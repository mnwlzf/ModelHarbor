package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

var ErrContinuation = errors.New("continuation unavailable")

type ResponseBinding struct {
	ID, UpstreamID                     string
	KeyID, RouteID, ChannelID, TokenID int64
	Model                              string
	Snapshot                           ProtocolSnapshot
	// BaseURL is the inference endpoint that created the upstream response id.
	// A site may configure several apiEndpoints and rotate between them, but an
	// upstream response id only exists on the host that produced it, so every
	// follow-up turn must be sent to this exact base URL instead of asking the
	// rotation again. An empty BaseURL means "not pinned" (a row written before
	// pinning existed, or a conversion that never stored state); callers then
	// fall back to rotation instead of failing the request.
	BaseURL string
	ToolIDs []string
	// InputBound is the counted input+output size that keeps stateful reuse
	// bounded; it is not content.
	InputBound int64
	Pending    bool
}

func (s *Store) migrateContinuation() error {
	_, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS response_bindings(id TEXT PRIMARY KEY,key_id INTEGER NOT NULL,route_id INTEGER NOT NULL,channel_id INTEGER NOT NULL,token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,upstream_id TEXT NOT NULL,credential TEXT NOT NULL,endpoint TEXT NOT NULL,tool_ids TEXT NOT NULL,input_bound INTEGER NOT NULL,expires_at INTEGER NOT NULL,created_at INTEGER NOT NULL,ready INTEGER NOT NULL DEFAULT 0,base_url TEXT NOT NULL DEFAULT '');CREATE INDEX IF NOT EXISTS response_bindings_expiry ON response_bindings(expires_at);CREATE INDEX IF NOT EXISTS response_bindings_key ON response_bindings(key_id,created_at);INSERT OR IGNORE INTO schema_migrations(name) VALUES('response_bindings_v1')`)
	if err != nil {
		return err
	}
	// Pin columns arrived after the first stateful release. Existing rows keep
	// '' = "not pinned" so an upgrade never invalidates a live conversation; the
	// next completed turn writes the host it actually used.
	if err = s.requireColumns("response_bindings", map[string]string{"base_url": "TEXT NOT NULL DEFAULT ''"}); err != nil {
		return err
	}
	// protocol_probe_states belongs to the model pool migration, which runs
	// before this one. The guard keeps a partially built database from failing
	// here instead of reporting the real problem.
	exists, err := s.tableExists("protocol_probe_states")
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	return s.requireColumns("protocol_probe_states", map[string]string{"base_url": "TEXT NOT NULL DEFAULT ''"})
}

// ProbeResponseState is the first-turn context of a continuation probe. BaseURL
// pins the host that created the upstream response id: the follow-up visit must
// reach the same host, because a sibling apiEndpoint of the same site has never
// seen that response and would reject it as unknown. An empty BaseURL is a
// pre-pinning row and falls back to endpoint rotation.
type ProbeResponseState struct {
	ID, Marker string
	BaseURL    string
}

func (s *Store) ProbeResponseState(ctx context.Context, w PoolWork, now time.Time) (ProbeResponseState, error) {
	var v ProbeResponseState
	// Endpoint is intentionally not part of the lookup: the first turn records
	// the concrete host it used, but the follow-up reservation only knows the
	// configuration fingerprint. The pinned base URL is validated after loading.
	err := s.DB.QueryRowContext(ctx, `SELECT upstream_id,marker,base_url FROM protocol_probe_states WHERE token_id=? AND model=? AND credential=? AND expires_at>?`, w.TokenID, w.Model, w.SealedKey, now.Unix()).Scan(&v.ID, &v.Marker, &v.BaseURL)
	return v, err
}

func (s *Store) CommitResponseProbeStart(ctx context.Context, w PoolWork, state ProbeResponseState, now time.Time) error {
	if !domain.ValidCorrelationID(state.ID) || !domain.ValidCorrelationID(state.Marker) {
		return ErrInvalidModels
	}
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
	if w.ProtocolSnapshot.Config != "" {
		if snapshot.Credential != w.ProtocolSnapshot.Credential || snapshot.Config != w.ProtocolSnapshot.Config {
			return ErrRouteConflict
		}
	} else if snapshot != w.ProtocolSnapshot {
		return ErrRouteConflict
	}
	endpoint := w.ProtocolSnapshot.Endpoint
	if endpoint == "" {
		endpoint = snapshot.Endpoint
	}
	// state.BaseURL is the host that just created the upstream response; it is
	// recorded verbatim so the follow-up cannot be rotated to another host.
	_, err = tx.ExecContext(ctx, `INSERT INTO protocol_probe_states(token_id,model,upstream_id,marker,credential,endpoint,base_url,expires_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(token_id,model) DO UPDATE SET upstream_id=excluded.upstream_id,marker=excluded.marker,credential=excluded.credential,endpoint=excluded.endpoint,base_url=excluded.base_url,expires_at=excluded.expires_at`, w.TokenID, w.Model, state.ID, state.Marker, snapshot.Credential, endpoint, state.BaseURL, now.Add(30*time.Minute).Unix())
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error='' WHERE token_id=?`, w.TokenID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SaveResponseBinding(ctx context.Context, v ResponseBinding, now time.Time) (string, error) {
	if !domain.ValidCorrelationID(v.UpstreamID) || len(v.ToolIDs) > 256 || v.InputBound < 1 || v.InputBound > 20000000 || !validBoundBase(v.BaseURL) {
		return "", ErrContinuation
	}
	seen := map[string]bool{}
	for _, id := range v.ToolIDs {
		if !domain.ValidCorrelationID(id) || seen[id] {
			return "", ErrContinuation
		}
		seen[id] = true
	}
	id, err := secure.Token("resp_mh_")
	if err != nil {
		return "", err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	current, err := protocolSnapshot(ctx, tx, v.TokenID)
	if err != nil {
		return "", err
	}
	if !snapshotMatches(current, v.Snapshot) {
		return "", ErrContinuation
	}
	if err = responseBindingActive(ctx, tx, v, now); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM response_bindings WHERE expires_at<=?`, now.Unix()); err != nil {
		return "", err
	}
	// Capacity pressure fails this stateful request before exposing its ID, never
	// evicts another live conversation unpredictably. No history content stored.
	var total, perKey int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(key_id=?),0) FROM response_bindings`, v.KeyID).Scan(&total, &perKey); err != nil {
		return "", err
	}
	if total >= 10000 || perKey >= 1000 {
		return "", ErrContinuation
	}
	tools, _ := json.Marshal(v.ToolIDs)
	ready := !v.Pending
	ttl := time.Hour
	if v.Pending {
		ttl = 5 * time.Minute
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO response_bindings(id,key_id,route_id,channel_id,token_id,model,upstream_id,credential,endpoint,tool_ids,input_bound,expires_at,created_at,ready,base_url) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, v.KeyID, v.RouteID, v.ChannelID, v.TokenID, v.Model, v.UpstreamID, current.Credential, current.Endpoint, string(tools), v.InputBound, now.Add(ttl).Unix(), now.Unix(), ready, v.BaseURL)
	if err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) ResponseBinding(ctx context.Context, id string, key int64, now time.Time) (ResponseBinding, error) {
	v := ResponseBinding{ID: id}
	var tools string
	err := s.DB.QueryRowContext(ctx, `SELECT key_id,route_id,channel_id,token_id,model,upstream_id,credential,endpoint,tool_ids,input_bound,base_url FROM response_bindings WHERE id=? AND key_id=? AND expires_at>? AND ready=1`, id, key, now.Unix()).Scan(&v.KeyID, &v.RouteID, &v.ChannelID, &v.TokenID, &v.Model, &v.UpstreamID, &v.Snapshot.Credential, &v.Snapshot.Endpoint, &tools, &v.InputBound, &v.BaseURL)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrContinuation
	}
	if err != nil {
		return v, err
	}
	current, err := s.ProtocolSnapshot(ctx, v.TokenID)
	if err != nil || !snapshotMatches(current, v.Snapshot) {
		return v, ErrContinuation
	}
	// Older rows store only the configuration endpoint; fill the current config
	// fingerprint so callers can compare complete snapshots.
	v.Snapshot.Config = current.Config
	if err = json.Unmarshal([]byte(tools), &v.ToolIDs); err != nil {
		return v, err
	}
	if err = responseBindingActive(ctx, s.DB, v, now); err != nil {
		return v, err
	}
	return v, nil
}

func (s *Store) CompleteResponseBinding(ctx context.Context, id string, v ResponseBinding, now time.Time) error {
	if len(v.ToolIDs) > 256 || !validBoundBase(v.BaseURL) {
		return ErrContinuation
	}
	seen := map[string]bool{}
	for _, tool := range v.ToolIDs {
		if !domain.ValidCorrelationID(tool) || seen[tool] {
			return ErrContinuation
		}
		seen[tool] = true
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := protocolSnapshot(ctx, tx, v.TokenID)
	if err != nil || !snapshotMatches(current, v.Snapshot) {
		return ErrContinuation
	}
	if err = responseBindingActive(ctx, tx, v, now); err != nil {
		return err
	}
	raw, _ := json.Marshal(v.ToolIDs)
	// The pin is written on every completed turn, but an empty BaseURL never
	// clears a pin recorded by the insert: a caller that only completes an
	// existing binding must not silently unpin the endpoint.
	result, err := tx.ExecContext(ctx, `UPDATE response_bindings SET ready=1,tool_ids=?,expires_at=?,base_url=CASE WHEN ?<>'' THEN ? ELSE base_url END WHERE id=? AND key_id=? AND token_id=? AND credential=? AND endpoint=? AND upstream_id=? AND ready=0 AND expires_at>?`, string(raw), now.Add(time.Hour).Unix(), v.BaseURL, v.BaseURL, id, v.KeyID, v.TokenID, current.Credential, current.Endpoint, v.UpstreamID, now.Unix())
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return ErrContinuation
	}
	return tx.Commit()
}

func responseBindingActive(ctx context.Context, db queryRower, v ResponseBinding, now time.Time) error {
	var active, managed bool
	var policyRaw, routeName, siteName, accountName, tokenName string
	var site, account int64
	err := db.QueryRowContext(ctx, `SELECT r.enabled AND r.deleted_at='' AND c.disabled=0 AND c.retired=0 AND t.enabled AND a.enabled AND s.enabled AND m.enabled AND m.available AND m.manual_disabled=0 AND COALESCE(json_extract(g.settings,'$.allowContinuation'),0)=1,r.managed,k.policy,s.id,a.id,r.name,s.name,a.name,t.name FROM route_channels c JOIN routes r ON r.id=c.route_id JOIN account_tokens t ON t.id=c.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id JOIN token_models m ON m.token_id=t.id AND m.name=c.upstream_model JOIN route_gateway_settings g ON g.route_id=r.id JOIN downstream_keys k ON k.id=? AND k.deleted_at='' WHERE c.id=? AND c.route_id=? AND c.token_id=? AND c.upstream_model=?`, v.KeyID, v.ChannelID, v.RouteID, v.TokenID, v.Model).Scan(&active, &managed, &policyRaw, &site, &account, &routeName, &siteName, &accountName, &tokenName)
	if err != nil || !active {
		return ErrContinuation
	}
	var p domain.KeyPolicy
	if json.Unmarshal([]byte(policyRaw), &p) != nil {
		return ErrContinuation
	}
	// The route name is read here so a model-scoped key is judged against the
	// model it is resuming, not against an empty identity.
	if !p.Enabled || p.Revoked || !p.RouteAllowed(domain.Route{ID: v.RouteID, Name: routeName, Managed: managed}) {
		return ErrContinuation
	}
	if p.ExpiresAt != "" {
		until, err := time.Parse(time.RFC3339, p.ExpiresAt)
		if err != nil || !now.Before(until) {
			return ErrContinuation
		}
	}
	// Source authorization is judged by the policy's one union rule, so this
	// re-check cannot disagree with the planner about a resumed response.
	if !p.AllowsSource(site, account, v.TokenID, siteName, accountName, tokenName) {
		return ErrContinuation
	}
	return nil
}
func (s *Store) DeletePendingResponseBinding(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM response_bindings WHERE id=? AND ready=0`, id)
	return err
}

// validBoundBase bounds a pinned endpoint string. The value is only ever
// compared for equality (never parsed as a path), but a bounded, whitespace-free
// value keeps junk out of the routing columns. Empty means "not pinned".
func validBoundBase(base string) bool {
	if base == "" {
		return true
	}
	if len(base) > 2048 || strings.TrimSpace(base) != base {
		return false
	}
	for _, r := range base {
		if r < 33 || r == 127 {
			return false
		}
	}
	return true
}
