package persistence

// observability_events 是跨模块的观察流（docs/probe-observability.md §3）。
//
// 与 probe_events / model_pool_probe_events 的分工：
//   - model_pool_probe_events 是池内部的探针审计，由调度侧在同一事务里写；
//   - observability_events 是"跨模块的观察流"，只承载 observability.Emit 投递的
//     契约事件（probe.result / channel.state / gate.decision / degrade.retry /
//     capability.block / budget.*），读侧按 kind 投影成六个观测面。
//
// 表结构与索引逐字来自契约 §3；任何改名都属于契约变更，不属于本文件。
//
// 本文件还负责保留期维护（默认 7 天、50 万行上限、每小时一次）与六个读接口的
// 查询。查询只读，且一律"先取完再返回"：Store 只开一个连接，游标未关闭时再发
// 第二条语句会自锁。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
)

const (
	// ObsDefaultRetentionHours is contract §3's default retention (7 days).
	ObsDefaultRetentionHours int64 = 168
	// ObsMaxRows is contract §3's hard row cap; the oldest rows (by at) go first.
	ObsMaxRows int64 = 500000
	// ObsRetentionEnv overrides the retention in hours.
	ObsRetentionEnv = "OBSERVABILITY_RETENTION_HOURS"

	// obsMaxRetentionHours keeps time.Duration arithmetic inside int64, so a
	// mistyped setting cannot overflow into a negative cutoff and wipe the table.
	obsMaxRetentionHours int64 = 24 * 365
	// obsMaxFieldsBytes bounds one event's extension blob. A candidate snapshot is
	// the largest producer payload; anything bigger is replaced by a marker
	// instead of a byte-truncated (and therefore invalid) JSON document.
	obsMaxFieldsBytes = 16384
	// obsPruneBatch bounds one DELETE so maintenance never holds the single write
	// connection for a whole-table scan while requests are waiting.
	obsPruneBatch = 2000
	// obsPruneInterval is contract §3's cleanup cadence.
	obsPruneInterval = time.Hour
)

// ObservabilityEvent is one row of observability_events, shaped like
// observability.Event (contract §2.1). Fields is the extension blob and is never
// nil after a read: an empty map serializes as {} and never as null.
type ObservabilityEvent struct {
	ID         int64
	At         time.Time
	Kind       string
	TokenID    int64
	Protocol   string
	Model      string
	RequestID  string
	Outcome    string
	Reason     string
	Trigger    string
	HTTPStatus int
	DurationMs int64
	TokensIn   int64
	TokensOut  int64
	Fields     map[string]any
}

// ObservabilityEventFilter is the query of GET /observability/events (§4.2).
// Cursor is the id the previous page ended at; paging is id-descending.
type ObservabilityEventFilter struct {
	Kind      string
	TokenID   int64
	RequestID string
	Outcome   string
	From      time.Time
	To        time.Time
	Cursor    int64
	Limit     int
}

// ObservabilityProbeSummary is the `probes` block of §4.1.
type ObservabilityProbeSummary struct {
	Total         int
	Healthy       int
	Failed        int
	ByTrigger     map[string]int
	Tokens        int64
	AvgDurationMs int64
}

// ObservabilityGateSummary is the `gate` block of §4.1.
type ObservabilityGateSummary struct {
	Requests         int
	NoCandidate      int
	DegradedFallback int
	RejectedReasons  map[string]int
}

// ObservabilityChannelSummary is the `channels` block of §4.1.
type ObservabilityChannelSummary struct {
	Total    int
	Healthy  int
	Degraded int
	Failed   int
	Unknown  int
}

// ObservabilityBudgetSummary is the `budget` block of §4.1.
type ObservabilityBudgetSummary struct {
	Used     int
	Limit    int
	Rejected int
	Paused   bool
	PausedAt time.Time
}

// ObservabilityDegradeSummary is the `degrade` block of §4.1.
type ObservabilityDegradeSummary struct {
	Retries             int
	Success             int
	BlockedCapabilities int
}

// ObservabilitySummary backs GET /observability/summary (§4.1). droppedEvents is
// not stored here: it is process state and the handler injects it.
type ObservabilitySummary struct {
	Window   string
	Probes   ObservabilityProbeSummary
	Gate     ObservabilityGateSummary
	Channels ObservabilityChannelSummary
	Budget   ObservabilityBudgetSummary
	Degrade  ObservabilityDegradeSummary
}

// ObservabilityChannel is one (key, protocol) row of GET /observability/channels
// (§4.3).
type ObservabilityChannel struct {
	TokenID        int64
	TokenName      string
	Protocol       string
	State          string
	CooldownUntil  time.Time
	Reason         string
	LastProbeAt    time.Time
	LastSuccessAt  time.Time
	LastFailureAt  time.Time
	ProbesTotal    int
	ProbesFailed   int
	RequestsTotal  int
	RequestsFailed int
	BudgetUsed     int
	BudgetLimit    int
}

// ObservabilityTransition is one recorded channel-state migration (§4.4).
type ObservabilityTransition struct {
	At            time.Time
	From          string
	To            string
	Reason        string
	CooldownUntil time.Time
}

// ObservabilityTimeline is GET /observability/channels/{tokenId}/{protocol}/timeline
// (§4.4).
type ObservabilityTimeline struct {
	Transitions  []ObservabilityTransition
	Probes       []ObservabilityEvent
	Degradations []ObservabilityEvent
}

// ObservabilityBudgetItem is one key's daily probe budget (§4.5).
type ObservabilityBudgetItem struct {
	TokenID   int64
	Used      int
	Limit     int
	ByTrigger map[string]int
	Tokens    int64
	Rejected  int
}

// ObservabilityBudget is GET /observability/budget (§4.5).
type ObservabilityBudget struct {
	Day      time.Time // business midnight of the requested day
	Items    []ObservabilityBudgetItem
	Paused   bool
	PausedAt time.Time
}

