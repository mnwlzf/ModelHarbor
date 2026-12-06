package persistence

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

const ProtocolEvidenceVersion = 2

// Snapshot is private routing metadata, never part of an HTTP response or log.
//
// Endpoint is the fingerprint of the inference base that actually served (or
// will serve) the request. Config is the fingerprint of the site's endpoint
// configuration. A multi-endpoint site must bind evidence to the base that was
// really used, while stale-visit checks still need the configuration-level
// fingerprint. Config is empty for legacy callers and then Endpoint doubles as
// the configuration fingerprint.
type ProtocolSnapshot struct{ Credential, Endpoint, Config string }

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// endpointHash fingerprints one concrete connection target: the base URL a
// request is actually sent to plus the site options that affect how it is sent.
// Scheduling-only fields are excluded so changing a local weight does not
// invalidate every probe. Options are normalised through domain.SiteOptions so a
// legacy JSON object with only three keys and a freshly marshalled object with
// six keys hash/compare identically.
func endpointHash(base, options string) string {
	options = normalizeEndpointOptions(options)
	hash := sha256.Sum256([]byte(base + "\n" + options))
	return hex.EncodeToString(hash[:])
}

// normalizeEndpointOptions canonicalises site options for comparison and
// hashing. Unknown/derived keys are dropped and the scheduling-only global
// weight is zeroed, so semantically identical configurations always encode the
// same way.
func normalizeEndpointOptions(raw string) string {
	var o domain.SiteOptions
	if json.Unmarshal([]byte(raw), &o) != nil {
		return raw
	}
	o.GlobalWeight = 0
	// Scheduling policy, not endpoint identity: turning default probing on or off
	// must not invalidate evidence gathered against the same endpoint.
	o.AutoProbeDefault = nil
	if o.APIEndpoints == nil {
		o.APIEndpoints = []domain.APIEndpoint{}
	}
	if o.CustomHeaders == nil {
		o.CustomHeaders = []domain.CustomHeader{}
	}
	encoded, err := json.Marshal(o)
	if err != nil {
		return raw
	}
	return string(encoded)
}

// snapshotMatches compares a stored/current snapshot with the expected one.
// Expected snapshots built before Config existed carry only Credential and
// Endpoint; those still match the corresponding configuration fingerprint.
func snapshotMatches(current, expected ProtocolSnapshot) bool {
	if expected.Credential != "" && current.Credential != expected.Credential {
		return false
	}
	if expected.Config != "" {
		return current.Config == expected.Config
	}
	if expected.Endpoint != "" {
		return current.Endpoint == expected.Endpoint || current.Config == expected.Endpoint
	}
	return true
}

func protocolSnapshot(ctx context.Context, db queryRower, token int64) (ProtocolSnapshot, error) {
	var v ProtocolSnapshot
	var base, options string
	err := db.QueryRowContext(ctx, `SELECT t.credential,s.base_url,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&v.Credential, &base, &options)
	v.Endpoint = endpointHash(base, options)
	v.Config = v.Endpoint
	return v, err
}

// protocolSnapshotForBase binds a visit to the inference base that will actually
// receive the request. Config still tracks the site-level configuration, so a
// concurrent endpoint edit invalidates the visit without confusing endpoint A
// with endpoint B.
func protocolSnapshotForBase(ctx context.Context, db queryRower, token int64, base string) (ProtocolSnapshot, error) {
	var v ProtocolSnapshot
	var siteBase, options string
	err := db.QueryRowContext(ctx, `SELECT t.credential,s.base_url,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&v.Credential, &siteBase, &options)
	if err != nil {
		return v, err
	}
	v.Config = endpointHash(siteBase, options)
	v.Endpoint = endpointHash(base, options)
	return v, nil
}

