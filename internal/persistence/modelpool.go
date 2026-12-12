package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/observability"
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
		// An account-level rejection (401/402/403/429) belongs to one account, not
		// to the site: keeping it here leaves every sibling account on the same
		// origin schedulable, which the shared model_pool_gates row could not do.
		`CREATE TABLE IF NOT EXISTS model_pool_account_backoffs(account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,next_at INTEGER NOT NULL DEFAULT 0,reason TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS model_pool_first_queue(token_id INTEGER PRIMARY KEY REFERENCES account_tokens(id) ON DELETE CASCADE,credential TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending',catalog_done INTEGER NOT NULL DEFAULT 0,catalog_attempts INTEGER NOT NULL DEFAULT 0,probe_requests INTEGER NOT NULL DEFAULT 0,next_at INTEGER NOT NULL DEFAULT 0,expires_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS model_pool_first_attempts(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,protocol TEXT NOT NULL,PRIMARY KEY(token_id,model,protocol))`,
		`CREATE TABLE IF NOT EXISTS model_pool_first_gates(origin TEXT PRIMARY KEY,next_at INTEGER NOT NULL,lease_until INTEGER NOT NULL DEFAULT 0,lease_visit INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS protocol_evidence(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,model TEXT NOT NULL,client_protocol TEXT NOT NULL,upstream_protocol TEXT NOT NULL,feature TEXT NOT NULL,status TEXT NOT NULL,tested_at INTEGER NOT NULL,valid_until INTEGER NOT NULL,error_code TEXT NOT NULL DEFAULT '',source TEXT NOT NULL,credential TEXT NOT NULL,endpoint TEXT NOT NULL,version INTEGER NOT NULL,observation TEXT NOT NULL DEFAULT '{}',site_id INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(token_id,model,client_protocol,upstream_protocol,feature))`,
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
	// site_id is a dimension of the evidence, not part of its identity: the
	// primary key and every verdict stay (token, model, client, upstream,
	// feature) scoped. It exists so the pool can aggregate per site and so a pass
	// on one key can hint its siblings.
	//
	// The column is added outside the DDL loop above, because that loop runs on
	// every start: an ALTER inside it fails the second time with "duplicate
	// column". requireColumns is the idempotent form and leaves an old row at its
	// documented default of 0.
	if err = s.requireColumns("protocol_evidence", map[string]string{"site_id": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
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
	// due_at is the planned re-check time of a passed probe: valid_until minus
	// the revalidation lead time. Scheduling reads it instead of guessing from
	// next_at, which is also used by retries.
	if err = s.requireColumns("model_pool_probes", map[string]string{"due_at": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	// last_event_id links the last probe event written for this combination
	// (model × protocol) so the timeline can jump straight to its detail.
	if err = s.requireColumns("model_pool_probes", map[string]string{"last_event_id": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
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
	if err = s.migrateProtocolEvidenceConfig(); err != nil {
		return err
	}
	// Protocol support is a discovery verdict that does not expire; see
	// modelpool_support.go. The migration also opens the historical chat-only
	// default to Messages and Responses once, so first contact can discover them.
	return s.migrateProtocolSupport()
}

const (
	// probeRetryBase is the first re-check delay the *capability* evidence path
	// uses after an unsuccessful capability probe (see probeRetryDelay). The
	// channel ladder below is separate: a capability that was never observed is
	// re-checked much less often than a channel the gateway has circuit-broken.
	probeRetryBase = 30 * time.Minute
	// minAccountBackoff is the shortest pause an account-level rejection (401,
	// 402, 429, a dead credential or an exhausted balance) earns. Both lanes use
	// it: the maintenance tick runs every 15 seconds and the first-check lane
	// used to retry after five, so anything shorter than this let one rejected
	// credential burn the site's 30/hour and daily quotas in seconds.
	minAccountBackoff = 15 * time.Minute
	// probeFailureLimit is how many consecutive failures a capability may collect
	// on the short cadence before it is parked.
	probeFailureLimit = 6
	// probeParkDelay is the re-check delay of a permanently rejected capability.
	probeParkDelay = 7 * 24 * time.Hour
)

// Channel recovery cadence. A channel (token × protocol) that failed is
// re-probed on this ladder: 10 → 20 → 40 → 60 minutes, then it stays at the
// ceiling. The ceiling is deliberate: a channel that stays broken still costs
// ~24 probes a day, and the daily budget is the second, harder bound.
const (
	channelRetryBase = 10 * time.Minute
	channelRetryCap  = 60 * time.Minute
	// coldWarmAge is how stale a channel's evidence must be before the scheduler
	// spends another probe on it. It replaces the old "re-probe the whole catalog
	// every 24h" band: a channel that carries traffic is proven by that traffic,
	// and only an idle one needs a pre-warm.
	coldWarmAge = 24 * time.Hour
)

// recoveryBackoffLadder is the sequence above, exposed for tests and for the
// operator-facing timeline.
var recoveryBackoffLadder = []time.Duration{channelRetryBase, 20 * time.Minute, 40 * time.Minute, channelRetryCap}

// channelRetryDelay is the ladder step for the n-th consecutive failure of one
// channel.
func channelRetryDelay(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	i := failures - 1
	if i >= len(recoveryBackoffLadder) {
		i = len(recoveryBackoffLadder) - 1
	}
	return recoveryBackoffLadder[i]
}

// probeJitterSeed derives a stable per-channel seed for the recovery jitter. It
// must not depend on the wall clock: the same channel and attempt count produce
// the same offset, which keeps a scheduled retry stable across ticks (a shifting
// next_at would re-arm the retry forever).
func probeJitterSeed(w PoolWork, attempt int) int64 {
	seed := int64(1469598103934665603)
	for _, s := range []string{strconv.FormatInt(w.TokenID, 10), w.Model, w.Protocol} {
		for i := 0; i < len(s); i++ {
			seed ^= int64(s[i])
			seed *= 1099511628211
		}
	}
	seed ^= int64(attempt) * 7919
	if seed < 0 {
		seed = -seed
	}
	return seed
}

// channelRecoveryDelay adds a deterministic jitter of at most a tenth of the
// step. A site whose channels all failed at the same moment must not re-probe
// them in lockstep: that burst is exactly what the per-minute gate exists to
// smooth, and jitter keeps the recovery probes spread instead of piling up.
func channelRecoveryDelay(failures int, seed int64) time.Duration {
	base := channelRetryDelay(failures)
	bucket := int64(base/time.Second) / 10
	if bucket < 1 {
		return base
	}
	if seed < 0 {
		seed = -seed
	}
	return base + time.Duration(seed%bucket)*time.Second
}

// Probe tiers, in scheduling order. The values are part of the probe-flow
// contract and are stored verbatim on every event and decision row.
const (
	TierManual       = "manual"
	TierRecovery     = "recovery"
	TierRevalidation = "revalidation"
	TierDiscovery    = "discovery"
	TierBootstrap    = "bootstrap"
)

// Failure classes decide how far a failed probe reaches: an account rejection
// must not silence sibling accounts, and a rejected model must not silence its
// siblings either.
const (
	FailureAccount   = "account"
	FailureModel     = "model"
	FailureTransport = "transport"
	FailureNone      = "none"
)

// ClassifyProbeFailure maps an upstream answer to the blast radius of its
// failure. It is the single source of truth for that decision: the write path
// uses it to choose the affected scope, and the read path stores it so the
// timeline can group a failure without re-deriving it.
//
//	account   401/402/429, rejected credential, exhausted balance, rate limit
//	model     403/400/404/422, a model or route this key may not use
//	transport timeout, connection reset, DNS, an unattributed upstream error
//	none      success
func ClassifyProbeFailure(httpStatus int, errorCode string) string {
	switch httpStatus {
	case 401, 402, 429:
		return FailureAccount
	case 403:
		// A 403 is "this key may not use this model/route" far more often than "the
		// credential is dead". Parking the whole account for it hid every healthy
		// model behind one forbidden one, and the recovery lane then re-probed them
		// all against the same wall.
		return FailureModel
	}
	switch errorCode {
	case "upstream_auth_rejected", "billing_required", "upstream_rate_limited", "account_unavailable":
		return FailureAccount
	case "model_missing", "model_disabled", "upstream_request_rejected", "probe_feature_not_observed":
		return FailureModel
	}
	switch httpStatus {
	case 400, 404, 422:
		return FailureModel
	case 200, 201, 202, 204, 206:
		if errorCode == "" {
			return FailureNone
		}
	}
	// Everything else is a transport-level or unclassified upstream error: it
	// is short-lived and belongs to the site, not to a single account.
	return FailureTransport
}

// normalizePoolConfig 只做「旧配置合法化」：0 是合法值（= 不限），负数按未设置处理。
// 它不再把 0 补成默认额度——补了就等于替操作员偷偷设回一个上限。
func normalizePoolConfig(v *domain.ModelPoolConfig) {
	// 探测已经没有任何预算上限：负数是「未设置」，0 是「不限」，正数只有在上层
	// 显式启用时才参与 pacing。这里不再把 0 补成默认额度——补了就等于偷偷设回上限。
	if v.ProbeRatePerMinute < 0 {
		v.ProbeRatePerMinute = 0
	}
	if v.DiscoveryDailyLimit < 0 {
		v.DiscoveryDailyLimit = 0
	}
	if v.ProbeDailyLimit < 0 {
		v.ProbeDailyLimit = 0
	}
	// 流量闸窗口：0 是「调用方还不认识这个字段」，补默认值；负数表示显式关闭，
	// 必须原样保留，否则改一次配置就会把操作员的「关」又读回「开」。
	if v.TrafficFreshMinutes == 0 {
		v.TrafficFreshMinutes = DefaultTrafficFreshMinutes
	}
}

// legacyProbeDailyLimit is the pre-tier default of ProbeDailyLimit.
const legacyProbeDailyLimit = 12

// probeSafetyLimit is the hard number of paid probes one key may issue per day,
// or 0 when the operator removed the ceiling (the UI no longer sets one; pacing
// and the per-hour gate are then the only bounds).
//
// It is a ceiling, not a per-catalog allowance: the old "three probes per enabled
// model" growth let a forty-model key spend 120 probes a day, which is exactly the
// runaway the budget existed to stop. The legacy default (12) is lifted to the
// floor through normalizePoolConfig; any other explicit value is deliberate.
//
// The models argument is retained so the two scheduling lanes keep one call
// shape; it no longer influences the cap.
func probeSafetyLimit(cfg domain.ModelPoolConfig, models int) int {
	_ = models
	return cfg.ProbeDailyLimit
}

// ---------------------------------------------------------------------------
// Data budget (§6 of the redesign): three gates, one ledger, one pause switch.
// ---------------------------------------------------------------------------

// 探测不再设预算上限：站点级的每小时/每分钟闸门都取消（0 = 不限）。保留这两个名字
// 是为了让拒绝理由与文档引用还能编译；真正仍生效的只有上游拒绝后的失败退避。
const (
	originHourlyProbeLimit = 0
	originMinuteProbeLimit = 0
)

// probeVisitKinds is the paid-probe ledger: every kind of paid visit counts
// against the daily cap, including the one-time first check, so the two lanes
// cannot double the configured spend.
const probeVisitKinds = "'probe','revalidation','recovery','manual','first_probe'"

// ProbeBudgetStatus is the operator-facing view of one key's probe budget. It
// is derived from the recorded visits and usage, never stored, so it cannot
// drift from what the scheduler enforces.
type ProbeBudgetStatus struct {
	Day            string `json:"day"`
	DailyLimit     int    `json:"dailyLimit"`
	DailyUsed      int    `json:"dailyUsed"`
	DiscoveryLimit int    `json:"discoveryLimit"`
	DiscoveryUsed  int    `json:"discoveryUsed"`
	HourlyLimit    int    `json:"hourlyLimit"`
	HourlyUsed     int    `json:"hourlyUsed"`
	PerMinuteLimit int    `json:"perMinuteLimit"`
	PerMinuteUsed  int    `json:"perMinuteUsed"`
	Paused         bool   `json:"paused"`
	ResetAt        string `json:"resetAt"`
	EstTokens      int64  `json:"estTokens"`
}

// budgetPauseMark remembers that this process reported a budget pause for one
// business day. The pause itself is derived from the ledger (see
// ProbeBudget), so a restart or the day rollover resumes probing without any
// bookkeeping here; the mark only keeps budget.pause from being emitted on every
// scheduler tick, and lets the first granted probe of a new day report
// budget.resume.
type budgetPauseMark struct {
	day    string
	paused bool
}

var probeBudgetPause = struct {
	sync.Mutex
	marks map[int64]budgetPauseMark
}{marks: map[int64]budgetPauseMark{}}

// markProbeBudgetPaused reports whether this is the first pause of the day for
// this key.
func markProbeBudgetPaused(token int64, day string) bool {
	probeBudgetPause.Lock()
	defer probeBudgetPause.Unlock()
	if mark := probeBudgetPause.marks[token]; mark.day == day && mark.paused {
		return false
	}
	probeBudgetPause.marks[token] = budgetPauseMark{day: day, paused: true}
	return true
}

// resumeProbeBudget reports whether this key was paused on an earlier day: the
// first probe of a new business day is the automatic rollover.
func resumeProbeBudget(token int64, day string) bool {
	probeBudgetPause.Lock()
	defer probeBudgetPause.Unlock()
	mark := probeBudgetPause.marks[token]
	if mark.day == "" || mark.day == day {
		return false
	}
	probeBudgetPause.marks[token] = budgetPauseMark{day: day}
	return true
}

// clearProbeBudgetPaused forgets the pause marker and reports whether this key
// was paused before (which is what a budget.resume event means).
func clearProbeBudgetPaused(token int64) bool {
	probeBudgetPause.Lock()
	defer probeBudgetPause.Unlock()
	mark, was := probeBudgetPause.marks[token]
	delete(probeBudgetPause.marks, token)
	return was && mark.paused
}

// budgetDayStart is the first instant of now's business day. The ledger, the
// scheduler and the page all roll over at the same configured midnight
// (bizclock), so "today" means one thing everywhere.
func budgetDayStart(now time.Time) time.Time { return bizclock.DayStart(now) }

// probeBudgetStart is the instant today's probe usage is counted from: business
// midnight, moved forward by the last manual reset. A reset recorded on a
// previous day is ignored, so the automatic rollover always wins.
func probeBudgetStart(cfg domain.ModelPoolConfig, now time.Time) int64 {
	start := budgetDayStart(now)
	if cfg.BudgetResetAt != "" {
		if at, err := time.Parse(time.RFC3339, cfg.BudgetResetAt); err == nil && at.After(start) && !at.After(now) {
			return at.Unix()
		}
	}
	return start.Unix()
}

// probeBudgetUsed reads today's paid-probe ledger of one key.
func probeBudgetUsed(ctx context.Context, db queryRower, token int64, cfg domain.ModelPoolConfig, now time.Time) (start int64, used, discovery int, err error) {
	start = probeBudgetStart(cfg, now)
	err = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE token_id=? AND kind IN (`+probeVisitKinds+`) AND at>=?`, token, start).Scan(&used)
	if err != nil {
		return start, 0, 0, err
	}
	err = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE token_id=? AND kind='probe' AND at>=?`, token, start).Scan(&discovery)
	return start, used, discovery, err
}

// ProbeBudget reports the ledger and the gates of one key. Paused is derived:
// probing stops when today's paid visits reach the daily cap, and it resumes at
// business midnight or after ResetProbeBudget. Business traffic is never affected.
func (s *Store) ProbeBudget(ctx context.Context, token int64, now time.Time) (ProbeBudgetStatus, error) {
	v := ProbeBudgetStatus{Day: bizclock.DayKey(now), HourlyLimit: originHourlyProbeLimit, PerMinuteLimit: originMinuteProbeLimit}
	cfg, err := s.PoolConfig(ctx, token)
	if err != nil {
		return v, err
	}
	normalizePoolConfig(&cfg)
	v.DailyLimit, v.DiscoveryLimit, v.PerMinuteLimit, v.ResetAt = probeSafetyLimit(cfg, 0), cfg.DiscoveryDailyLimit, cfg.ProbeRatePerMinute, cfg.BudgetResetAt
	start, used, discovery, err := probeBudgetUsed(ctx, s.DB, token, cfg, now)
	if err != nil {
		return v, err
	}
	v.DailyUsed, v.DiscoveryUsed = used, discovery
	v.Paused = v.DailyLimit > 0 && used >= v.DailyLimit
	var baseURL string
	if err = s.DB.QueryRowContext(ctx, `SELECT s.base_url FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&baseURL); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	if origin := PoolOrigin(baseURL); origin != "" {
		if err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE origin=? AND kind IN (`+probeVisitKinds+`) AND at>=?`, origin, now.Add(-time.Hour).Unix()).Scan(&v.HourlyUsed); err != nil {
			return v, err
		}
		if err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE origin=? AND kind IN (`+probeVisitKinds+`) AND at>=?`, origin, now.Add(-time.Minute).Unix()).Scan(&v.PerMinuteUsed); err != nil {
			return v, err
		}
	}
	// Token estimate: accumulated from the usage the probes already recorded.
	// No new table, no second accounting path.
	err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN json_valid(detail) THEN COALESCE(json_extract(detail,'$.usage.input'),0)+COALESCE(json_extract(detail,'$.usage.output'),0) ELSE 0 END),0) FROM model_pool_probe_events WHERE token_id=? AND finished_at>=?`, token, start).Scan(&v.EstTokens)
	return v, err
}

// ResetProbeBudget clears today's probe spend for one key. It is the operator's
// "the fault is fixed, probe now" button: the recorded visits stay (the history
// is the audit trail), but the ledger is counted from this instant on, so the
// scheduler resumes immediately instead of waiting for the next midnight.
//
// The config row is updated with json_set so the optimistic version is
// untouched: an in-flight worker must not be discarded just because the
// operator reset a counter.
func (s *Store) ResetProbeBudget(ctx context.Context, tokenID int64) (int, error) {
	return s.ResetProbeBudgetAt(ctx, tokenID, time.Now())
}

// ResetProbeBudgetAt is ResetProbeBudget with an explicit clock (tests, and the
// scheduler's own simulated time).
func (s *Store) ResetProbeBudgetAt(ctx context.Context, tokenID int64, now time.Time) (int, error) {
	cfg, err := s.PoolConfig(ctx, tokenID)
	if err != nil {
		return 0, err
	}
	normalizePoolConfig(&cfg)
	_, used, _, err := probeBudgetUsed(ctx, s.DB, tokenID, cfg, now)
	if err != nil {
		return 0, err
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE model_pool_config SET config=json_set(config,'$.budgetResetAt',?) WHERE token_id=?`, bizclock.Stamp(now), tokenID)
	if err != nil {
		return 0, err
	}
	if n, e := res.RowsAffected(); e == nil && n == 0 {
		// A key without a stored configuration row has nothing to reset: its
		// ledger would be counted from midnight either way.
		return used, nil
	}
	clearProbeBudgetPaused(tokenID)
	observability.Emit(ctx, observability.Event{Kind: observability.KindBudgetResume, Outcome: "resumed", Reason: "manual_reset", TokenID: tokenID, Fields: map[string]any{"usedBefore": used}})
	return used, nil
}

// probeTriggerTier maps a scheduling band onto the observation contract's
// trigger enum (`docs/probe-observability.md` §2.2). The scheduler speaks tiers;
// the event stream speaks triggers.
func probeTriggerTier(tier string) string {
	switch tier {
	case TierRecovery:
		return "recovery"
	case TierRevalidation:
		// The revalidation band is now the cold-channel pre-warm: evidence older
		// than 24h on a channel that carries no traffic.
		return "cold_warm"
	case TierDiscovery:
		return "discovery"
	case TierBootstrap:
		return "first_use"
	case TierManual:
		return "manual"
	}
	return "cold_warm"
}

// emitBudgetReject records one refused probe together with the gate that
// refused it. Observability is best effort: a dropped event never fails a
// reservation.
func emitBudgetReject(ctx context.Context, w PoolWork, reason string) {
	observability.Emit(ctx, observability.Event{
		Kind:     observability.KindBudgetReject,
		TokenID:  w.TokenID,
		Protocol: w.Protocol,
		Model:    w.Model,
		Outcome:  "rejected",
		Reason:   reason,
		Trigger:  string(probeTriggerTier(w.Tier)),
	})
}

// emitBudgetPause reports the transition into "active probing stopped". It is
// emitted once per key per business day: the rank and file of the refusals are
// budget.reject events, and repeating the pause on every tick would bury them.
func emitBudgetPause(ctx context.Context, w PoolWork, now time.Time, used, limit int) {
	day := bizclock.DayKey(now)
	if !markProbeBudgetPaused(w.TokenID, day) {
		return
	}
	observability.Emit(ctx, observability.Event{
		Kind:    observability.KindBudgetPause,
		At:      now,
		TokenID: w.TokenID,
		Outcome: "paused",
		Reason:  "daily_exhausted",
		Fields:  map[string]any{"used": used, "limit": limit, "day": day},
	})
}

// emitBudgetResume reports the automatic day rollover: the key was paused when
// the previous business day ended, and a probe has just been granted.
func emitBudgetResume(ctx context.Context, w PoolWork, now time.Time) {
	day := bizclock.DayKey(now)
	if !resumeProbeBudget(w.TokenID, day) {
		return
	}
	observability.Emit(ctx, observability.Event{
		Kind:    observability.KindBudgetResume,
		At:      now,
		TokenID: w.TokenID,
		Outcome: "resumed",
		Reason:  "day_rollover",
		Fields:  map[string]any{"day": day},
	})
}

// revalidationLead is how long before valid_until a passed probe is re-checked.
func revalidationLead(cfg domain.ModelPoolConfig) time.Duration {
	validity := time.Duration(cfg.ProbeValidityHours) * time.Hour
	lead := validity / 3
	if cfg.RevalidateBeforeHours > 0 {
		lead = time.Duration(cfg.RevalidateBeforeHours) * time.Hour
	}
	if lead >= validity {
		// A lead equal to (or beyond) the validity would plan the re-check at or
		// before the probe itself, turning every pass into an immediate loop.
		lead = validity / 3
	}
	return lead
}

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
// site opted out or the key belongs to a group this gateway must not probe (image,
// video, audio, embedding: billed per item, not per token). It never overwrites an
// existing configuration, so an operator who disabled a key keeps that decision,
// and every opt-out is written as a row so a later switch flip cannot resurrect it.
func (s *Store) EnableKeyProbing(ctx context.Context, token int64) error {
	var options string
	if err := s.DB.QueryRowContext(ctx, `SELECT s.options
		FROM account_tokens t
		JOIN accounts a ON a.id=t.account_id
		JOIN sites s ON s.id=a.site_id
		WHERE t.id=?`, token).Scan(&options); err != nil {
		return err
	}
	cfg := enabledPoolConfig()
	// Every branch below persists a row, including the opt-outs. Returning early
	// without one made the backfill treat the key as "never configured", so
	// flipping a site switch back on silently enabled probing for every key it
	// had ever skipped.
	if !siteAutoProbeEnabled(options) {
		cfg.Enabled, cfg.AutoProbe = false, false
	} else if excluded, err := s.probeGroupExcluded(ctx, token); err != nil {
		return err
	} else if excluded {
		// A drawing/video/audio group is billed per item: keep the key usable but
		// never spend money probing it. An operator can still enable it by hand.
		cfg.AutoProbe = false
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_config(token_id,version,config) VALUES(?,?,?) ON CONFLICT(token_id) DO NOTHING`, token, cfg.Version, string(raw))
	return err
}

// probeGroupExcluded reports whether the key's management group is one this
// gateway must never probe. The backfill used to ignore group identity entirely,
// so a key sitting in a drawing group was probed (and billed) as soon as the
// process restarted without a stored configuration row.
func (s *Store) probeGroupExcluded(ctx context.Context, token int64) (bool, error) {
	var snapshot string
	var upstreamID int64
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(m.snapshot,''), COALESCE(t.upstream_id,0)
		FROM account_tokens t
		LEFT JOIN account_management m ON m.account_id=t.account_id
		WHERE t.id=?`, token).Scan(&snapshot, &upstreamID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if snapshot == "" || upstreamID <= 0 {
		return false, nil
	}
	var snap domain.ManagementSnapshot
	if json.Unmarshal([]byte(snapshot), &snap) != nil {
		return false, nil
	}
	groupID := int64(0)
	for _, key := range snap.Keys {
		if key.ID == upstreamID && key.GroupID != nil {
			groupID = *key.GroupID
			break
		}
	}
	if groupID == 0 {
		return false, nil
	}
	for _, group := range snap.Groups {
		if group.ID == groupID {
			skip, _ := ProbeGroupExcluded(group)
			return skip, nil
		}
	}
	return false, nil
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
//
// Everything happens in one transaction and the visit id is bumped, so an in-flight
// worker cannot write its pre-reset result back over the rows this call just
// cleared (poolCurrent fences on version, catalog and visit).
func (s *Store) ResetTokenProbes(ctx context.Context, tokenID int64, now time.Time) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var exists int
	// A reset for a key that no longer exists is a 404, not a silent no-op.
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, tokenID).Scan(&exists); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE model_pool_probes SET status='pending',tested_at=0,valid_until=0,next_at=0,due_at=0,fail_count=0,error_code='',endpoint='' WHERE token_id=?`, tokenID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=0,lease_until=0,lease_visit=lease_visit+1,catalog_version=catalog_version+1,last_error='',backoff_until=0,manual_until=? WHERE token_id=?`, now.Add(manualProbeWindow).Unix(), tokenID); err != nil {
		return 0, err
	}
	// Protocol evidence is the fallback the gateway uses when the pool probe is not
	// ready; leaving it untouched let a manually reset key still pass the native
	// gate on evidence from before the reset. A hard failure is cleared as well, and
	// so is its consecutive-failure counter: otherwise the reset would still be
	// waiting behind the exponential cooldown the failures earned.
	if _, err = tx.ExecContext(ctx, `UPDATE protocol_evidence SET valid_until=0,tested_at=0,fail_count=0,status='unverified',observation='{}' WHERE token_id=?`, tokenID); err != nil {
		return 0, err
	}
	// Capability probes continue a stored turn/state on the *next* visit. Those
	// describe the pre-reset target, so a fresh probe must start from the beginning
	// instead of continuing a conversation that belonged to another endpoint.
	for _, table := range []string{"protocol_probe_turns", "protocol_probe_states"} {
		if _, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE token_id=?`, tokenID); err != nil {
			return 0, err
		}
	}
	// A pending first-discovery row would otherwise keep the manual reset waiting
	// behind automatic work.
	if _, err = tx.ExecContext(ctx, `DELETE FROM model_pool_first_queue WHERE token_id=? AND status='pending'`, tokenID); err != nil {
		return 0, err
	}
	// The shared origin gate is deliberately left alone: it protects sibling
	// accounts on the same site, and the manual window already bypasses it for this
	// key (ReservePoolWork skips the gate while manual_until is in the future).
	// An operator asking for a fresh probe also lifts this account's own
	// backoff; otherwise a 429 that expired minutes ago would keep the manual
	// request queued behind an automatic policy.
	if _, err = tx.ExecContext(ctx, `DELETE FROM model_pool_account_backoffs WHERE account_id=(SELECT account_id FROM account_tokens WHERE id=?)`, tokenID); err != nil {
		return 0, err
	}
	// Retire the routes whose evidence just became void instead of waiting for the
	// next maintenance tick: until then the pool page and routing page disagree.
	if err = reconcileModelPools(ctx, tx, now); err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// PoolOrigin normalizes a site base URL to the origin key used by the shared
// provider gates (model_pool_gates). Every writer and reader must agree on this
// spelling or a gate becomes unreachable.
func PoolOrigin(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

func defaultPoolConfig() domain.ModelPoolConfig {
	// All three text protocols are discovery candidates: first contact probes each
	// one, and a protocol that answers becomes permanently supported while the
	// others are marked unsupported and retried only after the recheck delay.
	// 探测默认不设任何额度：每日、发现配额、每分钟、每小时都是 0（不限）。
	// 新 Key 拿到的是「没有上限」的配置；只有操作员显式写正数才会重新变成上限。
	return domain.ModelPoolConfig{Version: 1, RefreshMinutes: 30, ProbeDailyLimit: 0, ProbeValidityHours: 24,
		// 频率与发现配额也默认 0（不限）：探测不设上限，节奏只由调度轮次与失败退避决定。
		ProbeRatePerMinute: 0, DiscoveryDailyLimit: 0,
		// 真实流量是比探针更强的证据：最近十分钟内有过成功请求的通道不需要再被
		// 合成探针验证，调度器会把那次探测推迟到流量静默之后。
		TrafficFreshMinutes: DefaultTrafficFreshMinutes,
		Protocols:           []string{"chat", "messages", "responses"}, Strategy: "balanced"}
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
	if v.Version < 1 || v.RefreshMinutes < 5 || v.RefreshMinutes > 1440 || v.ProbeDailyLimit < 0 || v.ProbeDailyLimit > 100 || v.ProbeValidityHours < 1 || v.ProbeValidityHours > 168 || !routeStrategyValid(v.Strategy) || len(v.Protocols) == 0 || len(v.Protocols) > 4 {
		return false
	}
	if v.ProbeRatePerMinute < 0 || v.ProbeRatePerMinute > 60 || v.DiscoveryDailyLimit < 0 || v.DiscoveryDailyLimit > 200 || v.RevalidateBeforeHours < 0 || v.RevalidateBeforeHours >= v.ProbeValidityHours {
		return false
	}
	// -1 是显式关闭流量闸（见 normalizePoolConfig），其它负数不合法。
	if v.TrafficFreshMinutes < -1 || v.TrafficFreshMinutes > MaxTrafficFreshMinutes {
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
	normalizePoolConfig(&v)
	if next > 0 {
		v.NextRefresh = bizclock.Stamp(time.Unix(next, 0))
	}
	if last > 0 {
		v.LastRefresh = bizclock.Stamp(time.Unix(last, 0))
	}
	start := bizclock.DayStart(time.Now()).Unix()
	err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE token_id=? AND kind IN ('probe','revalidation','recovery','manual','first_probe') AND at>=?`, token, start).Scan(&v.TodayProbeRequests)
	return v, err
}
func (s *Store) SetPoolConfig(ctx context.Context, token int64, v domain.ModelPoolConfig) error {
	// A caller that predates these fields sends zero; storing that would read as
	// "never probe" later, so the defaults are applied before validation.
	normalizePoolConfig(&v)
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
	if err = s.DB.QueryRowContext(ctx, `SELECT s.enabled AND a.enabled AND t.enabled AND t.credential<>'' FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&v.Active); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	endpoints, err := protocolEndpointHashes(ctx, s.DB, token)
	if err != nil {
		return v, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT x.model,x.protocol,x.status,x.support_status,x.support_until,x.tested_at,x.valid_until,x.due_at,x.next_at,x.error_code,x.usage,x.endpoint,
 CASE WHEN c.token_id IS NULL OR json_extract(c.config,'$.enabled')<>1 THEN 'pool_disabled'
 WHEN t.enabled<>1 OR a.enabled<>1 OR s.enabled<>1 THEN 'source_disabled'
 WHEN m.enabled<>1 OR m.manual_disabled=1 THEN 'model_disabled' WHEN m.available<>1 THEN 'model_missing'
 WHEN x.credential<>t.credential THEN 'probe_required'
 WHEN x.support_status='unsupported' THEN 'protocol_unsupported'
 WHEN x.status='failed' THEN 'probe_failed'
 WHEN x.status NOT IN ('passed','retry') THEN 'probe_required'
 WHEN NOT EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=x.protocol) THEN 'protocol_disabled'
 WHEN r.id IS NOT NULL AND (r.managed=0 OR r.deleted_at<>'') THEN 'name_conflict'
 WHEN r.id IS NOT NULL AND r.enabled=0 THEN 'route_disabled' ELSE 'ready' END
 FROM model_pool_probes x JOIN account_tokens t ON t.id=x.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id JOIN token_models m ON m.token_id=x.token_id AND m.name=x.model
 LEFT JOIN model_pool_config c ON c.token_id=x.token_id LEFT JOIN routes r ON r.name=x.model
 WHERE x.token_id=? ORDER BY x.model,x.protocol LIMIT 4000`, token)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	// A row proven against an endpoint the site no longer exposes is not ready, but
	// hiding it made the model silently vanish from this view; it is reported as
	// probe_required instead so the operator can see why and re-probe.
	allowedEndpoints := map[string]bool{}
	for _, e := range endpoints {
		allowedEndpoints[e] = true
	}
	stamp := func(n int64) string {
		if n == 0 {
			return ""
		}
		return bizclock.Stamp(time.Unix(n, 0))
	}
	for rows.Next() {
		var p domain.ModelPoolProbe
		var tested, valid, due, next, supportUntil int64
		var raw, endpoint string
		if err = rows.Scan(&p.Model, &p.Protocol, &p.Status, &p.SupportStatus, &supportUntil, &tested, &valid, &due, &next, &p.ErrorCode, &raw, &endpoint, &p.RouteState); err != nil {
			return v, err
		}
		// A supported protocol has no meaningful expiry: report the instant as the
		// permanent horizon so the page can render "永久" instead of a 2100 date.
		if p.SupportStatus == domain.SupportSupported {
			supportUntil = domain.SupportPermanentUntil
		}
		p.SupportUntil = stamp(supportUntil)
		// A verdict earned against an endpoint the site no longer exposes describes a
		// target that no longer exists, so it reads as "probe again" and never as
		// "probe failed": the old endpoint's rejection says nothing about the new one.
		if (p.RouteState == "ready" || p.RouteState == "probe_failed") && endpoint != "" && !allowedEndpoints[endpoint] {
			p.RouteState = "probe_required"
			if p.ErrorCode == "" {
				p.ErrorCode = "endpoint_changed"
			}
		}
		p.TestedAt, p.ValidUntil, p.DueAt, p.NextAt = stamp(tested), stamp(valid), stamp(due), stamp(next)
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
			// Keep the specific cause. Collapsing every upstream reason into
			// "source_disabled" told the operator the site or key was switched off even
			// when the real answer was "quota exhausted", "expired" or "subscription
			// key"; the model card then showed the wrong reason.
			p.RouteState = upstreamReason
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
	Recovery []domain.GatewayCooldown
	TokenID  int64
	// SiteID/AccountID denormalize the token's owner so the probe history can be
	// written in the same transaction as the evidence without a second lookup.
	SiteID, AccountID       int64
	Version, CatalogVersion int64
	SealedKey, Origin       string
	Config                  domain.ModelPoolConfig
	Model, Protocol         string
	VisitID                 int64
	Feature                 string
	First                   bool
	ClientProtocol          string
	ProtocolSnapshot        ProtocolSnapshot
	// Tier records which scheduling band produced this reservation. It is
	// empty for a catalog read, which is not a probe.
	Tier string
	// StartedAt is when this visit was reserved (unix seconds). The traffic veto
	// compares it with the last success a real request recorded: a success *after*
	// the probe started means the channel was serving while the synthetic request
	// failed, so the failure is not a channel verdict.
	StartedAt int64
	// Manual mirrors the operator priority window (manual_until) of this
	// reservation. The traffic gate rides on the frozen band signatures, so it
	// reads the fact from here: an explicit operator trigger bypasses every gate,
	// including "real traffic just proved this channel".
	Manual bool
	// Challenge marks a visit that ran the single channel challenge (random
	// arithmetic, streamed) rather than a per-feature capability probe. Such a
	// visit must never extend a business cooldown: a probe that fails because the
	// channel is already cooling is not allowed to extend the very cooldown it
	// exists to disprove.
	Challenge bool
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

// ReservePoolWork reserves one unit of upstream work for a key before any
// network I/O.
//
// Selection is tiered, in this order (the probe-flow contract calls them P0-P4):
//
//	P0 manual        an operator trigger: bypasses gate, budgets and quotas
//	P1 recovery      an expired cooldown needs one passing re-probe
//	P2 revalidation  an existing proof expired or is about to: never budgeted
//	P3 discovery     a model that was never verified (DiscoveryDailyLimit)
//
// A pending first check (P4 bootstrap) still blocks discovery and the catalog
// read, because that lane performs them itself, but it no longer freezes the
// re-checks that keep the models already in service alive. Per-origin pacing,
// the per-minute rate and the hourly read cap throttle new probes only: a
// cooldown expiry or an overdue re-check must never wait behind them, which is
// what previously deadlocked maintenance until the day rolled over.
func (s *Store) ReservePoolWork(ctx context.Context, token int64, origin string, now time.Time) (PoolWork, bool, error) {
	w := PoolWork{TokenID: token, Origin: origin, StartedAt: now.Unix()}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return w, false, err
	}
	defer tx.Rollback()
	// stop closes a refused reservation. The read transaction is released first:
	// the store keeps a single connection, so writing the decision while it is
	// still open would wait for itself.
	stop := func(reason string) (PoolWork, bool, error) {
		_ = tx.Rollback()
		if reason == "" {
			reason = "queue_empty"
		}
		s.recordPoolDecision(ctx, w, "skipped", reason, now)
		return w, false, nil
	}
	var raw string
	var next, lease, manualUntil, backoff int64
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT p.version,p.catalog_version,p.config,p.next_refresh,p.lease_until,p.manual_until,p.backoff_until,t.credential,s.enabled AND a.enabled AND t.enabled,t.account_id,s.id FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE p.token_id=?`, token).Scan(&w.Version, &w.CatalogVersion, &raw, &next, &lease, &manualUntil, &backoff, &w.SealedKey, &active, &w.AccountID, &w.SiteID)
	if err != nil {
		return w, false, err
	}
	if err = json.Unmarshal([]byte(raw), &w.Config); err != nil {
		return w, false, err
	}
	normalizePoolConfig(&w.Config)
	// Every exit records why this key has no work. Without the decision row the
	// operator can only see an idle key, never the switch that stopped it.
	if !active || !w.Config.Enabled || lease > now.Unix() || w.SealedKey == "" {
		return stop("disabled")
	}
	// A catalog failure pauses this key for a while: re-reading a catalog that
	// just failed only repeats the failing call, and its models cannot be
	// scheduled meanwhile. The pause is per key, so nothing else on the site
	// waits for it, and an operator reset clears it at once.
	if backoff > now.Unix() {
		return stop("backoff")
	}
	// Manual actions outrank automatic scheduling: the priority window opened by an
	// operator trigger bypasses the per-origin gate and the probe budgets below.
	manual := manualUntil > now.Unix()
	w.Manual = manual
	// A rejected credential, an exhausted balance or a rate limit belongs to one
	// account. Waiting it out here keeps every sibling account on the site
	// schedulable, which writing the shared origin gate could not do.
	if blocked, e := accountBackoffActive(ctx, tx, w.AccountID, now); e != nil {
		return w, false, e
	} else if blocked && !manual {
		return stop("account_unavailable")
	}
	if reason, e := upstreamStatusReason(ctx, tx, token, now); e != nil {
		return w, false, e
	} else if reason != "" {
		return stop("upstream_status")
	}
	var firstPending int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_first_queue WHERE token_id=? AND status='pending' AND credential=? AND expires_at>?`, token, w.SealedKey, now.Unix()).Scan(&firstPending); err != nil {
		return w, false, err
	}
	// The first-check lane owns this key's bootstrap pass. A pending catalog read
	// there makes a second discovery read pointless, but it must not stop the
	// re-checks that keep the models already in service alive.
	blockDiscovery := firstPending != 0
	var gate int64
	err = tx.QueryRowContext(ctx, `SELECT next_at FROM model_pool_gates WHERE origin=?`, origin).Scan(&gate)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return w, false, err
	}
	// 默认配置不设任何上限（0 = 不限）：每分钟、每小时、每日、发现配额与 pacing 全部
	// 只在操作员显式写了正数时才生效。迁移会把存量配置清零，所以「升级后还撞上限」
	// 只可能来自有人后来显式写回了一个数字。
	rate := w.Config.ProbeRatePerMinute
	var reads, lastMinute int
	if rate > 0 || originHourlyProbeLimit > 0 {
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE origin=? AND at>? AND kind IN ('catalog','probe','recovery','revalidation','manual','first_catalog','first_probe')`, origin, now.Add(-time.Hour).Unix()).Scan(&reads); err != nil {
			return w, false, err
		}
		var retained int
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_origin_reads WHERE origin=? AND at>?`, origin, now.Add(-time.Hour).Unix()).Scan(&retained); err != nil {
			return w, false, err
		}
		if retained > reads {
			reads = retained
		}
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE origin=? AND at>? AND kind IN ('catalog','probe','recovery','revalidation','manual','first_catalog','first_probe')`, origin, now.Add(-time.Minute).Unix()).Scan(&lastMinute); err != nil {
			return w, false, err
		}
	}
	throttled := !manual && (gate > now.Unix() || (rate > 0 && lastMinute >= rate) || (originHourlyProbeLimit > 0 && reads >= originHourlyProbeLimit))
	// throttleReason names the *budget* gate that stopped a probe, so a refusal
	// can be reported as budget.reject. Plain pacing (the origin gate) is not a
	// budget: it is the ordinary spacing between two visits.
	throttleReason := ""
	if !manual {
		switch {
		case rate > 0 && lastMinute >= rate:
			throttleReason = "per_minute"
		case originHourlyProbeLimit > 0 && reads >= originHourlyProbeLimit:
			throttleReason = "hourly"
		}
	}
	kind := ""
	// A due catalog read only takes the slot when it may actually run. Returning
	// early on a gated catalog read starved the recovery and revalidation bands:
	// a key whose cooldown expired, or one whose proof was about to lapse, waited
	// for the next refresh interval while the origin gate was still closed.
	if next <= now.Unix() && !blockDiscovery && !throttled {
		// A catalog read is a discovery-grade read: it is what a first check
		// already performs while pending, and it queues behind the site throttle.
		kind = "catalog"
	} else {
		if !w.Config.AutoProbe {
			return stop("disabled")
		}
		var billing string
		err = tx.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&billing)
		if errors.Is(err, sql.ErrNoRows) {
			return stop("billing")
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
			return stop("billing")
		}
		// Paid probes need a confirmed balance mode: an unverified or expired
		// billing snapshot would spend money nobody agreed to.
		_, used, discoveryUsed, e := probeBudgetUsed(ctx, tx, token, w.Config, now)
		if e != nil {
			return w, false, e
		}
		var models int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM token_models WHERE token_id=? AND available=1 AND enabled=1 AND manual_disabled=0`, token).Scan(&models); err != nil {
			return w, false, err
		}
		reserved, noWork, e := reserveProbeWork(ctx, tx, &w, now, probeBudget{
			manual:         manual,
			blockDiscovery: blockDiscovery,
			throttled:      throttled,
			throttleReason: throttleReason,
			used:           used,
			discoveryUsed:  discoveryUsed,
			models:         models,
		})
		if e != nil {
			return w, false, e
		}
		if !reserved {
			if noWork == "traffic_fresh" {
				// 推迟必须真的落库：流量闸的全部效果就是把候选的 next_at 推到「最后
				// 一次成功 + 窗口」，而这里的读事务会被 stop() 回滚。先释放读事务
				// （store 只有一个连接），再用自己的写事务落地，闸门才能自愈——流量
				// 一停，行就重新到点。
				_ = tx.Rollback()
				if e = s.parkTrafficFresh(ctx, &w, now); e != nil {
					return w, false, e
				}
			}
			return stop(noWork)
		}
		kind = visitKindForTier(w.Tier)
	}
	w.ProtocolSnapshot, err = protocolSnapshot(ctx, tx, token)
	if err != nil {
		return w, false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,?,1)`, token, origin, now.Unix(), kind)
	if err != nil {
		return w, false, err
	}
	w.VisitID, err = res.LastInsertId()
	if err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_origin_reads(origin,at,request_count) VALUES(?,?,1)`, origin, now.Unix()); err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM model_pool_origin_reads WHERE at<?`, now.Add(-48*time.Hour).Unix()); err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=?,lease_visit=? WHERE token_id=?`, now.Add(5*time.Minute).Unix(), w.VisitID, token); err != nil {
		return w, false, err
	}
	// 频率为 0（默认，也是「不设上限」）时不再写站点 spacing：成功探测不制造额外
	// 等待；失败退避仍由失败写入的 model_pool_gates 挡住整站。只有操作员显式写了
	// 正数频率，才保留原来的每分钟间距。
	if rate > 0 {
		pacing := time.Minute / time.Duration(rate)
		jitter := time.Duration(w.VisitID%5) * time.Second
		// MAX, not assignment: a reservation must never shorten a site backoff.
		if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_gates(origin,next_at) VALUES(?,?) ON CONFLICT(origin) DO UPDATE SET next_at=MAX(next_at,excluded.next_at)`, origin, now.Add(pacing+jitter).Unix()); err != nil {
			return w, false, err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM model_pool_visits WHERE at<?`, now.Add(-48*time.Hour).Unix())
	if err != nil {
		return w, false, err
	}
	if err = tx.Commit(); err != nil {
		return w, false, err
	}
	if kind != "catalog" && kind != "first_catalog" {
		// The first granted probe after a day the key was paused is the
		// automatic rollover: report it once so the timeline explains why.
		emitBudgetResume(ctx, w, now)
	}
	s.recordPoolDecision(ctx, w, reservationDecision(kind, w.Tier), "", now)
	return w, true, nil
}

// parkTrafficFresh persists the traffic gate's deferral. reserveProbeWork only
// reports the reason (it runs on the shared read transaction); the write needs
// its own commit, otherwise the parked rows would look due again on the very
// next tick and the gate would have no effect at all.
func (s *Store) parkTrafficFresh(ctx context.Context, w *PoolWork, now time.Time) error {
	window := trafficWindow(w.Config)
	if window <= 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.deferTrafficFreshProbes(ctx, tx, w, now, window); err != nil {
		return err
	}
	return tx.Commit()
}

// reservationDecision maps a granted visit onto the contract's decision enum.
func reservationDecision(kind, tier string) string {
	switch {
	case kind == "catalog" || kind == "first_catalog":
		return "reserved_catalog"
	case tier == TierRecovery:
		return "reserved_recovery"
	default:
		return "reserved_probe"
	}
}

// probeDecisionHeartbeat is how often an unchanged decision refreshes its
// timestamp. The scheduler runs every 15 seconds per key; writing a decision row on
// every tick meant one transaction and one fsync per idle key, on a database with a
// single write connection.
const probeDecisionHeartbeat = 5 * time.Minute

// recordPoolDecision stores one scheduling decision for a key. Failures are
// swallowed on purpose: the write is deduplicated per key, and a decision that
// cannot be stored must not stop the probe it explains.
func (s *Store) recordPoolDecision(ctx context.Context, w PoolWork, decision, reason string, now time.Time) {
	if w.TokenID == 0 {
		return
	}
	d := ProbeDecision{
		SiteID:    w.SiteID,
		AccountID: w.AccountID,
		TokenID:   w.TokenID,
		At:        now.Unix(),
		Decision:  decision,
		Reason:    reason,
		Tier:      w.Tier,
	}
	// Nothing to say: the previous row already states this decision, and the
	// heartbeat has not elapsed. Skipping here also skips the three counter queries.
	if changed, err := s.probeDecisionChanged(ctx, d); err != nil || !changed {
		return
	}
	// Counters make the timeline useful without a join: how much work is waiting
	// and what the two daily budgets already consumed.
	d.QueueLen, d.DiscoveryUsed, d.RevalidationUsed = s.poolDecisionCounters(ctx, w.TokenID, now)
	_ = s.RecordProbeDecision(ctx, d)
}

// probeDecisionChanged reports whether this decision adds information: a different
// decision/reason/tier, or a heartbeat interval since the stored one.
func (s *Store) probeDecisionChanged(ctx context.Context, d ProbeDecision) (bool, error) {
	var at int64
	var decision, reason, tier string
	err := s.DB.QueryRowContext(ctx, `SELECT at,decision,reason,tier FROM model_pool_probe_decisions WHERE token_id=? ORDER BY at DESC,id DESC LIMIT 1`, d.TokenID).Scan(&at, &decision, &reason, &tier)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if decision != d.Decision || reason != d.Reason || tier != d.Tier {
		return true, nil
	}
	return d.At-at >= int64(probeDecisionHeartbeat/time.Second), nil
}

// poolDecisionCounters reads the queue depth and today's probe usage of one key.
// Every query tolerates a missing table (older database): the decision row is
// still more useful than no row at all.
func (s *Store) poolDecisionCounters(ctx context.Context, token int64, now time.Time) (due, discovery, revalidation int64) {
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE p.token_id=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND (p.next_at<=? OR p.valid_until<=?)`, token, now.Unix(), now.Unix()).Scan(&due)
	dayStart := bizclock.DayStart(now).Unix()
	_ = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE token_id=? AND kind='probe' AND at>=?`, token, dayStart).Scan(&discovery)
	_ = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE token_id=? AND kind='revalidation' AND at>=?`, token, dayStart).Scan(&revalidation)
	return due, discovery, revalidation
}

