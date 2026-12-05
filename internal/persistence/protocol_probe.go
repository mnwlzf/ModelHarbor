package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"modelharbor/internal/domain"
	"slices"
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
func reserveCodingFeature(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time) error {
	snapshot, err := protocolSnapshot(ctx, tx, w.TokenID)
	if err != nil {
		return err
	}
	endpoints, err := protocolEndpointHashes(ctx, tx, w.TokenID)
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

// probeCooldown keeps a feature quiet for half an hour after it was last
// attempted, so one broken capability cannot burn the whole visit budget. A
// reasoning_tools retry without an error code is the expected second half of a
// two-visit chain and must be allowed to run immediately.
func probeCooldown(feature string, e domain.ProtocolEvidence, now time.Time) bool {
	tested, err := time.Parse(time.RFC3339, e.TestedAt)
	if err != nil || tested.IsZero() || !now.Before(tested.Add(30*time.Minute)) {
		return false
	}
	return !(feature == "reasoning_tools" && e.Status == "retry" && e.ErrorCode == "")
}

// pendingReasoningToolsTurn reports whether the first half of a reasoning_tools
// probe is stored and still usable. Selecting `reasoning_tools` directly from
// this state is what makes the two-visit chain finish instead of waiting for the
// half-life re-check of an older pass.
func pendingReasoningToolsTurn(ctx context.Context, tx *sql.Tx, token int64, credential, endpoint, model, protocol, client string, now time.Time) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=? AND credential=? AND expires_at>? AND kind='reasoning_tools_start'`, token, model, protocol, client, credential, now.Unix()).Scan(&count)
	return count > 0, err
}

// probeChainFeature continues a two-visit capability instead of restarting it
// when the stored context is still available; otherwise it starts a new chain.
func probeChainFeature(ctx context.Context, tx *sql.Tx, token int64, credential, endpoint, model, protocol, client, feature string, now time.Time) (string, error) {
	if feature == "tool_roundtrip" || feature == "reasoning_tools" {
		kind := "tools"
		if feature == "reasoning_tools" {
			kind = "reasoning_tools_start"
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=? AND credential=? AND expires_at>? AND kind=?`, token, model, protocol, client, credential, now.Unix(), kind).Scan(&count); err != nil {
			return "", err
		}
		if count == 0 {
			return kind, nil
		}
	}
	if feature == "continuation" {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_states WHERE token_id=? AND model=? AND credential=? AND expires_at>?`, token, model, credential, now.Unix()).Scan(&count); err != nil {
			return "", err
		}
		if count == 0 {
			return "continuation_start", nil
		}
	}
	return feature, nil
}

type ProbeToolTurn struct{ ID, Name, Arguments, Reasoning string }

func (s *Store) ProbeToolTurn(ctx context.Context, w PoolWork, now time.Time) (ProbeToolTurn, error) {
	var v ProbeToolTurn
	kind := "tools"
	if w.Feature == "reasoning_tools" {
		kind = "reasoning_tools_start"
	}
	var encrypted string
	err := s.DB.QueryRowContext(ctx, `SELECT call_id,name,arguments,context FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=? AND credential=? AND endpoint=? AND expires_at>? AND kind=?`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol, w.SealedKey, w.ProtocolSnapshot.Endpoint, now.Unix(), kind).Scan(&v.ID, &v.Name, &v.Arguments, &encrypted)
	if err == nil && encrypted != "" {
		var raw string
		raw, err = s.Vault.Open(encrypted, fmt.Sprintf("probe-reasoning:%d", w.TokenID))
		if err == nil {
			err = json.Unmarshal([]byte(raw), &v.Reasoning)
		}
	}
	return v, err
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
	if w.Feature == "continuation" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_states WHERE token_id=? AND model=?`, w.TokenID, w.Model); err != nil {
			return err
		}
	}
	if turn != nil && status == "passed" {
		_, err = tx.ExecContext(ctx, `INSERT INTO protocol_probe_turns(token_id,model,protocol,client_protocol,call_id,name,arguments,credential,endpoint,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(token_id,model,protocol,client_protocol) DO UPDATE SET call_id=excluded.call_id,name=excluded.name,arguments=excluded.arguments,credential=excluded.credential,endpoint=excluded.endpoint,expires_at=excluded.expires_at`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol, turn.ID, turn.Name, turn.Arguments, w.SealedKey, probeEndpoint, now.Add(30*time.Minute).Unix())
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
	return tx.Commit()
}

// transientProbeFailure lists failures that do not disprove the capability: a
// rate limit, an ambiguous transport/response failure, or local probe-context
// expiry. Everything else (explicit 4xx, wrong tool shape, conversion rejection)
// is a hard verdict and must clear the older pass.
func transientProbeFailure(code string) bool {
	switch code {
	case "probe_tool_context_expired", "probe_response_context_expired", "probe_feature_not_observed",
		"protocol_conversion_unsupported",
		"upstream_rate_limited", "upstream_http_error", "upstream_transport_unknown",
		"upstream_body_incomplete", "upstream_invalid_json", "upstream_error_envelope",
		"upstream_stream_incomplete", "upstream_response_failed", "endpoint_unavailable":
		return true
	}
	return false
}

// retainedPassedEvidence reports whether the stored evidence for exactly this
// capability is still an unexpired pass for the same credential, endpoint and
// evidence revision. A row written for a different endpoint (or an older
// scoring revision) proves nothing about the current target and must not shadow
// a failure.
func retainedPassedEvidence(ctx context.Context, tx *sql.Tx, token int64, model, client, upstream, feature string, snapshot ProtocolSnapshot, now time.Time) (bool, error) {
	var status, credential, endpoint string
	var valid int64
	var version int
	err := tx.QueryRowContext(ctx, `SELECT status,valid_until,credential,endpoint,version FROM protocol_evidence WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature=?`, token, model, client, upstream, feature).Scan(&status, &valid, &credential, &endpoint, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if credential != snapshot.Credential || endpoint != snapshot.Endpoint || version != ProtocolEvidenceVersion {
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