// protocolEndpointHashes returns every endpoint fingerprint that is currently
// allowed for a key: the configuration fingerprint plus each enabled inference
// base. Legacy rows with an empty endpoint are accepted separately by callers.
// This lets maintenance ignore evidence bound to an endpoint that was removed
// or disabled, without guessing which sibling endpoint a probe used.
func protocolEndpointHashes(ctx context.Context, db queryRower, token int64) ([]string, error) {
	var base, options string
	err := db.QueryRowContext(ctx, `SELECT s.base_url,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&base, &options)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []string{}
	add := func(b string) {
		h := endpointHash(b, options)
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	add(base)
	var o domain.SiteOptions
	if json.Unmarshal([]byte(options), &o) == nil {
		for _, ep := range o.APIEndpoints {
			if ep.Enabled && strings.TrimSpace(ep.URL) != "" {
				add(ep.URL)
			}
		}
	}
	return out, nil
}

// endpointBaseURLs maps every currently allowed endpoint fingerprint back to the
// base URL it was computed from. Scheduling only needs the fingerprint, but a
// two-turn probe must dial the exact host again, so the URL has to be recoverable.
func endpointBaseURLs(ctx context.Context, db queryRower, token int64) (map[string]string, error) {
	var base, options string
	err := db.QueryRowContext(ctx, `SELECT s.base_url,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&base, &options)
	if err != nil {
		return nil, err
	}
	out := map[string]string{endpointHash(base, options): base}
	var o domain.SiteOptions
	if json.Unmarshal([]byte(options), &o) == nil {
		for _, ep := range o.APIEndpoints {
			if ep.Enabled && strings.TrimSpace(ep.URL) != "" {
				out[endpointHash(ep.URL, options)] = ep.URL
			}
		}
	}
	return out, nil
}

// endpointBaseURL resolves one endpoint fingerprint back to its base URL. An
// unknown fingerprint returns "" (the host was removed or the options changed).
func endpointBaseURL(ctx context.Context, db queryRower, token int64, hash string) (string, error) {
	if hash == "" {
		return "", nil
	}
	bases, err := endpointBaseURLs(ctx, db, token)
	if err != nil {
		return "", err
	}
	return bases[hash], nil
}

// endpointAllowedSQL builds an "empty legacy or currently configured endpoint"
// predicate plus its arguments. The column is a call-site constant.
func endpointAllowedSQL(column string, hashes []string) (string, []any) {
	if len(hashes) == 0 {
		return "", nil
	}
	marks := make([]string, len(hashes))
	args := make([]any, len(hashes))
	for i, h := range hashes {
		marks[i] = "?"
		args[i] = h
	}
	return " AND (" + column + "='' OR " + column + " IN (" + strings.Join(marks, ",") + "))", args
}

// endpointStaleSQL matches rows whose recorded endpoint is neither empty nor one
// of the current hashes: such a row needs a fresh probe instead of being dropped
// from scheduling.
func endpointStaleSQL(column string, hashes []string) (string, []any) {
	if len(hashes) == 0 {
		return "", nil
	}
	marks := make([]string, len(hashes))
	args := make([]any, len(hashes))
	for i, h := range hashes {
		marks[i] = "?"
		args[i] = h
	}
	return " OR (" + column + "<>'' AND " + column + " NOT IN (" + strings.Join(marks, ",") + "))", args
}

func (s *Store) ProtocolSnapshot(ctx context.Context, token int64) (ProtocolSnapshot, error) {
	return protocolSnapshot(ctx, s.DB, token)
}

// ProtocolSnapshotForBase binds a visit/evidence write to the concrete base URL
// the request will actually use.
func (s *Store) ProtocolSnapshotForBase(ctx context.Context, token int64, base string) (ProtocolSnapshot, error) {
	return protocolSnapshotForBase(ctx, s.DB, token, base)
}

func validFeature(f string) bool {
	return f == "basic" || f == "streaming" || f == "tools" || f == "streaming_tools" || f == "tool_roundtrip" || f == "reasoning" || f == "streaming_reasoning" || f == "reasoning_tools" || f == "continuation" || f == "multimodal" || f == "web_search"
}

