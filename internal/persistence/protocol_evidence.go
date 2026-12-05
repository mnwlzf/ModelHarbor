package persistence

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"modelharbor/internal/domain"
)

const ProtocolEvidenceVersion = 2

// Snapshot is private routing metadata, never part of an HTTP response or log.
type ProtocolSnapshot struct{ Credential, Endpoint string }

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// endpointHash fingerprints the connection target of a key: base URL plus the
// site options that affect how requests are sent. Scheduling-only fields are
// excluded so changing a local weight does not invalidate every probe.
func endpointHash(base, options string) string {
	trimmed := map[string]any{}
	if json.Unmarshal([]byte(options), &trimmed) == nil {
		delete(trimmed, "globalWeight")
		if encoded, err := json.Marshal(trimmed); err == nil {
			options = string(encoded)
		}
	}
	hash := sha256.Sum256([]byte(base + "\n" + options))
	return hex.EncodeToString(hash[:])
}

func protocolSnapshot(ctx context.Context, db queryRower, token int64) (ProtocolSnapshot, error) {
	var v ProtocolSnapshot
	var base, options string
	err := db.QueryRowContext(ctx, `SELECT t.credential,s.base_url,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&v.Credential, &base, &options)
	v.Endpoint = endpointHash(base, options)
	return v, err
}

func (s *Store) ProtocolSnapshot(ctx context.Context, token int64) (ProtocolSnapshot, error) {
	return protocolSnapshot(ctx, s.DB, token)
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
	if current != snapshot || current.Credential == "" {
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
	_, err = tx.ExecContext(ctx, `INSERT INTO protocol_evidence(token_id,model,client_protocol,upstream_protocol,feature,status,tested_at,valid_until,error_code,source,credential,endpoint,version) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(token_id,model,client_protocol,upstream_protocol,feature) DO UPDATE SET status=excluded.status,tested_at=excluded.tested_at,valid_until=CASE WHEN excluded.status='retry' AND protocol_evidence.credential=excluded.credential AND protocol_evidence.endpoint=excluded.endpoint AND protocol_evidence.version=excluded.version THEN protocol_evidence.valid_until ELSE excluded.valid_until END,error_code=excluded.error_code,source=excluded.source,observation=CASE WHEN excluded.status='passed' THEN protocol_evidence.observation ELSE '{}' END,credential=excluded.credential,endpoint=excluded.endpoint,version=excluded.version
 WHERE protocol_evidence.tested_at<=excluded.tested_at`, token, model, client, upstream, feature, status, now.Unix(), valid, code, source, current.Credential, current.Endpoint, ProtocolEvidenceVersion)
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
	err := db.QueryRowContext(ctx, `SELECT status,tested_at,valid_until,error_code,source,credential,endpoint,version,observation FROM protocol_evidence WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature=?`, token, model, client, upstream, feature).Scan(&v.Status, &tested, &valid, &v.ErrorCode, &v.Source, &credential, &endpoint, &version, &observation)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	if credential != snapshot.Credential || endpoint != snapshot.Endpoint || version != ProtocolEvidenceVersion {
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