// probeBudget carries the throttles and daily counters a probe reservation
// needs. Every automatic band is subject to the daily cap; the two per-source
// gates apply to the pre-warm and discovery bands, while recovery is exempt from
// the *pacing* gates (an expired cooldown can only be cleared by a probe) but
// never from the hard daily ceiling. A manual run is the operator speaking and
// ignores the budget, which is what makes "probe this now" meaningful.
type probeBudget struct {
	manual         bool
	blockDiscovery bool
	throttled      bool
	// throttleReason names the budget gate behind throttled (per_minute /
	// hourly); it is empty when only the origin pacing gate is closed.
	throttleReason string
	used           int
	discoveryUsed  int
	models         int
}

// probeGate is the gate a candidate ran into, if any.
type probeGate string

const (
	gateNone      probeGate = ""
	gateCooldown  probeGate = "cooldown"
	gatePerMinute probeGate = "per_minute"
	gateHourly    probeGate = "hourly"
	gateDaily     probeGate = "daily"
	gateDiscovery probeGate = "discovery"
	// gateTraffic is not a budget gate: it means the queue came up empty only
	// because live business traffic just proved the channels that were due. It is
	// reported apart from queue_empty so the probe-flow page can show that the
	// scheduler skipped a paid probe on purpose instead of having nothing to do.
	gateTraffic probeGate = "traffic_fresh"
)

