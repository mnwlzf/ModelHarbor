package persistence

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

func observabilityStore(t *testing.T) (*Store, int64) {
	t.Helper()
	vault, _ := secure.New(make([]byte, 32))
	store, err := Open(filepath.Join(t.TempDir(), "observability.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "sub", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "acct", Enabled: true}, "")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "key", "sk-upstream", true)
	require.NoError(t, err)
	require.NoError(t, store.EnableKeyProbing(ctx, token))
	return store, token
}

// 契约 §3 的表与索引是冻结的：列名、默认值、索引名逐字断言，避免"顺手改一下"
// 让读侧 SQL 或前端契约悄悄漂移。
func TestObservabilitySchemaMatchesContract(t *testing.T) {
	store, _ := observabilityStore(t)
	ctx := context.Background()
	require.NoError(t, store.EnsureObservabilitySchema(ctx))
	columns := map[string]string{
		"id": "INTEGER", "at": "INTEGER", "kind": "TEXT", "token_id": "INTEGER", "protocol": "TEXT",
		"model": "TEXT", "request_id": "TEXT", "outcome": "TEXT", "reason": "TEXT", "trigger": "TEXT",
		"http_status": "INTEGER", "duration_ms": "INTEGER", "tokens_in": "INTEGER", "tokens_out": "INTEGER",
		"fields": "TEXT",
	}
	rows, err := store.DB.Query(`PRAGMA table_info(observability_events)`)
	require.NoError(t, err)
	found := map[string]string{}
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, kind string
		var fallback any
		require.NoError(t, rows.Scan(&cid, &name, &kind, &notNull, &fallback, &primaryKey))
		found[name] = kind
	}
	rows.Close()
	require.Equal(t, columns, found, "observability_events columns")

	for _, index := range []string{"idx_obs_kind_at", "idx_obs_token_at", "idx_obs_request"} {
		var count int
		require.NoError(t, store.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, index).Scan(&count))
		require.EqualValues(t, 1, count, index)
	}
	// Re-running the DDL must be free (the maintenance loop and every handler may
	// call it on any cheap path).
	require.NoError(t, store.EnsureObservabilitySchema(ctx))
	var count int
	require.NoError(t, store.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name LIKE 'idx_obs%'`).Scan(&count))
	require.EqualValues(t, 3, count)
}

func seedObservabilityEvents(t *testing.T, store *Store, events ...ObservabilityEvent) []ObservabilityEvent {
	t.Helper()
	require.NoError(t, store.InsertObservabilityEvents(context.Background(), events))
	items, _, err := store.ObservabilityEventPage(context.Background(), ObservabilityEventFilter{Limit: 100})
	require.NoError(t, err)
	return items
}

// 契约 §4.2：筛选（kind / tokenId / outcome / requestId / from-to）与游标分页。
func TestObservabilityEventPageFiltersAndCursor(t *testing.T) {
	store, token := observabilityStore(t)
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	seedObservabilityEvents(t, store,
		ObservabilityEvent{At: base, Kind: "probe.result", TokenID: token, Protocol: "chat", Model: "m1", Outcome: "healthy", Trigger: "cold_warm"},
		ObservabilityEvent{At: base.Add(time.Minute), Kind: "probe.result", TokenID: token + 1, Protocol: "chat", Model: "m2", Outcome: "failed", Reason: "upstream_auth_rejected", Trigger: "recovery"},
		ObservabilityEvent{At: base.Add(2 * time.Minute), Kind: "gate.decision", TokenID: token, RequestID: "req_1", Outcome: "chosen"},
		ObservabilityEvent{At: base.Add(3 * time.Minute), Kind: "degrade.retry", TokenID: token, RequestID: "req_1", Outcome: "success", Reason: "web_search_unsupported"},
	)
	ctx := context.Background()

	all, next, err := store.ObservabilityEventPage(ctx, ObservabilityEventFilter{Limit: 100})
	require.NoError(t, err)
	require.EqualValues(t, 4, len(all))
	require.Equal(t, "", next, "a complete page has no cursor")
	require.EqualValues(t, base.Add(3*time.Minute).Unix(), all[0].At.Unix(), "newest first")

	// Cursor: two pages of two, second page never repeats the first.
	first, cursor, err := store.ObservabilityEventPage(ctx, ObservabilityEventFilter{Limit: 2})
	require.NoError(t, err)
	require.EqualValues(t, 2, len(first))
	require.NotEmpty(t, cursor)
	require.Equal(t, first[1].ID-1, mustParseInt64(t, cursor), "cursor is the id just above the next page")
	second, cursor2, err := store.ObservabilityEventPage(ctx, ObservabilityEventFilter{Limit: 2, Cursor: mustParseInt64(t, cursor)})
	require.NoError(t, err)
	require.EqualValues(t, 2, len(second))
	require.Equal(t, "", cursor2)
	require.Less(t, second[0].ID, first[1].ID, "second page must not repeat the first")

	byKind, _, err := store.ObservabilityEventPage(ctx, ObservabilityEventFilter{Kind: "probe.result", Limit: 100})
	require.NoError(t, err)
	require.EqualValues(t, 2, len(byKind))
	for _, item := range byKind {
		require.Equal(t, "probe.result", item.Kind)
	}
	byToken, _, err := store.ObservabilityEventPage(ctx, ObservabilityEventFilter{TokenID: token + 1, Limit: 100})
	require.NoError(t, err)
	require.EqualValues(t, 1, len(byToken))
	require.Equal(t, "failed", byToken[0].Outcome)
	byOutcome, _, err := store.ObservabilityEventPage(ctx, ObservabilityEventFilter{Outcome: "success", Limit: 100})
	require.NoError(t, err)
	require.EqualValues(t, 1, len(byOutcome))
	byRequest, _, err := store.ObservabilityEventPage(ctx, ObservabilityEventFilter{RequestID: "req_1", Limit: 100})
	require.NoError(t, err)
	require.EqualValues(t, 2, len(byRequest))
	window, _, err := store.ObservabilityEventPage(ctx, ObservabilityEventFilter{From: base.Add(time.Minute), To: base.Add(2 * time.Minute), Limit: 100})
	require.NoError(t, err)
	require.EqualValues(t, 2, len(window))
	require.EqualValues(t, base.Add(2*time.Minute).Unix(), window[0].At.Unix())
}

func mustParseInt64(t *testing.T, raw string) int64 {
	t.Helper()
	value, err := strconv.ParseInt(raw, 10, 64)
	require.NoError(t, err)
	return value
}

// 契约 §3：默认 7 天保留期，8 天前的行必须被清理，且清理只删过期行。
func TestObservabilityRetentionDeletesExpiredRows(t *testing.T) {
	t.Setenv(ObsRetentionEnv, "168")
	store, token := observabilityStore(t)
	now := time.Now()
	old := ObservabilityEvent{At: now.Add(-8 * 24 * time.Hour), Kind: "probe.result", TokenID: token, Outcome: "healthy"}
	fresh := ObservabilityEvent{At: now.Add(-time.Hour), Kind: "probe.result", TokenID: token, Outcome: "healthy"}
	seedObservabilityEvents(t, store, old, fresh)

	deleted, err := store.PruneObservabilityEvents(context.Background(), now)
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted, "only the expired row goes")

	var count int64
	require.NoError(t, store.DB.QueryRow(`SELECT COUNT(*) FROM observability_events`).Scan(&count))
	require.EqualValues(t, 1, count)
	var at int64
	require.NoError(t, store.DB.QueryRow(`SELECT at FROM observability_events`).Scan(&at))
	require.Equal(t, fresh.At.Unix(), at, "the fresh row survives")
}

// 保留期可被环境变量覆盖；非法值回落到默认 7 天（不能因为一个笔误把表清空）。
func TestObservabilityRetentionPolicy(t *testing.T) {
	t.Setenv(ObsRetentionEnv, "48")
	require.EqualValues(t, 48, ObservabilityRetentionHours())
	t.Setenv(ObsRetentionEnv, "not-a-number")
	require.EqualValues(t, ObsDefaultRetentionHours, ObservabilityRetentionHours())
	t.Setenv(ObsRetentionEnv, "-1")
	require.EqualValues(t, ObsDefaultRetentionHours, ObservabilityRetentionHours())
	t.Setenv(ObsRetentionEnv, "")
	require.EqualValues(t, ObsDefaultRetentionHours, ObservabilityRetentionHours())
}

// 契约 §3：行数上限 50 万，超出按 at 升序删。上限是参数，测试不必造 50 万行。
func TestObservabilityRowCapDropsOldest(t *testing.T) {
	store, token := observabilityStore(t)
	base := time.Now().Add(-time.Hour)
	seedObservabilityEvents(t, store,
		ObservabilityEvent{At: base, Kind: "probe.result", TokenID: token, Model: "oldest"},
		ObservabilityEvent{At: base.Add(time.Minute), Kind: "probe.result", TokenID: token, Model: "old"},
		ObservabilityEvent{At: base.Add(2 * time.Minute), Kind: "probe.result", TokenID: token, Model: "new"},
		ObservabilityEvent{At: base.Add(3 * time.Minute), Kind: "probe.result", TokenID: token, Model: "newest"},
	)
	deleted, err := store.pruneObservabilityEvents(context.Background(), time.Now(), 0, 2)
	require.NoError(t, err)
	require.EqualValues(t, 2, deleted)
	var models []string
	rows, err := store.DB.Query(`SELECT model FROM observability_events ORDER BY at`)
	require.NoError(t, err)
	for rows.Next() {
		var model string
		require.NoError(t, rows.Scan(&model))
		models = append(models, model)
	}
	rows.Close()
	require.Equal(t, []string{"new", "newest"}, models, "the oldest rows by at are dropped")
}

// 预算读的是调度器自己的计数器（model_pool_visits），重置也只清这份计数：
// 观测事件（审计）永远不动。
func TestObservabilityBudgetCountsAndResetsToday(t *testing.T) {
	store, token := observabilityStore(t)
	ctx := context.Background()
	now := time.Now()
	dayStart := bizclock.DayStart(now)
	_, err := store.DB.Exec(`INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,'probe',1)`, token, "https://example.test", now.Unix())
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,'recovery',1)`, token, "https://example.test", now.Unix())
	require.NoError(t, err)
	// Yesterday's visit must not count against today.
	_, err = store.DB.Exec(`INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,'probe',1)`, token, "https://example.test", dayStart.Unix()-3600)
	require.NoError(t, err)
	seedObservabilityEvents(t, store,
		ObservabilityEvent{At: now, Kind: "probe.result", TokenID: token, Outcome: "healthy", Trigger: "cold_warm", TokensIn: 100, TokensOut: 20},
		ObservabilityEvent{At: now, Kind: "probe.result", TokenID: token, Outcome: "healthy", Trigger: "cold_warm"},
		ObservabilityEvent{At: now, Kind: "budget.reject", TokenID: token, Outcome: "rejected", Reason: "daily"},
	)

	budget, err := store.ObservabilityBudget(ctx, now)
	require.NoError(t, err)
	require.Equal(t, dayStart.Format("2006-01-02"), budget.Day.Format("2006-01-02"))
	require.EqualValues(t, 1, len(budget.Items))
	item := budget.Items[0]
	require.EqualValues(t, token, item.TokenID)
	require.EqualValues(t, 2, item.Used, "today's probe + recovery visits")
	require.EqualValues(t, domain.MinProbeDailySafetyLimit, item.Limit, "the safety valve is the contract's 48")
	require.EqualValues(t, 2, item.ByTrigger["cold_warm"])
	require.EqualValues(t, 120, item.Tokens)
	require.EqualValues(t, 1, item.Rejected)

	reset, err := store.ResetObservabilityBudget(ctx, now, token)
	require.NoError(t, err)
	require.EqualValues(t, 2, reset, "today's budgeted visits only")
	budget, err = store.ObservabilityBudget(ctx, now)
	require.NoError(t, err)
	require.EqualValues(t, 0, budget.Items[0].Used, "the scheduler now sees a fresh day")
	var events int64
	require.NoError(t, store.DB.QueryRow(`SELECT COUNT(*) FROM observability_events`).Scan(&events))
	require.EqualValues(t, 3, events, "a budget reset must never delete the audit stream")
}

