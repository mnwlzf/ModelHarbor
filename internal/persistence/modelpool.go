package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"modelharbor/internal/domain"
)

func (s *Store) migrateModelPool() error {
	for _, item := range []struct {
		table   string
		columns map[string]string
	}{
		{"routes", map[string]string{"managed": "INTEGER NOT NULL DEFAULT 0"}},
		{"route_channels", map[string]string{"auto_managed": "INTEGER NOT NULL DEFAULT 0"}},
		{"token_models", map[string]string{"manual_disabled": "INTEGER NOT NULL DEFAULT 0"}},
	} {
		if err := s.requireColumns(item.table, item.columns); err != nil {
			return err
		}
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS model_pool_config(token_id INTEGER PRIMARY KEY REFERENCES account_tokens(id) ON DELETE CASCADE,version INTEGER NOT NULL DEFAULT 1,config TEXT NOT NULL,next_refresh INTEGER NOT NULL DEFAULT 0,last_refresh INTEGER NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',catalog_version INTEGER NOT NULL DEFAULT 0,lease_until INTEGER NOT NULL DEFAULT 0,lease_visit INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS model_pool_probes(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,protocol TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending',tested_at INTEGER NOT NULL DEFAULT 0,valid_until INTEGER NOT NULL DEFAULT 0,next_at INTEGER NOT NULL DEFAULT 0,error_code TEXT NOT NULL DEFAULT '',credential TEXT NOT NULL DEFAULT '',usage TEXT NOT NULL DEFAULT '{}',PRIMARY KEY(token_id,model,protocol))`,
		`CREATE TABLE IF NOT EXISTS model_pool_visits(id INTEGER PRIMARY KEY,token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,origin TEXT NOT NULL,at INTEGER NOT NULL,kind TEXT NOT NULL,request_count INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS model_pool_visits_budget_idx ON model_pool_visits(token_id,at)`,
		`CREATE INDEX IF NOT EXISTS model_pool_visits_origin_idx ON model_pool_visits(origin,at)`,
		`CREATE TABLE IF NOT EXISTS model_pool_gates(origin TEXT PRIMARY KEY,next_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS model_pool_first_queue(token_id INTEGER PRIMARY KEY REFERENCES account_tokens(id) ON DELETE CASCADE,credential TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending',catalog_done INTEGER NOT NULL DEFAULT 0,catalog_attempts INTEGER NOT NULL DEFAULT 0,probe_requests INTEGER NOT NULL DEFAULT 0,next_at INTEGER NOT NULL DEFAULT 0,expires_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS model_pool_first_attempts(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,protocol TEXT NOT NULL,PRIMARY KEY(token_id,model,protocol))`,
		`CREATE TABLE IF NOT EXISTS model_pool_first_gates(origin TEXT PRIMARY KEY,next_at INTEGER NOT NULL,lease_until INTEGER NOT NULL DEFAULT 0,lease_visit INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS protocol_evidence(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,client_protocol TEXT NOT NULL,upstream_protocol TEXT NOT NULL,feature TEXT NOT NULL,status TEXT NOT NULL,tested_at INTEGER NOT NULL,valid_until INTEGER NOT NULL,error_code TEXT NOT NULL DEFAULT '',source TEXT NOT NULL,credential TEXT NOT NULL,endpoint TEXT NOT NULL,version INTEGER NOT NULL,observation TEXT NOT NULL DEFAULT '{}',PRIMARY KEY(token_id,model,client_protocol,upstream_protocol,feature))`,
		`INSERT OR IGNORE INTO schema_migrations(name) VALUES('protocol_evidence_v1')`,
		`CREATE TABLE IF NOT EXISTS protocol_probe_turns(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,protocol TEXT NOT NULL,client_protocol TEXT NOT NULL,call_id TEXT NOT NULL,name TEXT NOT NULL,arguments TEXT NOT NULL,credential TEXT NOT NULL,endpoint TEXT NOT NULL,base_url TEXT NOT NULL DEFAULT '',expires_at INTEGER NOT NULL,PRIMARY KEY(token_id,model,protocol,client_protocol))`,
		`CREATE TABLE IF NOT EXISTS protocol_probe_states(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,upstream_id TEXT NOT NULL,marker TEXT NOT NULL,credential TEXT NOT NULL,endpoint TEXT NOT NULL,expires_at INTEGER NOT NULL,PRIMARY KEY(token_id,model))`,
	} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	// Disable legacy manual mappings at every startup. Managed routes are never
	// touched; their user-selected enabled state survives upgrades/restarts.
	if _, err = tx.Exec(`UPDATE routes SET enabled=0,version=version+1 WHERE managed=0 AND enabled=1 AND deleted_at=''`); err != nil {
		return err
	}
	var done int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='model_pool_v1'`).Scan(&done); err != nil {
		return err
	}
	if done == 0 {
		if _, err = tx.Exec(`UPDATE token_models SET manual_disabled=1 WHERE enabled=0`); err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('model_pool_v1')`); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	// Probes are bound to the endpoint they were verified against; a site with
	// several apiEndpoints must not let a probe on endpoint A admit endpoint B.
	if err = s.requireColumns("model_pool_probes", map[string]string{"endpoint": "TEXT NOT NULL DEFAULT ''"}); err != nil {
		return err
	}
	// fail_count carries the consecutive failures that decide the re-check
	// delay, so a permanently rejected combination backs off instead of paying
	// for a probe every half hour.
	if err = s.requireColumns("model_pool_probes", map[string]string{"fail_count": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	// manual_until carries the short priority window opened by an operator action.
	if err = s.requireColumns("model_pool_config", map[string]string{"manual_until": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	// backoff_until pauses probing for this key after its catalog could not be
	// read. Only catalog failures may set it: a rejected model must never take
	// its siblings offline, which is exactly what the previous key-wide pause
	// did when a single probe returned 401.
	if err = s.requireColumns("model_pool_config", map[string]string{"backoff_until": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	// config fingerprints the endpoint configuration an evidence row belongs to.
	// Multi-endpoint sites share it across sibling endpoints, while endpoint
	// keeps the concrete host that produced the proof.
	if err = s.requireColumns("protocol_evidence", map[string]string{"config": "TEXT NOT NULL DEFAULT ''"}); err != nil {
		return err
	}
	// A tool chain is produced by one concrete host: the upstream tool-call id
	// only exists there, so the follow-up visit must be sent back to the base URL
	// recorded on the turn instead of replaying it on a sibling apiEndpoint.
	if err = s.requireColumns("protocol_probe_turns", map[string]string{"base_url": "TEXT NOT NULL DEFAULT ''"}); err != nil {
		return err
	}
	// Evidence written before config existed matched any endpoint, so a site edit
	// kept treating an old proof as valid. Backfill it exactly once.
	return s.migrateProtocolEvidenceConfig()
}

const (
	// probeRetryBase is the first re-check delay after an unsuccessful probe.
	probeRetryBase = 30 * time.Minute
	// probeFailureLimit is how many consecutive failures a model/protocol pair
	// may collect on the short cadence before it is treated as permanently
	// rejected.
	probeFailureLimit = 6
	// probeParkDelay is the re-check delay of a permanently rejected
	// combination. It still gives the pair a bounded recovery attempt without
	// spending the daily probe budget that untested combinations need.
	probeParkDelay = 7 * 24 * time.Hour
)

// probeRetryDelay doubles the re-check delay after every consecutive failure
// and switches to the parked cadence once the failure limit is reached.
func probeRetryDelay(failures int) time.Duration {
	if failures >= probeFailureLimit {
		return probeParkDelay
	}
	if failures < 1 {
		failures = 1
	}
	delay := probeRetryBase
	for i := 1; i < failures; i++ {
		delay *= 2
	}
	return delay
}

// siteAutoProbeEnabled reports whether keys on this site start with automatic
// model discovery and probing. The gateway default is on; a site can opt out with
// autoProbeDefault=false. An unreadable options blob keeps the default.
func siteAutoProbeEnabled(optionsJSON string) bool {
	var o domain.SiteOptions
	if json.Unmarshal([]byte(optionsJSON), &o) != nil {
		return true
	}
	return o.AutoProbeDefault == nil || *o.AutoProbeDefault
}

// enabledPoolConfig is the configuration new keys receive by default: the pool is
// maintained and probed automatically, bounded by the normal daily/hourly limits.
func enabledPoolConfig() domain.ModelPoolConfig {
	cfg := defaultPoolConfig()
	cfg.Enabled, cfg.AutoProbe = true, true
	return cfg
}

// EnableKeyProbing turns automatic discovery and probing on for one key unless its
// site opted out. It never overwrites an existing configuration, so an operator who
// disabled a key keeps that decision.
func (s *Store) EnableKeyProbing(ctx context.Context, token int64) error {
	var options string
	if err := s.DB.QueryRowContext(ctx, `SELECT s.options
		FROM account_tokens t
		JOIN accounts a ON a.id=t.account_id
		JOIN sites s ON s.id=a.site_id
		WHERE t.id=?`, token).Scan(&options); err != nil {
		return err
	}
	if !siteAutoProbeEnabled(options) {
		return nil
	}
	cfg := enabledPoolConfig()
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_config(token_id,version,config) VALUES(?,?,?) ON CONFLICT(token_id) DO NOTHING`, token, cfg.Version, string(raw))
	return err
}

// EnableDefaultProbing backfills automatic probing for keys that were never
// configured. It only touches keys without a model_pool_config row, so an
// operator who deliberately disabled a key keeps that decision across restarts.
func (s *Store) EnableDefaultProbing(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT t.id
		FROM account_tokens t
		JOIN accounts a ON a.id=t.account_id
		JOIN sites s ON s.id=a.site_id
		LEFT JOIN model_pool_config c ON c.token_id=t.id
		WHERE c.token_id IS NULL AND t.credential<>''`)
	if err != nil {
		return err
	}
	pending := []int64{}
	for rows.Next() {
		var token int64
		if err = rows.Scan(&token); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, token)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, token := range pending {
		if err = s.EnableKeyProbing(ctx, token); err != nil {
			return err
		}
	}
	return nil
}

// manualProbeWindow is how long a manual trigger outranks automatic scheduling.
const manualProbeWindow = 10 * time.Minute

// ResetTokenProbes schedules a fresh probe for every model of one key. It clears
// the recorded endpoint so the next probe rebinds to the current target, and opens
// a short priority window: a manual action must not wait for the per-origin gate or
// the daily/hourly probe budgets that guard automatic maintenance.
func (s *Store) ResetTokenProbes(ctx context.Context, tokenID int64, now time.Time) (int, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='pending',tested_at=0,valid_until=0,next_at=0,fail_count=0,error_code='',endpoint='' WHERE token_id=?`, tokenID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=0,lease_until=0,last_error='',backoff_until=0,manual_until=? WHERE token_id=?`, now.Add(manualProbeWindow).Unix(), tokenID); err != nil {
		return 0, err
	}
	// A pending first-discovery row or a site-wide gate would otherwise keep the
	// manual reset waiting behind automatic work.
	if _, err = s.DB.ExecContext(ctx, `DELETE FROM model_pool_first_queue WHERE token_id=? AND status='pending'`, tokenID); err != nil {
		return 0, err
	}
	if _, err = s.DB.ExecContext(ctx, `DELETE FROM model_pool_gates WHERE origin IN (SELECT s.base_url FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?)`, tokenID); err != nil {
		return 0, err
	}
	return int(n), nil
}

func defaultPoolConfig() domain.ModelPoolConfig {
	return domain.ModelPoolConfig{Version: 1, RefreshMinutes: 30, ProbeDailyLimit: 12, ProbeValidityHours: 24, Protocols: []string{"chat"}, Strategy: "balanced"}
}
func ValidPoolConfig(v domain.ModelPoolConfig) bool {
	clients := map[string]bool{}
	for _, p := range v.ProbeClientProtocols {
		if !slices.Contains([]string{"chat", "messages", "responses", "gemini"}, p) || clients[p] {
			return false
		}
		clients[p] = true
	}
	if v.ProbeProfile != "" && v.ProbeProfile != "basic" && v.ProbeProfile != "coding" {
		return false
	}
	if v.Version < 1 || v.RefreshMinutes < 5 || v.RefreshMinutes > 1440 || v.ProbeDailyLimit < 1 || v.ProbeDailyLimit > 100 || v.ProbeValidityHours < 1 || v.ProbeValidityHours > 168 || !routeStrategyValid(v.Strategy) || len(v.Protocols) == 0 || len(v.Protocols) > 4 {
		return false
	}
	seen := map[string]bool{}
	for _, p := range v.Protocols {
		if !slices.Contains([]string{"chat", "messages", "responses", "gemini"}, p) || seen[p] {
			return false
		}
		seen[p] = true
	}
	return true
}
func (s *Store) PoolConfig(ctx context.Context, token int64) (domain.ModelPoolConfig, error) {
	v := defaultPoolConfig()
	var raw string
	var next, last int64
	err := s.DB.QueryRowContext(ctx, `SELECT p.config,p.version,p.next_refresh,p.last_refresh,p.last_error FROM account_tokens t LEFT JOIN model_pool_config p ON p.token_id=t.id WHERE t.id=?`, token).Scan(&raw, &v.Version, &next, &last, &v.LastError)
	if err != nil {
		var exists int
		if e := s.DB.QueryRowContext(ctx, `SELECT 1 FROM account_tokens WHERE id=?`, token).Scan(&exists); e != nil {
			return v, e
		}
		var configured int
		if e := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_config WHERE token_id=?`, token).Scan(&configured); e != nil {
			return v, e
		}
		if configured == 0 {
			return v, nil
		}
		return v, err
	}
	version := v.Version
	lastError := v.LastError
	if err = json.Unmarshal([]byte(raw), &v); err != nil {
		return v, err
	}
	v.Version = version
	v.LastError = lastError
	if next > 0 {
		v.NextRefresh = time.Unix(next, 0).UTC().Format(time.RFC3339)
	}
	if last > 0 {
		v.LastRefresh = time.Unix(last, 0).UTC().Format(time.RFC3339)
	}
	start := time.Now().UTC().Truncate(24 * time.Hour).Unix()
	err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE token_id=? AND kind IN ('probe','first_probe','recovery') AND at>=?`, token, start).Scan(&v.TodayProbeRequests)
	return v, err
}
func (s *Store) SetPoolConfig(ctx context.Context, token int64, v domain.ModelPoolConfig) error {
	if !ValidPoolConfig(v) {
		return ErrRouteChannel
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM account_tokens WHERE id=?`, token).Scan(&exists); err != nil {
		return err
	}
	var version int64
	err = tx.QueryRowContext(ctx, `SELECT version FROM model_pool_config WHERE token_id=?`, token).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		version = 1
	} else if err != nil {
		return err
	}
	if v.Version != version {
		return ErrRouteConflict
	}
	v.Version = version + 1
	v.NextRefresh = ""
	v.LastRefresh = ""
	v.LastError = ""
	v.TodayProbeRequests = 0
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_config(token_id,version,config) VALUES(?,?,?) ON CONFLICT(token_id) DO UPDATE SET version=excluded.version,config=excluded.config,next_refresh=0,lease_until=0`, token, v.Version, string(raw)); err != nil {
		return err
	}
	if err = reconcileModelPools(ctx, tx, time.Now()); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) PoolStatus(ctx context.Context, token int64) (domain.ModelPoolStatus, error) {
	v := domain.ModelPoolStatus{Probes: []domain.ModelPoolProbe{}}
	var err error
	v.Config, err = s.PoolConfig(ctx, token)
	if err != nil {
		return v, err
	}
	endpoints, err := protocolEndpointHashes(ctx, s.DB, token)
	if err != nil {
		return v, err
	}
	filter, filterArgs := endpointAllowedSQL("x.endpoint", endpoints)
	args := []any{time.Now().Unix(), token}
	args = append(args, filterArgs...)
	rows, err := s.DB.QueryContext(ctx, `SELECT x.model,x.protocol,x.status,x.tested_at,x.valid_until,x.next_at,x.error_code,x.usage,
 CASE WHEN c.token_id IS NULL OR json_extract(c.config,'$.enabled')<>1 THEN 'pool_disabled'
 WHEN t.enabled<>1 OR a.enabled<>1 OR s.enabled<>1 THEN 'source_disabled'
 WHEN m.enabled<>1 OR m.manual_disabled=1 THEN 'model_disabled' WHEN m.available<>1 THEN 'model_missing'
 WHEN x.credential<>t.credential THEN 'probe_required'
 WHEN x.status NOT IN ('passed','retry') OR x.valid_until<=? THEN 'probe_required'
 WHEN NOT EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=x.protocol) THEN 'protocol_disabled'
 WHEN r.id IS NOT NULL AND (r.managed=0 OR r.deleted_at<>'') THEN 'name_conflict'
 WHEN r.id IS NOT NULL AND r.enabled=0 THEN 'route_disabled' ELSE 'ready' END
 FROM model_pool_probes x JOIN account_tokens t ON t.id=x.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id JOIN token_models m ON m.token_id=x.token_id AND m.name=x.model
 LEFT JOIN model_pool_config c ON c.token_id=x.token_id LEFT JOIN routes r ON r.name=x.model
 WHERE x.token_id=?`+filter+` ORDER BY x.model,x.protocol LIMIT 4000`, args...)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	stamp := func(n int64) string {
		if n == 0 {
			return ""
		}
		return time.Unix(n, 0).UTC().Format(time.RFC3339)
	}
	for rows.Next() {
		var p domain.ModelPoolProbe
		var tested, valid, next int64
		var raw string
		if err = rows.Scan(&p.Model, &p.Protocol, &p.Status, &tested, &valid, &next, &p.ErrorCode, &raw, &p.RouteState); err != nil {
			return v, err
		}
		p.TestedAt, p.ValidUntil, p.NextAt = stamp(tested), stamp(valid), stamp(next)
		var u struct {
			domain.Usage
			domain.PoolObservation
		}
		if err = json.Unmarshal([]byte(raw), &u); err != nil {
			return v, err
		}
		p.Input, p.Output = u.Input, u.Output
		p.PoolObservation = u.PoolObservation
		v.Probes = append(v.Probes, p)
	}
	err = rows.Err()
	rows.Close() // The store has one connection; close before loading capabilities.
	if err == nil {
		err = s.attachPoolCapabilities(ctx, token, v.Probes)
	}
	if err != nil {
		return v, err
	}
	return v, s.applyPoolBlockers(ctx, token, v.Config, v.Probes)
}

// applyPoolBlockers adds the scheduling blockers ModelPoolOverview already
// applies. A probe can pass and still be unusable: an unverified billing mode
// means no request may be charged, and an active cooldown means the upstream is
// currently refusing. Reporting "ready" for either state sends the operator to
// a key that cannot serve, so the two views must agree.
func (s *Store) applyPoolBlockers(ctx context.Context, token int64, config domain.ModelPoolConfig, probes []domain.ModelPoolProbe) error {
	hasReady := false
	for i := range probes {
		if probes[i].RouteState == "ready" {
			hasReady = true
			break
		}
	}
	if !hasReady {
		return nil
	}
	billing, err := s.TokenGatewaySettings(ctx, token)
	if err != nil {
		return err
	}
	now := time.Now()
	upstreamReason, err := upstreamStatusReason(ctx, s.DB, token, now)
	if err != nil {
		return err
	}
	validUntil, _ := time.Parse(time.RFC3339, billing.ValidUntil)
	billingReady := billing.BillingMode == "balance" && now.Before(validUntil)
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	type modelState struct{ cooled, refreshing, channelDisabled bool }
	states := map[string]modelState{}
	for i := range probes {
		p := &probes[i]
		if p.RouteState != "ready" {
			continue
		}
		if upstreamReason != "" {
			// The upstream status snapshot says this key cannot serve right now;
			// "ready" would send the operator to a source that is known unusable.
			p.RouteState = "source_disabled"
			if p.ErrorCode == "" {
				p.ErrorCode = upstreamReason
			}
			continue
		}
		if !billingReady {
			p.RouteState = "billing_required"
			continue
		}
		state, cached := states[p.Model]
		if !cached {
			scopes, cooled, e := recoveryScopes(ctx, tx, PoolWork{TokenID: token, Model: p.Model}, now)
			if e != nil {
				return e
			}
			// A channel the operator disabled cannot serve even though the probe
			// passed. Only live auto-managed channels count: retired rows are
			// historical and an explicit operator channel may already be gone.
			var live, disabled int
			if e = tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(disabled),0) FROM route_channels rc JOIN routes r ON r.id=rc.route_id WHERE rc.token_id=? AND rc.upstream_model=? AND rc.retired=0 AND rc.auto_managed=1 AND r.managed=1 AND r.deleted_at=''`, token, p.Model).Scan(&live, &disabled); e != nil {
				return e
			}
			state = modelState{cooled: cooled, refreshing: !cooled && config.Enabled && config.AutoProbe && len(scopes) > 0, channelDisabled: live > 0 && disabled == live}
			states[p.Model] = state
		}
		switch {
		case state.channelDisabled:
			p.RouteState = "route_disabled"
		case state.cooled:
			p.RouteState = "upstream_cooldown"
		case state.refreshing:
			// The cooldown expired but an explicit paid re-probe has not run yet;
			// the key is not usable until that probe passes.
			p.RouteState = "upstream_recovery_pending"
		}
	}
	return nil
}

type PoolWork struct {
	Recovery                []domain.GatewayCooldown
	TokenID                 int64
	Version, CatalogVersion int64
	SealedKey, Origin       string
	Config                  domain.ModelPoolConfig
	Model, Protocol         string
	VisitID                 int64
	Feature                 string
	First                   bool
	ClientProtocol          string
	ProtocolSnapshot        ProtocolSnapshot
}

func (s *Store) PoolTokens(ctx context.Context) ([]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT p.token_id FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE s.enabled=1 AND a.enabled=1 AND t.enabled=1 AND t.credential<>'' AND json_extract(p.config,'$.enabled')=1 ORDER BY COALESCE((SELECT MAX(v.at) FROM model_pool_visits v WHERE v.token_id=p.token_id),0),p.token_id LIMIT 1000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Reserve before network I/O. Per-origin minute/hour gates and daily probe
// counts survive restart, configuration changes and manual queue requests.
func (s *Store) ReservePoolWork(ctx context.Context, token int64, origin string, now time.Time) (PoolWork, bool, error) {
	w := PoolWork{TokenID: token, Origin: origin}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return w, false, err
	}
	defer tx.Rollback()
	var raw string
	var next, lease, manualUntil, backoff int64
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT p.version,p.catalog_version,p.config,p.next_refresh,p.lease_until,p.manual_until,p.backoff_until,t.credential,s.enabled AND a.enabled AND t.enabled FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE p.token_id=?`, token).Scan(&w.Version, &w.CatalogVersion, &raw, &next, &lease, &manualUntil, &backoff, &w.SealedKey, &active)
	if err != nil {
		return w, false, err
	}
	if err = json.Unmarshal([]byte(raw), &w.Config); err != nil {
		return w, false, err
	}
	if !active || !w.Config.Enabled || lease > now.Unix() || w.SealedKey == "" {
		return w, false, nil
	}
	// A catalog failure pauses this key for a while: re-reading a catalog that
	// just failed only repeats the failing call, and its models cannot be
	// scheduled meanwhile. The pause is per key, so nothing else on the site
	// waits for it, and an operator reset clears it at once.
	if backoff > now.Unix() {
		return w, false, nil
	}
	var firstPending int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_first_queue WHERE token_id=? AND status='pending' AND credential=? AND expires_at>?`, token, w.SealedKey, now.Unix()).Scan(&firstPending); err != nil {
		return w, false, err
	}
	if firstPending != 0 {
		return w, false, nil
	}
	if reason, e := upstreamStatusReason(ctx, tx, token, now); e != nil {
		return w, false, e
	} else if reason != "" {
		return w, false, nil
	}
	var gate int64
	err = tx.QueryRowContext(ctx, `SELECT next_at FROM model_pool_gates WHERE origin=?`, origin).Scan(&gate)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return w, false, err
	}
	// Manual actions outrank automatic scheduling: the priority window opened by an
	// operator trigger bypasses the per-origin gate and the probe budgets below.
	manual := manualUntil > now.Unix()
	if gate > now.Unix() && !manual {
		return w, false, nil
	}
	var reads int
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE origin=? AND at>? AND kind IN ('catalog','probe','recovery','first_catalog','first_probe')`, origin, now.Add(-time.Hour).Unix()).Scan(&reads); err != nil {
		return w, false, err
	}
	var retained int
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_origin_reads WHERE origin=? AND at>?`, origin, now.Add(-time.Hour).Unix()).Scan(&retained); err != nil {
		return w, false, err
	}
	if retained > reads {
		reads = retained
	}
	if reads >= 30 {
		return w, false, nil
	}
	kind, count := "catalog", 1
	if next > now.Unix() {
		if !w.Config.AutoProbe {
			return w, false, nil
		}
		var billing string
		err = tx.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&billing)
		if errors.Is(err, sql.ErrNoRows) {
			return w, false, nil
		}
		if err != nil {
			return w, false, err
		}
		var ts domain.TokenGatewaySettings
		if err = json.Unmarshal([]byte(billing), &ts); err != nil {
			return w, false, err
		}
		until, e := time.Parse(time.RFC3339, ts.ValidUntil)
		if e != nil || !now.Before(until) || ts.BillingMode != "balance" {
			return w, false, nil
		}
		start := now.UTC().Truncate(24 * time.Hour).Unix()
		var used int
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE token_id=? AND kind IN ('probe','first_probe','recovery') AND at>=?`, token, start).Scan(&used); err != nil {
			return w, false, err
		}
		endpoints, e := protocolEndpointHashes(ctx, tx, token)
		if e != nil {
			return w, false, e
		}
		if !manual && (used+1 > w.Config.ProbeDailyLimit || reads+1 > 30) {
			// The daily budget only stops discovery probes. Recovery must still be
			// allowed to run, otherwise an expired cooldown would deadlock until
			// the UTC day rolls over. It still has to go through the normal tail
			// (snapshot, durable visit, lease and commit), otherwise Worker.execute
			// sees a different ProtocolSnapshot and silently discards the job.
			recovery := w
			recovery.Model, recovery.Protocol, recovery.Feature = "", "", ""
			if err = reserveRecovery(ctx, tx, &recovery, now); err != nil {
				return w, false, err
			}
			if len(recovery.Recovery) == 0 {
				return w, false, nil
			}
			recovery.ProtocolSnapshot, err = protocolSnapshot(ctx, tx, token)
			if err != nil {
				return w, false, err
			}
			w = recovery
			kind, count = "recovery", 1
		} else {
			// A probe recorded against another endpoint is not evidence for this one,
			// but it must stay schedulable: the row is exactly what needs a fresh
			// probe. Excluding it here parked the model forever after any site edit.
			stale, staleArgs := endpointStaleSQL("p.endpoint", endpoints)
			args := []any{token, now.Unix(), w.SealedKey}
			args = append(args, staleArgs...)
			rows, e := tx.QueryContext(ctx, `SELECT p.model,p.protocol FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE p.token_id=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND (p.next_at<=? OR p.credential<>?`+stale+`) ORDER BY p.tested_at,p.model,p.protocol`, args...)
			if e != nil {
				return w, false, e
			}
			for rows.Next() {
				var model, protocol string
				if e = rows.Scan(&model, &protocol); e != nil {
					rows.Close()
					return w, false, e
				}
				if slices.Contains(w.Config.Protocols, protocol) {
					if skip, _ := ProbeModelExcluded(model); skip {
						continue
					}
					w.Model, w.Protocol = model, protocol
					break
				}
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return w, false, e
			}
			// Interleave advanced visits with basic discovery. A large catalog must
			// not starve all coding checks behind hundreds of fresh basic probes.
			if w.Config.ProbeProfile == "coding" && (w.Model == "" || used%2 == 1) {
				advanced := w
				advanced.Model = ""
				advanced.Protocol = ""
				if err = reserveCodingFeature(ctx, tx, &advanced, now); err != nil {
					return w, false, err
				}
				if advanced.Model != "" {
					w = advanced
				}
			}
			recovery := w
			recovery.Model, recovery.Protocol, recovery.Feature = "", "", ""
			if err = reserveRecovery(ctx, tx, &recovery, now); err != nil {
				return w, false, err
			}
			if len(recovery.Recovery) > 0 {
				w = recovery
			}
			if w.Model == "" {
				return w, false, nil
			}
			if len(w.Recovery) == 0 {
				_, blocked, e := recoveryScopes(ctx, tx, w, now)
				if e != nil {
					return w, false, e
				}
				if blocked {
					return w, false, nil
				}
			}
			kind, count = "probe", 1
		}
	}
	w.ProtocolSnapshot, err = protocolSnapshot(ctx, tx, token)
	if err != nil {
		return w, false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,?,?)`, token, origin, now.Unix(), kind, count)
	if err != nil {
		return w, false, err
	}
	w.VisitID, err = res.LastInsertId()
	if err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_origin_reads(origin,at,request_count) VALUES(?,?,?)`, origin, now.Unix(), count); err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM model_pool_origin_reads WHERE at<?`, now.Add(-48*time.Hour).Unix()); err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=?,lease_visit=? WHERE token_id=?`, now.Add(5*time.Minute).Unix(), w.VisitID, token); err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_gates(origin,next_at) VALUES(?,?) ON CONFLICT(origin) DO UPDATE SET next_at=excluded.next_at`, origin, now.Add(time.Minute+time.Duration(w.VisitID%20)*time.Second).Unix()); err != nil {
		return w, false, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM model_pool_visits WHERE at<?`, now.Add(-48*time.Hour).Unix())
	if err != nil {
		return w, false, err
	}
	return w, true, tx.Commit()
}

