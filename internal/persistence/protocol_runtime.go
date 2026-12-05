package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"modelharbor/internal/domain"
)

func (s *Store) migrateProtocolRuntime() error {
	if _, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS model_pool_origin_reads(id INTEGER PRIMARY KEY,origin TEXT NOT NULL,at INTEGER NOT NULL,request_count INTEGER NOT NULL);CREATE INDEX IF NOT EXISTS pool_origin_reads_budget ON model_pool_origin_reads(origin,at);INSERT INTO model_pool_origin_reads(origin,at,request_count) SELECT origin,at,request_count FROM model_pool_visits WHERE kind IN ('catalog','probe') AND NOT EXISTS(SELECT 1 FROM schema_migrations WHERE name='pool_origin_budget_v1');INSERT OR IGNORE INTO schema_migrations(name) VALUES('pool_origin_budget_v1')`); err != nil {
		return err
	}
	if err := s.requireColumns("protocol_probe_turns", map[string]string{"kind": "TEXT NOT NULL DEFAULT 'tools'", "context": "TEXT NOT NULL DEFAULT ''"}); err != nil {
		return err
	}
	_, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS passive_tool_calls(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,key_id INTEGER NOT NULL,model TEXT NOT NULL,client_protocol TEXT NOT NULL,upstream_protocol TEXT NOT NULL,call_hash TEXT NOT NULL,credential TEXT NOT NULL,endpoint TEXT NOT NULL,expires_at INTEGER NOT NULL,PRIMARY KEY(token_id,key_id,model,client_protocol,upstream_protocol,call_hash));CREATE INDEX IF NOT EXISTS passive_calls_expiry ON passive_tool_calls(expires_at)`)
	if err != nil {
		return err
	}
	return s.requireColumns("passive_tool_calls", map[string]string{"reasoning": "INTEGER NOT NULL DEFAULT 0"})
}

type BusinessObservation struct {
	TokenID, KeyID          int64
	Model, Client, Upstream string
	Snapshot                ProtocolSnapshot
	Features                []string
	Calls, Results          []string
	Reasoning               bool
	Observation             domain.ProtocolProbeObservation
}