// 契约 §4.6：决策链 = gate.decision 的候选 + proxy_attempts 的尝试 + degrade.retry
// 的降级；三者任一缺失都不能让接口 500。
func TestObservabilityTraceJoinsDecisionAttemptsAndDegradations(t *testing.T) {
	store, token := observabilityStore(t)
	ctx := context.Background()
	key, _, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "client"})
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO proxy_requests(id,key_id,route_id,started_at,status,data) VALUES('req_x',?,3,?,'failed','{"routeId":3,"model":"deepseek-v4-pro","protocol":"chat"}')`,
		key.ID, obsRequestStamp(time.Now()))
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES('req_x',1,?,16,'succeeded','{"httpStatus":200,"durationMs":900,"upstreamRequestId":"up_1"}')`, token)
	require.NoError(t, err)
	now := time.Now()
	fields := map[string]any{
		"routeId":      3,
		"routeVersion": 512,
		"strategy":     "balanced",
		"chosen":       map[string]any{"channelId": 16, "tokenId": token},
		"candidates": []any{
			map[string]any{"channelId": 16, "tokenId": token, "eligible": true, "reason": "unknown_allowed", "state": "unknown"},
			map[string]any{"channelId": 17, "tokenId": token + 1, "eligible": false, "reason": "cooldown_active", "state": "failed", "cooldownUntil": "2026-12-07T11:40:00+08:00"},
		},
	}
	seedObservabilityEvents(t, store,
		ObservabilityEvent{At: now, Kind: "gate.decision", TokenID: token, RequestID: "req_x", Model: "deepseek-v4-pro", Protocol: "chat", Outcome: "chosen", Fields: fields},
		ObservabilityEvent{At: now, Kind: "degrade.retry", TokenID: token, RequestID: "req_x", Outcome: "success", Reason: "web_search_unsupported",
			Fields: map[string]any{"attempt": 1, "capability": "web_search", "dropped": []any{"web_search_options"}}},
	)

	trace, err := store.ObservabilityTrace(ctx, "req_x")
	require.NoError(t, err)
	require.True(t, trace.Found)
	require.EqualValues(t, 3, trace.RouteID)
	require.Equal(t, "chosen", trace.Outcome)
	require.Equal(t, "deepseek-v4-pro", trace.Model)
	require.EqualValues(t, 1, len(trace.Attempts))
	require.Equal(t, "up_1", trace.Attempts[0].UpstreamID)
	require.EqualValues(t, 900, trace.Attempts[0].DurationMs)
	require.EqualValues(t, 1, len(trace.Degradations))
	require.Equal(t, []string{"web_search_options"}, trace.Degradations[0].Dropped)
	require.Equal(t, "web_search", trace.Degradations[0].Capability)
	var candidates []map[string]any
	require.NoError(t, json.Unmarshal(trace.Candidates, &candidates))
	require.EqualValues(t, 2, len(candidates))
	require.Equal(t, "cooldown_active", candidates[1]["reason"])

	// A request known only to the gateway still yields its attempts.
	_, err = store.DB.Exec(`INSERT INTO proxy_requests(id,key_id,route_id,started_at,status,data) VALUES('req_y',?,7,?,'succeeded','{"routeId":7,"model":"m","protocol":"chat"}')`,
		key.ID, obsRequestStamp(time.Now()))
	require.NoError(t, err)
	legacy, err := store.ObservabilityTrace(ctx, "req_y")
	require.NoError(t, err)
	require.True(t, legacy.Found)
	require.EqualValues(t, 7, legacy.RouteID)
	require.Equal(t, "succeeded", legacy.Outcome)
	require.Equal(t, "[]", string(legacy.Candidates))

	missing, err := store.ObservabilityTrace(ctx, "req_missing")
	require.NoError(t, err)
	require.False(t, missing.Found)
}
