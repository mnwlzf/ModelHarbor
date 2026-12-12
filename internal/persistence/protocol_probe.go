package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"modelharbor/internal/domain"
	"slices"
	"strings"
	"time"
)

// reserveCodingFeature selects at most one gated capability visit per
// reservation, including the follow-up tool turn. No feature runs outside the
// configured daily/hourly/origin request budgets.
//
// Selection happens in two rounds.
//
// Round one keeps the original precedence: only features that were never tested,
// expired, failed, or are waiting for their retry slot are candidates. A
// capability that is genuinely unknown or broken must never queue behind the
// re-verification of a capability that already passed, otherwise a large
// all-passing evidence set could delay a real regression indefinitely.
//
// Round two runs only when round one produced no candidate at all. It re-tests
// `passed` evidence whose validity is at least half spent
// (now >= tested_at + (valid_until-tested_at)/2), longest-untested first. That
// turns expiry from a cliff into a rolling re-check: a capability that silently
// degrades is noticed while the previous evidence is still valid, so routing and
// the UI are not forced to discover the regression through a failed real
// request. A re-check consumes the same visit budget as any other probe, skips
// features whose prerequisite just failed, and never retries a feature that is
// already inside its retry cooldown.
//
// window is the key's traffic freshness window (see trafficWindow): a capability
// that live business traffic proved inside it is skipped, exactly like a channel
// proven by traffic is skipped in the pool bands. That is per dimension
// (token × model × client × upstream × feature), so chat traffic can never
// postpone a tools re-check.
func reserveCodingFeature(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time, window time.Duration) error {
	snapshot, err := protocolSnapshot(ctx, tx, w.TokenID)
	if err != nil {
		return err
	}
	endpoints, err := protocolEndpointHashes(ctx, tx, w.TokenID)
	if err != nil {
		return err
	}
	// The capability-dimension traffic gate is resolved once per reservation: it
	// is one read of the evidence table, and every candidate below shares it.
	fresh, err := freshBusinessFeatures(ctx, tx, w, snapshot, now, window)
	if err != nil {
		return err
	}
	allowedEndpoint := map[string]bool{"": true}
	for _, h := range endpoints {
		allowedEndpoint[h] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.model,p.protocol,p.endpoint FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE p.token_id=? AND p.credential=? AND p.status IN ('passed','retry') AND p.valid_until>? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 ORDER BY p.model,p.protocol`, w.TokenID, w.SealedKey, now.Unix())
	if err != nil {
		return err
	}
	type item struct{ model, protocol string }
	items := []item{}
	for rows.Next() {
		var v item
		var endpoint string
		if err = rows.Scan(&v.model, &v.protocol, &endpoint); err != nil {
			rows.Close()
			return err
		}
		if !allowedEndpoint[endpoint] {
			continue
		}
		if slices.Contains(w.Config.Protocols, v.protocol) {
			items = append(items, v)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// refresh is the most overdue half-life re-check seen in round one. It is
	// only used when round one finds nothing to test.
	type refresh struct {
		model, protocol, client, feature string
		tested                           int64
	}
	var overdue refresh
	for _, v := range items {
		clients := []string{v.protocol}
		for _, client := range w.Config.ProbeClientProtocols {
			if !slices.Contains(clients, client) {
				clients = append(clients, client)
			}
		}
		for _, client := range clients {
			// A completed reasoning_tools_start stores only the first-turn context.
			// The follow-up must run next, even though the capability's previous
			// evidence (if any) is still valid and would otherwise be skipped by
			// round one and by the half-life re-check.
			if w.Config.ProbeReasoning && client != "gemini" && v.protocol != "gemini" {
				pending, e := pendingReasoningToolsTurn(ctx, tx, w.TokenID, w.SealedKey, snapshot.Endpoint, v.model, v.protocol, client, now)
				if e != nil {
					return e
				}
				if pending {
					feature, e := probeChainFeature(ctx, tx, w.TokenID, w.SealedKey, snapshot.Endpoint, v.model, v.protocol, client, "reasoning_tools", now)
					if e != nil {
						return e
					}
					w.Model, w.Protocol, w.Feature = v.model, v.protocol, feature
					w.ClientProtocol = client
					return nil
				}
			}
			features := []string{"streaming", "tools", "tool_roundtrip", "streaming_tools"}
			if client != v.protocol {
				features = append([]string{"basic"}, features...)
			}
			if w.Config.ProbeReasoning && client != "gemini" && v.protocol != "gemini" {
				features = append(features, "reasoning", "streaming_reasoning", "reasoning_tools")
			}
			if w.Config.ProbeContinuation && client == "responses" && v.protocol == "responses" {
				features = append(features, "continuation")
			}
			blocked := map[string]bool{}
			for _, feature := range features {
				// Only skip features whose prerequisite just failed or is cooling
				// down; independent capabilities must not be starved by an
				// unrelated failure earlier in the chain.
				if prereqBlocked(feature, blocked) {
					continue
				}
				// 真实流量刚证明过这个能力维度：不再花一次合成探测，也不允许它进入
				// 半衰期复检候选。只按 (client, upstream, feature) 生效——chat 的
				// 流量不能替 tools 的证据说话，一个维度的流量也不能替另一个维度。
				// 失败/冷却分支不受影响：能进这张表的只有仍然有效的 passed 业务证据。
				if fresh[featureTrafficKey(v.model, client, v.protocol, feature)] {
					continue
				}
				e, err := protocolEvidence(ctx, tx, w.TokenID, v.model, client, v.protocol, feature, snapshot, now)
				if err != nil {
					return err
				}
				if e.Status == "passed" {
					// Round one never re-tests a pass; the candidate is remembered
					// for round two only once half of its lifetime is gone.
					if tested, ok := refreshCandidate(e, now); ok && !probeCooldown(feature, e, now) {
						if overdue.model == "" || tested < overdue.tested {
							overdue = refresh{model: v.model, protocol: v.protocol, client: client, feature: feature, tested: tested}
						}
					}
					continue
				}
				if probeCooldown(feature, e, now) {
					blocked[feature] = true
					continue
				}
				feature, err = probeChainFeature(ctx, tx, w.TokenID, w.SealedKey, snapshot.Endpoint, v.model, v.protocol, client, feature, now)
				if err != nil {
					return err
				}
				w.Model, w.Protocol, w.Feature = v.model, v.protocol, feature
				w.ClientProtocol = client
				return nil
			}
		}
	}
	if overdue.model == "" {
		return nil
	}
	feature, err := probeChainFeature(ctx, tx, w.TokenID, w.SealedKey, snapshot.Endpoint, overdue.model, overdue.protocol, overdue.client, overdue.feature, now)
	if err != nil {
		return err
	}
	w.Model, w.Protocol, w.Feature = overdue.model, overdue.protocol, feature
	w.ClientProtocol = overdue.client
	return nil
}

// featureTrafficKey identifies one capability dimension: the triple the evidence
// table is keyed by, plus the feature itself.
func featureTrafficKey(model, client, upstream, feature string) string {
	return model + "\x00" + client + "\x00" + upstream + "\x00" + feature
}

// freshBusinessFeatures returns the capability dimensions that live business
// traffic proved inside the freshness window. Only a still-valid `passed`
// business row counts: a failed or expired one is exactly what the probe is for,
// and a row written for another credential or configuration says nothing about
// the target this key uses now.
func freshBusinessFeatures(ctx context.Context, tx *sql.Tx, w *PoolWork, snapshot ProtocolSnapshot, now time.Time, window time.Duration) (map[string]bool, error) {
	fresh := map[string]bool{}
	if window <= 0 || tx == nil || w == nil {
		return fresh, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT model,client_protocol,upstream_protocol,feature FROM protocol_evidence WHERE token_id=? AND source='business_request' AND status='passed' AND valid_until>? AND tested_at>? AND credential=? AND version=? AND (config='' OR ?='' OR config=?)`, w.TokenID, now.Unix(), now.Add(-window).Unix(), snapshot.Credential, ProtocolEvidenceVersion, snapshot.Config, snapshot.Config)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var model, client, upstream, feature string
		if err := rows.Scan(&model, &client, &upstream, &feature); err != nil {
			return nil, err
		}
		fresh[featureTrafficKey(model, client, upstream, feature)] = true
	}
	return fresh, rows.Err()
}

