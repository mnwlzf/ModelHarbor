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
	// Requested lists the capabilities the request asked for, as reported by
	// requestFeatures. Only the soft dimensions (multimodal, web_search) are
	// acted on; see SaveRequestCapabilityObservation.
	Requested   []string
	Observation domain.ProtocolProbeObservation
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
	if !snapshotMatches(current, v.Snapshot) {
		return ErrRouteConflict
	}
	// A zero-feature result cannot establish any fresh proof or tool context.
	if len(v.Features) == 0 {
		return nil
	}
	validity, err := protocolValidity(ctx, tx, v.TokenID)
	if err != nil {
		return err
	}
	observation, err := json.Marshal(v.Observation)
	if err != nil {
		return err
	}
	// Every stored proof carries the same usage/HTTP observation so the UI can
	// compare capabilities by cost, latency and status.
	record := func(feature string) error {
		if err := saveProtocolEvidence(ctx, tx, v.TokenID, v.Model, v.Client, v.Upstream, feature, "passed", "", "business_request", v.Snapshot, now, validity); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE protocol_evidence SET observation=? WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature=? AND source='business_request' AND tested_at=?`, string(observation), v.TokenID, v.Model, v.Client, v.Upstream, feature, now.Unix())
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM passive_tool_calls WHERE expires_at<=?`, now.Unix()); err != nil {
		return err
	}
	// 一次真实的成功请求就是这条（Key × 模型 × 上游协议）链路可用的最强证明：它带
	// 着真实的下游 body，比合成探针更准确。basic / streaming 代表"上游真的返回了可
	// 用的正文/流"，所以它们把池行续成 passed，和一次通过的探针等价。
	//
	// 续期不再要求 client 协议等于 upstream 协议：池行是按上游协议记的，messages→chat
	// 这类转换链路的成功同样证明 chat 这条上游链路可用；client 维度的能力由
	// protocol_evidence 单独记账。
	//
	// 续期只增不减：探针通过的池行写的是永久有效（domain.SupportPermanentUntil），
	// 这里若直接覆盖成 now+validity 会把刚拿到的永久证据缩短成 24 小时，忙碌通道反而
	// 更快被冷启动档重探。所以 valid_until / due_at / next_at 全部用 MAX。
	renewPoolLive := false
	for _, feature := range v.Features {
		if feature == "tool_roundtrip" || feature == "reasoning_tools" || feature == "continuation" {
			continue
		}
		if err = record(feature); err != nil {
			return err
		}
		if feature == "basic" || feature == "streaming" {
			renewPoolLive = true
		}
	}
	if renewPoolLive {
		raw, e := json.Marshal(struct {
			domain.Usage
			domain.PoolObservation
		}{v.Observation.Usage, v.Observation.PoolObservation})
		if e != nil {
			return e
		}
		due := now.Add(validity - validity/3).Unix()
		valid := now.Add(validity).Unix()
		if _, e = tx.ExecContext(ctx, `UPDATE model_pool_probes SET status='passed',tested_at=?,valid_until=MAX(valid_until,?),due_at=MAX(due_at,?),next_at=MAX(next_at,?),fail_count=0,error_code='',usage=?,credential=?,endpoint=CASE WHEN endpoint<>'' THEN endpoint ELSE ? END WHERE token_id=? AND model=? AND protocol=? AND tested_at<=?`, now.Unix(), valid, due, due, string(raw), v.Snapshot.Credential, v.Snapshot.Endpoint, v.TokenID, v.Model, v.Upstream, now.Unix()); e != nil {
			return e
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
	// A tool round-trip is only proven when the second turn really answered: a
	// reply that merely emits another tool call, or nothing at all, shows the
	// call was accepted but not that the model finished the exchange. Reply text
	// is reported as basic/streaming, visible thinking as reasoning/streaming_reasoning.
	replied, answeredWithReasoning := false, false
	for _, feature := range v.Features {
		switch feature {
		case "basic", "streaming":
			replied = true
		case "reasoning", "streaming_reasoning":
			answeredWithReasoning = true
		}
	}
	if matched {
		// An unproven round-trip is skipped silently instead of being recorded
		// as failed, matching the zero-feature rule: nothing is upgraded, but a
		// truncated or empty answer must not block the channel.
		if replied {
			features := []string{"tool_roundtrip"}
			// reasoning_tools additionally needs the second turn to reason. The
			// first turn's thought only proves the option was accepted, not that
			// the model still thinks after consuming a tool result.
			if thought && answeredWithReasoning {
				features = append(features, "reasoning_tools")
			}
			for _, feature := range features {
				if err = record(feature); err != nil {
					return err
				}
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

// softCapabilityCorroboration is how many consecutive attributable body
// rejections one chain needs before an ambiguous 400/422 becomes a blocking
// verdict. A soft capability has no probe: it is only ever proven or refuted by
// real traffic, and the evidence row is shared by every downstream tenant routed
// through the same key/model/protocol chain. One tenant's malformed body (an
// oversized image, a bad tool argument, a parameter the upstream happens to
// dislike) therefore must not write a 24h failure for all of them. The count is
// the existing protocol_evidence.fail_count column: it grows on every non-passed
// verdict for the same credential/configuration/revision and resets to zero on a
// pass, so a success, a rotated credential or a changed configuration all start
// the corroboration over.
//
// A 415 is not ambiguous — it names the requested representation itself — so it
// keeps refuting a live pass immediately (see refutesPassed) and skips the count.
const softCapabilityCorroboration = 2

// SaveRequestCapabilityObservation records the soft request capabilities that
// real traffic proved or refuted. The prober sends text only, so multimodal and
// web_search can never be established by a probe: a successful request proves
// them, while an explicit body rejection (400/415/422) refutes them for this
// token/model/client/upstream chain until a later request succeeds again.
//
// A body rejection only refutes what the request asked for when this chain has no
// live pass; refutesPassed (a 415, which names the representation itself) skips
// that check. The verdict is read inside the same transaction as the write: read
// outside it, a 400 that observed "unverified" before a concurrent success
// committed still overwrote the fresh pass and locked every tenant out for a day.
//
// An ambiguous rejection (400/422, i.e. !refutesPassed) is also only recorded as
// a non-blocking `retry` until softCapabilityCorroboration consecutive ones agree,
// because the shared row would otherwise let a single tenant take the whole chain
// out of rotation. `retry` is the state machine's existing "undecided, re-check"
// verdict: the routing gate blocks only on `failed`, and saveProtocolEvidence
// keeps a still-valid pass untouched for it.
// It returns the features that were actually recorded.
func (s *Store) SaveRequestCapabilityObservation(ctx context.Context, v BusinessObservation, features []string, status, code string, refutesPassed bool, now time.Time) ([]string, error) {
	if len(features) == 0 {
		return nil, nil
	}
	if status != "passed" && status != "failed" {
		return nil, ErrInvalidModels
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	validity, err := protocolValidity(ctx, tx, v.TokenID)
	if err != nil {
		return nil, err
	}
	observation, err := json.Marshal(v.Observation)
	if err != nil {
		return nil, err
	}
	applied := make([]string, 0, len(features))
	for _, feature := range features {
		verdict := status
		if status == "failed" {
			evidence, readErr := protocolEvidence(ctx, tx, v.TokenID, v.Model, v.Client, v.Upstream, feature, v.Snapshot, now)
			if readErr != nil {
				return nil, readErr
			}
			if !refutesPassed {
				if evidence.Status == "passed" {
					continue
				}
				// An ambiguous rejection needs corroboration before it may block
				// every tenant of this chain. fail_count+1 is the count this write
				// would store (saveProtocolEvidence grows it from the same row), so
				// the first rejection stays non-blocking.
				if evidence.FailCount+1 < softCapabilityCorroboration {
					verdict = "retry"
				}
			}
		}
		if err = saveProtocolEvidence(ctx, tx, v.TokenID, v.Model, v.Client, v.Upstream, feature, verdict, code, "business_request", v.Snapshot, now, validity); err != nil {
			return nil, err
		}
		// Keep the usage, HTTP status and latency of the request that produced
		// this verdict, exactly like the other business-request evidence.
		if _, err = tx.ExecContext(ctx, `UPDATE protocol_evidence SET observation=? WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature=? AND source='business_request' AND tested_at=?`, string(observation), v.TokenID, v.Model, v.Client, v.Upstream, feature, now.Unix()); err != nil {
			return nil, err
		}
		applied = append(applied, feature)
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return applied, nil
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
