package persistence

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
	"unicode/utf8"
)

// probe-flow-contract.md §3.1/§3.2 fixes both tables. The schema below is copied
// from the contract verbatim: any change belongs in the contract first, because
// the scheduler (group A) and the admin API (group C) read these columns.
const (
	// MaxProbeEventDetailBytes caps ProbeEvent.Detail. The contract asks for a
	// JSON summary of at most 4 KiB; an oversized payload is clamped instead of
	// failing the write, because a lost event loses the whole trace.
	MaxProbeEventDetailBytes = 4096

	// defaultProbeEventRetentionHours / defaultProbeDecisionRetentionHours keep
	// one week of history when the operator configures nothing.
	defaultProbeEventRetentionHours    int64 = 168
	defaultProbeDecisionRetentionHours int64 = 168
	// defaultProbePruneInterval is the cleanup cadence used before the operator
	// overrides MODELHARBOR_PROBE_PRUNE_INTERVAL_MINUTES.
	defaultProbePruneInterval = time.Hour
)

// ProbeEvent is one probe attempt, exactly as the scheduler observed it. Tier,
// Status and FailureClass use the enums of contract §2.1/§2.2/§2.3.
type ProbeEvent struct {
	SiteID, AccountID, TokenID                       int64
	Model, UpstreamProtocol, ClientProtocol, Feature string
	Tier, Status                                     string
	StartedAt, FinishedAt                            int64
	HTTPStatus                                       int
	ErrorCode, FailureClass                          string
	DurationMS, RequestBytes, ResponseBytes          int64
	StateBefore, StateAfter                          string
	Detail                                           string
	VisitID                                          int64
}

// ProbeDecision records why the scheduler did (or did not) start a probe for a
// key. Decision, Reason and Tier use the enums of contract §2.4.
type ProbeDecision struct {
	SiteID, AccountID, TokenID                int64
	At                                        int64
	Decision, Reason, Tier                    string
	QueueLen, DiscoveryUsed, RevalidationUsed int64
	NextActionAt                              int64
}

// ProbeRetention is the operator-configured history policy of contract §3.4.
type ProbeRetention struct {
	EventHours    int64
	DecisionHours int64
	PruneInterval time.Duration
}

// probePruneState keeps the retention policy and the throttle timestamp on the
// store, so the maintenance loop never has to hold scheduler state of its own.
type probePruneState struct {
	mu            sync.Mutex
	retention     ProbeRetention
	lastAttemptAt time.Time
}