// refreshCandidate reports whether a still-valid `passed` evidence has spent at
// least half of its lifetime, and returns the time it was tested so callers can
// prefer the longest-untested capability.
func refreshCandidate(e domain.ProtocolEvidence, now time.Time) (int64, bool) {
	tested, err := time.Parse(time.RFC3339, e.TestedAt)
	if err != nil || tested.IsZero() {
		return 0, false
	}
	valid, err := time.Parse(time.RFC3339, e.ValidUntil)
	if err != nil || !valid.After(tested) || now.Before(tested.Add(valid.Sub(tested)/2)) {
		return 0, false
	}
	return tested.Unix(), true
}

// probeCooldown keeps a feature quiet after it was last attempted, so one broken
// capability cannot burn the whole visit budget. The window grows with the number
// of consecutive failures (the same curve the model probe uses) and is capped so a
// capability is never parked forever by a transient upstream problem. A
// reasoning_tools retry without an error code is the expected second half of a
// two-visit chain and must be allowed to run immediately.
func probeCooldown(feature string, e domain.ProtocolEvidence, now time.Time) bool {
	tested, err := time.Parse(time.RFC3339, e.TestedAt)
	if err != nil || tested.IsZero() {
		return false
	}
	window := probeRetryDelay(e.FailCount)
	if window > probeParkDelay {
		window = probeParkDelay
	}
	if !now.Before(tested.Add(window)) {
		return false
	}
	return !(feature == "reasoning_tools" && e.Status == "retry" && e.ErrorCode == "")
}

