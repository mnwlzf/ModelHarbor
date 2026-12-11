package httpapi

// 形状测试：六个观测接口的 JSON 逐字段等于 docs/probe-observability.md §4。
//
// 断言方式：把响应整体解码成 map[string]any，再与"期望的完整 JSON 文档"比较。
// 期望文档里列出契约的每一个字段——少一个字段、改一个名字、多一层嵌套都会让
// 比较失败；因此这些用例同时也是"字段被不小心改名"的回归网。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
)

// obsFixture is the fixed event sample every shape assertion is derived from.
type obsFixture struct {
	at            time.Time
	token         int64
	tokenName     string
	cooldownUntil time.Time
}

// obsSeedFixture creates one key through the admin API (so the budget limit comes
// from a real pool configuration) and writes a fixed event/attempt/visit sample.
//
// The key keeps the default pool configuration, so its daily probe limit is 0
// ("不限"): the field must still be present in every payload — the page renders
// "（不限）" for it — but it is no longer the old 48 safety valve.
//
// Every event carries the same second as `at`: the observation windows and the
// UTC budget day are then inclusive by construction, and the order inside a
// payload is decided by id, which keeps the assertions deterministic at any hour.
func obsSeedFixture(t *testing.T) (http.Handler, *persistence.Store, obsFixture) {
	t.Helper()
	h, store := handler(t)
	ctx := context.Background()
	if w := post(h, "/api/v1/admin/sites", `{"name":"site","platform":"sub2api","baseUrl":"https://example.test"}`); w.Code != http.StatusCreated {
		require.EqualValues(t, http.StatusCreated, w.Code, "site: %s", w.Body.String())
	}
	if w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"account"}`); w.Code != http.StatusCreated {
		require.EqualValues(t, http.StatusCreated, w.Code, "account: %s", w.Body.String())
	}
	if w := post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"服务器密钥","apiKey":"sk-upstream"}`); w.Code != http.StatusCreated {
		require.EqualValues(t, http.StatusCreated, w.Code, "token: %s", w.Body.String())
	}
	tokens, err := store.AccountTokens(ctx, 1)
	require.NoError(t, err)
	require.EqualValues(t, 1, len(tokens))
	at := time.Unix(time.Now().Unix(), 0)
	fixture := obsFixture{at: at, token: tokens[0].ID, tokenName: tokens[0].Name, cooldownUntil: at.Add(15 * time.Minute)}

	require.NoError(t, store.InsertObservabilityEvents(ctx, []persistence.ObservabilityEvent{
		// 1: a healthy probe (trigger + duration + tokens are what §7.2 asks for).
		{At: at, Kind: observability.KindProbeResult, TokenID: fixture.token, Protocol: "chat", Model: "deepseek-v4-pro",
			Outcome: "healthy", Trigger: "cold_warm", HTTPStatus: 200, DurationMs: 812, TokensIn: 72, TokensOut: 3},
		// 2: a failed probe with an upstream reason code.
		{At: at, Kind: observability.KindProbeResult, TokenID: fixture.token, Protocol: "chat", Model: "deepseek-v4-pro",
			Outcome: "failed", Reason: "upstream_auth_rejected", Trigger: "recovery", HTTPStatus: 429, DurationMs: 500},
		// 3+4: the two migrations of §7.3 (unknown → failed → healthy).
		{At: at, Kind: observability.KindChannelState, TokenID: fixture.token, Protocol: "chat",
			Outcome: "failed", Reason: "auth_rejected",
			Fields: map[string]any{"cooldownUntil": obsStamp(fixture.cooldownUntil)}},
		{At: at, Kind: observability.KindChannelState, TokenID: fixture.token, Protocol: "chat",
			Outcome: "healthy", Reason: "recovered_probe"},
		// 5: the decision chain of req_x, with the candidate snapshot of §2.2.
		{At: at, Kind: observability.KindGateDecision, TokenID: fixture.token, Protocol: "chat", Model: "deepseek-v4-pro",
			RequestID: "req_x", Outcome: "chosen",
			Fields: map[string]any{
				"routeId":      3,
				"routeVersion": 512,
				"strategy":     "balanced",
				"chosen":       map[string]any{"channelId": 16, "tokenId": fixture.token},
				"candidates": []any{
					map[string]any{"channelId": 16, "tokenId": fixture.token, "eligible": true, "reason": "unknown_allowed", "state": "unknown"},
					map[string]any{"channelId": 17, "tokenId": fixture.token, "eligible": false, "reason": "cooldown_active", "state": "failed", "cooldownUntil": "2026-12-07T11:40:00+08:00"},
				},
			}},
		// 6: the stripped-capability retry of §7.5.
		{At: at, Kind: observability.KindDegradeRetry, TokenID: fixture.token, Protocol: "chat",
			RequestID: "req_x", Outcome: "success", Reason: "web_search_unsupported",
			Fields: map[string]any{"attempt": 1, "capability": "web_search", "dropped": []any{"web_search_options"}}},
		// 7: a capability block (no protocol: an account-level fact).
		{At: at, Kind: observability.KindCapabilityBlock, TokenID: fixture.token,
			Outcome: "blocked", Reason: "tools_unsupported",
			Fields: map[string]any{"capability": "tools"}},
		// 8: a budget rejection for the daily budget block of §4.1/§4.5.
		{At: at, Kind: observability.KindBudgetReject, TokenID: fixture.token,
			Outcome: "rejected", Reason: "daily", Trigger: "cold_warm"},
	}))

	// The scheduler's own counters: two budgeted probes today.
	for _, kind := range []string{"probe", "recovery"} {
		_, err = store.DB.Exec(`INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,?,1)`,
			fixture.token, "https://example.test", at.Unix(), kind)
		require.NoError(t, err)
	}
	// Real traffic for the channel table: four attempts, one failed.
	key, _, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "client"})
	require.NoError(t, err)
	stamp := at.UTC().Format("2006-01-02T15:04:05.000000000Z")
	for _, sample := range []struct {
		id, status string
	}{
		{"req_ch1", "succeeded"},
		{"req_ch2", "succeeded"},
		{"req_ch3", "failed"},
		{"req_x", "succeeded"},
	} {
		_, err = store.DB.Exec(`INSERT INTO proxy_requests(id,key_id,route_id,started_at,status,data) VALUES(?,?,3,?,?,?)`,
			sample.id, key.ID, stamp, sample.status, `{"routeId":3,"model":"deepseek-v4-pro","protocol":"chat"}`)
		require.NoError(t, err)
		_, err = store.DB.Exec(`INSERT INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES(?,1,?,16,?,?)`,
			sample.id, fixture.token, sample.status, `{"httpStatus":200,"durationMs":900,"upstreamRequestId":"up_1"}`)
		require.NoError(t, err)
	}
	return h, store, fixture
}