// decisionReason maps a gate onto the scheduler decision vocabulary the
// probe-flow page already understands. The event stream uses the gate names
// themselves (see emitBudgetReject).
func decisionReason(g probeGate) string {
	switch g {
	case gateDiscovery:
		return "budget_discovery"
	case gateDaily, gatePerMinute, gateHourly:
		return "budget_rate"
	case gateCooldown:
		return "gate_cooldown"
	case gateTraffic:
		return "traffic_fresh"
	}
	return "queue_empty"
}

// visitKindForTier maps a tier onto the durable visit kind. The daily counters
// read the visit table, so a manual probe must not consume the discovery quota
// and a re-check must not be counted as a new-model discovery.
func visitKindForTier(tier string) string {
	switch tier {
	case TierRecovery:
		return "recovery"
	case TierRevalidation:
		return "revalidation"
	case TierManual:
		return "manual"
	default:
		return "probe"
	}
}

// reserveProbeWork selects one probe visit in consumption-priority order:
//
//	P1  recovery   a channel the gateway circuit-broke needs one passing probe
//	P1b failed     a channel already judged failed is re-probed on its ladder
//	P1c regression real traffic just failed: worth one confirmation probe
//	P2  cold warm  evidence older than 24h on a channel that carries no traffic
//	P3  discovery  a model that was never verified (DiscoveryDailyLimit)
//
// The old third band, "re-probe the whole catalog every 24h", is gone: a channel
// that serves traffic is proven by that traffic, and re-probing every model
// every day was the single largest source of probe spend.
//
// The traffic gate only ever *postpones* work in P2/P3 (and the capability
// lane): a channel a real request just served is skipped here instead of being
// re-probed, and the gate clears itself because deferTrafficFreshProbes parks the
// row at last_success + window. The recovery bands (P1, P1b, P1c) are exempt: a
// channel judged failed must be exonerated by a probe or by real traffic, never
// parked by the very traffic that may be failing.
//
// When no visit is granted the function also returns the scheduler's reason, and
// every *budget* refusal is reported on the event stream so the operator can see
// why probing stopped (business traffic is never affected).
func reserveProbeWork(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time, b probeBudget) (bool, string, error) {
	// The freshness window is resolved once per reservation: it is a property of
	// the key's configuration, so every band must agree on it (a band that
	// computed its own copy could disagree with the deferral below).
	window := trafficWindow(w.Config)
	// P1 recovery: an expired cooldown is only cleared by a passing probe, and
	// until then every model of the key is unusable. Nothing may starve it but
	// the daily ceiling.
	if err := reserveRecoveryWork(ctx, tx, w, now); err != nil {
		return false, "", err
	}
	if w.Model != "" {
		w.Tier = TierRecovery
		ok, gate, err := admitProbe(ctx, tx, w, now, b)
		if err != nil || ok {
			return ok, "", err
		}
		return false, reportBudgetRefusal(ctx, w, b, gate, now), nil
	}
	// P1b channel recovery: a channel the scheduler already judged failed is
	// re-probed on the recovery ladder (10 → 20 → 40 → 60 minutes). Without this
	// band a failed channel would wait for the cold-warm age before its next
	// attempt, which is not a recovery schedule.
	if err := reserveFailedProbe(ctx, tx, w, now); err != nil {
		return false, "", err
	}
	if w.Model != "" {
		w.Tier = TierRecovery
		ok, gate, err := admitProbe(ctx, tx, w, now, b)
		if err != nil || ok {
			return ok, "", err
		}
		return false, reportBudgetRefusal(ctx, w, b, gate, now), nil
	}
	// P1c traffic regression: the last real attempt on this channel failed and
	// nothing has confirmed it since. A real failure is a stronger hint than
	// "the proof is getting old", so it earns one confirmation probe ahead of
	// the cold-warm band — and the band is exempt from the traffic gate (the
	// failure itself is the traffic evidence being acted on).
	if err := reserveTrafficRegression(ctx, tx, w, now, window); err != nil {
		return false, "", err
	}
	if w.Model != "" {
		w.Tier = TierRevalidation
		ok, gate, err := admitProbe(ctx, tx, w, now, b)
		if err != nil || ok {
			return ok, "", err
		}
		return false, reportBudgetRefusal(ctx, w, b, gate, now), nil
	}
	// P2 cold warm: an idle channel whose evidence is about to become meaningless
	// gets one pre-warm before it is first used again.
	if err := reserveColdWarmProbe(ctx, tx, w, now); err != nil {
		return false, "", err
	}
	if w.Model != "" {
		w.Tier = TierRevalidation
		ok, gate, err := admitProbe(ctx, tx, w, now, b)
		if err != nil || ok {
			return ok, "", err
		}
		return false, reportBudgetRefusal(ctx, w, b, gate, now), nil
	}
	// P3 discovery: models that were never verified for this credential. These
	// are the only visits the discovery quota applies to.
	if b.blockDiscovery {
		return false, "first_pending", nil
	}
	if b.throttled {
		return false, reportBudgetRefusal(ctx, w, b, throttleGate(b), now), nil
	}
	if err := reserveUnverifiedProbe(ctx, tx, w, now, b.manual); err != nil {
		return false, "", err
	}
	// Interleave advanced visits with basic discovery. A large catalog must not
	// starve every capability check behind hundreds of fresh basic probes. A
	// capability visit re-checks a model that is already discovered, so it is a
	// revalidation: it must not consume the new-model discovery quota.
	//
	// This lane is opt-in (ProbeProfile == "coding"). The default path never
	// writes capability evidence: only basic/streaming are proven by the channel
	// challenge.
	if w.Config.ProbeProfile == "coding" && (w.Model == "" || b.used%2 == 1) {
		advanced := *w
		advanced.Model, advanced.Protocol, advanced.Feature, advanced.ClientProtocol = "", "", "", ""
		// An operator trigger bypasses every gate, including this one: a manual
		// run must never be answered with "live traffic already proved it".
		capabilityWindow := window
		if b.manual {
			capabilityWindow = 0
		}
		if err := reserveCodingFeature(ctx, tx, &advanced, now, capabilityWindow); err != nil {
			return false, "", err
		}
		if advanced.Model != "" {
			*w = advanced
			w.Tier = TierRevalidation
			ok, gate, err := admitProbe(ctx, tx, w, now, b)
			if err != nil || ok {
				return ok, "", err
			}
			return false, reportBudgetRefusal(ctx, w, b, gate, now), nil
		}
	}
	if w.Model == "" {
		// Nothing was granted. Before calling it an empty queue, ask whether the
		// queue only looked empty because live traffic proved the due channels:
		// that is a deliberate skip, not an idle key, and the page must say so.
		// The band only *reports* it; the parking write itself runs in
		// ReservePoolWork, outside this read transaction (see parkTrafficFresh).
		if reason, err := poolTrafficSkipReason(ctx, tx, w, now, window); err != nil {
			return false, "", err
		} else if reason != "" {
			return false, reason, nil
		}
		return false, "queue_empty", nil
	}
	w.Tier = TierDiscovery
	ok, gate, err := admitProbe(ctx, tx, w, now, b)
	if err != nil || ok {
		return ok, "", err
	}
	return false, reportBudgetRefusal(ctx, w, b, gate, now), nil
}