// probeTurnKind maps a capability feature to the stored context kind. Both
// halves of a two-visit chain share the same chain row, so the same function
// decides which context a visit may continue.
func probeTurnKind(feature string) string {
	if feature == "reasoning_tools" {
		return "reasoning_tools_start"
	}
	return "tools"
}

// probeStore is the subset of *sql.DB and *sql.Tx the probe-context helpers need.
type probeStore interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// probeTurnEndpointHashes returns every endpoint fingerprint the key currently
// exposes. A stored turn may only be continued while its host is still one of
// them: a turn recorded for a removed host can never succeed upstream.
func probeTurnEndpointHashes(ctx context.Context, db queryRower, token int64) ([]string, error) {
	bases, err := endpointBaseURLs(ctx, db, token)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(bases))
	for hash := range bases {
		out = append(out, hash)
	}
	return out, nil
}

// endpointInSQL restricts a query to the currently configured endpoint hashes.
// No hash means every recorded turn is stale, hence "AND 0".
func endpointInSQL(column string, hashes []string) (string, []any) {
	if len(hashes) == 0 {
		return " AND 0", nil
	}
	marks := make([]string, len(hashes))
	args := make([]any, len(hashes))
	for i, h := range hashes {
		marks[i] = "?"
		args[i] = h
	}
	return " AND " + column + " IN (" + strings.Join(marks, ",") + ")", args
}

// invalidateStaleProbeTurns deletes turns that name a host the key no longer
// exposes. Keeping them made the reservation keep picking a follow-up that could
// never run, so the chain was rebuilt forever.
func invalidateStaleProbeTurns(ctx context.Context, db probeStore, token int64, hashes []string) error {
	if len(hashes) == 0 {
		_, err := db.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE token_id=? AND endpoint<>''`, token)
		return err
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(hashes)), ",")
	args := []any{token}
	for _, h := range hashes {
		args = append(args, h)
	}
	_, err := db.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE token_id=? AND endpoint<>'' AND endpoint NOT IN (`+marks+`)`, args...)
	return err
}