func poolCurrent(ctx context.Context, tx *sql.Tx, w PoolWork) error {
	var version, catalog, visit int64
	var sealed string
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT p.version,p.catalog_version,t.credential,s.enabled AND a.enabled AND t.enabled AND json_extract(p.config,'$.enabled')=1,p.lease_visit FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE p.token_id=?`, w.TokenID).Scan(&version, &catalog, &sealed, &enabled, &visit)
	if err != nil {
		return err
	}
	if version != w.Version || catalog != w.CatalogVersion || sealed != w.SealedKey || !enabled || visit != w.VisitID {
		return ErrRouteConflict
	}
	if w.ProtocolSnapshot.Credential != "" || w.ProtocolSnapshot.Endpoint != "" || w.ProtocolSnapshot.Config != "" {
		current, err := protocolSnapshot(ctx, tx, w.TokenID)
		if err != nil {
			return err
		}
		if w.ProtocolSnapshot.Config != "" {
			if current.Config != w.ProtocolSnapshot.Config || current.Credential != w.ProtocolSnapshot.Credential {
				return ErrRouteConflict
			}
		} else if current != w.ProtocolSnapshot {
			return ErrRouteConflict
		}
	}
	return nil
}
func (s *Store) CommitPoolCatalog(ctx context.Context, w PoolWork, names []string, now time.Time) error {
	if len(names) > domain.MaxTokenModels {
		return ErrInvalidModels
	}
	seen := map[string]bool{}
	for _, n := range names {
		if !domain.ValidModelName(n) || seen[n] {
			return ErrInvalidModels
		}
		seen[n] = true
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = poolCurrent(ctx, tx, w); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE token_models SET available=0 WHERE token_id=?`, w.TokenID); err != nil {
		return err
	}
	for _, name := range names {
		if _, err = tx.ExecContext(ctx, `INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,?,1,1) ON CONFLICT(token_id,name) DO UPDATE SET available=1,enabled=CASE WHEN token_models.manual_disabled=0 THEN 1 ELSE token_models.enabled END`, w.TokenID, name); err != nil {
			return err
		}
		for _, p := range w.Config.Protocols {
			if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_probes(token_id,model,protocol) VALUES(?,?,?) ON CONFLICT DO NOTHING`, w.TokenID, name, p); err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probes SET valid_until=0,next_at=0,fail_count=0,status='pending' WHERE token_id=? AND model NOT IN (SELECT name FROM token_models WHERE token_id=? AND available=1)`, w.TokenID, w.TokenID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=? AND model NOT IN (SELECT name FROM token_models WHERE token_id=? AND available=1)`, w.TokenID, w.TokenID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE token_id=? AND model NOT IN (SELECT name FROM token_models WHERE token_id=? AND available=1)`, w.TokenID, w.TokenID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_states WHERE token_id=? AND model NOT IN (SELECT name FROM token_models WHERE token_id=? AND available=1)`, w.TokenID, w.TokenID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=?,last_refresh=?,last_error='',catalog_version=catalog_version+1,lease_until=0,backoff_until=0 WHERE token_id=?`, now.Add(time.Duration(w.Config.RefreshMinutes)*time.Minute).Unix(), now.Unix(), w.TokenID); err != nil {
		return err
	}
	// A normal catalog visit already in flight when the import queued its first
	// check satisfies that queue too; never issue a second initial catalog read.
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_first_queue SET catalog_done=1,next_at=0 WHERE token_id=? AND status='pending' AND credential=?`, w.TokenID, w.SealedKey); err != nil {
		return err
	}
	if err = releaseFirstOrigin(ctx, tx, w); err != nil {
		return err
	}
	if err = reconcileModelPools(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) CommitPoolProbe(ctx context.Context, w PoolWork, status, code string, usage domain.Usage, now time.Time, observations ...domain.PoolObservation) error {
	if status != "passed" && status != "retry" && status != "failed" {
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
	if err = finishRecovery(ctx, tx, w, status, code, now); err != nil {
		return err
	}
	var active bool
	if err = tx.QueryRowContext(ctx, `SELECT enabled AND available FROM token_models WHERE token_id=? AND name=?`, w.TokenID, w.Model).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrModelDisabled
	}
	// Consecutive rejections stretch the re-check delay. Without it a model the
	// upstream rejects permanently would be re-probed every 30 minutes forever
	// and consume the daily probe budget of combinations that are still unproven.
	// A transient "retry" (rate limit / 5xx) keeps the base delay so a busy but
	// healthy combination is not parked.
	failures := 0
	err = tx.QueryRowContext(ctx, `SELECT fail_count FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`, w.TokenID, w.Model, w.Protocol).Scan(&failures)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	valid := int64(0)
	next := now.Add(probeRetryBase).Unix()
	if status == "failed" {
		next = now.Add(probeRetryDelay(failures + 1)).Unix()
	}
	if status == "passed" {
		valid = now.Add(time.Duration(w.Config.ProbeValidityHours) * time.Hour).Unix()
		next = now.Add(time.Duration(w.Config.ProbeValidityHours) * time.Hour / 2).Unix()
	}
	var obs domain.PoolObservation
	if len(observations) > 0 {
		obs = observations[0]
	}
	evidence := struct {
		domain.Usage
		domain.PoolObservation
	}{usage, obs}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	snapshot, err := protocolSnapshot(ctx, tx, w.TokenID)
	if err != nil {
		return err
	}
	probeEndpoint := w.ProtocolSnapshot.Endpoint
	if probeEndpoint == "" {
		probeEndpoint = snapshot.Endpoint
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probes SET status=?,tested_at=?,fail_count=CASE WHEN ?='passed' THEN 0 WHEN ?='failed' THEN fail_count+1 ELSE fail_count END,valid_until=CASE WHEN ?='retry' AND credential=? AND endpoint=? THEN valid_until ELSE ? END,next_at=?,error_code=?,usage=?,credential=?,endpoint=? WHERE token_id=? AND model=? AND protocol=?`, status, now.Unix(), status, status, status, w.SealedKey, probeEndpoint, valid, next, code, string(raw), w.SealedKey, probeEndpoint, w.TokenID, w.Model, w.Protocol); err != nil {
		return err
	}
	// A passing probe proves the key is serving again, so a catalog-caused pause
	// must not outlive the evidence that the credential works.
	_, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=?,backoff_until=CASE WHEN ?='passed' THEN 0 ELSE backoff_until END WHERE token_id=?`, code, status, w.TokenID)
	if err != nil {
		return err
	}
	if err = releaseFirstOrigin(ctx, tx, w); err != nil {
		return err
	}
	if err = reconcileModelPools(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) PoolWorkFailed(ctx context.Context, w PoolWork, code string, now time.Time, delays ...time.Duration) error {
	if w.First {
		return s.firstPoolWorkFailed(ctx, w, code, now, delays...)
	}
	delay := 15 * time.Minute
	for _, d := range delays {
		if d > delay {
			delay = d
		}
	}
	// No single failure may park a probe indefinitely; capability retry hints
	// are already bounded by the relay, and this keeps a corrupt caller value
	// from silencing maintenance for days.
	if delay > time.Hour {
		delay = time.Hour
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = poolCurrent(ctx, tx, w); errors.Is(err, ErrRouteConflict) || errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	// A catalog read failure is the only failure that concerns the whole key:
	// none of its models can be trusted while the listing is unreadable, and
	// re-reading it immediately just repeats the failing call. Pause this key
	// alone so the pause covers catalog reads and probes alike, without closing
	// the shared origin gate or touching a sibling key.
	if catalogFailure(code) {
		until := now.Add(delay).Unix()
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=?,backoff_until=MAX(backoff_until,?),next_refresh=MAX(next_refresh,?) WHERE token_id=? AND version=?`, code, until, until, w.TokenID, w.Version); err != nil {
			return err
		}
		return tx.Commit()
	}
	// A single model/protocol rejection must not freeze the whole origin: the
	// per-combination backoff already records it.
	if modelLevelFailure(code) {
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=? WHERE token_id=? AND version=?`, code, w.TokenID, w.Version); err != nil {
			return err
		}
		return tx.Commit()
	}
	// A rejected credential or unreadable catalog is this key's problem. Back
	// off the key's own next refresh instead of closing the shared origin gate,
	// which would also stop healthy accounts/keys on the same site.
	if keyLevelFailure(code) {
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=?,next_refresh=MAX(next_refresh,?) WHERE token_id=? AND version=?`, code, now.Add(delay).Unix(), w.TokenID, w.Version); err != nil {
			return err
		}
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=?,next_refresh=MAX(next_refresh,?) WHERE token_id=? AND version=?`, code, now.Add(delay).Unix(), w.TokenID, w.Version); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_gates(origin,next_at) VALUES(?,?) ON CONFLICT(origin) DO UPDATE SET next_at=MAX(next_at,excluded.next_at)`, w.Origin, now.Add(delay).Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) PoolProtocolReady(ctx context.Context, token int64, model, p, endpoint string) (bool, error) {
	// A gateway reservation only knows the site configuration fingerprint, not
	// which sibling apiEndpoint platform.InferenceBase will rotate to. Accept
	// evidence from any currently enabled endpoint in that case; explicit
	// callers (and the probe tests) pass a concrete endpoint hash and get an
	// exact per-endpoint answer.
	query := `SELECT COUNT(*) FROM model_pool_probes x JOIN model_pool_config c ON c.token_id=x.token_id JOIN account_tokens t ON t.id=x.token_id WHERE x.credential=t.credential AND (x.endpoint='' OR x.endpoint=?) AND x.token_id=? AND x.model=? AND x.protocol=? AND x.status IN ('passed','retry') AND x.valid_until>? AND json_extract(c.config,'$.enabled')=1 AND EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=x.protocol)`
	args := []any{endpoint, token, model, p, time.Now().Unix()}
	current, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		return false, err
	}
	if endpoint == current.Config {
		hashes, e := protocolEndpointHashes(ctx, s.DB, token)
		if e != nil {
			return false, e
		}
		filter, filterArgs := endpointAllowedSQL("x.endpoint", hashes)
		if filter != "" {
			query = `SELECT COUNT(*) FROM model_pool_probes x JOIN model_pool_config c ON c.token_id=x.token_id JOIN account_tokens t ON t.id=x.token_id WHERE x.credential=t.credential` + filter + ` AND x.token_id=? AND x.model=? AND x.protocol=? AND x.status IN ('passed','retry') AND x.valid_until>? AND json_extract(c.config,'$.enabled')=1 AND EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=x.protocol)`
			args = append(filterArgs, token, model, p, time.Now().Unix())
		}
	}
	var count int
	err = s.DB.QueryRowContext(ctx, query, args...).Scan(&count)
	return count > 0, err
}

// ModelProtocolReady gates manual as well as managed candidates on observed
// per-key, per-model success. Catalog presence and channel configuration alone
// are never proof that an inference request will work.
func (s *Store) ModelProtocolReady(ctx context.Context, token int64, model, client, upstream string) (bool, error) {
	var active bool
	err := s.DB.QueryRowContext(ctx, `SELECT m.enabled AND m.available AND m.manual_disabled=0 AND t.enabled AND t.credential<>'' AND a.enabled AND s.enabled FROM token_models m JOIN account_tokens t ON t.id=m.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE m.token_id=? AND m.name=?`, token, model).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || !active {
		return false, err
	}
	// Native basic pool probes cannot attest to cross-protocol conversion.
	if client == upstream {
		snapshot, snapErr := s.ProtocolSnapshot(ctx, token)
		if snapErr != nil {
			return false, snapErr
		}
		ready, err := s.PoolProtocolReady(ctx, token, model, upstream, snapshot.Endpoint)
		if err != nil || ready {
			return ready, err
		}
	}
	evidence, err := s.ProtocolEvidence(ctx, token, model, client, upstream, "basic")
	return evidence.Status == "passed", err
}

var ErrPoolManaged = errors.New("model pool membership is automatically managed")