// throttleGate names the per-source gate that is closed.
func throttleGate(b probeBudget) probeGate {
	switch b.throttleReason {
	case "per_minute":
		return gatePerMinute
	case "hourly":
		return gateHourly
	}
	return gateNone
}

// reportBudgetRefusal publishes the refusal and returns the reason the decision
// row should carry.
func reportBudgetRefusal(ctx context.Context, w *PoolWork, b probeBudget, gate probeGate, now time.Time) string {
	if gate == gateDaily || gate == gatePerMinute || gate == gateHourly {
		emitBudgetReject(ctx, *w, string(gate))
	}
	if gate == gateDaily {
		emitBudgetPause(ctx, *w, now, b.used, probeSafetyLimit(w.Config, b.models))
	}
	return decisionReason(gate)
}

// admitProbe 默认只保留两道真实条件：站点退避与冷却/恢复证据。
//
// 预算类上限（每日、发现配额、每小时、每分钟）默认全部取消：`0 = 不限`，迁移会把
// 存量配置清零。只有操作员后来显式写回正数时，这些额度才重新参与判定。
func admitProbe(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time, b probeBudget) (bool, probeGate, error) {
	if !b.manual {
		// Recovery is exempt from the backoff gate: an expired cooldown can only
		// be cleared by a probe, and a key stuck there serves nothing at all.
		if w.Tier != TierRecovery && b.throttled {
			return false, throttleGate(b), nil
		}
		if w.Tier == TierDiscovery {
			if limit := w.Config.DiscoveryDailyLimit; limit > 0 && b.discoveryUsed+1 > limit {
				return false, gateDiscovery, nil
			}
		}
		if limit := probeSafetyLimit(w.Config, b.models); limit > 0 && b.used+1 > limit {
			return false, gateDaily, nil
		}
	}
	if len(w.Recovery) == 0 {
		_, blocked, err := recoveryScopes(ctx, tx, *w, now)
		if err != nil {
			return false, gateNone, err
		}
		if blocked {
			return false, gateCooldown, nil
		}
	}
	if b.manual {
		// An operator trigger is its own band: the visit bypassed the gate and
		// the budgets, and the event must say so.
		w.Tier = TierManual
	}
	return true, gateNone, nil
}

