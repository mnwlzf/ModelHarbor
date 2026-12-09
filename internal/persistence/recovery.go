package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// Recovery uses the existing explicit paid-probe opt-in. Disabled probing
// preserves the normal cooldown expiry behavior and never sends paid traffic.
func (s *Store) AutomaticRecovery(ctx context.Context, token int64, model, protocol string) (bool, error) {
	var enabled bool
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*)>0 FROM model_pool_config c JOIN model_pool_probes p ON p.token_id=c.token_id JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE c.token_id=? AND p.model=? AND p.protocol=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND json_extract(c.config,'$.enabled')=1 AND json_extract(c.config,'$.autoProbe')=1 AND EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=p.protocol)`, token, model, protocol).Scan(&enabled)
	return enabled, err
}

func recoveryScopes(ctx context.Context, tx *sql.Tx, w PoolWork, now time.Time) ([]domain.GatewayCooldown, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT g.scope,g.until_at,g.reason FROM gateway_cooldowns g WHERE g.scope=(SELECT 'account:'||account_id FROM account_tokens WHERE id=?) OR g.scope=? OR g.scope IN (SELECT 'channel:'||id FROM route_channels WHERE token_id=? AND upstream_model=?)`, w.TokenID, fmt.Sprintf("token:%d", w.TokenID), w.TokenID, w.Model)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []domain.GatewayCooldown{}
	blocked := false
	for rows.Next() {
		var c domain.GatewayCooldown
		if err = rows.Scan(&c.Scope, &c.Until, &c.Reason); err != nil {
			return nil, false, err
		}
		until, e := time.Parse(time.RFC3339Nano, c.Until)
		if e != nil || until.After(now) {
			blocked = true
		} else {
			out = append(out, c)
		}
	}
	return out, blocked, rows.Err()
}

// catalogFailure reports a failure of the catalog read itself. Every model of an
// unreadable catalog is unproven at once, so this is the one failure that may
// pause the whole key; it is still not a site or channel problem.
func catalogFailure(code string) bool {
	switch code {
	case "catalog_unavailable", "catalog_invalid":
		return true
	}
	return false
}

// modelLevelFailure reports failures caused by one model/protocol rather than by
// the site, account or key. Such a rejection must not freeze the whole origin,
// and must not extend account/key cooldowns.
func modelLevelFailure(code string) bool {
	switch code {
	case "upstream_request_rejected", "probe_feature_not_observed", "model_disabled", "model_missing":
		return true
	}
	return false
}

// keyLevelFailure reports failures that concern the key/credential (a rejected
// credential), not the site as a whole. They must back off this key only:
// writing the shared origin gate would silence every other account/key on the
// site, and extending account/key cooldowns from a capability probe would
// punish unrelated models.
func keyLevelFailure(code string) bool {
	switch code {
	case "upstream_auth_rejected":
		return true
	}
	return false
}

func reserveRecovery(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time) error {
	// Only combinations that ever worked can prove a cooldown has cleared, and
	// rotating by oldest test avoids probing the same broken model forever.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT p.model,p.protocol FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model JOIN account_tokens t ON t.id=p.token_id JOIN gateway_cooldowns g ON g.scope='account:'||t.account_id OR g.scope='token:'||t.id OR g.scope IN (SELECT 'channel:'||id FROM route_channels WHERE token_id=t.id AND upstream_model=p.model) WHERE p.token_id=? AND p.status IN ('passed','retry') AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 ORDER BY p.tested_at ASC, p.model, p.protocol`, w.TokenID)
	if err != nil {
		return err
	}
	type item struct{ model, protocol string }
	items := []item{}
	for rows.Next() {
		var i item
		if err = rows.Scan(&i.model, &i.protocol); err != nil {
			rows.Close()
			return err
		}
		items = append(items, i)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, i := range items {
		allowed := false
		for _, p := range w.Config.Protocols {
			if p == i.protocol {
				allowed = true
			}
		}
		if !allowed {
			continue
		}
		candidate := *w
		candidate.Model, candidate.Protocol = i.model, i.protocol
		scopes, blocked, e := recoveryScopes(ctx, tx, candidate, now)
		if e != nil {
			return e
		}
		if !blocked && len(scopes) > 0 {
			w.Model, w.Protocol, w.Recovery = i.model, i.protocol, scopes
			return nil
		}
	}
	return nil
}

// finishRecovery clears the cooldowns a successful probe proved, and otherwise
// only pushes back the cooldowns that the failure actually concerns. A single
// model/protocol rejection must never extend an account- or key-level cooldown,
// because that would take the whole key out of service for an unrelated model.
func finishRecovery(ctx context.Context, tx *sql.Tx, w PoolWork, status, code string, now time.Time) error {
	// An absent endpoint is a discovery verdict, not a health observation: it must
	// not clear cooldowns it did not disprove, and must not extend the ones it
	// does not concern.
	if status == "unsupported" {
		return nil
	}
	modelLevel := status != "passed" && modelLevelFailure(code)
	keyLevel := status != "passed" && keyLevelFailure(code)
	catalog := status != "passed" && catalogFailure(code)
	for _, c := range w.Recovery {
		switch {
		case status == "passed":
			// CAS: a concurrent real failure/Retry-After always takes precedence.
			if _, err := tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope=? AND until_at=? AND reason=?`, c.Scope, c.Until, c.Reason); err != nil {
				return err
			}
		case catalog:
			// An unreadable catalog says nothing about this model or this
			// channel; PoolWorkFailed pauses the key instead, so every existing
			// cooldown expires on its own schedule.
			continue
		case keyLevel:
			// Key-level failures are recorded as this key's own backoff by
			// PoolWorkFailed; a model probe must not extend account or channel
			// cooldowns that other models still use.
			continue
		case modelLevel && strings.HasPrefix(c.Scope, "channel:"):
			// Only this model's channel cooldown is affected; extend that one.
			if _, err := tx.ExecContext(ctx, `UPDATE gateway_cooldowns SET until_at=? WHERE scope=? AND until_at=? AND reason=?`, now.Add(15*time.Minute).UTC().Format(time.RFC3339Nano), c.Scope, c.Until, c.Reason); err != nil {
				return err
			}
		case modelLevel:
			// Account/key cooldowns belong to the whole credential: leave them to
			// expire on their own.
			continue
		default:
			if _, err := tx.ExecContext(ctx, `UPDATE gateway_cooldowns SET until_at=? WHERE scope=? AND until_at=? AND reason=?`, now.Add(15*time.Minute).UTC().Format(time.RFC3339Nano), c.Scope, c.Until, c.Reason); err != nil {
				return err
			}
		}
	}
	return nil
}