// pendingReasoningToolsTurn reports whether the first half of a reasoning_tools
// probe is stored for a host the key still exposes. Selecting `reasoning_tools`
// directly from this state is what makes the two-visit chain finish instead of
// waiting for the half-life re-check of an older pass.
func pendingReasoningToolsTurn(ctx context.Context, tx *sql.Tx, token int64, credential, endpoint, model, protocol, client string, now time.Time) (bool, error) {
	hashes, err := probeTurnEndpointHashes(ctx, tx, token)
	if err != nil {
		return false, err
	}
	if err = invalidateStaleProbeTurns(ctx, tx, token, hashes); err != nil {
		return false, err
	}
	filter, args := endpointInSQL("endpoint", hashes)
	args = append([]any{token, model, protocol, client, credential, now.Unix()}, args...)
	var count int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=? AND credential=? AND expires_at>? AND kind='reasoning_tools_start'`+filter, args...).Scan(&count)
	return count > 0, err
}

// probeChainFeature continues a two-visit capability instead of restarting it
// when the stored context is still available on a live endpoint; otherwise it
// starts a new chain.
func probeChainFeature(ctx context.Context, tx *sql.Tx, token int64, credential, endpoint, model, protocol, client, feature string, now time.Time) (string, error) {
	if feature == "tool_roundtrip" || feature == "reasoning_tools" {
		kind := probeTurnKind(feature)
		hashes, err := probeTurnEndpointHashes(ctx, tx, token)
		if err != nil {
			return "", err
		}
		if err = invalidateStaleProbeTurns(ctx, tx, token, hashes); err != nil {
			return "", err
		}
		filter, filterArgs := endpointInSQL("endpoint", hashes)
		args := append([]any{token, model, protocol, client, credential, now.Unix(), kind}, filterArgs...)
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=? AND credential=? AND expires_at>? AND kind=?`+filter, args...).Scan(&count); err != nil {
			return "", err
		}
		if count == 0 {
			return kind, nil
		}
	}
	if feature == "continuation" {
		// Same endpoint discipline as protocol_probe_states: a state pinned to a
		// host that is no longer configured must not be resumed. A legacy row
		// without a fingerprint is still usable through its pinned base URL.
		hashes, err := probeTurnEndpointHashes(ctx, tx, token)
		if err != nil {
			return "", err
		}
		filter, filterArgs := endpointAllowedSQL("endpoint", hashes)
		args := append([]any{token, model, credential, now.Unix()}, filterArgs...)
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_states WHERE token_id=? AND model=? AND credential=? AND expires_at>?`+filter, args...).Scan(&count); err != nil {
			return "", err
		}
		if count == 0 {
			return "continuation_start", nil
		}
	}
	return feature, nil
}

type ProbeToolTurn struct{ ID, Name, Arguments, Reasoning, BaseURL string }

// ProbeToolTurn loads the stored first-turn context of a two-visit chain. The
// lookup is bound to the concrete endpoint fingerprint (the host that accepted
// the tool call), so a turn produced on endpoint A is never replayed on sibling
// endpoint B. A turn whose base URL was removed or disabled is failed and
// dropped here, because no later visit could continue it.
func (s *Store) ProbeToolTurn(ctx context.Context, w PoolWork, now time.Time) (ProbeToolTurn, error) {
	var v ProbeToolTurn
	var encrypted string
	err := s.DB.QueryRowContext(ctx, `SELECT call_id,name,arguments,context,base_url FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=? AND credential=? AND endpoint=? AND expires_at>? AND kind=?`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol, w.SealedKey, w.ProtocolSnapshot.Endpoint, now.Unix(), probeTurnKind(w.Feature)).Scan(&v.ID, &v.Name, &v.Arguments, &encrypted, &v.BaseURL)
	if err != nil {
		return v, err
	}
	if v.BaseURL != "" {
		live, err := probeBaseConfigured(ctx, s.DB, w.TokenID, v.BaseURL)
		if err != nil {
			return ProbeToolTurn{}, err
		}
		if !live {
			if _, err = s.DB.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=?`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol); err != nil {
				return ProbeToolTurn{}, err
			}
			return ProbeToolTurn{}, sql.ErrNoRows
		}
	} else if v.BaseURL, err = endpointBaseURL(ctx, s.DB, w.TokenID, w.ProtocolSnapshot.Endpoint); err != nil {
		return ProbeToolTurn{}, err
	}
	if encrypted != "" {
		var raw string
		raw, err = s.Vault.Open(encrypted, fmt.Sprintf("probe-reasoning:%d", w.TokenID))
		if err == nil {
			err = json.Unmarshal([]byte(raw), &v.Reasoning)
		}
	}
	return v, err
}