// reserveRecoveryWork wraps reserveRecovery, which fills Recovery plus the
// model/protocol that will prove the cooldown cleared.
func reserveRecoveryWork(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time) error {
	rec := *w
	rec.Model, rec.Protocol, rec.Feature = "", "", ""
	if err := reserveRecovery(ctx, tx, &rec, now); err != nil {
		return err
	}
	if len(rec.Recovery) > 0 {
		*w = rec
	}
	return nil
}

// reserveDueProbe picks the most urgent re-check among combinations that were
// already probed: evidence that just expired, then one inside the last sixth of its
// life, then the earliest planned re-check. A combination the upstream rejected
// outright comes last: retrying it ahead of a healthy model that is about to expire
// pushed good models out of the pool.
//
// A credential change only skips the planned re-check while the row still carries
// unexpired evidence: otherwise the row is simply due at its own next_at, and
// treating the mismatch as "probe now" turned one transient failure into a
// 15-second retry loop.
func reserveDueProbe(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time) error {
	return reserveStaleProbe(ctx, tx, w, now, 0)
}

// reserveFailedProbe picks a channel the scheduler has already judged failed
// whose recovery slot has arrived. It is the "恢复探测" band of the queue: the
// ladder in channelRetryDelay decides when the next attempt runs, and the daily
// budget decides whether there is one at all.
func reserveFailedProbe(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT p.model,p.protocol FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE p.token_id=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND p.status='failed' AND p.next_at<=? ORDER BY p.next_at,p.model,p.protocol`, w.TokenID, now.Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	return scanProbeCandidate(rows, w)
}

// reserveColdWarmProbe is the only re-check band of the new scheduler: a channel
// (token × protocol) whose evidence is older than coldWarmAge and that carries
// no business traffic gets one pre-warm, so a silent failure (quota exhausted,
// key revoked, model retired) is discovered before the first user request.
//
// It deliberately does NOT re-probe the whole catalog on a timer: a channel that
// serves traffic is proven by that traffic, and the old "everything every 24h"
// cadence was the largest single source of probe spend.
func reserveColdWarmProbe(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time) error {
	return reserveStaleProbe(ctx, tx, w, now, coldWarmAge)
}

// reserveStaleProbe selects the most urgent re-check among combinations that
// were already probed: evidence bound to a credential or endpoint this key no
// longer uses first (it is not evidence at all), then the oldest evidence.
//
//	age == 0        every planned re-check is eligible (the legacy inspector)
//	age == 24h      only an idle channel with evidence older than 24h qualifies
//
// A credential change only skips the planned re-check while the row still carries
// unexpired evidence: otherwise the row is simply due at its own next_at, and
// treating the mismatch as "probe now" turned one transient failure into a
// 15-second retry loop.
func reserveStaleProbe(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time, age time.Duration) error {
	endpoints, err := protocolEndpointHashes(ctx, tx, w.TokenID)
	if err != nil {
		return err
	}
	stale, staleArgs := endpointStaleSQL("p.endpoint", endpoints)
	validity := time.Duration(w.Config.ProbeValidityHours) * time.Hour
	overdue := int64(validity / (6 * time.Second))
	// The due branches refuse a row that live business traffic just proved. The
	// predicate is ANDed *inside* those branches only: a credential or endpoint
	// mismatch is not a statement about health, so such a row stays eligible
	// (its evidence does not describe the target this key now uses).
	//
	// The window is also the guard rail of the gate: it is capped at a third of
	// the probe validity, so a parked row keeps `valid_until > now` and the
	// routing candidate survives until the deferred probe runs. An explicit
	// operator trigger bypasses it like every other gate.
	predicate, predicateArgs := "", []any{}
	if window := trafficWindow(w.Config); window > 0 && !w.Manual {
		predicate, predicateArgs = trafficFreshCandidateSQL(now, window)
	}
	args := []any{w.TokenID}
	query := `SELECT p.model,p.protocol FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE p.token_id=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND p.tested_at>0 AND (`
	if age > 0 {
		// Idle and stale: the planned slot has arrived AND the evidence is older
		// than the cold-warm age AND no business request refreshed this channel
		// within that window (a busy channel proves itself). Failed rows are
		// owned by the recovery band, which runs on its own ladder.
		query += `(p.status<>'failed' AND p.next_at<=? AND p.tested_at<=? AND NOT EXISTS(SELECT 1 FROM protocol_evidence e WHERE e.token_id=p.token_id AND e.model=p.model AND e.source='business_request' AND e.tested_at>?)`
		args = append(args, now.Unix(), now.Add(-age).Unix(), now.Add(-age).Unix())
	} else {
		query += `p.next_at<=?`
		args = append(args, now.Unix())
	}
	if predicate != "" {
		query += ` AND NOT ` + predicate
		args = append(args, predicateArgs...)
	}
	if age > 0 {
		query += `)`
	}
	query += ` OR (p.credential<>? AND p.valid_until>?)`
	args = append(args, w.SealedKey, now.Unix())
	args = append(args, staleArgs...)
	query += stale + `) ORDER BY CASE WHEN p.status='failed' THEN 3 WHEN p.valid_until<=? THEN 0 WHEN p.valid_until<?+? THEN 1 ELSE 2 END,p.valid_until,p.next_at,p.tested_at,p.model,p.protocol`
	args = append(args, now.Unix(), now.Unix(), overdue)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	return scanProbeCandidate(rows, w)
}

// reserveUnverifiedProbe selects a model that was never probed for this
// credential. trigger marks a manual run, where the operator explicitly asked
// for fresh evidence and a pending retry slot must not delay it.
//
// The traffic gate is deep defence here: the ordinary path already writes a
// pending row as `passed` when real traffic proves it (see SaveBusinessObservation),
// so it leaves this band on its own. A row that somehow still has tested_at=0
// while live traffic serves it is not worth a discovery visit either — L1 will
// fill in its evidence on the next business request. A manual run keeps its
// promise ("probe this now") and is never parked by traffic.
func reserveUnverifiedProbe(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time, manual bool) error {
	query := `SELECT p.model,p.protocol FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE p.token_id=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND p.tested_at=0`
	args := []any{w.TokenID}
	if !manual {
		query += ` AND p.next_at<=?`
		args = append(args, now.Unix())
		if window := trafficWindow(w.Config); window > 0 {
			predicate, predicateArgs := trafficFreshCandidateSQL(now, window)
			query += ` AND NOT ` + predicate
			args = append(args, predicateArgs...)
		}
	}
	query += ` ORDER BY p.next_at,p.model,p.protocol`
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	return scanProbeCandidate(rows, w)
}

// scanProbeCandidate takes the first row the key is configured and allowed to
// probe. Both selection queries share it so they cannot disagree about which
// model/protocol pairs are off limits.
func scanProbeCandidate(rows *sql.Rows, w *PoolWork) error {
	for rows.Next() {
		var model, protocol string
		if err := rows.Scan(&model, &protocol); err != nil {
			return err
		}
		if !slices.Contains(w.Config.Protocols, protocol) {
			continue
		}
		if skip, _ := ProbeModelExcluded(model); skip {
			continue
		}
		w.Model, w.Protocol = model, protocol
		return nil
	}
	return rows.Err()
}

// accountBackoffActive reports whether an account-level rejection is still in
// force. It is scoped to the account, so a sibling account on the same site
// keeps its schedule.
func accountBackoffActive(ctx context.Context, tx *sql.Tx, account int64, now time.Time) (bool, error) {
	var until int64
	err := tx.QueryRowContext(ctx, `SELECT next_at FROM model_pool_account_backoffs WHERE account_id=?`, account).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return until > now.Unix(), nil
}

// backOffAccount parks exactly one account after a rejection that belongs to
// its credential or balance. The shared origin gate is deliberately untouched:
// writing it would silence every healthy account on the same site.
func backOffAccount(ctx context.Context, tx *sql.Tx, account int64, code string, until time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO model_pool_account_backoffs(account_id,next_at,reason) VALUES(?,?,?) ON CONFLICT(account_id) DO UPDATE SET next_at=MAX(next_at,excluded.next_at),reason=excluded.reason`, account, until.Unix(), code)
	return err
}

