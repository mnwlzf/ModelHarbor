package persistence

import (
	"context"
	"database/sql"
	"fmt"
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

func reserveRecovery(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time) error {
	// Oldest failure first, one minimal protocol request per reserved visit.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT p.model,p.protocol FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model JOIN account_tokens t ON t.id=p.token_id JOIN gateway_cooldowns g ON g.scope='account:'||t.account_id OR g.scope='token:'||t.id OR g.scope IN (SELECT 'channel:'||id FROM route_channels WHERE token_id=t.id AND upstream_model=p.model) WHERE p.token_id=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 ORDER BY p.model,p.protocol`, w.TokenID)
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

func finishRecovery(ctx context.Context, tx *sql.Tx, w PoolWork, status string, now time.Time) error {
	for _, c := range w.Recovery {
		if status == "passed" {
			// CAS: a concurrent real failure/Retry-After always takes precedence.
			if _, err := tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope=? AND until_at=? AND reason=?`, c.Scope, c.Until, c.Reason); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE gateway_cooldowns SET until_at=? WHERE scope=? AND until_at=? AND reason=?`, now.Add(15*time.Minute).UTC().Format(time.RFC3339Nano), c.Scope, c.Until, c.Reason); err != nil {
				return err
			}
		}
	}
	return nil
}