// ObservabilityAttempt is one upstream attempt of a request (§4.6). It is read
// from proxy_attempts, so a trace also works before any event was written.
type ObservabilityAttempt struct {
	Sequence   int
	ChannelID  int64
	TokenID    int64
	Status     string
	HTTPStatus int
	DurationMs int64
	UpstreamID string
}

// ObservabilityDegradation is one stripped capability retry (§4.6).
type ObservabilityDegradation struct {
	Attempt    int
	Capability string
	Dropped    []string
	Outcome    string
}

// ObservabilityTrace is GET /observability/requests/{requestId}/trace (§4.6).
// Candidates carries the producer's own candidate snapshot verbatim, so the
// reason vocabulary stays the one gate.decision wrote. Found reports whether any
// source (event or request row) knew the id.
type ObservabilityTrace struct {
	RequestID    string
	RouteID      int64
	Model        string
	Protocol     string
	Outcome      string
	Candidates   json.RawMessage
	Attempts     []ObservabilityAttempt
	Degradations []ObservabilityDegradation
	Found        bool
}

// ---------------------------------------------------------------------------
// schema
// ---------------------------------------------------------------------------

// obsSchemaReady remembers which databases already carry the table. The DDL is
// idempotent, so a lost flag costs one cheap no-op pass, never a failure. It is
// keyed by *sql.DB because one process may hold several stores in tests.
var obsSchemaReady sync.Map

// obsPruneClocks throttles maintenance per database, exactly like probePrune but
// without adding a field to Store (that struct belongs to another workstream).
var obsPruneClocks sync.Map // map[*sql.DB]*obsPruneClock

type obsPruneClock struct {
	mu   sync.Mutex
	last time.Time
}

func obsClock(db *sql.DB) *obsPruneClock {
	if v, ok := obsPruneClocks.Load(db); ok {
		return v.(*obsPruneClock)
	}
	clock := &obsPruneClock{}
	actual, _ := obsPruneClocks.LoadOrStore(db, clock)
	return actual.(*obsPruneClock)
}