// SaveBusinessObservation receives feature flags and IDs only. No prompt,
// response text, arguments, tool results or reasoning are persisted here.
func (s *Store) SaveBusinessObservation(ctx context.Context, v BusinessObservation, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := protocolSnapshot(ctx, tx, v.TokenID)
	if err != nil {
		return err
	}
	if current != v.Snapshot {
		return ErrRouteConflict
	}
	// A zero-feature result cannot establish any fresh proof or tool context.
	if len(v.Features) == 0 {
		return nil
	}
	var maxHours int
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT json_extract(config,'$.probeValidityHours') FROM model_pool_config WHERE token_id=?),24)`, v.TokenID).Scan(&maxHours); err != nil {
		return err
	}
	if maxHours < 1 || maxHours > 168 {
		maxHours = 24
	}
	validity := time.Duration(maxHours) * time.Hour
	observation, err := json.Marshal(v.Observation)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM passive_tool_calls WHERE expires_at<=?`, now.Unix()); err != nil {
		return err
	}
	for _, feature := range v.Features {
		if feature == "tool_roundtrip" || feature == "reasoning_tools" || feature == "continuation" {
			continue
		}
		if err = saveProtocolEvidence(ctx, tx, v.TokenID, v.Model, v.Client, v.Upstream, feature, "passed", "", "business_request", v.Snapshot, now, validity); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE protocol_evidence SET observation=? WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature=? AND source='business_request' AND tested_at=?`, string(observation), v.TokenID, v.Model, v.Client, v.Upstream, feature, now.Unix()); err != nil {
			return err
		}
		if feature == "basic" && v.Client == v.Upstream {
			raw, e := json.Marshal(struct {
				domain.Usage
				domain.PoolObservation
			}{v.Observation.Usage, v.Observation.PoolObservation})
			if e != nil {
				return e
			}
			if _, e = tx.ExecContext(ctx, `UPDATE model_pool_probes SET status='passed',tested_at=?,valid_until=?,next_at=?,error_code='',usage=?,credential=?,endpoint=? WHERE token_id=? AND model=? AND protocol=? AND tested_at<=?`, now.Unix(), now.Add(validity).Unix(), now.Add(validity/2).Unix(), string(raw), v.Snapshot.Credential, v.Snapshot.Endpoint, v.TokenID, v.Model, v.Upstream, now.Unix()); e != nil {
				return e
			}
		}
	}
	hash := func(id string) string { h := sha256.Sum256([]byte(id)); return hex.EncodeToString(h[:]) }
	// All returned tool-result IDs must have been emitted by a successful
	// previous request on this exact downstream key and source chain.
	matched := len(v.Results) > 0 && len(v.Results) <= 64
	thought := true
	for _, id := range v.Results {
		var count int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM passive_tool_calls WHERE token_id=? AND key_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND call_hash=? AND credential=? AND endpoint=? AND expires_at>?`, v.TokenID, v.KeyID, v.Model, v.Client, v.Upstream, hash(id), v.Snapshot.Credential, v.Snapshot.Endpoint, now.Unix()).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			matched = false
		}
		var reasoning bool
		if count == 1 {
			if err = tx.QueryRowContext(ctx, `SELECT reasoning FROM passive_tool_calls WHERE token_id=? AND key_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND call_hash=?`, v.TokenID, v.KeyID, v.Model, v.Client, v.Upstream, hash(id)).Scan(&reasoning); err != nil {
				return err
			}
		}
		thought = thought && reasoning
	}
	if matched {
		features := []string{"tool_roundtrip"}
		if thought {
			features = append(features, "reasoning_tools")
		}
		for _, feature := range features {
			if err = saveProtocolEvidence(ctx, tx, v.TokenID, v.Model, v.Client, v.Upstream, feature, "passed", "", "business_request", v.Snapshot, now, validity); err != nil {
				return err
			}
		}
		for _, id := range v.Results {
			if _, err = tx.ExecContext(ctx, `DELETE FROM passive_tool_calls WHERE token_id=? AND key_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND call_hash=?`, v.TokenID, v.KeyID, v.Model, v.Client, v.Upstream, hash(id)); err != nil {
				return err
			}
		}
	}
	if len(v.Calls) <= 64 {
		consumed := map[string]bool{}
		if matched {
			for _, id := range v.Results {
				consumed[id] = true
			}
		}
		for _, id := range v.Calls {
			if !domain.ValidCorrelationID(id) || consumed[id] {
				continue
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO passive_tool_calls(token_id,key_id,model,client_protocol,upstream_protocol,call_hash,credential,endpoint,expires_at,reasoning) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, v.TokenID, v.KeyID, v.Model, v.Client, v.Upstream, hash(id), v.Snapshot.Credential, v.Snapshot.Endpoint, now.Add(30*time.Minute).Unix(), v.Reasoning); err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM passive_tool_calls WHERE rowid IN (SELECT rowid FROM passive_tool_calls ORDER BY expires_at DESC,rowid DESC LIMIT -1 OFFSET 10000)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) PruneProtocolContexts(ctx context.Context, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"protocol_probe_turns", "protocol_probe_states", "passive_tool_calls"} {
		if _, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE expires_at<=?`, now.Unix()); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE rowid IN (SELECT rowid FROM protocol_probe_turns ORDER BY expires_at DESC,rowid DESC LIMIT -1 OFFSET 1000)`); err != nil {
		return err
	}
	return tx.Commit()
}

func marshalProbeReasoning(s *Store, token int64, reasoning string) (string, error) {
	if reasoning == "" {
		return "", nil
	}
	if len(reasoning) > 8192 {
		return "", ErrInvalidModels
	}
	raw, _ := json.Marshal(reasoning)
	return s.Vault.Seal(string(raw), fmt.Sprintf("probe-reasoning:%d", token))
}