// ProbeToolTurnBase returns the base URL of the stored first turn of this chain
// while it is still usable, so the caller can send the follow-up to the host that
// produced the tool-call id instead of letting endpoint rotation pick a sibling.
func (s *Store) ProbeToolTurnBase(ctx context.Context, w PoolWork, now time.Time) (string, error) {
	var endpoint, baseURL string
	err := s.DB.QueryRowContext(ctx, `SELECT endpoint,base_url FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=? AND credential=? AND expires_at>? AND kind=?`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol, w.SealedKey, now.Unix(), probeTurnKind(w.Feature)).Scan(&endpoint, &baseURL)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	hashes, err := probeTurnEndpointHashes(ctx, s.DB, w.TokenID)
	if err != nil {
		return "", err
	}
	live := slices.Contains(hashes, endpoint)
	if live && baseURL != "" {
		live, err = probeBaseConfigured(ctx, s.DB, w.TokenID, baseURL)
		if err != nil {
			return "", err
		}
	}
	if !live {
		if _, err = s.DB.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=?`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol); err != nil {
			return "", err
		}
		return "", nil
	}
	if baseURL == "" {
		baseURL, err = endpointBaseURL(ctx, s.DB, w.TokenID, endpoint)
	}
	return baseURL, err
}

// probeBaseConfigured reports whether base is still one of the key's enabled
// inference bases (the primary address or one of its apiEndpoints).
func probeBaseConfigured(ctx context.Context, db queryRower, token int64, base string) (bool, error) {
	bases, err := endpointBaseURLs(ctx, db, token)
	if err != nil {
		return false, err
	}
	for _, candidate := range bases {
		if candidate == base {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) CommitCodingProbe(ctx context.Context, w PoolWork, status, code string, turn *ProbeToolTurn, now time.Time, observations ...domain.ProtocolProbeObservation) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = poolCurrent(ctx, tx, w); err != nil {
		return err
	}
	snapshot, err := protocolSnapshot(ctx, tx, w.TokenID)
	if err != nil {
		return err
	}
	if w.ProtocolSnapshot.Credential != "" || w.ProtocolSnapshot.Endpoint != "" || w.ProtocolSnapshot.Config != "" {
		if w.ProtocolSnapshot.Config != "" {
			if snapshot.Credential != w.ProtocolSnapshot.Credential || snapshot.Config != w.ProtocolSnapshot.Config {
				return ErrRouteConflict
			}
		} else if snapshot != w.ProtocolSnapshot {
			return ErrRouteConflict
		}
	}
	probeEndpoint := w.ProtocolSnapshot.Endpoint
	if probeEndpoint == "" {
		probeEndpoint = snapshot.Endpoint
	}
	// The turn is continued on the host that produced it, so its base URL is
	// recorded next to the fingerprint and validated before it is written.
	probeBase, err := endpointBaseURL(ctx, tx, w.TokenID, probeEndpoint)
	if err != nil {
		return err
	}
	if w.Feature == "continuation" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_states WHERE token_id=? AND model=?`, w.TokenID, w.Model); err != nil {
			return err
		}
	}
	if turn != nil && status == "passed" {
		_, err = tx.ExecContext(ctx, `INSERT INTO protocol_probe_turns(token_id,model,protocol,client_protocol,call_id,name,arguments,credential,endpoint,base_url,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(token_id,model,protocol,client_protocol) DO UPDATE SET call_id=excluded.call_id,name=excluded.name,arguments=excluded.arguments,credential=excluded.credential,endpoint=excluded.endpoint,base_url=excluded.base_url,expires_at=excluded.expires_at`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol, turn.ID, turn.Name, turn.Arguments, w.SealedKey, probeEndpoint, probeBase, now.Add(30*time.Minute).Unix())
		if err != nil {
			return err
		}
		encrypted, e := marshalProbeReasoning(s, w.TokenID, turn.Reasoning)
		if e != nil {
			return e
		}
		if _, err = tx.ExecContext(ctx, `UPDATE protocol_probe_turns SET kind=?,context=? WHERE token_id=? AND model=? AND protocol=? AND client_protocol=?`, w.Feature, encrypted, w.TokenID, w.Model, w.Protocol, w.ClientProtocol); err != nil {
			return err
		}
	}
	if w.Feature == "tool_roundtrip" || w.Feature == "reasoning_tools" || status != "passed" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=?`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE expires_at<=?`, now.Unix()); err != nil {
		return err
	}
	// A turn recorded for an endpoint the site no longer exposes (or whose
	// options changed) can never be continued; drop it so the next reservation
	// starts a fresh chain instead of retrying a dead context forever.
	if hashes, e := probeTurnEndpointHashes(ctx, tx, w.TokenID); e != nil {
		return e
	} else if e = invalidateStaleProbeTurns(ctx, tx, w.TokenID, hashes); e != nil {
		return e
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=? WHERE token_id=?`, code, w.TokenID); err != nil {
		return err
	}
	feature := w.Feature
	if feature == "reasoning_tools_start" {
		feature = "reasoning_tools"
		if status == "passed" {
			// The first turn only emitted the tool call. It is not evidence that
			// reasoning_tools works, so it must neither overwrite the stored
			// verdict nor advance tested_at (which would push the follow-up
			// behind the half-life re-check and leave the chain unfinished).
			if err = s.recordProbeOutcome(ctx, tx, w, status, code, "", observationUsage(observations), observationPool(observations), now); err != nil {
				return err
			}
			return tx.Commit()
		}
	}
	// A failed attempt must not revoke evidence that is still valid. The attempt
	// may have failed for a transient reason (an upstream blip, a rate limit, a
	// sibling host answering), and until valid_until the earlier pass is still
	// the best proof that the capability works. Writing `failed` would flip
	// routing and the UI to broken before the evidence actually expired, so a
	// downgrade is recorded as `retry`: saveProtocolEvidence keeps the stored
	// valid_until for a retry on the same credential/endpoint/revision, which
	// keeps the capability usable while still advancing attempt bookkeeping (and
	// therefore the retry cooldown).
	if status == "failed" {
		// Only a transient failure may keep an earlier still-valid pass. An
		// explicit body/auth rejection (400/401/403/404/422) or a probe that
		// produced the wrong shape disproves the capability for this chain and
		// must revoke the old pass instead of being rewritten as `retry`.
		if transientProbeFailure(code) {
			kept, err := retainedPassedEvidence(ctx, tx, w.TokenID, w.Model, w.ClientProtocol, w.Protocol, feature, w.ProtocolSnapshot, now)
			if err != nil {
				return err
			}
			if kept {
				status = "retry"
			}
		}
	}
	if err = saveProtocolEvidence(ctx, tx, w.TokenID, w.Model, w.ClientProtocol, w.Protocol, feature, status, code, "coding_probe", w.ProtocolSnapshot, now, time.Duration(w.Config.ProbeValidityHours)*time.Hour); err != nil {
		return err
	}
	if len(observations) > 0 {
		raw, err := json.Marshal(observations[0])
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE protocol_evidence SET observation=? WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature=? AND tested_at=?`, string(raw), w.TokenID, w.Model, w.ClientProtocol, w.Protocol, feature, now.Unix()); err != nil {
			return err
		}
	}
	if err = s.recordProbeOutcome(ctx, tx, w, status, code, "", observationUsage(observations), observationPool(observations), now); err != nil {
		return err
	}
	return tx.Commit()
}