// migrateProbeEvents creates the two probe-history tables plus the columns the
// scheduler needs on model_pool_probes. Every statement is idempotent, so the
// migration runs unchanged on every start of an existing database.
func (s *Store) migrateProbeEvents() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS model_pool_probe_events(
  id INTEGER PRIMARY KEY,
  site_id INTEGER NOT NULL DEFAULT 0,
  account_id INTEGER NOT NULL DEFAULT 0,
  token_id INTEGER NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  upstream_protocol TEXT NOT NULL DEFAULT '',
  client_protocol TEXT NOT NULL DEFAULT '',
  feature TEXT NOT NULL DEFAULT '',
  tier TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL DEFAULT 0,
  finished_at INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT '',
  http_status INTEGER NOT NULL DEFAULT 0,
  error_code TEXT NOT NULL DEFAULT '',
  failure_class TEXT NOT NULL DEFAULT '',
  duration_ms INTEGER NOT NULL DEFAULT 0,
  request_bytes INTEGER NOT NULL DEFAULT 0,
  response_bytes INTEGER NOT NULL DEFAULT 0,
  state_before TEXT NOT NULL DEFAULT '',
  state_after TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  visit_id INTEGER NOT NULL DEFAULT 0
)`,
		`CREATE INDEX IF NOT EXISTS idx_mppe_token_at ON model_pool_probe_events(token_id, started_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_mppe_model_at ON model_pool_probe_events(model, started_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_mppe_site_at ON model_pool_probe_events(site_id, started_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_mppe_class_at ON model_pool_probe_events(failure_class, started_at DESC)`,
		// Retention prunes by age alone, and the timeline reads one key's events for
		// one model. Without these two prefixes both scans walked every event row.
		`CREATE INDEX IF NOT EXISTS idx_mppe_started ON model_pool_probe_events(started_at)`,
		`CREATE INDEX IF NOT EXISTS idx_mppe_token_model ON model_pool_probe_events(token_id, model, id DESC)`,
		`CREATE TABLE IF NOT EXISTS model_pool_probe_decisions(
  id INTEGER PRIMARY KEY,
  site_id INTEGER NOT NULL DEFAULT 0,
  account_id INTEGER NOT NULL DEFAULT 0,
  token_id INTEGER NOT NULL,
  at INTEGER NOT NULL DEFAULT 0,
  decision TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  tier TEXT NOT NULL DEFAULT '',
  queue_len INTEGER NOT NULL DEFAULT 0,
  discovery_used INTEGER NOT NULL DEFAULT 0,
  revalidation_used INTEGER NOT NULL DEFAULT 0,
  next_action_at INTEGER NOT NULL DEFAULT 0
)`,
		`CREATE INDEX IF NOT EXISTS idx_mppd_token_at ON model_pool_probe_decisions(token_id, at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_mppd_at ON model_pool_probe_decisions(at DESC)`,
	} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	// Contract §3.3: the scheduler stores its planned re-check moment and the
	// event that produced the current state next to each probe row. The columns
	// are additive, so an older database keeps working until the scheduler reads
	// them.
	return s.requireColumns("model_pool_probes", map[string]string{
		"due_at":        "INTEGER NOT NULL DEFAULT 0",
		"last_event_id": "INTEGER NOT NULL DEFAULT 0",
	})
}

// probeExecer is the subset of *sql.DB / *sql.Tx an event write needs. The
// scheduler writes its event inside the same transaction as the evidence it
// describes, so a crash can never leave a probe row without its trace or a
// trace for a probe that was rolled back.
type probeExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

const insertProbeEventSQL = `INSERT INTO model_pool_probe_events(site_id,account_id,token_id,model,upstream_protocol,client_protocol,feature,tier,started_at,finished_at,status,http_status,error_code,failure_class,duration_ms,request_bytes,response_bytes,state_before,state_after,detail,visit_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

// RecordProbeEvent stores one probe attempt and returns its row id, which the
// scheduler keeps as model_pool_probes.last_event_id.
func (s *Store) RecordProbeEvent(ctx context.Context, ev ProbeEvent) (int64, error) {
	return recordProbeEvent(ctx, s.DB, ev)
}

func recordProbeEvent(ctx context.Context, db probeExecer, ev ProbeEvent) (int64, error) {
	res, err := db.ExecContext(ctx, insertProbeEventSQL,
		ev.SiteID, ev.AccountID, ev.TokenID, ev.Model, ev.UpstreamProtocol, ev.ClientProtocol, ev.Feature, ev.Tier, ev.StartedAt, ev.FinishedAt, ev.Status, ev.HTTPStatus, ev.ErrorCode, ev.FailureClass, ev.DurationMS, ev.RequestBytes, ev.ResponseBytes, ev.StateBefore, ev.StateAfter, clampProbeDetail(ev.Detail), ev.VisitID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// tokenScope resolves the site and account a token belongs to. The history
// tables denormalize both ids because the timeline is read by site/account and a
// later deletion must not change what the operator already saw.
func tokenScope(ctx context.Context, db queryRower, token int64) (siteID, accountID int64, err error) {
	err = db.QueryRowContext(ctx, `SELECT s.id,a.id FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&siteID, &accountID)
	return siteID, accountID, err
}

// clampProbeDetail bounds the JSON summary without breaking UTF-8. A probe that
// returns a huge upstream error body must not grow the history table, and the
// event itself must never be dropped because its description is too long.
func clampProbeDetail(detail string) string {
	if len(detail) <= MaxProbeEventDetailBytes {
		return detail
	}
	clamped := detail[:MaxProbeEventDetailBytes]
	for len(clamped) > 0 && !utf8.ValidString(clamped) {
		clamped = clamped[:len(clamped)-1]
	}
	return clamped
}

// RecordProbeDecision appends a scheduling decision, deduplicating the steady
// state: while a key keeps producing the same decision+reason+tier, only its
// timestamp, queue length and next action move (contract §3.2). Without that
// rule an idle key would write one row every maintenance tick and drown the
// timeline the operator uses to answer "why was this model never probed?".
func (s *Store) RecordProbeDecision(ctx context.Context, d ProbeDecision) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	var decision, reason, tier string
	err = tx.QueryRowContext(ctx, `SELECT id,decision,reason,tier FROM model_pool_probe_decisions WHERE token_id=? ORDER BY at DESC,id DESC LIMIT 1`, d.TokenID).Scan(&id, &decision, &reason, &tier)
	switch {
	case err == nil && decision == d.Decision && reason == d.Reason && tier == d.Tier:
		// Two maintenance lanes may report the same key at almost the same
		// moment; a stale report must not rewind the timeline, so `at` only ever
		// moves forward while the queue length and next action always refresh.
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probe_decisions SET at=CASE WHEN ?>=at THEN ? ELSE at END,queue_len=?,next_action_at=? WHERE id=?`, d.At, d.At, d.QueueLen, d.NextActionAt, id); err != nil {
			return err
		}
		return tx.Commit()
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_probe_decisions(site_id,account_id,token_id,at,decision,reason,tier,queue_len,discovery_used,revalidation_used,next_action_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		d.SiteID, d.AccountID, d.TokenID, d.At, d.Decision, d.Reason, d.Tier, d.QueueLen, d.DiscoveryUsed, d.RevalidationUsed, d.NextActionAt); err != nil {
		return err
	}
	return tx.Commit()
}

// pruneBatchSize bounds one DELETE statement. A single unbounded DELETE over a
// large history held the only write connection for the whole scan while every other
// writer waited; batches let the scheduler and the gateway interleave.
const pruneBatchSize = 1000

// maxPruneHours keeps `time.Duration(hours) * time.Hour` inside int64. A corrupt
// retention setting must not overflow into a negative cutoff and delete everything.
const maxPruneHours = 24 * 365

// PruneProbeHistory deletes history older than the configured retention and
// reports how many rows of each table it removed. A non-positive retention
// disables pruning for that table instead of wiping it, so a mistyped setting
// can never erase the whole trace.
func (s *Store) PruneProbeHistory(ctx context.Context, now time.Time, eventHours, decisionHours int64) (events int64, decisions int64, err error) {
	prune := func(table, column string, hours int64) (int64, error) {
		if hours <= 0 {
			return 0, nil
		}
		if hours > maxPruneHours {
			hours = maxPruneHours
		}
		cutoff := now.Add(-time.Duration(hours) * time.Hour).Unix()
		var total int64
		for {
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			tx, e := s.DB.BeginTx(ctx, nil)
			if e != nil {
				return total, e
			}
			res, e := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE rowid IN (SELECT rowid FROM `+table+` WHERE `+column+`<? LIMIT ?)`, cutoff, pruneBatchSize)
			if e != nil {
				_ = tx.Rollback()
				return total, e
			}
			n, _ := res.RowsAffected()
			if e = tx.Commit(); e != nil {
				return total, e
			}
			total += n
			if n < pruneBatchSize {
				return total, nil
			}
		}
	}
	if events, err = prune("model_pool_probe_events", "started_at", eventHours); err != nil {
		return 0, 0, err
	}
	if decisions, err = prune("model_pool_probe_decisions", "at", decisionHours); err != nil {
		return events, 0, err
	}
	return events, decisions, nil
}

// SetProbeRetention applies the operator configuration read at startup. Unset
// or non-positive values keep the documented defaults.
func (s *Store) SetProbeRetention(r ProbeRetention) {
	s.probePrune.mu.Lock()
	defer s.probePrune.mu.Unlock()
	s.probePrune.retention = r
}

// probeRetention resolves the effective policy of this store.
func (s *Store) probeRetention() ProbeRetention {
	s.probePrune.mu.Lock()
	defer s.probePrune.mu.Unlock()
	r := s.probePrune.retention
	if r.EventHours <= 0 {
		r.EventHours = defaultProbeEventRetentionHours
	}
	if r.DecisionHours <= 0 {
		r.DecisionHours = defaultProbeDecisionRetentionHours
	}
	if r.PruneInterval <= 0 {
		r.PruneInterval = defaultProbePruneInterval
	}
	return r
}

// ProbeRetentionPolicy 返回当前生效的探测历史保留策略（已填默认值），供管理端展示。
// 只读视图：写入仍只走 SetProbeRetention，管理端不能绕过启动配置改变清理语义。
func (s *Store) ProbeRetentionPolicy() ProbeRetention {
	return s.probeRetention()
}

// MaybePruneProbeHistory is the maintenance entry point: it prunes only when the
// configured interval has elapsed, so the 15-second tick does not delete on
// every pass. The attempt time is stamped before the delete runs, so a broken
// database cannot turn every tick into a full table scan.
func (s *Store) MaybePruneProbeHistory(ctx context.Context, now time.Time) (events int64, decisions int64, pruned bool, err error) {
	policy := s.probeRetention()
	s.probePrune.mu.Lock()
	if !s.probePrune.lastAttemptAt.IsZero() && now.Sub(s.probePrune.lastAttemptAt) < policy.PruneInterval {
		s.probePrune.mu.Unlock()
		return 0, 0, false, nil
	}
	s.probePrune.lastAttemptAt = now
	s.probePrune.mu.Unlock()
	events, decisions, err = s.PruneProbeHistory(ctx, now, policy.EventHours, policy.DecisionHours)
	return events, decisions, err == nil, err
}
