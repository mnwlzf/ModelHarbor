package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"modelharbor/internal/domain"
	"slices"
	"time"
)

// Every feature is one gated visit, including the follow-up tool turn. No
// feature runs outside the configured daily/hourly/origin request budgets.
func reserveCodingFeature(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time) error {
	snapshot, err := protocolSnapshot(ctx, tx, w.TokenID)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.model,p.protocol FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE p.token_id=? AND p.credential=? AND p.status IN ('passed','retry') AND p.valid_until>? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 ORDER BY p.model,p.protocol`, w.TokenID, w.SealedKey, now.Unix())
	if err != nil {
		return err
	}
	type item struct{ model, protocol string }
	items := []item{}
	for rows.Next() {
		var v item
		if err = rows.Scan(&v.model, &v.protocol); err != nil {
			rows.Close()
			return err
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
	for _, v := range items {
		clients := []string{v.protocol}
		for _, client := range w.Config.ProbeClientProtocols {
			if !slices.Contains(clients, client) {
				clients = append(clients, client)
			}
		}
		for _, client := range clients {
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
					continue
				}
				tested, _ := time.Parse(time.RFC3339, e.TestedAt)
				if !tested.IsZero() && now.Before(tested.Add(30*time.Minute)) && !(feature == "reasoning_tools" && e.Status == "retry" && e.ErrorCode == "") {
					blocked[feature] = true
					continue
				}
				if feature == "tool_roundtrip" || feature == "reasoning_tools" {
					kind := "tools"
					if feature == "reasoning_tools" {
						kind = "reasoning_tools_start"
					}
					var count int
					if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_turns WHERE token_id=? AND model=? AND protocol=? AND client_protocol=? AND credential=? AND endpoint=? AND expires_at>? AND kind=?`, w.TokenID, v.model, v.protocol, client, w.SealedKey, snapshot.Endpoint, now.Unix(), kind).Scan(&count); err != nil {
						return err
					}
					if count == 0 {
						feature = kind
					}
				}
				if feature == "continuation" {
					var count int
					if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_states WHERE token_id=? AND model=? AND credential=? AND endpoint=? AND expires_at>?`, w.TokenID, v.model, w.SealedKey, snapshot.Endpoint, now.Unix()).Scan(&count); err != nil {
						return err
					}
					if count == 0 {
						feature = "continuation_start"
					}
				}
				w.Model, w.Protocol, w.Feature = v.model, v.protocol, feature
				w.ClientProtocol = client
				return nil
			}
		}
	}
	return nil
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
	if snapshot != w.ProtocolSnapshot {
		return ErrRouteConflict
	}
	if w.Feature == "continuation" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_states WHERE token_id=? AND model=?`, w.TokenID, w.Model); err != nil {
			return err
		}
	}
	if turn != nil && status == "passed" {
		_, err = tx.ExecContext(ctx, `INSERT INTO protocol_probe_turns(token_id,model,protocol,client_protocol,call_id,name,arguments,credential,endpoint,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(token_id,model,protocol,client_protocol) DO UPDATE SET call_id=excluded.call_id,name=excluded.name,arguments=excluded.arguments,credential=excluded.credential,endpoint=excluded.endpoint,expires_at=excluded.expires_at`, w.TokenID, w.Model, w.Protocol, w.ClientProtocol, turn.ID, turn.Name, turn.Arguments, w.SealedKey, snapshot.Endpoint, now.Add(30*time.Minute).Unix())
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
			status = "retry"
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