// observationUsage / observationPool read the optional observation argument of
// the commit functions without repeating the nil check in every branch.
func observationUsage(obs []domain.ProtocolProbeObservation) domain.Usage {
	if len(obs) == 0 {
		return domain.Usage{}
	}
	return obs[0].Usage
}

func observationPool(obs []domain.ProtocolProbeObservation) domain.PoolObservation {
	if len(obs) == 0 {
		return domain.PoolObservation{}
	}
	return obs[0].PoolObservation
}

// transientProbeFailure lists failures that do not disprove the capability: a
// rate limit, an ambiguous transport/response failure, or local probe-context
// expiry. Everything else (explicit 4xx, wrong tool shape, conversion rejection,
// and a 200 that simply never showed the feature) is a hard verdict and must
// clear the older pass.
//
// `probe_feature_not_observed` and `protocol_conversion_unsupported` used to sit
// in this list, which meant a capability that had silently degraded kept its old
// "passed" validity forever: a 200 without the promised tool/thinking/continuation
// block is evidence against the capability, not a retryable accident.
func transientProbeFailure(code string) bool {
	switch code {
	case "probe_tool_context_expired", "probe_response_context_expired",
		"upstream_rate_limited", "upstream_http_error", "upstream_transport_unknown",
		"upstream_body_incomplete", "upstream_invalid_json", "upstream_error_envelope",
		"upstream_stream_incomplete", "upstream_response_failed", "endpoint_unavailable":
		return true
	}
	return false
}