func obsCall(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := request(h, http.MethodGet, path, "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "%s: %s", path, w.Body.String())
	return w
}

// obsDocument decodes a response into the generic tree the expectations use, so
// every number is a JSON number and the comparison is field-for-field.
func obsDocument(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var document map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &document), w.Body.String())
	return document
}

func obsDocumentOf(t *testing.T, raw string) map[string]any {
	t.Helper()
	var document map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &document), raw)
	return document
}

// assertRFC3339 checks the contract's time format for real: RFC3339 with an
// explicit zone designator, the configured business zone, and the expected
// instant. The process zone must not matter — the deployment image runs without
// TZ (UTC) and a developer laptop may be anywhere.
func assertRFC3339(t *testing.T, raw string, want time.Time) {
	t.Helper()
	stamp, err := time.Parse(time.RFC3339, raw)
	require.NoError(t, err, "not RFC3339: %q", raw)
	require.True(t, stamp.Equal(want), "instant mismatch: %q vs %s", raw, want)
	wantOffset := bizclock.OffsetMinutes(want) * 60
	_, gotOffset := stamp.Zone()
	require.Equal(t, wantOffset, gotOffset, "时间必须使用业务时区: %q", raw)
	require.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:[+-]\d{2}:\d{2}|Z)$`, raw)
}

// TestObservabilityStampsUseBusinessZoneNotProcessZone pins the `at` shape on
// MODELHARBOR_BUSINESS_ZONE. The same handler is read twice with two different
// process zones: identical output is the point, because the old code rendered
// time.Local and a UTC image and a Shanghai laptop disagreed.
func TestObservabilityStampsUseBusinessZoneNotProcessZone(t *testing.T) {
	original := time.Local
	t.Cleanup(func() { time.Local = original })

	h, _, fixture := obsSeedFixture(t)
	read := func() string {
		items := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/events?kind=probe.result"))["items"].([]any)
		require.NotEmpty(t, items)
		at, ok := items[0].(map[string]any)["at"].(string)
		require.True(t, ok, "at 必须是字符串")
		return at
	}
	time.Local = time.UTC
	inUTC := read()
	time.Local = time.FixedZone("UTC+5", 5*60*60)
	inPlus5 := read()
	require.Equal(t, inUTC, inPlus5, "输出时区不得跟随进程 time.Local")
	assertRFC3339(t, inUTC, fixture.at)
	require.False(t, strings.HasSuffix(inUTC, "Z"), "默认业务时区是 Asia/Shanghai，不应输出 Z: %q", inUTC)
}

// §4.1 聚合指标：逐字段等于契约示例的形状。
func TestObservabilitySummaryShape(t *testing.T) {
	h, _, _ := obsSeedFixture(t)
	// droppedEvents is process state, so the expectation reads the same counter:
	// a hardcoded 0 would make the shape test lie once the queue really drops.
	dropped := observability.Dropped()
	want := fmt.Sprintf(`{
		"window":"24h",
		"probes":{"total":2,"healthy":1,"failed":1,"byTrigger":{"cold_warm":1,"recovery":1},"tokens":75,"avgDurationMs":656,"droppedEvents":%d},
		"gate":{"requests":1,"noCandidate":0,"degradedFallback":0,"rejectedReasons":{"cooldown_active":1}},
		"channels":{"total":1,"healthy":1,"degraded":0,"failed":0,"unknown":0},
		"budget":{"used":2,"limit":0,"rejected":1,"paused":false},
		"degrade":{"retries":1,"success":1,"blockedCapabilities":1}
	}`, dropped)
	got := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/summary?window=24h"))
	require.Equal(t, obsDocumentOf(t, want), got)
	// The echo of ?window= is what the page renders, so it must round-trip.
	require.Equal(t, "1h", obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/summary?window=1h"))["window"])
	require.Equal(t, "7d", obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/summary?window=7d"))["window"])
	require.EqualValues(t, http.StatusBadRequest, request(h, http.MethodGet, "/api/v1/admin/observability/summary?window=30d", "", true).Code)
}

// §4.2 事件流：字段名、空对象 fields、分页游标。
func TestObservabilityEventsShape(t *testing.T) {
	h, _, fixture := obsSeedFixture(t)
	at := obsStamp(fixture.at)
	want := fmt.Sprintf(`{"items":[
		{"id":2,"at":%q,"kind":"probe.result","tokenId":%d,"protocol":"chat","model":"deepseek-v4-pro",
		 "requestId":"","outcome":"failed","reason":"upstream_auth_rejected","trigger":"recovery",
		 "httpStatus":429,"durationMs":500,"tokensIn":0,"tokensOut":0,"fields":{}},
		{"id":1,"at":%q,"kind":"probe.result","tokenId":%d,"protocol":"chat","model":"deepseek-v4-pro",
		 "requestId":"","outcome":"healthy","reason":"","trigger":"cold_warm",
		 "httpStatus":200,"durationMs":812,"tokensIn":72,"tokensOut":3,"fields":{}}
	],"nextCursor":""}`, at, fixture.token, at, fixture.token)
	got := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/events?kind=probe.result"))
	require.Equal(t, obsDocumentOf(t, want), got)
	items := got["items"].([]any)
	assertRFC3339(t, items[0].(map[string]any)["at"].(string), fixture.at)

	// kind / tokenId / outcome filters all narrow the same stream.
	byToken := obsDocument(t, obsCall(t, h, fmt.Sprintf("/api/v1/admin/observability/events?tokenId=%d&outcome=failed&kind=probe.result", fixture.token)))
	require.EqualValues(t, 1, len(byToken["items"].([]any)))
	byOtherToken := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/events?tokenId=9999"))
	require.Equal(t, []any{}, byOtherToken["items"], "空结果必须是空数组而不是 null")

	// Cursor paging: two pages of two, the second never repeating the first.
	page := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/events?limit=2"))
	require.EqualValues(t, 2, len(page["items"].([]any)))
	cursor, ok := page["nextCursor"].(string)
	require.True(t, ok)
	require.NotEmpty(t, cursor)
	lastID := int64(page["items"].([]any)[1].(map[string]any)["id"].(float64))
	require.EqualValues(t, lastID-1, mustInt64(t, cursor))
	second := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/events?limit=2&cursor="+cursor))
	require.EqualValues(t, 2, len(second["items"].([]any)))
	require.NotEqual(t, page["items"].([]any)[1].(map[string]any)["id"], second["items"].([]any)[0].(map[string]any)["id"])
	require.EqualValues(t, http.StatusBadRequest, request(h, http.MethodGet, "/api/v1/admin/observability/events?cursor=abc", "", true).Code)
}

func mustInt64(t *testing.T, raw string) int64 {
	t.Helper()
	value, err := strconv.ParseInt(raw, 10, 64)
	require.NoError(t, err)
	return value
}

// §4.3 渠道健康。
func TestObservabilityChannelsShape(t *testing.T) {
	h, _, fixture := obsSeedFixture(t)
	at := obsStamp(fixture.at)
	want := fmt.Sprintf(`{"items":[{
		"tokenId":%d,"tokenName":%q,"protocol":"chat","state":"healthy",
		"cooldownUntil":"","reason":"recovered_probe",
		"lastProbeAt":%q,"lastSuccessAt":%q,"lastFailureAt":%q,
		"probes":{"total":2,"failed":1},
		"requests":{"total":4,"failed":1,"successRate":0.75},
		"budget":{"used":2,"limit":0}
	}]}`, fixture.token, fixture.tokenName, at, at, at)
	got := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/channels?window=24h"))
	require.Equal(t, obsDocumentOf(t, want), got)
	item := got["items"].([]any)[0].(map[string]any)
	assertRFC3339(t, item["lastProbeAt"].(string), fixture.at)
	require.EqualValues(t, http.StatusBadRequest, request(h, http.MethodGet, "/api/v1/admin/observability/channels?window=2h", "", true).Code)
}

// §4.4 单渠道时间线：unknown → failed → healthy 的两次迁移都在。
func TestObservabilityTimelineShape(t *testing.T) {
	h, _, fixture := obsSeedFixture(t)
	at := obsStamp(fixture.at)
	want := fmt.Sprintf(`{
		"transitions":[
			{"at":%q,"from":"unknown","to":"failed","reason":"auth_rejected","cooldownUntil":%q},
			{"at":%q,"from":"failed","to":"healthy","reason":"recovered_probe","cooldownUntil":""}
		],
		"probes":[
			{"id":1,"at":%q,"kind":"probe.result","tokenId":%d,"protocol":"chat","model":"deepseek-v4-pro",
			 "requestId":"","outcome":"healthy","reason":"","trigger":"cold_warm",
			 "httpStatus":200,"durationMs":812,"tokensIn":72,"tokensOut":3,"fields":{}},
			{"id":2,"at":%q,"kind":"probe.result","tokenId":%d,"protocol":"chat","model":"deepseek-v4-pro",
			 "requestId":"","outcome":"failed","reason":"upstream_auth_rejected","trigger":"recovery",
			 "httpStatus":429,"durationMs":500,"tokensIn":0,"tokensOut":0,"fields":{}}
		],
		"degradations":[
			{"id":6,"at":%q,"kind":"degrade.retry","tokenId":%d,"protocol":"chat","model":"",
			 "requestId":"req_x","outcome":"success","reason":"web_search_unsupported","trigger":"",
			 "httpStatus":0,"durationMs":0,"tokensIn":0,"tokensOut":0,
			 "fields":{"attempt":1,"capability":"web_search","dropped":["web_search_options"]}},
			{"id":7,"at":%q,"kind":"capability.block","tokenId":%d,"protocol":"","model":"",
			 "requestId":"","outcome":"blocked","reason":"tools_unsupported","trigger":"",
			 "httpStatus":0,"durationMs":0,"tokensIn":0,"tokensOut":0,
			 "fields":{"capability":"tools"}}
		]}`, at, obsStamp(fixture.cooldownUntil), at,
		at, fixture.token, at, fixture.token,
		at, fixture.token, at, fixture.token)
	path := fmt.Sprintf("/api/v1/admin/observability/channels/%d/chat/timeline?hours=24", fixture.token)
	got := obsDocument(t, obsCall(t, h, path))
	require.Equal(t, obsDocumentOf(t, want), got)
	require.EqualValues(t, http.StatusBadRequest,
		request(h, http.MethodGet, "/api/v1/admin/observability/channels/0/chat/timeline", "", true).Code)
}

// §4.5 预算：当日计数、按触发拆分、暂停状态与下一次重置时刻。
func TestObservabilityBudgetShape(t *testing.T) {
	h, store, fixture := obsSeedFixture(t)
	dayStart := bizclock.DayStart(fixture.at)
	want := fmt.Sprintf(`{
		"day":%q,
		"items":[{"tokenId":%d,"used":2,"limit":0,"byTrigger":{"cold_warm":1,"recovery":1},"tokens":75,"rejected":1}],
		"paused":false,"pausedAt":"","resetAt":%q
	}`, bizclock.DayKey(fixture.at), fixture.token, bizclock.Stamp(bizclock.NextDayStart(dayStart)))
	got := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/budget?day=today"))
	require.Equal(t, obsDocumentOf(t, want), got)

	// A budget.pause event turns the flag on; the admin reset clears it again and
	// zeroes the day's counters.
	pauseAt := time.Unix(time.Now().Unix(), 0)
	require.NoError(t, store.InsertObservabilityEvents(context.Background(), []persistence.ObservabilityEvent{
		{At: pauseAt, Kind: observability.KindBudgetPause, TokenID: fixture.token, Outcome: "paused", Reason: "daily_exhausted"},
	}))
	paused := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/budget?day=today"))
	require.Equal(t, true, paused["paused"])
	require.NotEmpty(t, paused["pausedAt"])
	assertRFC3339(t, paused["pausedAt"].(string), pauseAt)

	reset := post(h, "/api/v1/admin/observability/budget/reset", "")
	require.EqualValues(t, http.StatusOK, reset.Code, reset.Body.String())
	cleared := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/budget?day=today"))
	require.Equal(t, false, cleared["paused"])
	require.EqualValues(t, 0, cleared["items"].([]any)[0].(map[string]any)["used"], "重置后当日预算必须归零")
	// The audit stream is never touched by a budget reset.
	events := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/events?kind=probe.result"))
	require.EqualValues(t, 2, len(events["items"].([]any)))
}

// §4.6 单请求决策链：候选的排除原因、尝试、降级。
func TestObservabilityTraceShape(t *testing.T) {
	h, _, fixture := obsSeedFixture(t)
	want := fmt.Sprintf(`{
		"requestId":"req_x","routeId":3,"model":"deepseek-v4-pro","protocol":"chat","outcome":"chosen",
		"candidates":[
			{"channelId":16,"tokenId":%d,"eligible":true,"reason":"unknown_allowed","state":"unknown"},
			{"channelId":17,"tokenId":%d,"eligible":false,"reason":"cooldown_active","state":"failed","cooldownUntil":"2026-12-07T11:40:00+08:00"}
		],
		"attempts":[{"sequence":1,"channelId":16,"tokenId":%d,"status":"succeeded","httpStatus":200,"durationMs":900,"upstreamId":"up_1"}],
		"degradations":[{"attempt":1,"capability":"web_search","dropped":["web_search_options"],"outcome":"success"}]
	}`, fixture.token, fixture.token, fixture.token)
	got := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/requests/req_x/trace"))
	require.Equal(t, obsDocumentOf(t, want), got)

	missing := request(h, http.MethodGet, "/api/v1/admin/observability/requests/req_missing/trace", "", true)
	require.EqualValues(t, http.StatusNotFound, missing.Code)
	var problemBody map[string]any
	require.NoError(t, json.Unmarshal(missing.Body.Bytes(), &problemBody))
	require.Equal(t, "request_not_found", problemBody["error"].(map[string]any)["code"])
}

// 空数据：每个接口都必须给空数组/零值，而不是 null，也不能 500。
func TestObservabilityEmptyDatabaseReturnsEmptyShapes(t *testing.T) {
	h, _ := handler(t)
	summary := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/summary"))
	require.Equal(t, obsDocumentOf(t, fmt.Sprintf(`{
		"window":"24h",
		"probes":{"total":0,"healthy":0,"failed":0,"byTrigger":{},"tokens":0,"avgDurationMs":0,"droppedEvents":%d},
		"gate":{"requests":0,"noCandidate":0,"degradedFallback":0,"rejectedReasons":{}},
		"channels":{"total":0,"healthy":0,"degraded":0,"failed":0,"unknown":0},
		"budget":{"used":0,"limit":0,"rejected":0,"paused":false},
		"degrade":{"retries":0,"success":0,"blockedCapabilities":0}
	}`, observability.Dropped())), summary)

	require.Equal(t, obsDocumentOf(t, `{"items":[],"nextCursor":""}`), obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/events")))
	require.Equal(t, obsDocumentOf(t, `{"items":[]}`), obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/channels")))
	require.Equal(t, obsDocumentOf(t, `{"transitions":[],"probes":[],"degradations":[]}`),
		obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/channels/1/chat/timeline")))

	budget := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/budget?day=today"))
	require.Equal(t, []any{}, budget["items"])
	require.Equal(t, false, budget["paused"])
	require.Equal(t, "", budget["pausedAt"])
	require.NotEmpty(t, budget["resetAt"])

	// The read interfaces stay behind the admin bearer token.
	require.EqualValues(t, http.StatusUnauthorized, request(h, http.MethodGet, "/api/v1/admin/observability/summary", "", false).Code)
	require.EqualValues(t, http.StatusUnauthorized, request(h, http.MethodGet, "/api/v1/admin/observability/events", "", false).Code)
	require.EqualValues(t, http.StatusUnauthorized, request(h, http.MethodGet, "/api/v1/admin/observability/budget", "", false).Code)
}

// 六个读接口是只读的：重置预算只接受 POST。
func TestObservabilityRoutesAreReadOnlyExceptBudgetReset(t *testing.T) {
	h, _ := handler(t)
	for _, path := range []string{
		"/api/v1/admin/observability/summary",
		"/api/v1/admin/observability/events",
		"/api/v1/admin/observability/channels",
		"/api/v1/admin/observability/budget",
	} {
		require.EqualValues(t, http.StatusMethodNotAllowed, request(h, http.MethodPost, path, "", true).Code, path)
	}
	require.NotEqual(t, http.StatusMethodNotAllowed, request(h, http.MethodPost, "/api/v1/admin/observability/budget/reset", "", true).Code)
	require.EqualValues(t, http.StatusMethodNotAllowed, request(h, http.MethodGet, "/api/v1/admin/observability/budget/reset", "", true).Code)
}

// 既有 /probe-flow/* 接口在新增观测路由之后仍然可用（契约 §6）。
func TestProbeFlowRoutesSurviveObservabilityRoutes(t *testing.T) {
	h, _ := handler(t)
	for _, path := range []string{
		"/api/v1/admin/probe-flow/overview",
		"/api/v1/admin/probe-flow/matrix",
		"/api/v1/admin/probe-flow/timeline",
	} {
		require.EqualValues(t, http.StatusOK, request(h, http.MethodGet, path, "", true).Code, path)
	}
}

// 丢弃计数必须从 /summary 可见：观测流自己出问题时，页面要能看出来，而不是
// 安静地少一半事件（契约 §2.1）。
func TestObservabilitySummaryExposesDroppedEvents(t *testing.T) {
	h, _ := handler(t)
	release := make(chan struct{})
	// Park the writer so the queue fills up; Emit must drop instead of blocking.
	observability.Register(&blockingSink{release: release})
	before := observability.Dropped()
	for i := 0; i < 4096; i++ {
		observability.Emit(context.Background(), observability.Event{Kind: observability.KindProbeResult, TokenID: 1, Outcome: "healthy"})
	}
	require.Greater(t, observability.Dropped(), before, "full queue must be counted")
	close(release)

	summary := obsDocument(t, obsCall(t, h, "/api/v1/admin/observability/summary"))
	dropped := summary["probes"].(map[string]any)["droppedEvents"].(float64)
	require.GreaterOrEqual(t, dropped, float64(before+1), "summary must expose the drop counter")
}

type blockingSink struct {
	release chan struct{}
	once    sync.Once
}

func (s *blockingSink) WriteBatch(ctx context.Context, events []observability.Event) error {
	s.once.Do(func() { <-s.release })
	return nil
}