// EnsureObservabilitySchema creates the contract table and its three indexes on
// first use. Every statement is IF NOT EXISTS, so it is safe on every start and
// safe to run concurrently.
func (s *Store) EnsureObservabilitySchema(ctx context.Context) error {
	if _, ok := obsSchemaReady.Load(s.DB); ok {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS observability_events(
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  at          INTEGER NOT NULL,
  kind        TEXT    NOT NULL,
  token_id    INTEGER NOT NULL DEFAULT 0,
  protocol    TEXT    NOT NULL DEFAULT '',
  model       TEXT    NOT NULL DEFAULT '',
  request_id  TEXT    NOT NULL DEFAULT '',
  outcome     TEXT    NOT NULL DEFAULT '',
  reason      TEXT    NOT NULL DEFAULT '',
  trigger     TEXT    NOT NULL DEFAULT '',
  http_status INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  tokens_in   INTEGER NOT NULL DEFAULT 0,
  tokens_out  INTEGER NOT NULL DEFAULT 0,
  fields      TEXT    NOT NULL DEFAULT '{}'
)`,
		`CREATE INDEX IF NOT EXISTS idx_obs_kind_at  ON observability_events(kind, at)`,
		`CREATE INDEX IF NOT EXISTS idx_obs_token_at ON observability_events(token_id, at)`,
		`CREATE INDEX IF NOT EXISTS idx_obs_request  ON observability_events(request_id)`,
	} {
		if _, err := s.DB.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	obsSchemaReady.Store(s.DB, true)
	return nil
}

// ---------------------------------------------------------------------------
// write path
// ---------------------------------------------------------------------------

const insertObservabilityEventSQL = `INSERT INTO observability_events(at,kind,token_id,protocol,model,request_id,outcome,reason,trigger,http_status,duration_ms,tokens_in,tokens_out,fields) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

// InsertObservabilityEvents writes one batch in a single transaction (§3). A
// failed batch is reported once and never retried by the caller: the sink counts
// it. An empty batch is a no-op so the flush ticker costs nothing when idle.
func (s *Store) InsertObservabilityEvents(ctx context.Context, events []ObservabilityEvent) error {
	if len(events) == 0 {
		return nil
	}
	if err := s.EnsureObservabilitySchema(ctx); err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, insertObservabilityEventSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, event := range events {
		at := event.At
		if at.IsZero() {
			at = time.Now()
		}
		if _, err = stmt.ExecContext(ctx, at.Unix(), event.Kind, event.TokenID, event.Protocol, event.Model,
			event.RequestID, event.Outcome, event.Reason, event.Trigger, event.HTTPStatus,
			event.DurationMs, event.TokensIn, event.TokensOut, encodeObservabilityFields(event.Fields)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// encodeObservabilityFields marshals the extension blob as valid JSON. An
// oversized payload is replaced by a marker rather than truncated mid-rune: a
// half-written document would make every later json_each projection fail.
func encodeObservabilityFields(fields map[string]any) string {
	if len(fields) == 0 {
		return "{}"
	}
	raw, err := json.Marshal(fields)
	if err != nil || len(raw) == 0 {
		return "{}"
	}
	if len(raw) > obsMaxFieldsBytes {
		marker, marshalErr := json.Marshal(map[string]any{"truncated": true, "bytes": len(raw)})
		if marshalErr != nil {
			return "{}"
		}
		return string(marker)
	}
	return string(raw)
}

// ---------------------------------------------------------------------------
// retention
// ---------------------------------------------------------------------------

// ObservabilityRetentionHours resolves the configured retention (contract §3).
// A missing, unparsable or non-positive value keeps the 7 day default; a huge
// value is clamped so the cutoff arithmetic cannot overflow.
func ObservabilityRetentionHours() int64 {
	raw := os.Getenv(ObsRetentionEnv)
	if raw == "" {
		return ObsDefaultRetentionHours
	}
	hours, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || hours <= 0 {
		return ObsDefaultRetentionHours
	}
	if hours > obsMaxRetentionHours {
		return obsMaxRetentionHours
	}
	return hours
}

// PruneObservabilityEvents applies the retention window and the row cap.
func (s *Store) PruneObservabilityEvents(ctx context.Context, now time.Time) (int64, error) {
	return s.pruneObservabilityEvents(ctx, now, ObservabilityRetentionHours(), ObsMaxRows)
}

// pruneObservabilityEvents is the testable core: retention and row cap are
// parameters so a unit test does not have to fabricate 500 000 rows.
func (s *Store) pruneObservabilityEvents(ctx context.Context, now time.Time, retentionHours, maxRows int64) (int64, error) {
	if err := s.EnsureObservabilitySchema(ctx); err != nil {
		return 0, err
	}
	deleted := int64(0)
	if retentionHours > 0 {
		cutoff := now.Add(-time.Duration(retentionHours) * time.Hour).Unix()
		for {
			if ctx.Err() != nil {
				return deleted, ctx.Err()
			}
			n, err := s.deleteObservabilityBatch(ctx, `DELETE FROM observability_events WHERE id IN (SELECT id FROM observability_events WHERE at<? ORDER BY at ASC,id ASC LIMIT ?)`, cutoff, obsPruneBatch)
			if err != nil {
				return deleted, err
			}
			deleted += n
			if n < obsPruneBatch {
				break
			}
		}
	}
	if maxRows > 0 {
		var total int64
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM observability_events`).Scan(&total); err != nil {
			return deleted, err
		}
		for excess := total - maxRows; excess > 0; {
			limit := excess
			if limit > obsPruneBatch {
				limit = obsPruneBatch
			}
			// Contract §3: the row cap drops the oldest rows by `at`.
			n, err := s.deleteObservabilityBatch(ctx, `DELETE FROM observability_events WHERE id IN (SELECT id FROM observability_events ORDER BY at ASC,id ASC LIMIT ?)`, limit)
			if err != nil {
				return deleted, err
			}
			deleted += n
			excess -= n
			if n == 0 {
				break
			}
		}
	}
	return deleted, nil
}

func (s *Store) deleteObservabilityBatch(ctx context.Context, query string, args ...any) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// MaybePruneObservabilityEvents is the maintenance entry point: it prunes at most
// once per hour, so the sink's ticker never turns into a full table scan every
// pass. The attempt is stamped before the delete runs, so a broken database
// cannot retry it on every tick either.
func (s *Store) MaybePruneObservabilityEvents(ctx context.Context, now time.Time) (int64, bool, error) {
	clock := obsClock(s.DB)
	clock.mu.Lock()
	if !clock.last.IsZero() && now.Sub(clock.last) < obsPruneInterval {
		clock.mu.Unlock()
		return 0, false, nil
	}
	clock.last = now
	clock.mu.Unlock()
	deleted, err := s.PruneObservabilityEvents(ctx, now)
	return deleted, err == nil, err
}

// ---------------------------------------------------------------------------
// read path helpers
// ---------------------------------------------------------------------------

// obsScan drains every row before returning: the store has a single connection,
// so a caller must never issue another statement while a cursor is open.
func obsScan[T any](ctx context.Context, db *sql.DB, query string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]T, 0)
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

// decodeObservabilityFields turns the stored blob back into a map. An unreadable
// or empty blob reads as an empty map, never as nil: the JSON view of an event
// must always carry `{}`.
func decodeObservabilityFields(raw string) map[string]any {
	fields := map[string]any{}
	if raw == "" {
		return fields
	}
	if err := json.Unmarshal([]byte(raw), &fields); err != nil || fields == nil {
		return map[string]any{}
	}
	return fields
}

func scanObservabilityEvent(rows *sql.Rows) (ObservabilityEvent, error) {
	var event ObservabilityEvent
	var at int64
	var fields string
	err := rows.Scan(&event.ID, &at, &event.Kind, &event.TokenID, &event.Protocol, &event.Model,
		&event.RequestID, &event.Outcome, &event.Reason, &event.Trigger, &event.HTTPStatus,
		&event.DurationMs, &event.TokensIn, &event.TokensOut, &fields)
	if err != nil {
		return event, err
	}
	event.At = time.Unix(at, 0)
	event.Fields = decodeObservabilityFields(fields)
	return event, nil
}

const observabilityEventColumns = `id,at,kind,token_id,protocol,model,request_id,outcome,reason,trigger,http_status,duration_ms,tokens_in,tokens_out,fields`

// ObservabilityEventPage returns one page of events, newest first, plus the
// cursor of the next page (§4.2).
//
// Cursor semantics: the returned cursor is the id just above the next page and
// the query keeps `id<=cursor`. With the contract's own example (last row 981,
// nextCursor "980") the next page therefore starts at 980 — the same set an
// `id<981` query would return, expressed the way §4.2 writes it.
func (s *Store) ObservabilityEventPage(ctx context.Context, filter ObservabilityEventFilter) ([]ObservabilityEvent, string, error) {
	if err := s.EnsureObservabilitySchema(ctx); err != nil {
		return nil, "", err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	where := "WHERE 1=1"
	args := []any{}
	if filter.Kind != "" {
		where += " AND kind=?"
		args = append(args, filter.Kind)
	}
	if filter.TokenID > 0 {
		where += " AND token_id=?"
		args = append(args, filter.TokenID)
	}
	if filter.RequestID != "" {
		where += " AND request_id=?"
		args = append(args, filter.RequestID)
	}
	if filter.Outcome != "" {
		where += " AND outcome=?"
		args = append(args, filter.Outcome)
	}
	if !filter.From.IsZero() {
		where += " AND at>=?"
		args = append(args, filter.From.Unix())
	}
	if !filter.To.IsZero() {
		where += " AND at<=?"
		args = append(args, filter.To.Unix())
	}
	if filter.Cursor > 0 {
		where += " AND id<=?"
		args = append(args, filter.Cursor)
	}
	args = append(args, limit+1)
	items, err := obsScan(ctx, s.DB, `SELECT `+observabilityEventColumns+` FROM observability_events `+where+` ORDER BY id DESC LIMIT ?`, scanObservabilityEvent, args...)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		if cursor := items[len(items)-1].ID - 1; cursor > 0 {
			next = strconv.FormatInt(cursor, 10)
		}
	}
	return items, next, nil
}

// ObservabilitySummary aggregates the six observation surfaces over one window
// (§4.1). Channel state and the daily budget are current-state views, exactly
// like the contract's example (both answer "now", not "in this window").
func (s *Store) ObservabilitySummary(ctx context.Context, window string, since, now time.Time) (ObservabilitySummary, error) {
	summary := ObservabilitySummary{
		Window: window,
		Probes: ObservabilityProbeSummary{ByTrigger: map[string]int{}},
		Gate:   ObservabilityGateSummary{RejectedReasons: map[string]int{}},
	}
	if err := s.EnsureObservabilitySchema(ctx); err != nil {
		return summary, err
	}
	from, to := since.Unix(), now.Unix()
	var avg float64
	err := s.DB.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN kind='probe.result' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN kind='probe.result' AND outcome='healthy' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN kind='probe.result' AND outcome IN ('failed','error') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN kind='probe.result' THEN tokens_in+tokens_out ELSE 0 END),0),
		COALESCE(AVG(CASE WHEN kind='probe.result' THEN duration_ms END),0),
		COALESCE(SUM(CASE WHEN kind='degrade.retry' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN kind='degrade.retry' AND outcome='success' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN kind='capability.block' THEN 1 ELSE 0 END),0),
		COALESCE(COUNT(DISTINCT CASE WHEN kind='gate.decision' AND request_id<>'' THEN request_id END),0),
		COALESCE(SUM(CASE WHEN kind='gate.decision' AND outcome='no_candidate' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN kind='gate.decision' AND outcome='degraded_fallback' THEN 1 ELSE 0 END),0)
		FROM observability_events WHERE at>=? AND at<=?`, from, to).Scan(
		&summary.Probes.Total, &summary.Probes.Healthy, &summary.Probes.Failed, &summary.Probes.Tokens,
		&avg, &summary.Degrade.Retries, &summary.Degrade.Success, &summary.Degrade.BlockedCapabilities,
		&summary.Gate.Requests, &summary.Gate.NoCandidate, &summary.Gate.DegradedFallback)
	if err != nil {
		return summary, err
	}
	summary.Probes.AvgDurationMs = int64(avg + 0.5)

	if err = s.observabilityProbeTriggers(ctx, from, to, summary.Probes.ByTrigger); err != nil {
		return summary, err
	}
	if err = s.observabilityRejectedReasons(ctx, from, to, summary.Gate.RejectedReasons); err != nil {
		return summary, err
	}
	if summary.Channels, err = s.observabilityChannelSummary(ctx); err != nil {
		return summary, err
	}
	budget, err := s.ObservabilityBudget(ctx, now)
	if err != nil {
		return summary, err
	}
	summary.Budget.Paused = budget.Paused
	summary.Budget.PausedAt = budget.PausedAt
	for _, item := range budget.Items {
		summary.Budget.Used += item.Used
		summary.Budget.Limit += item.Limit
		summary.Budget.Rejected += item.Rejected
	}
	return summary, nil
}

func (s *Store) observabilityProbeTriggers(ctx context.Context, from, to int64, into map[string]int) error {
	items, err := obsScan(ctx, s.DB, `SELECT trigger,COUNT(*) FROM observability_events
		WHERE kind='probe.result' AND at>=? AND at<=? AND trigger<>'' GROUP BY trigger`, func(rows *sql.Rows) (struct {
		trigger string
		count   int
	}, error) {
		var item struct {
			trigger string
			count   int
		}
		err := rows.Scan(&item.trigger, &item.count)
		return item, err
	}, from, to)
	if err != nil {
		return err
	}
	for _, item := range items {
		into[item.trigger] = item.count
	}
	return nil
}

// observabilityRejectedReasons counts why candidates were rejected. The reason
// vocabulary lives in the gate.decision candidate snapshot (§2.2), so the count
// is a projection of that JSON rather than a second copy of the rule.
func (s *Store) observabilityRejectedReasons(ctx context.Context, from, to int64, into map[string]int) error {
	items, err := obsScan(ctx, s.DB, `SELECT COALESCE(json_extract(c.value,'$.reason'),''),COUNT(*)
		FROM observability_events e, json_each(e.fields,'$.candidates') c
		WHERE e.kind='gate.decision' AND e.at>=? AND e.at<=?
		AND COALESCE(json_extract(c.value,'$.eligible'),1)=0
		AND COALESCE(json_extract(c.value,'$.reason'),'')<>''
		GROUP BY 1`, func(rows *sql.Rows) (struct {
		reason string
		count  int
	}, error) {
		var item struct {
			reason string
			count  int
		}
		err := rows.Scan(&item.reason, &item.count)
		return item, err
	}, from, to)
	if err != nil {
		return err
	}
	for _, item := range items {
		into[item.reason] = item.count
	}
	return nil
}

// observabilityChannelSummary counts the latest state of every (key, protocol).
// Latest state, not windowed history: §4.1's block answers "how many channels are
// healthy right now".
func (s *Store) observabilityChannelSummary(ctx context.Context) (ObservabilityChannelSummary, error) {
	summary := ObservabilityChannelSummary{}
	items, err := obsScan(ctx, s.DB, `SELECT COALESCE(e.outcome,''),COUNT(*) FROM observability_events e
		JOIN (SELECT token_id,protocol,MAX(id) AS id FROM observability_events WHERE kind='channel.state' GROUP BY token_id,protocol) g
		ON g.id=e.id GROUP BY 1`, func(rows *sql.Rows) (struct {
		state string
		count int
	}, error) {
		var item struct {
			state string
			count int
		}
		err := rows.Scan(&item.state, &item.count)
		return item, err
	})
	if err != nil {
		return summary, err
	}
	for _, item := range items {
		summary.Total += item.count
		switch item.state {
		case "healthy":
			summary.Healthy += item.count
		case "degraded":
			summary.Degraded += item.count
		case "failed":
			summary.Failed += item.count
		default:
			summary.Unknown += item.count
		}
	}
	return summary, nil
}

// ObservabilityChannels returns the channel-health table of §4.3: one row per
// (key, protocol) that observability actually saw inside the window or that has
// a recorded state transition.
func (s *Store) ObservabilityChannels(ctx context.Context, since, now time.Time) ([]ObservabilityChannel, error) {
	if err := s.EnsureObservabilitySchema(ctx); err != nil {
		return nil, err
	}
	type key struct {
		token    int64
		protocol string
	}
	channels := map[key]*ObservabilityChannel{}
	order := make([]key, 0)
	ensure := func(token int64, protocol string) *ObservabilityChannel {
		k := key{token, protocol}
		if channel, ok := channels[k]; ok {
			return channel
		}
		channel := &ObservabilityChannel{TokenID: token, Protocol: protocol, State: "unknown"}
		channels[k] = channel
		order = append(order, k)
		return channel
	}
	// Probe activity inside the window creates the rows.
	probes, err := obsScan(ctx, s.DB, `SELECT token_id,protocol,
		COUNT(*),
		COALESCE(SUM(CASE WHEN outcome IN ('failed','error') THEN 1 ELSE 0 END),0),
		COALESCE(MAX(at),0),
		COALESCE(MAX(CASE WHEN outcome='healthy' THEN at END),0),
		COALESCE(MAX(CASE WHEN outcome IN ('failed','error') THEN at END),0)
		FROM observability_events WHERE kind='probe.result' AND at>=? AND at<=?
		GROUP BY token_id,protocol ORDER BY token_id,protocol`, func(rows *sql.Rows) (struct {
		token    int64
		protocol string
		total    int
		failed   int
		last     int64
		success  int64
		failure  int64
	}, error) {
		var item struct {
			token    int64
			protocol string
			total    int
			failed   int
			last     int64
			success  int64
			failure  int64
		}
		err := rows.Scan(&item.token, &item.protocol, &item.total, &item.failed, &item.last, &item.success, &item.failure)
		return item, err
	}, since.Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	for _, item := range probes {
		channel := ensure(item.token, item.protocol)
		channel.ProbesTotal = item.total
		channel.ProbesFailed = item.failed
		channel.LastProbeAt = obsUnix(item.last)
		channel.LastSuccessAt = obsUnix(item.success)
		channel.LastFailureAt = obsUnix(item.failure)
	}
	// The latest state transition is current state, so it is read without the
	// window: a channel that failed three days ago is still failed today.
	states, err := obsScan(ctx, s.DB, `SELECT e.token_id,e.protocol,COALESCE(e.outcome,''),COALESCE(e.reason,''),e.at,e.fields
		FROM observability_events e
		JOIN (SELECT token_id,protocol,MAX(id) AS id FROM observability_events WHERE kind='channel.state' GROUP BY token_id,protocol) g
		ON g.id=e.id ORDER BY e.token_id,e.protocol`, func(rows *sql.Rows) (struct {
		token    int64
		protocol string
		state    string
		reason   string
		at       int64
		fields   string
	}, error) {
		var item struct {
			token    int64
			protocol string
			state    string
			reason   string
			at       int64
			fields   string
		}
		err := rows.Scan(&item.token, &item.protocol, &item.state, &item.reason, &item.at, &item.fields)
		return item, err
	})
	if err != nil {
		return nil, err
	}
	for _, item := range states {
		channel := ensure(item.token, item.protocol)
		channel.State = item.state
		channel.Reason = item.reason
		if until := obsFieldStamp(decodeObservabilityFields(item.fields), "cooldownUntil"); until.After(now) {
			channel.CooldownUntil = until
		}
		// A state row carries the moment it was recorded; lastProbeAt stays
		// probe-only so the page can tell "the probe said so" from "we assumed so".
		if channel.LastProbeAt.IsZero() {
			channel.LastProbeAt = obsUnix(item.at)
		}
	}
	names, err := obsScan(ctx, s.DB, `SELECT id,name FROM account_tokens`, func(rows *sql.Rows) (struct {
		id   int64
		name string
	}, error) {
		var item struct {
			id   int64
			name string
		}
		err := rows.Scan(&item.id, &item.name)
		return item, err
	})
	if err != nil {
		return nil, err
	}
	tokenNames := make(map[int64]string, len(names))
	for _, item := range names {
		tokenNames[item.id] = item.name
	}
	// Real traffic is the honest source for `requests`: an event stream alone
	// cannot count what the gateway served.
	requests, err := obsScan(ctx, s.DB, `SELECT a.token_id,COUNT(*),
		COALESCE(SUM(CASE WHEN a.status='failed' THEN 1 ELSE 0 END),0)
		FROM proxy_attempts a JOIN proxy_requests r ON r.id=a.request_id
		WHERE r.started_at>=? GROUP BY a.token_id`, func(rows *sql.Rows) (struct {
		token  int64
		total  int
		failed int
	}, error) {
		var item struct {
			token  int64
			total  int
			failed int
		}
		err := rows.Scan(&item.token, &item.total, &item.failed)
		return item, err
	}, obsRequestStamp(since))
	if err != nil {
		// proxy_requests is optional for this view: a database without gateway
		// history still renders channel health.
		if !obsTableMissing(err) {
			return nil, err
		}
	}
	requestCounts := make(map[int64][2]int, len(requests))
	for _, item := range requests {
		requestCounts[item.token] = [2]int{item.total, item.failed}
	}
	budget, err := s.ObservabilityBudget(ctx, now)
	if err != nil {
		return nil, err
	}
	budgetItems := make(map[int64]ObservabilityBudgetItem, len(budget.Items))
	for _, item := range budget.Items {
		budgetItems[item.TokenID] = item
	}
	out := make([]ObservabilityChannel, 0, len(order))
	for _, k := range order {
		channel := channels[k]
		channel.TokenName = tokenNames[channel.TokenID]
		if counts, ok := requestCounts[channel.TokenID]; ok {
			channel.RequestsTotal, channel.RequestsFailed = counts[0], counts[1]
		}
		if item, ok := budgetItems[channel.TokenID]; ok {
			channel.BudgetUsed, channel.BudgetLimit = item.Used, item.Limit
		}
		out = append(out, *channel)
	}
	return out, nil
}

// obsTableMissing reports whether an error means "this database never had that
// table" (the API degrades to an empty view instead of a 500). Only the precise
// message is accepted: a generic SQLITE_ERROR must still surface, because a real
// query bug must not look like an empty page.
func obsTableMissing(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "no such table")
}

func obsUnix(v int64) time.Time {
	if v <= 0 {
		return time.Time{}
	}
	return time.Unix(v, 0)
}

// obsRequestStamp renders a moment the way proxy_requests.started_at stores it
// (canonicalRequestTime), so a string comparison is a date comparison. It must
// stay UTC: this is a storage form compared byte-wise against started_at, not an
// operator-facing string (those go through bizclock.Stamp).
func obsRequestStamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

// obsFieldStamp reads an RFC3339 timestamp out of an extension blob.
func obsFieldStamp(fields map[string]any, key string) time.Time {
	raw, ok := fields[key].(string)
	if !ok || raw == "" {
		return time.Time{}
	}
	stamp, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return stamp
}

// obsFieldInt reads an integer out of an extension blob (JSON numbers decode as
// float64, and a producer may also have written a JSON string).
func obsFieldInt(fields map[string]any, key string) int64 {
	switch value := fields[key].(type) {
	case float64:
		return int64(value)
	case int64:
		return value
	case int:
		return int64(value)
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return n
		}
	case string:
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			return n
		}
	}
	return 0
}

func obsFieldStrings(fields map[string]any, key string) []string {
	raw, ok := fields[key].([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// ObservabilityTimeline returns the migrations, probes and degradations of one
// (key, protocol) inside the window (§4.4).
func (s *Store) ObservabilityTimeline(ctx context.Context, tokenID int64, protocol string, since, now time.Time) (ObservabilityTimeline, error) {
	timeline := ObservabilityTimeline{
		Transitions:  []ObservabilityTransition{},
		Probes:       []ObservabilityEvent{},
		Degradations: []ObservabilityEvent{},
	}
	if err := s.EnsureObservabilitySchema(ctx); err != nil {
		return timeline, err
	}
	states, err := obsScan(ctx, s.DB, `SELECT `+observabilityEventColumns+` FROM observability_events
		WHERE kind='channel.state' AND token_id=? AND protocol=? AND at>=? AND at<=? ORDER BY at ASC,id ASC`,
		scanObservabilityEvent, tokenID, protocol, since.Unix(), now.Unix())
	if err != nil {
		return timeline, err
	}
	// `from` is the state the channel left. A producer that recorded it in its own
	// snapshot wins; otherwise the previous transition of the same channel is the
	// only honest answer, and the first one starts from "unknown".
	previous := "unknown"
	for _, event := range states {
		from := previous
		if recorded, ok := event.Fields["from"].(string); ok && recorded != "" {
			from = recorded
		}
		transition := ObservabilityTransition{
			At:     event.At,
			From:   from,
			To:     event.Outcome,
			Reason: event.Reason,
		}
		if until := obsFieldStamp(event.Fields, "cooldownUntil"); !until.IsZero() {
			transition.CooldownUntil = until
		}
		timeline.Transitions = append(timeline.Transitions, transition)
		previous = event.Outcome
	}
	if timeline.Probes, err = obsScan(ctx, s.DB, `SELECT `+observabilityEventColumns+` FROM observability_events
		WHERE kind='probe.result' AND token_id=? AND protocol=? AND at>=? AND at<=? ORDER BY at ASC,id ASC`,
		scanObservabilityEvent, tokenID, protocol, since.Unix(), now.Unix()); err != nil {
		return timeline, err
	}
	// A capability block or a stripped retry may not carry a protocol (it can be
	// an account-level fact), so the empty protocol is included rather than
	// silently dropping the degradation the operator is looking for.
	if timeline.Degradations, err = obsScan(ctx, s.DB, `SELECT `+observabilityEventColumns+` FROM observability_events
		WHERE kind IN ('degrade.retry','capability.block') AND token_id=? AND (protocol=? OR protocol='')
		AND at>=? AND at<=? ORDER BY at ASC,id ASC`,
		scanObservabilityEvent, tokenID, protocol, since.Unix(), now.Unix()); err != nil {
		return timeline, err
	}
	return timeline, nil
}

// ObservabilityBudget returns every key's probe budget for the business day of now
// (§4.5).
//
// `used` is the scheduler's own counter — SUM(request_count) over
// model_pool_visits for the kinds ReservePoolWork counts — so the page and the
// probe loop can never disagree about how much of the day is spent. `limit` is
// probeSafetyLimit, the same valve admitProbe applies. `byTrigger` and `tokens`
// are projections of probe.result events (that is where a trigger is recorded),
// and `rejected` counts budget.reject events.
func (s *Store) ObservabilityBudget(ctx context.Context, now time.Time) (ObservabilityBudget, error) {
	dayStart := bizclock.DayStart(now)
	budget := ObservabilityBudget{Day: dayStart, Items: []ObservabilityBudgetItem{}}
	if err := s.EnsureObservabilitySchema(ctx); err != nil {
		return budget, err
	}
	type tokenRow struct {
		id     int64
		name   string
		config string
		models int
	}
	rows, err := obsScan(ctx, s.DB, `SELECT t.id,COALESCE(t.name,''),COALESCE(c.config,''),
		(SELECT COUNT(*) FROM token_models m WHERE m.token_id=t.id AND m.available=1 AND m.enabled=1 AND m.manual_disabled=0)
		FROM account_tokens t LEFT JOIN model_pool_config c ON c.token_id=t.id ORDER BY t.id`, func(rows *sql.Rows) (tokenRow, error) {
		var item tokenRow
		err := rows.Scan(&item.id, &item.name, &item.config, &item.models)
		return item, err
	})
	if err != nil {
		if !obsTableMissing(err) {
			return budget, err
		}
		return budget, nil
	}
	used, err := obsScan(ctx, s.DB, `SELECT token_id,COALESCE(SUM(request_count),0) FROM model_pool_visits
		WHERE kind IN ('probe','revalidation','recovery','manual','first_probe') AND at>=? GROUP BY token_id`,
		func(rows *sql.Rows) (struct {
			token int64
			used  int
		}, error) {
			var item struct {
				token int64
				used  int
			}
			err := rows.Scan(&item.token, &item.used)
			return item, err
		}, dayStart.Unix())
	if err != nil {
		if !obsTableMissing(err) {
			return budget, err
		}
		used = nil
	}
	usedByToken := make(map[int64]int, len(used))
	for _, item := range used {
		usedByToken[item.token] = item.used
	}
	triggers, err := obsScan(ctx, s.DB, `SELECT token_id,trigger,COUNT(*),
		COALESCE(SUM(tokens_in+tokens_out),0)
		FROM observability_events WHERE kind='probe.result' AND at>=? AND trigger<>'' GROUP BY token_id,trigger`,
		func(rows *sql.Rows) (struct {
			token   int64
			trigger string
			count   int
			tokens  int64
		}, error) {
			var item struct {
				token   int64
				trigger string
				count   int
				tokens  int64
			}
			err := rows.Scan(&item.token, &item.trigger, &item.count, &item.tokens)
			return item, err
		}, dayStart.Unix())
	if err != nil {
		return budget, err
	}
	byTrigger := map[int64]map[string]int{}
	tokens := map[int64]int64{}
	for _, item := range triggers {
		if byTrigger[item.token] == nil {
			byTrigger[item.token] = map[string]int{}
		}
		byTrigger[item.token][item.trigger] += item.count
		tokens[item.token] += item.tokens
	}
	rejected, err := obsScan(ctx, s.DB, `SELECT token_id,COUNT(*) FROM observability_events
		WHERE kind='budget.reject' AND at>=? GROUP BY token_id`, func(rows *sql.Rows) (struct {
		token int64
		count int
	}, error) {
		var item struct {
			token int64
			count int
		}
		err := rows.Scan(&item.token, &item.count)
		return item, err
	}, dayStart.Unix())
	if err != nil {
		return budget, err
	}
	rejectedByToken := make(map[int64]int, len(rejected))
	for _, item := range rejected {
		rejectedByToken[item.token] = item.count
	}
	for _, token := range rows {
		config := domain.ModelPoolConfig{}
		if token.config != "" {
			if err := json.Unmarshal([]byte(token.config), &config); err != nil {
				config = domain.ModelPoolConfig{}
			}
		}
		normalizePoolConfig(&config)
		item := ObservabilityBudgetItem{
			TokenID:   token.id,
			Used:      usedByToken[token.id],
			Limit:     probeSafetyLimit(config, token.models),
			ByTrigger: byTrigger[token.id],
			Tokens:    tokens[token.id],
			Rejected:  rejectedByToken[token.id],
		}
		if item.ByTrigger == nil {
			item.ByTrigger = map[string]int{}
		}
		budget.Items = append(budget.Items, item)
	}
	if budget.Paused, budget.PausedAt, err = s.observabilityBudgetPause(ctx, dayStart); err != nil {
		return budget, err
	}
	return budget, nil
}

// observabilityBudgetPause derives the pause flag from the event stream: the
// latest budget.pause / budget.resume of the day decides. A manual reset writes a
// budget.resume row, so the page clears itself without a second flag to keep.
func (s *Store) observabilityBudgetPause(ctx context.Context, dayStart time.Time) (bool, time.Time, error) {
	var kind string
	var at int64
	err := s.DB.QueryRowContext(ctx, `SELECT kind,at FROM observability_events
		WHERE kind IN ('budget.pause','budget.resume') AND at>=? ORDER BY at DESC,id DESC LIMIT 1`, dayStart.Unix()).Scan(&kind, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, err
	}
	if kind != "budget.pause" {
		return false, time.Time{}, nil
	}
	return true, obsUnix(at), nil
}

// ResetObservabilityBudget clears today's probe budget.
//
// W2 owns the probe scheduler, so this implementation stays on the data the
// scheduler already reads: deleting today's budget-counted model_pool_visits is
// what makes the next ReservePoolWork see a fresh day. It is the whole point of
// the button — a marker the scheduler ignored would report a reset that never
// happened. The trade-off (today's per-minute origin rate also forgets those
// visits, and the day's probe history for that key is gone) is documented in the
// W3 report. Observability events are never deleted here.
func (s *Store) ResetObservabilityBudget(ctx context.Context, day time.Time, tokenID int64) (int64, error) {
	dayStart := bizclock.DayStart(day)
	query := `DELETE FROM model_pool_visits WHERE at>=? AND kind IN ('probe','revalidation','recovery','manual','first_probe')`
	args := []any{dayStart.Unix()}
	if tokenID > 0 {
		query += ` AND token_id=?`
		args = append(args, tokenID)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		if obsTableMissing(err) {
			return 0, nil
		}
		return 0, err
	}
	n, _ := res.RowsAffected()
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	// 只删账本不清暂停标记，调度器会继续认为"今天已暂停"，重置按钮就变成只改
	// 页面不改行为。这里顺手清掉进程内的暂停标记（不清就会一直等下一个零点）。
	if tokenID > 0 {
		clearProbeBudgetPaused(tokenID)
	} else if rows, qerr := s.DB.QueryContext(ctx, `SELECT token_id FROM model_pool_config`); qerr == nil {
		ids := make([]int64, 0, 16)
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		for _, id := range ids {
			clearProbeBudgetPaused(id)
		}
	}
	return n, nil
}

// ObservabilityTrace assembles the decision chain of one request (§4.6).
//
// Three sources, in order of authority: the gate.decision event (candidates and
// the decision itself), the persisted request/attempt rows (what really ran), and
// the degrade.retry events (which capability was stripped). A request that only
// exists in the gateway log still gets its attempts instead of a 404.
func (s *Store) ObservabilityTrace(ctx context.Context, requestID string) (ObservabilityTrace, error) {
	trace := ObservabilityTrace{
		RequestID:    requestID,
		Candidates:   json.RawMessage("[]"),
		Attempts:     []ObservabilityAttempt{},
		Degradations: []ObservabilityDegradation{},
	}
	if err := s.EnsureObservabilitySchema(ctx); err != nil {
		return trace, err
	}
	var fields string
	err := s.DB.QueryRowContext(ctx, `SELECT model,protocol,outcome,fields FROM observability_events
		WHERE kind='gate.decision' AND request_id=? ORDER BY id DESC LIMIT 1`, requestID).
		Scan(&trace.Model, &trace.Protocol, &trace.Outcome, &fields)
	switch {
	case err == nil:
		trace.Found = true
		decoded := decodeObservabilityFields(fields)
		trace.RouteID = obsFieldInt(decoded, "routeId")
		if candidates, ok := decoded["candidates"]; ok {
			if raw, marshalErr := json.Marshal(candidates); marshalErr == nil {
				trace.Candidates = raw
			}
		}
	case !errors.Is(err, sql.ErrNoRows):
		return trace, err
	}
	// The gateway's own row fills the gaps: a request without a gate.decision
	// event (decided before W1 landed, or an event lost to a full queue) must
	// still show its attempts.
	var routeID int64
	var status, data string
	err = s.DB.QueryRowContext(ctx, `SELECT route_id,status,data FROM proxy_requests WHERE id=?`, requestID).Scan(&routeID, &status, &data)
	switch {
	case err == nil:
		trace.Found = true
		if trace.RouteID == 0 {
			trace.RouteID = routeID
		}
		var request struct {
			RouteID  int64  `json:"routeId"`
			Model    string `json:"model"`
			Protocol string `json:"protocol"`
		}
		if json.Unmarshal([]byte(data), &request) == nil {
			if trace.RouteID == 0 && request.RouteID != 0 {
				trace.RouteID = request.RouteID
			}
			if trace.Model == "" {
				trace.Model = request.Model
			}
			if trace.Protocol == "" {
				trace.Protocol = request.Protocol
			}
		}
		// The status column is the request's own verdict; the JSON copy is a
		// snapshot and may legitimately omit it.
		if trace.Outcome == "" {
			trace.Outcome = status
		}
	case !errors.Is(err, sql.ErrNoRows) && !obsTableMissing(err):
		return trace, err
	}
	attempts, err := obsScan(ctx, s.DB, `SELECT sequence,token_id,channel_id,status,data FROM proxy_attempts
		WHERE request_id=? ORDER BY sequence`, func(rows *sql.Rows) (ObservabilityAttempt, error) {
		var attempt ObservabilityAttempt
		var raw string
		if err := rows.Scan(&attempt.Sequence, &attempt.TokenID, &attempt.ChannelID, &attempt.Status, &raw); err != nil {
			return attempt, err
		}
		var detail struct {
			HTTPStatus        int    `json:"httpStatus"`
			DurationMs        int64  `json:"durationMs"`
			UpstreamRequestID string `json:"upstreamRequestId"`
		}
		if json.Unmarshal([]byte(raw), &detail) == nil {
			attempt.HTTPStatus = detail.HTTPStatus
			attempt.DurationMs = detail.DurationMs
			attempt.UpstreamID = detail.UpstreamRequestID
		}
		return attempt, nil
	}, requestID)
	if err != nil && !obsTableMissing(err) {
		return trace, err
	}
	if len(attempts) > 0 {
		trace.Attempts = attempts
	}
	degradations, err := obsScan(ctx, s.DB, `SELECT outcome,fields FROM observability_events
		WHERE kind='degrade.retry' AND request_id=? ORDER BY id`, func(rows *sql.Rows) (ObservabilityDegradation, error) {
		var degradation ObservabilityDegradation
		var raw string
		if err := rows.Scan(&degradation.Outcome, &raw); err != nil {
			return degradation, err
		}
		fields := decodeObservabilityFields(raw)
		degradation.Attempt = int(obsFieldInt(fields, "attempt"))
		if capability, ok := fields["capability"].(string); ok {
			degradation.Capability = capability
		}
		degradation.Dropped = obsFieldStrings(fields, "dropped")
		return degradation, nil
	}, requestID)
	if err != nil {
		return trace, err
	}
	if len(degradations) > 0 {
		trace.Degradations = degradations
	}
	return trace, nil
}