// retainedPassedEvidence reports whether the stored evidence for exactly this
// capability is still an unexpired pass for the same credential, configuration and
// evidence revision. The endpoint is deliberately not part of the identity: a site
// with several apiEndpoints probes them in rotation, and a transient failure on one
// endpoint says nothing about the pass another endpoint earned. The configuration
// fingerprint *is* part of it: after an endpoint or proxy change the old proof
// describes a target that no longer exists, and inheriting it would promote a
// transient failure on the new target to "passed".
func retainedPassedEvidence(ctx context.Context, tx *sql.Tx, token int64, model, client, upstream, feature string, snapshot ProtocolSnapshot, now time.Time) (bool, error) {
	var status, credential, config string
	var valid int64
	var version int
	err := tx.QueryRowContext(ctx, `SELECT status,valid_until,credential,config,version FROM protocol_evidence WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature=?`, token, model, client, upstream, feature).Scan(&status, &valid, &credential, &config, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if credential != snapshot.Credential || version != ProtocolEvidenceVersion {
		return false, nil
	}
	if config != "" && snapshot.Config != "" && config != snapshot.Config {
		return false, nil
	}
	return (status == "passed" || status == "retry") && valid > now.Unix(), nil
}

// probePrerequisites lists the only dependencies between advanced capabilities.
// Everything else is independent: a failure in `tools` must not starve
// `reasoning` or `continuation` for thirty minutes.
var probePrerequisites = map[string][]string{
	"tool_roundtrip":      {"tools"},
	"streaming_tools":     {"tools", "streaming"},
	"streaming_reasoning": {"reasoning", "streaming"},
	"reasoning_tools":     {"reasoning", "tools"},
}

func prereqBlocked(feature string, blocked map[string]bool) bool {
	for _, prerequisite := range probePrerequisites[feature] {
		if blocked[prerequisite] {
			return true
		}
	}
	return false
}