// refundOriginRead gives back the shared per-origin read a visit consumed when
// the failure turned out to be account-level. Without it a rejected credential
// would still spend the site's quota and delay the accounts that can serve.
func refundOriginRead(ctx context.Context, tx *sql.Tx, w PoolWork) error {
	if w.VisitID == 0 {
		return nil
	}
	var at int64
	err := tx.QueryRowContext(ctx, `SELECT at FROM model_pool_visits WHERE id=? AND token_id=?`, w.VisitID, w.TokenID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_visits SET request_count=0 WHERE id=?`, w.VisitID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE model_pool_origin_reads SET request_count=MAX(request_count-1,0) WHERE origin=? AND at=?`, w.Origin, at)
	return err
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
	if status != "passed" && status != "retry" && status != "failed" && status != "unsupported" {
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
	// A challenge visit never rewrites the business circuit breaker. Its whole
	// point is to find out whether a cooled channel came back; letting its own
	// failure extend the cooldown it is trying to disprove is how a channel that
	// hit one 503 stays dark forever (Higress' documented trap). A passing
	// challenge still clears the cooldowns it proved gone.
	if w.Challenge && status != "passed" {
		// Nothing to finish: the recovery ladder below owns the retry cadence.
	} else if err = finishRecovery(ctx, tx, w, status, code, now); err != nil {
		return err
	}
	var active bool
	if err = tx.QueryRowContext(ctx, `SELECT enabled AND available FROM token_models WHERE token_id=? AND name=?`, w.TokenID, w.Model).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrModelDisabled
	}
	// Consecutive rejections stretch the re-check delay along the channel
	// recovery ladder (10 → 20 → 40 → 60 minutes, capped). Without it a channel
	// the upstream rejects permanently would be re-probed every few minutes
	// forever and consume the daily probe budget of the channels that still work.
	// A recovery visit adds jitter so a site-wide outage does not make every
	// channel of every key retry in lockstep.
	failures := 0
	stateBefore, evidenceCredential := "", ""
	err = tx.QueryRowContext(ctx, `SELECT fail_count,COALESCE(status,''),COALESCE(credential,'') FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`, w.TokenID, w.Model, w.Protocol).Scan(&failures, &stateBefore, &evidenceCredential)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if stateBefore == "" {
		stateBefore = "pending"
	}
	// A rotated credential starts its own failure history: inheriting the previous
	// key's fail_count parked a brand-new credential at the longest cadence.
	if evidenceCredential != "" && evidenceCredential != w.SealedKey {
		failures = 0
	}
	// 真实流量否决：探针把这次访问判成失败，但同一链路在探针运行期间仍被真实请求
	// 成功使用过——坏的是合成请求（例如 reasoning 模型被 max_tokens 截断），不是
	// 通道。这里必须在计算 valid/due/next 之前降级，让后面的状态机、事件流和路由
	// 全部看到同一个结论；鉴权/模型级拒绝不降级，那是真实的上游拒绝。
	if status == "failed" {
		status, code = trafficVetoPoolFailure(ctx, tx, w, status, code, now)
	}
	retryDelay := func(attempt int) time.Duration {
		if w.Tier != TierRecovery {
			return channelRetryDelay(attempt)
		}
		return channelRecoveryDelay(attempt, probeJitterSeed(w, attempt))
	}
	// A pass keeps the evidence authoritative until it expires and plans the
	// next re-check ahead of that deadline: two thirds of the validity by
	// default.
	valid := int64(0)
	next := now.Add(retryDelay(failures + 1)).Unix()
	due := next
	if status == "failed" {
		// A rejected combination returns to the scheduled band once its backoff
		// ends instead of starting over as an undiscovered model.
		due = next
	}
	if status == "retry" {
		// A transient answer (rate limit, 5xx, transport) keeps the same ladder:
		// the channel is not proven bad, but it must not be hammered either.
		due = next
	}
	if status == "passed" {
		// A passing probe is a discovery result: the protocol works, and it keeps
		// working until the key, endpoint or configuration changes or a real
		// request proves it absent. That is why a pass no longer earns a 24-hour
		// lease with a scheduled re-check: real traffic is the health probe, and
		// the only scheduled visits left are first contact and recovery.
		valid = domain.SupportPermanentUntil
		due = domain.SupportPermanentUntil
		next = domain.SupportPermanentUntil
	}
	if status == "unsupported" {
		// The endpoint does not exist on this upstream (404/405). That is a
		// discovery verdict, not a failure: no recovery ladder, no account or site
		// pause. One re-check is planned after the support recheck delay, which is
		// how an upstream that later adds the endpoint returns.
		until := now.Add(domain.SupportRecheckDelay).Unix()
		valid, due, next = 0, until, until
	}
	// due_at always follows next_at. It is the row's "next review" moment for the
	// pool overview and the probe-flow page, while the scheduler itself only reads
	// next_at; keeping a passed row's old due_at on a retry left a past review
	// time next to a future retry slot and the page reported "0 待办 · 1 逾期".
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
	// keepEndpoint is the SQL predicate that says "the proof already on the row
	// still points at an endpoint this key is configured for". An empty endpoint
	// is the legacy wildcard and always qualifies.
	//
	// The obsolete case is the one that loops: this probe just ran on a currently
	// configured endpoint while the row's evidence names an endpoint the site no
	// longer exposes. reserveDueProbe treats such a row as "probe now", so keeping
	// its validity made one 503 re-probe the pair on every tick (the 15-second
	// retry storm) instead of waiting for next_at. A retry reported from an
	// endpoint this key does not configure at all says nothing about the old
	// target, so that evidence is kept (see the sibling-endpoint contract).
	hashes, err := protocolEndpointHashes(ctx, tx, w.TokenID)
	if err != nil {
		return err
	}
	keepEndpoint, keepArgs := "1", []any{}
	if len(hashes) > 0 && slices.Contains(hashes, probeEndpoint) {
		marks := make([]string, len(hashes))
		keepArgs = make([]any, len(hashes))
		for i, h := range hashes {
			marks[i], keepArgs[i] = "?", h
		}
		keepEndpoint = "(endpoint='' OR endpoint IN (" + strings.Join(marks, ",") + "))"
	}
	// A transient retry may only keep the previous credential, endpoint and
	// validity while the row still holds unexpired evidence for the *current*
	// credential. Preserving them unconditionally (the earlier fix for sibling
	// endpoints) left a fresh model with an empty credential and a still-valid
	// window on a stale one, and reserveDueProbe treats "credential differs" as
	// "probe now": one 503 then re-probed the model every 15 seconds.
	setArgs := []any{status, now.Unix(), status, w.SealedKey, status, status,
		status, w.SealedKey, now.Unix()}
	setArgs = append(setArgs, keepArgs...)
	setArgs = append(setArgs, valid, due, next, code, string(raw),
		status, w.SealedKey, now.Unix())
	setArgs = append(setArgs, keepArgs...)
	setArgs = append(setArgs, w.SealedKey,
		status, w.SealedKey, now.Unix())
	setArgs = append(setArgs, keepArgs...)
	setArgs = append(setArgs, probeEndpoint, w.TokenID, w.Model, w.Protocol)
	query := `UPDATE model_pool_probes SET status=?,tested_at=?,fail_count=CASE WHEN ?='passed' THEN 0 WHEN credential<>? THEN CASE WHEN ?='failed' THEN 1 ELSE 0 END WHEN ?='failed' THEN fail_count+1 ELSE fail_count END,valid_until=CASE WHEN ?='retry' AND credential=? AND valid_until>? AND ` + keepEndpoint + ` THEN valid_until ELSE ? END,due_at=?,next_at=?,error_code=?,usage=?,credential=CASE WHEN ?='retry' AND credential=? AND valid_until>? AND ` + keepEndpoint + ` THEN credential ELSE ? END,endpoint=CASE WHEN ?='retry' AND credential=? AND valid_until>? AND ` + keepEndpoint + ` THEN endpoint ELSE ? END WHERE token_id=? AND model=? AND protocol=?`
	if _, err = tx.ExecContext(ctx, query, setArgs...); err != nil {
		return err
	}
	// Support is remembered separately from health: a pass makes the protocol
	// permanently supported, while a failed or retried visit only speaks about
	// health and never revokes a discovered protocol. Keeping this in its own
	// statement keeps the (already wide) health update readable.
	if status == "passed" {
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probes SET support_status='supported',support_until=? WHERE token_id=? AND model=? AND protocol=?`, domain.SupportPermanentUntil, w.TokenID, w.Model, w.Protocol); err != nil {
			return err
		}
	}
	if status == "unsupported" {
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probes SET support_status='unsupported',support_until=? WHERE token_id=? AND model=? AND protocol=?`, now.Add(domain.SupportRecheckDelay).Unix(), w.TokenID, w.Model, w.Protocol); err != nil {
			return err
		}
	}
	// The attempt history is committed with the evidence it explains: a rolled
	// back probe leaves no event, and a stored probe always leaves one.
	if err = s.recordProbeOutcome(ctx, tx, w, status, code, stateBefore, usage, obs, now); err != nil {
		return err
	}
	// A passing probe proves the key is serving again, so a catalog-caused pause
	// must not outlive the evidence that the credential works. The same holds for
	// an account-level backoff: the credential just answered.
	_, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=?,backoff_until=CASE WHEN ?='passed' THEN 0 ELSE backoff_until END WHERE token_id=?`, code, status, w.TokenID)
	if err != nil {
		return err
	}
	if status == "passed" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM model_pool_account_backoffs WHERE account_id=(SELECT account_id FROM account_tokens WHERE id=?)`, w.TokenID); err != nil {
			return err
		}
	}
	if err = releaseFirstOrigin(ctx, tx, w); err != nil {
		return err
	}
	if err = reconcileModelPools(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

// recordProbeOutcome stores one probe attempt inside the caller's transaction
// and points the probe row at it. It is the single write path for both basic and
// capability probes, so the timeline can never disagree with the evidence table.
func (s *Store) recordProbeOutcome(ctx context.Context, tx *sql.Tx, w PoolWork, status, code, stateBefore string, usage domain.Usage, obs domain.PoolObservation, now time.Time) error {
	if w.SiteID == 0 || w.AccountID == 0 {
		site, account, err := tokenScope(ctx, tx, w.TokenID)
		if err != nil {
			return err
		}
		w.SiteID, w.AccountID = site, account
	}
	started := now.Unix()
	if obs.DurationMs > 0 {
		started = now.Add(-time.Duration(obs.DurationMs) * time.Millisecond).Unix()
	}
	eventID, err := recordProbeEvent(ctx, tx, ProbeEvent{
		SiteID: w.SiteID, AccountID: w.AccountID, TokenID: w.TokenID,
		Model: w.Model, UpstreamProtocol: w.Protocol, ClientProtocol: w.ClientProtocol, Feature: w.Feature,
		Tier: w.Tier, StartedAt: started, FinishedAt: now.Unix(), Status: status,
		HTTPStatus: obs.HTTPStatus, ErrorCode: code, FailureClass: ClassifyProbeFailure(obs.HTTPStatus, code),
		DurationMS: obs.DurationMs, StateBefore: stateBefore, StateAfter: status,
		Detail: probeEventDetail(usage, obs), VisitID: w.VisitID,
		ExternalID:       obs.UpstreamClientRequestID,
		InputTokens:      tokenPtr(usage.Input),
		OutputTokens:     tokenPtr(usage.Output),
		CacheReadTokens:  tokenPtr(usage.CacheRead),
		CacheWriteTokens: tokenPtr(usage.CacheWrite),
	})
	if err != nil {
		return err
	}
	// 探测是真实计费调用：拿到 client id 就让对账 worker 也扫一次这个范围，
	// 命中后实报金额会写回这条事件（见 matchProbeBilling）。
	if obs.UpstreamClientRequestID != "" {
		if err = ensureProbeBillingTask(ctx, tx, w, now); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE model_pool_probes SET last_event_id=? WHERE token_id=? AND model=? AND protocol=?`, eventID, w.TokenID, w.Model, w.Protocol)
	return err
}

// tokenPtr 把可空的 token 计数转成 0：列是 NOT NULL，「上游没报」与「0 token」
// 在消耗统计里没有区别。
func tokenPtr(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// probeEventDetail summarizes an attempt for the timeline. It carries the token
// usage the upstream reported and the correlation ids needed to find the bill;
// request bodies and user content are never stored here.
func probeEventDetail(usage domain.Usage, obs domain.PoolObservation) string {
	raw, err := json.Marshal(struct {
		Usage domain.Usage `json:"usage"`
		domain.PoolObservation
	}{usage, obs})
	if err != nil {
		return ""
	}
	return string(raw)
}

// PoolProbeState reports the evidence status already stored for one channel.
// The worker uses it to write channel.state only on a real migration, and to
// describe the migration it observed.
func (s *Store) PoolProbeState(ctx context.Context, token int64, model, protocol string) (string, error) {
	var status string
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(status,'') FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`, token, model, protocol).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return status, err
}

func (s *Store) PoolWorkFailed(ctx context.Context, w PoolWork, code string, now time.Time, delays ...time.Duration) error {
	return s.PoolWorkFailedStatus(ctx, w, code, 0, now, delays...)
}

// PoolWorkFailedStatus records a failed visit with the upstream HTTP status that
// produced it.
//
// The status is part of the blast radius: "upstream_auth_rejected" covers both 401
// (the credential is dead) and 403 (this key may not use this model), and a 402 is
// one account's unpaid bill rather than a site-wide outage. Classifying from the
// code alone forced every one of those into the account branch, which parked
// healthy models behind one forbidden one and wrote a site-wide gate for one
// account's billing.
func (s *Store) PoolWorkFailedStatus(ctx context.Context, w PoolWork, code string, httpStatus int, now time.Time, delays ...time.Duration) error {
	if w.First {
		return s.firstPoolWorkFailed(ctx, w, code, httpStatus, now, delays...)
	}
	delay := minAccountBackoff
	if w.Challenge {
		// A challenge visit already follows the channel recovery ladder
		// (10 → 20 → 40 → 60 minutes), and the per-origin gates plus the daily
		// budget bound how often it can run. Keeping the account floor here would
		// make the first ladder step unreachable and delay every recovery.
		delay = channelRetryBase
	}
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
	stale := false
	if err = poolCurrent(ctx, tx, w); errors.Is(err, ErrRouteConflict) || errors.Is(err, sql.ErrNoRows) {
		// A concurrent visit took the lease while this one was failing (the caller
		// releases it before recording the failure). The version-guarded config
		// writes below belong to the visit that is gone, and so does the shared
		// account/origin response: a lease only moves on when this key was reset,
		// rotated or the site was repaired, and replaying the old verdict would
		// re-park the freshly fixed source for another 15-60 minutes. The stale
		// visit therefore only commits an empty transaction.
		stale = true
	} else if err != nil {
		return err
	}
	// A catalog read failure is the only failure that concerns the whole key:
	// none of its models can be trusted while the listing is unreadable, and
	// re-reading it immediately just repeats the failing call. Pause this key
	// alone so the pause covers catalog reads and probes alike, without closing
	// the shared origin gate or touching a sibling key.
	if catalogFailure(code) {
		if stale {
			return tx.Commit()
		}
		until := now.Add(delay).Unix()
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=?,backoff_until=MAX(backoff_until,?),next_refresh=MAX(next_refresh,?),manual_until=0 WHERE token_id=? AND version=?`, code, until, until, w.TokenID, w.Version); err != nil {
			return err
		}
		return tx.Commit()
	}
	// A single model/protocol rejection must not freeze the whole origin: the
	// per-combination backoff already records it. The HTTP status is part of the
	// verdict: a 403 is "this key may not use this model", and classifying it only by
	// code (upstream_auth_rejected is not in modelLevelFailure) dropped it through to
	// the site-level branch below, which closed the origin gate for every sibling
	// account and cleared the manual window.
	if modelLevelFailure(code) || ClassifyProbeFailure(httpStatus, code) == FailureModel {
		if stale {
			return tx.Commit()
		}
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=? WHERE token_id=? AND version=?`, code, w.TokenID, w.Version); err != nil {
			return err
		}
		return tx.Commit()
	}
	// A rejected credential, an exhausted balance or a rate limit is this
	// account's problem, not the site's: park the account alone, give the shared
	// read budget back (the request never read a model), and leave every sibling
	// account on the same origin schedulable.
	//
	// A stale visit must not do any of it. The lease moved on, which in practice
	// means ResetTokenProbes, UpdateSiteConfiguration or a credential rotation
	// just cleared this account's backoff and the origin gate; replaying the old
	// verdict froze the repaired source for another 15-60 minutes and parked the
	// brand-new credential on the previous key's rejection.
	if ClassifyProbeFailure(httpStatus, code) == FailureAccount && !catalogFailure(code) {
		if stale {
			return tx.Commit()
		}
		var account int64
		if err = tx.QueryRowContext(ctx, `SELECT account_id FROM account_tokens WHERE id=?`, w.TokenID).Scan(&account); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if account != 0 {
			if err = backOffAccount(ctx, tx, account, code, now.Add(delay)); err != nil {
				return err
			}
		}
		if err = refundOriginRead(ctx, tx, w); err != nil {
			return err
		}
		// The key's catalog refresh is still pushed back: an unreadable listing is
		// how a rejected credential usually surfaces, and retrying it immediately
		// would only repeat the rejection.
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=?,next_refresh=MAX(next_refresh,?),manual_until=0 WHERE token_id=? AND version=?`, code, now.Add(delay).Unix(), w.TokenID, w.Version); err != nil {
			return err
		}
		return tx.Commit()
	}
	// A transport or rate-limit failure also ends the manual priority window: a
	// manual reset must not keep the 15-second tick hammering a provider that just
	// asked for less traffic, which is how a source quota (30/hr) disappears.
	if !stale {
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=?,next_refresh=MAX(next_refresh,?),manual_until=0 WHERE token_id=? AND version=?`, code, now.Add(delay).Unix(), w.TokenID, w.Version); err != nil {
			return err
		}
		// The origin gate is shared with every sibling account, so a late worker
		// whose lease was taken over (a repaired site, a rotated key) must not
		// close it again after UpdateSiteConfiguration cleared it.
		if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_gates(origin,next_at) VALUES(?,?) ON CONFLICT(origin) DO UPDATE SET next_at=MAX(next_at,excluded.next_at)`, w.Origin, now.Add(delay).Unix()); err != nil {
			return err
		}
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
