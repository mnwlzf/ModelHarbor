package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	ToolIDs                            []string
	InputBound                         int64
	Pending                            bool
}

func (s *Store) migrateContinuation() error {
	_, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS response_bindings(id TEXT PRIMARY KEY,key_id INTEGER NOT NULL,route_id INTEGER NOT NULL,channel_id INTEGER NOT NULL,token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,upstream_id TEXT NOT NULL,credential TEXT NOT NULL,endpoint TEXT NOT NULL,tool_ids TEXT NOT NULL,input_bound INTEGER NOT NULL,expires_at INTEGER NOT NULL,created_at INTEGER NOT NULL,ready INTEGER NOT NULL DEFAULT 0);CREATE INDEX IF NOT EXISTS response_bindings_expiry ON response_bindings(expires_at);CREATE INDEX IF NOT EXISTS response_bindings_key ON response_bindings(key_id,created_at);INSERT OR IGNORE INTO schema_migrations(name) VALUES('response_bindings_v1')`)
	if err != nil {
		return err
	}
	return nil
}

type ProbeResponseState struct{ ID, Marker string }

func (s *Store) ProbeResponseState(ctx context.Context, w PoolWork, now time.Time) (ProbeResponseState, error) {
	var v ProbeResponseState
	err := s.DB.QueryRowContext(ctx, `SELECT upstream_id,marker FROM protocol_probe_states WHERE token_id=? AND model=? AND credential=? AND endpoint=? AND expires_at>?`, w.TokenID, w.Model, w.SealedKey, w.ProtocolSnapshot.Endpoint, now.Unix()).Scan(&v.ID, &v.Marker)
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
	if err != nil || snapshot != w.ProtocolSnapshot {
		return ErrRouteConflict
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO protocol_probe_states(token_id,model,upstream_id,marker,credential,endpoint,expires_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(token_id,model) DO UPDATE SET upstream_id=excluded.upstream_id,marker=excluded.marker,credential=excluded.credential,endpoint=excluded.endpoint,expires_at=excluded.expires_at`, w.TokenID, w.Model, state.ID, state.Marker, snapshot.Credential, snapshot.Endpoint, now.Add(30*time.Minute).Unix())
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error='' WHERE token_id=?`, w.TokenID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SaveResponseBinding(ctx context.Context, v ResponseBinding, now time.Time) (string, error) {
	if !domain.ValidCorrelationID(v.UpstreamID) || len(v.ToolIDs) > 256 || v.InputBound < 1 || v.InputBound > 20000000 {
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
	if current != v.Snapshot {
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
	_, err = tx.ExecContext(ctx, `INSERT INTO response_bindings(id,key_id,route_id,channel_id,token_id,model,upstream_id,credential,endpoint,tool_ids,input_bound,expires_at,created_at,ready) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, v.KeyID, v.RouteID, v.ChannelID, v.TokenID, v.Model, v.UpstreamID, current.Credential, current.Endpoint, string(tools), v.InputBound, now.Add(ttl).Unix(), now.Unix(), ready)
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
	err := s.DB.QueryRowContext(ctx, `SELECT key_id,route_id,channel_id,token_id,model,upstream_id,credential,endpoint,tool_ids,input_bound FROM response_bindings WHERE id=? AND key_id=? AND expires_at>? AND ready=1`, id, key, now.Unix()).Scan(&v.KeyID, &v.RouteID, &v.ChannelID, &v.TokenID, &v.Model, &v.UpstreamID, &v.Snapshot.Credential, &v.Snapshot.Endpoint, &tools, &v.InputBound)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrContinuation
	}
	if err != nil {
		return v, err
	}
	current, err := s.ProtocolSnapshot(ctx, v.TokenID)
	if err != nil || current != v.Snapshot {
		return v, ErrContinuation
	}
	if err = json.Unmarshal([]byte(tools), &v.ToolIDs); err != nil {
		return v, err
	}
	if err = responseBindingActive(ctx, s.DB, v, now); err != nil {
		return v, err
	}
	return v, nil
}

func (s *Store) CompleteResponseBinding(ctx context.Context, id string, v ResponseBinding, now time.Time) error {
	if len(v.ToolIDs) > 256 {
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
	if err != nil || current != v.Snapshot {
		return ErrContinuation
	}
	if err = responseBindingActive(ctx, tx, v, now); err != nil {
		return err
	}
	raw, _ := json.Marshal(v.ToolIDs)
	result, err := tx.ExecContext(ctx, `UPDATE response_bindings SET ready=1,tool_ids=?,expires_at=? WHERE id=? AND key_id=? AND token_id=? AND credential=? AND endpoint=? AND upstream_id=? AND ready=0 AND expires_at>?`, string(raw), now.Add(time.Hour).Unix(), id, v.KeyID, v.TokenID, current.Credential, current.Endpoint, v.UpstreamID, now.Unix())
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
	var policyRaw string
	var site, account int64
	err := db.QueryRowContext(ctx, `SELECT r.enabled AND r.deleted_at='' AND c.disabled=0 AND c.retired=0 AND t.enabled AND a.enabled AND s.enabled AND m.enabled AND m.available AND m.manual_disabled=0 AND COALESCE(json_extract(g.settings,'$.allowContinuation'),0)=1,r.managed,k.policy,s.id,a.id FROM route_channels c JOIN routes r ON r.id=c.route_id JOIN account_tokens t ON t.id=c.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id JOIN token_models m ON m.token_id=t.id AND m.name=c.upstream_model JOIN route_gateway_settings g ON g.route_id=r.id JOIN downstream_keys k ON k.id=? AND k.deleted_at='' WHERE c.id=? AND c.route_id=? AND c.token_id=? AND c.upstream_model=?`, v.KeyID, v.ChannelID, v.RouteID, v.TokenID, v.Model).Scan(&active, &managed, &policyRaw, &site, &account)
	if err != nil || !active {
		return ErrContinuation
	}
	var p domain.KeyPolicy
	if json.Unmarshal([]byte(policyRaw), &p) != nil {
		return ErrContinuation
	}
	if !p.Enabled || p.Revoked || !p.RouteAllowed(domain.Route{ID: v.RouteID, Managed: managed}) {
		return ErrContinuation
	}
	if p.ExpiresAt != "" {
		until, err := time.Parse(time.RFC3339, p.ExpiresAt)
		if err != nil || !now.Before(until) {
			return ErrContinuation
		}
	}
	allowed := func(ids []int64, id int64) bool {
		if len(ids) == 0 {
			return true
		}
		for _, v := range ids {
			if v == id {
				return true
			}
		}
		return false
	}
	if !allowed(p.SiteIDs, site) || !allowed(p.AccountIDs, account) || !allowed(p.TokenIDs, v.TokenID) {
		return ErrContinuation
	}
	return nil
}
func (s *Store) DeletePendingResponseBinding(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM response_bindings WHERE id=? AND ready=0`, id)
	return err
}