// protocolValidity is the configured evidence lifetime for one Key, clamped to
// the accepted range so a corrupt option cannot pin evidence forever.
func protocolValidity(ctx context.Context, db queryRower, token int64) (time.Duration, error) {
	var hours int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT json_extract(config,'$.probeValidityHours') FROM model_pool_config WHERE token_id=?),24)`, token).Scan(&hours); err != nil {
		return 0, err
	}
	if hours < 1 || hours > 168 {
		hours = 24
	}
	return time.Duration(hours) * time.Hour, nil
}

// SaveProtocolEvidence stores only the observed feature, not a whole-protocol
// success. The captured credential/endpoint must still match at commit time.
func (s *Store) SaveProtocolEvidence(ctx context.Context, token int64, model, client, upstream, feature, status, code, source string, snapshot ProtocolSnapshot, now time.Time, validity time.Duration) error {
	if !validFeature(feature) || status != "passed" && status != "failed" && status != "retry" || validity <= 0 || validity > 7*24*time.Hour {
		return ErrInvalidModels
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = saveProtocolEvidence(ctx, tx, token, model, client, upstream, feature, status, code, source, snapshot, now, validity); err != nil {
		return err
	}
	return tx.Commit()
}

func saveProtocolEvidence(ctx context.Context, tx *sql.Tx, token int64, model, client, upstream, feature, status, code, source string, snapshot ProtocolSnapshot, now time.Time, validity time.Duration) error {
	if !validFeature(feature) || status != "passed" && status != "failed" && status != "retry" || validity <= 0 || validity > 7*24*time.Hour {
		return ErrInvalidModels
	}
	current, err := protocolSnapshot(ctx, tx, token)
	if err != nil {
		return err
	}
	if !snapshotMatches(current, snapshot) || current.Credential == "" {
		return ErrRouteConflict
	}
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT m.enabled AND m.available AND m.manual_disabled=0 AND t.enabled AND a.enabled AND s.enabled FROM token_models m JOIN account_tokens t ON t.id=m.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE m.token_id=? AND m.name=?`, token, model).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return ErrModelDisabled
	}
	valid := int64(0)
	if status == "passed" {
		valid = now.Add(validity).Unix()
	}
	evidenceConfig := snapshot.Config
	if evidenceConfig == "" {
		evidenceConfig = current.Config
	}
	evidenceEndpoint := current.Endpoint
	if snapshot.Config != "" && snapshot.Endpoint != "" {
		evidenceEndpoint = snapshot.Endpoint
	}
	// The cooldown after a failed attempt grows with the number of consecutive
	// failures, so a capability the upstream keeps rejecting stops consuming the
	// paid probe budget at the base cadence. A pass resets the counter. The count is
	// grown in SQL from the stored row, and only while that row still describes the
	// same credential, configuration and revision: reading it up front let a rotated
	// credential (same configuration) inherit the old key's cooldown, which parked a
	// brand-new key at the multi-day cadence.
	failures := 1
	if status == "passed" {
		failures = 0
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO protocol_evidence(token_id,model,client_protocol,upstream_protocol,feature,status,tested_at,valid_until,error_code,source,credential,endpoint,config,version,fail_count) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(token_id,model,client_protocol,upstream_protocol,feature) DO UPDATE SET status=excluded.status,tested_at=excluded.tested_at,valid_until=CASE WHEN excluded.status='retry' AND protocol_evidence.credential=excluded.credential AND protocol_evidence.config=excluded.config AND protocol_evidence.version=excluded.version THEN protocol_evidence.valid_until ELSE excluded.valid_until END,error_code=excluded.error_code,source=excluded.source,observation=CASE WHEN excluded.status='passed' THEN protocol_evidence.observation ELSE '{}' END,credential=CASE WHEN excluded.status='retry' AND protocol_evidence.credential=excluded.credential AND protocol_evidence.config=excluded.config THEN protocol_evidence.credential ELSE excluded.credential END,endpoint=CASE WHEN excluded.status='retry' AND protocol_evidence.credential=excluded.credential AND protocol_evidence.config=excluded.config THEN protocol_evidence.endpoint ELSE excluded.endpoint END,config=excluded.config,version=excluded.version,fail_count=CASE WHEN excluded.status='passed' THEN 0 WHEN protocol_evidence.credential=excluded.credential AND protocol_evidence.config=excluded.config AND protocol_evidence.version=excluded.version THEN protocol_evidence.fail_count+1 ELSE 1 END
 WHERE protocol_evidence.tested_at<=excluded.tested_at`, token, model, client, upstream, feature, status, now.Unix(), valid, code, source, current.Credential, evidenceEndpoint, evidenceConfig, ProtocolEvidenceVersion, failures)
	if err != nil {
		return err
	}
	return nil
}

func protocolEvidence(ctx context.Context, db queryRower, token int64, model, client, upstream, feature string, snapshot ProtocolSnapshot, now time.Time) (domain.ProtocolEvidence, error) {
	v := domain.ProtocolEvidence{ClientProtocol: client, UpstreamProtocol: upstream, Feature: feature, Status: "unverified"}
	var tested, valid int64
	var credential, endpoint string
	var version int
	var observation string
	err := db.QueryRowContext(ctx, `SELECT status,tested_at,valid_until,error_code,source,credential,endpoint,version,observation,fail_count FROM protocol_evidence WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature=? AND credential=? AND version=? AND (config='' OR ?='' OR config=?) ORDER BY tested_at DESC LIMIT 1`, token, model, client, upstream, feature, snapshot.Credential, ProtocolEvidenceVersion, snapshot.Config, snapshot.Config).Scan(&v.Status, &tested, &valid, &v.ErrorCode, &v.Source, &credential, &endpoint, &version, &observation, &v.FailCount)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	if credential != snapshot.Credential || version != ProtocolEvidenceVersion {
		v.Status = "unverified"
		v.ErrorCode = ""
		return v, nil
	}
	return finishProtocolEvidence(v, tested, valid, observation, now)
}

func finishProtocolEvidence(v domain.ProtocolEvidence, tested, valid int64, observation string, now time.Time) (domain.ProtocolEvidence, error) {
	var obs domain.ProtocolProbeObservation
	if err := json.Unmarshal([]byte(observation), &obs); err != nil {
		return v, err
	}
	v.PoolObservation, v.Usage = obs.PoolObservation, obs.Usage
	if tested > 0 {
		v.TestedAt = time.Unix(tested, 0).UTC().Format(time.RFC3339)
	}
	if valid > 0 {
		v.ValidUntil = time.Unix(valid, 0).UTC().Format(time.RFC3339)
	}
	if (v.Status == "passed" || v.Status == "retry") && valid > now.Unix() {
		v.Status = "passed"
	} else if v.Status == "passed" {
		v.Status = "expired"
	}
	return v, nil
}

func (s *Store) ProtocolEvidence(ctx context.Context, token int64, model, client, upstream, feature string) (domain.ProtocolEvidence, error) {
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		return domain.ProtocolEvidence{}, err
	}
	return protocolEvidence(ctx, s.DB, token, model, client, upstream, feature, snapshot, time.Now())
}

// migrateProtocolEvidenceBackoff adds the consecutive-failure counter that lets a
// capability's re-check cooldown grow. Without it every failing capability was
// retried on the fixed base cadence, so one permanently rejected capability kept
// spending the paid probe budget on every maintenance pass.
func (s *Store) migrateProtocolEvidenceBackoff() error {
	return s.requireColumns("protocol_evidence", map[string]string{"fail_count": "INTEGER NOT NULL DEFAULT 0"})
}

// migrateProtocolEvidenceConfig backfills the configuration fingerprint on rows
// written before evidence carried one. Such a row had an empty configuration
// fingerprint and matched every endpoint, so after a site edit an old proof
// silently kept the new target verified. A row is backfilled only while it still
// names the key's current credential and a host the key currently exposes;
// anything else is downgraded to unverified instead of deleted, so a stale pass
// cannot survive while no 400 storm is triggered by missing rows.
func (s *Store) migrateProtocolEvidenceConfig() error {
	var done int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='protocol_evidence_config_v1'`).Scan(&done); err != nil {
		return err
	}
	if done != 0 {
		return nil
	}
	ctx := context.Background()
	rows, err := s.DB.Query(`SELECT rowid,token_id,credential,endpoint FROM protocol_evidence WHERE config=''`)
	if err != nil {
		return err
	}
	type legacyRow struct {
		rowid, token         int64
		credential, endpoint string
	}
	items := []legacyRow{}
	for rows.Next() {
		var v legacyRow
		if err = rows.Scan(&v.rowid, &v.token, &v.credential, &v.endpoint); err != nil {
			rows.Close()
			return err
		}
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	type siteState struct {
		snapshot ProtocolSnapshot
		bases    map[string]string
		ok       bool
	}
	states := map[int64]siteState{}
	state := func(token int64) siteState {
		if v, seen := states[token]; seen {
			return v
		}
		v := siteState{}
		if snap, e := protocolSnapshot(ctx, s.DB, token); e == nil {
			v.snapshot = snap
			if bases, e := endpointBaseURLs(ctx, s.DB, token); e == nil {
				v.bases, v.ok = bases, true
			}
		}
		states[token] = v
		return v
	}
	// Resolve every state before opening the write transaction: the store uses a
	// single connection, so a query issued while the transaction is open would
	// wait for itself.
	type decision struct {
		rowid  int64
		config string
	}
	planned := make([]decision, 0, len(items))
	for _, v := range items {
		st := state(v.token)
		_, known := st.bases[v.endpoint]
		if st.ok && v.endpoint != "" && known && v.credential == st.snapshot.Credential {
			planned = append(planned, decision{rowid: v.rowid, config: st.snapshot.Config})
		} else {
			planned = append(planned, decision{rowid: v.rowid})
		}
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, d := range planned {
		if d.config != "" {
			_, err = tx.Exec(`UPDATE protocol_evidence SET config=? WHERE rowid=?`, d.config, d.rowid)
		} else {
			_, err = tx.Exec(`UPDATE protocol_evidence SET status='unverified',valid_until=0 WHERE rowid=?`, d.rowid)
		}
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT OR IGNORE INTO schema_migrations(name) VALUES('protocol_evidence_config_v1')`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) attachPoolCapabilities(ctx context.Context, token int64, probes []domain.ModelPoolProbe) error {
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		return err
	}
	models := []string{}
	seen := map[string]bool{}
	for _, p := range probes {
		if !seen[p.Model] {
			models = append(models, p.Model)
			seen[p.Model] = true
		}
	}
	view, err := loadEvidenceView(ctx, s.DB, token, models, snapshot, time.Now())
	if err != nil {
		return err
	}
	for i := range probes {
		attachPoolCapabilities(&probes[i], view, time.Now())
	}
	return nil
}
func attachPoolCapabilities(p *domain.ModelPoolProbe, view evidenceView, now time.Time) {
	p.Compatibility = []domain.ProtocolEvidence{}
	p.Evidence = []domain.ProtocolEvidence{}
	p.Capabilities = domain.ModelPoolCapabilities{Basic: "unverified", Streaming: "unverified", Tools: "unverified", StreamingTools: "unverified", ToolRoundtrip: "unverified", Reasoning: "unverified", StreamingReasoning: "unverified", Continuation: "unverified", Multimodal: "unverified", WebSearch: "unverified"}
	until, _ := time.Parse(time.RFC3339, p.ValidUntil)
	if p.Status == "failed" {
		p.Capabilities.Basic = "failed"
	} else if (p.Status == "passed" || p.Status == "retry") && now.Before(until) && p.RouteState != "probe_required" {
		p.Capabilities.Basic = "passed"
	}
	// multimodal and web_search have no probe of their own: their status only
	// ever comes from real traffic, so an unverified value is the normal state.
	for feature, target := range map[string]*string{"streaming": &p.Capabilities.Streaming, "tools": &p.Capabilities.Tools, "streaming_tools": &p.Capabilities.StreamingTools, "tool_roundtrip": &p.Capabilities.ToolRoundtrip, "reasoning": &p.Capabilities.Reasoning, "streaming_reasoning": &p.Capabilities.StreamingReasoning, "reasoning_tools": &p.Capabilities.ReasoningTools, "continuation": &p.Capabilities.Continuation, "multimodal": &p.Capabilities.Multimodal, "web_search": &p.Capabilities.WebSearch} {
		v := view.get(p.Model, p.Protocol, p.Protocol, feature)
		*target = v.Status
		if v.TestedAt != "" {
			p.Evidence = append(p.Evidence, v)
		}
	}
	for _, client := range []string{"chat", "messages", "responses", "gemini"} {
		if client == p.Protocol {
			continue
		}
		for _, feature := range []string{"basic", "streaming", "tools", "tool_roundtrip", "streaming_tools", "reasoning", "streaming_reasoning", "reasoning_tools", "multimodal", "web_search"} {
			v := view.get(p.Model, client, p.Protocol, feature)
			if v.TestedAt != "" {
				p.Compatibility = append(p.Compatibility, v)
			}
		}
	}
	sort.Slice(p.Evidence, func(i, j int) bool { return p.Evidence[i].Feature < p.Evidence[j].Feature })
}
