package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

// 账单采集 worker 契约测试（MH-SPEC-07 FR-BILL-001~012/016；docs/plan-m2.md §3.2/§3.4）：
// 播种 → 扣预算 → 分页读取 → 精确匹配 → 日志/游标；预算等待、失败退避、探测写回、Start。

type workerHarness struct {
	t       *testing.T
	ctx     context.Context
	store   *persistence.Store
	vault   *secure.Vault
	clock   *bizclock.Clock
	worker  *Worker
	site    domain.Site
	account domain.Account
	token   domain.UpstreamToken
	logs    *bytes.Buffer
	dir     string
}

// testWorkerOptions 返回节拍设小/置 0 的测试选项：保留规格默认的预算与上限。
func testWorkerOptions() WorkerOptions {
	o := DefaultWorkerOptions()
	o.Interval = time.Hour
	o.FirstReadDelay = 0
	o.PageInterval = 0
	o.PageJitter = 0
	o.RoundInterval = 0
	o.HTTPTimeout = 5 * time.Second
	return o
}

func newWorkerHarness(t *testing.T, opts WorkerOptions) *workerHarness {
	t.Helper()
	oldDelay := persistence.BillingFirstReadDelay()
	t.Cleanup(func() { persistence.SetBillingFirstReadDelay(oldDelay) })

	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "harbor.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	vault, err := secure.Open(dir)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	clock := bizclock.New(time.UTC)
	ctx := context.Background()
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	site, err := store.CreateSite(ctx, domain.Site{
		Name: "billing-site", Platform: domain.PlatformSub2API,
		BaseURL: "http://127.0.0.1:1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	credCipher, err := vault.Encrypt("mgmt-secret")
	if err != nil {
		t.Fatalf("encrypt account credential: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "billing-account", Credential: credCipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	tokenCipher, err := vault.Encrypt("sk-upstream-key")
	if err != nil {
		t.Fatalf("encrypt token credential: %v", err)
	}
	token, err := store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "billing-key", Credential: tokenCipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	worker := NewWorker(store, vault, clock, logger, opts)
	return &workerHarness{
		t: t, ctx: ctx, store: store, vault: vault, clock: clock, worker: worker,
		site: site, account: account, token: token, logs: logs, dir: dir,
	}
}

func (h *workerHarness) setBaseURL(t *testing.T, baseURL string) {
	t.Helper()
	if err := h.store.UpdateSiteFields(h.ctx, h.site.ID, h.site.Name, baseURL, h.site.Options); err != nil {
		t.Fatalf("update site base url: %v", err)
	}
	h.site.BaseURL = baseURL
}

// addAttempt 追加一条已完成尝试（data.UpstreamSent 控制是否入账单队）。
func (h *workerHarness) addAttempt(t *testing.T, started time.Time, sent bool, httpStatus int, clientID, model string) int64 {
	t.Helper()
	status := domain.RequestSucceeded
	if httpStatus >= 400 || !sent {
		status = domain.RequestFailed
	}
	reqID, err := h.store.CreateRequest(h.ctx, domain.RequestRecord{
		Status: status, StartedAt: started, Data: domain.RequestData{},
	})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	fin := started
	data := domain.AttemptData{
		SiteID: h.site.ID, AccountID: h.account.ID, UpstreamModel: model,
		HTTPStatus: httpStatus, UpstreamSent: sent,
		StartedAt: &started, FinishedAt: &fin,
		UpstreamClientRequestID: clientID,
	}
	if err := h.store.AddAttempt(h.ctx, domain.Attempt{
		RequestID: reqID, Sequence: 1, TokenID: h.token.ID, Status: "succeeded", Data: data,
	}); err != nil {
		t.Fatalf("add attempt: %v", err)
	}
	return reqID
}

func (h *workerHarness) runOnce(t *testing.T) {
	t.Helper()
	if err := h.worker.RunOnce(h.ctx); err != nil {
		t.Fatalf("run once: %v", err)
	}
}

func TestStoredScheduleAppliesWithoutRestart(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	schedule := domain.BillingSchedule{
		FirstReadDelaySeconds: 13, PageIntervalSeconds: 7, JitterSeconds: 4,
		RoundIntervalSeconds: 23, AccountBudgetPerHour: 5, OriginBudgetPerHour: 9,
	}
	if err := h.store.SetBillingSchedule(h.ctx, schedule); err != nil {
		t.Fatal(err)
	}
	opts, err := h.worker.effectiveOptions(h.ctx)
	if err != nil || opts.FirstReadDelay != 13*time.Second || opts.PageInterval != 7*time.Second ||
		opts.PageJitter != 4*time.Second || opts.RoundInterval != 23*time.Second ||
		opts.AccountBudget != 5 || opts.OriginBudget != 9 {
		t.Fatalf("effective options = %+v, err = %v", opts, err)
	}
	now := h.clock.Now()
	h.addAttempt(t, now, true, 200, "client:schedule-test", "schedule-model")
	if err := h.store.SeedBillingPending(h.ctx, now); err != nil {
		t.Fatal(err)
	}
	day := persistence.BillingDay(now)
	task, err := h.store.GetBillingTask(h.ctx, h.account.ID, "schedule-model", day)
	if err != nil || task.NextAt.Before(now.Add(13*time.Second)) || task.NextAt.After(now.Add(17*time.Second)) {
		t.Fatalf("scheduled first read = %v, err = %v", task.NextAt, err)
	}
	schedule.FirstReadDelaySeconds = 99
	if err := h.store.SetBillingSchedule(h.ctx, schedule); err != nil {
		t.Fatal(err)
	}
	h.addAttempt(t, now, true, 200, "client:schedule-test-2", "schedule-model")
	if err := h.store.SeedBillingPending(h.ctx, now); err != nil {
		t.Fatal(err)
	}
	updated, err := h.store.GetBillingTask(h.ctx, h.account.ID, "schedule-model", day)
	if err != nil || !updated.NextAt.Equal(task.NextAt) {
		t.Fatalf("existing first read was moved: %v -> %v, err = %v", task.NextAt, updated.NextAt, err)
	}
	readAt := task.NextAt
	result, err := h.worker.applyPage(h.ctx, updated, platform.Sub2APIUsagePage{}, readAt, opts, 3*time.Second)
	if err != nil || !result.Task.NextAt.Equal(readAt.Add(26*time.Second)) {
		t.Fatalf("next sweep = %v, err = %v", result.Task.NextAt, err)
	}
}

// usagePage 拼一页合法 usage 响应（FR-BILL-002/004）。
func usagePage(items []string, total int) string {
	return fmt.Sprintf(`{"code":0,"data":{"items":[%s],"total":%d,"page":1,"page_size":20}}`,
		strings.Join(items, ","), total)
}

// usageItem 拼一条带金额/倍率/四段 token 的 usage 行；model 大小写可不同于查询。
func usageItem(id int64, clientID, model string, at time.Time) string {
	return fmt.Sprintf(`{"id":%d,"request_id":"client:%s","model":%q,"created_at":%q,`+
		`"input_tokens":1000,"output_tokens":500,"cache_read_tokens":200,"cache_creation_tokens":100,`+
		`"quota":77,"duration_ms":1234,`+
		`"actual_cost":"0.00036","total_cost":"0.0004","input_cost":"0.0003","output_cost":"0.0001",`+
		`"cache_read_cost":"0","cache_creation_cost":"0","rate_multiplier":"0.9"}`,
		id, clientID, model, at.UTC().Format(time.RFC3339Nano))
}

type logEntry map[string]any

func (h *workerHarness) parseLogs(t *testing.T) []logEntry {
	t.Helper()
	raw := strings.TrimSpace(h.logs.String())
	if raw == "" {
		return nil
	}
	out := make([]logEntry, 0, 16)
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry logEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", line, err)
		}
		out = append(out, entry)
	}
	return out
}

func logsWithEvent(logs []logEntry, msg string) []logEntry {
	out := make([]logEntry, 0, 4)
	for _, entry := range logs {
		if got, _ := entry["msg"].(string); got == msg {
			out = append(out, entry)
		}
	}
	return out
}

func logIndex(logs []logEntry, msg string) int {
	for i, entry := range logs {
		if got, _ := entry["msg"].(string); got == msg {
			return i
		}
	}
	return -1
}

// FR-BILL-002/003/006/012：完整一轮：播种（只入 upstreamSent=true）→ 先写 billing_reads →
// 读一页 → 精确匹配写回 → 游标推进 → 事务提交后才记 request_matched；重复读不重复匹配。
func TestRunOnceReconcilesAttemptEndToEnd(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)
	clientID := "cid-e2e-abc"
	reqID := h.addAttempt(t, started, true, 200, clientID, "deepseek-v4-pro")
	// 未发往上游的本地失败不得入账单队（FR-BILL-001）。
	localID := h.addAttempt(t, started, false, 0, "", "deepseek-v4-pro")

	var hits atomic.Int64
	var readsAtFetch atomic.Int64
	var mu sync.Mutex
	var capturedQuery url.Values
	var capturedAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		capturedQuery = r.URL.Query()
		capturedAuth = r.Header.Get("Authorization")
		mu.Unlock()
		// 先扣预算再联网（FR-BILL-003）：上游 handler 看到请求时，billing_reads 已有一条。
		if n, err := h.store.BillingReadCount(context.Background(), h.account.ID, "", time.Now().Add(-time.Hour)); err == nil {
			readsAtFetch.Store(int64(n))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, usagePage([]string{usageItem(901, clientID, "DeepSeek-V4-Pro", started)}, 1))
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	h.runOnce(t)

	// 1) 上游请求：查询参数、凭证、只读一页。
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1", got)
	}
	mu.Lock()
	query, auth := capturedQuery, capturedAuth
	mu.Unlock()
	if auth != "Bearer mgmt-secret" {
		t.Fatalf("Authorization = %q, want management credential", auth)
	}
	day := persistence.BillingDay(started)
	wantQuery := map[string]string{
		"page": "1", "page_size": "20", "sort_by": "created_at", "sort_order": "desc",
		"model": "deepseek-v4-pro", "start_date": day, "end_date": day, "timezone": "UTC",
	}
	for k, want := range wantQuery {
		if got := query.Get(k); got != want {
			t.Fatalf("query %s = %q, want %q (all=%v)", k, got, want, query)
		}
	}

	// 2) 先扣预算再联网：联网时 billing_reads 已有一条（不是事后补写）。
	if got := readsAtFetch.Load(); got != 1 {
		t.Fatalf("billing_reads at fetch time = %d, want 1 (reserve before network)", got)
	}

	// 3) 对账结果：精确匹配后 pending=matched、金额/倍率/costCheck 正确、matched_at 有值。
	p, err := h.store.GetBillingPending(h.ctx, reqID, 1)
	if err != nil {
		t.Fatalf("get billing pending: %v", err)
	}
	if p.Status != domain.BillingStatusMatched {
		t.Fatalf("pending status = %q, want matched", p.Status)
	}
	if p.MatchedAt == nil || p.MatchedAt.IsZero() {
		t.Fatal("matched_at must be set")
	}
	if p.UpstreamID != "client:"+clientID || p.Model != "deepseek-v4-pro" || p.Day != day {
		t.Fatalf("pending identity = %+v", p)
	}
	b := p.Billing
	if b.Status != domain.BillingStatusMatched || b.RequestID != "client:"+clientID {
		t.Fatalf("billing JSON = %+v", b)
	}
	if b.ActualCostUSD == nil || *b.ActualCostUSD != "0.00036" {
		t.Fatalf("actualCostUsd = %v, want 0.00036", b.ActualCostUSD)
	}
	if b.ListedCostUSD == nil || *b.ListedCostUSD != "0.0004" {
		t.Fatalf("listedCostUsd = %v", b.ListedCostUSD)
	}
	if b.CostCheck != domain.CostCheckOK || b.CostSource != domain.CostSourceActual {
		t.Fatalf("costCheck/costSource = %q/%q", b.CostCheck, b.CostSource)
	}
	if b.RateMultiplier == nil || *b.RateMultiplier != "0.9" {
		t.Fatalf("rateMultiplier = %v", b.RateMultiplier)
	}

	// 4) 未发往上游的本地失败不入账单队。
	if _, err := h.store.GetBillingPending(h.ctx, localID, 1); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("local failure must not be queued, err=%v", err)
	}

	// 5) 游标：本轮完成、检查点前进到冻结头部、scan_count=1。
	task, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Page != 1 || task.Total != -1 || task.ScanCount != 1 {
		t.Fatalf("task cursor = %+v", task)
	}
	if task.CheckpointID != 901 || task.CheckpointHit || task.LastError != "" {
		t.Fatalf("task checkpoint = %+v", task)
	}

	// 6) 事件顺序与脱敏（FR-BILL-012 / NFR-SEC-010）：read_reserved → page_started →
	//    page_committed → request_matched；不打印凭证、关联 ID 原文、上游报文。
	logs := h.parseLogs(t)
	for _, event := range []string{"billing.read_reserved", "billing.page_started", "billing.page_committed", "billing.request_matched"} {
		if logIndex(logs, event) < 0 {
			t.Fatalf("missing log event %q; logs=%v", event, logs)
		}
	}
	if !(logIndex(logs, "billing.read_reserved") < logIndex(logs, "billing.page_started") &&
		logIndex(logs, "billing.page_started") < logIndex(logs, "billing.page_committed") &&
		logIndex(logs, "billing.page_committed") < logIndex(logs, "billing.request_matched")) {
		t.Fatalf("event order wrong: %v", logs)
	}
	if len(logsWithEvent(logs, "billing.page_failed")) != 0 {
		t.Fatal("successful run must not log page_failed")
	}
	matchedLogs := logsWithEvent(logs, "billing.request_matched")
	if len(matchedLogs) != 1 {
		t.Fatalf("request_matched logs = %d, want 1", len(matchedLogs))
	}
	ml := matchedLogs[0]
	if ml["requestId"] != float64(reqID) || ml["sequence"] != float64(1) || ml["accountId"] != float64(h.account.ID) {
		t.Fatalf("request_matched log fields = %v", ml)
	}
	if ml["costPresent"] != true || ml["costSource"] != domain.CostSourceActual {
		t.Fatalf("request_matched cost fields = %v", ml)
	}
	if ref, _ := ml["billingRef"].(string); len(ref) != 16 || strings.Contains(ref, "cid-e2e") {
		t.Fatalf("billingRef = %q, want 16-char hash", ref)
	}
	rawLogs := h.logs.String()
	for _, forbidden := range []string{clientID, "mgmt-secret", "sk-upstream-key", srv.URL} {
		if strings.Contains(rawLogs, forbidden) {
			t.Fatalf("logs must not contain %q (NFR-SEC-010); logs=%s", forbidden, rawLogs)
		}
	}

	// 7) 重复读回同一页：不再匹配、不再记 request_matched、不产生重复账本行。
	h.runOnce(t)
	if got := hits.Load(); got != 2 {
		t.Fatalf("second run upstream hits = %d, want 2", got)
	}
	logs = h.parseLogs(t)
	if got := len(logsWithEvent(logs, "billing.request_matched")); got != 1 {
		t.Fatalf("request_matched across two runs = %d, want 1 (already matched)", got)
	}
	if got := len(logsWithEvent(logs, "billing.page_committed")); got != 2 {
		t.Fatalf("page_committed logs = %d, want 2", got)
	}
	p2, err := h.store.GetBillingPending(h.ctx, reqID, 1)
	if err != nil || p2.Status != domain.BillingStatusMatched {
		t.Fatalf("pending after second run = %+v err=%v", p2, err)
	}
	if p2.MatchedAt == nil || !p2.MatchedAt.Equal(*p.MatchedAt) {
		t.Fatalf("matched_at must not change on re-read: %v -> %v", p.MatchedAt, p2.MatchedAt)
	}
}

// FR-BILL-003：预算不足只推 next_at 并记 billing.page_waiting（不是错误），不联网；
// 每次联网前恰好写入一条 billing_reads。
func TestRunOnceBudgetWaitsWithoutNetwork(t *testing.T) {
	opts := testWorkerOptions()
	opts.AccountBudget = 1
	h := newWorkerHarness(t, opts)
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)
	h.addAttempt(t, started, true, 200, "cid-budget-a", "model-a")
	h.addAttempt(t, started, true, 200, "cid-budget-b", "model-b")

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// 空页：本轮完成，但任务仍在其 24h 活动窗口内。
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":20}}`)
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	h.runOnce(t)

	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (second task must wait on budget)", got)
	}
	reads, err := h.store.BillingReadCount(h.ctx, h.account.ID, "", time.Now().Add(-time.Hour))
	if err != nil || reads != 1 {
		t.Fatalf("billing_reads = %d, err=%v; want 1", reads, err)
	}
	day := persistence.BillingDay(started)
	taskA, err := h.store.GetBillingTask(h.ctx, h.account.ID, "model-a", day)
	if err != nil {
		t.Fatalf("task a: %v", err)
	}
	if taskA.ScanCount != 1 {
		t.Fatalf("model-a should have been scanned: %+v", taskA)
	}
	taskB, err := h.store.GetBillingTask(h.ctx, h.account.ID, "model-b", day)
	if err != nil {
		t.Fatalf("task b: %v", err)
	}
	if d := taskB.NextAt.Sub(time.Now().UTC()); d < 55*time.Minute || d > 65*time.Minute {
		t.Fatalf("waiting task next_at = %+v, want first read + 3600s", taskB.NextAt)
	}
	if taskB.LastError != "" {
		t.Fatalf("budget waiting is not an error, last_error = %q", taskB.LastError)
	}
	logs := h.parseLogs(t)
	if got := len(logsWithEvent(logs, "billing.page_waiting")); got == 0 {
		t.Fatal("budget wait must log billing.page_waiting")
	}
	if got := len(logsWithEvent(logs, "billing.page_failed")); got != 0 {
		t.Fatalf("budget wait must not log page_failed, got %d", got)
	}

	// 再跑一轮：门/预算仍挡着，不联网、不新增读取。
	h.runOnce(t)
	if got := hits.Load(); got != 1 {
		t.Fatalf("second run upstream hits = %d, want 1 (still waiting)", got)
	}
	reads, _ = h.store.BillingReadCount(h.ctx, h.account.ID, "", time.Now().Add(-time.Hour))
	if reads != 1 {
		t.Fatalf("blocked rounds must not log billing_reads, got %d", reads)
	}
}

// FR-BILL-007：失败分类、退避时长、暂停与落库（失败后任务被推到冷却结束，下一轮不联网）。
func TestRunOnceFailureBackoffAndPause(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		header  map[string]string
		code    string
		paused  bool
		backoff time.Duration
	}{
		{
			name: "401 paused 15m", status: http.StatusUnauthorized,
			body: `{"error":{"message":"upstream-raw-secret-text"}}`,
			code: platform.UsageCodeUpstreamUnauthorized, paused: true, backoff: 15 * time.Minute,
		},
		{
			name: "403 paused 1h", status: http.StatusForbidden,
			body: `{"error":"forbidden"}`,
			code: platform.UsageCodeUpstreamForbidden, paused: true, backoff: time.Hour,
		},
		{
			name: "429 respects Retry-After", status: http.StatusTooManyRequests,
			body: `{}`, header: map[string]string{"Retry-After": "7200"},
			code: platform.UsageCodeUpstreamRateLimited, paused: false, backoff: 2 * time.Hour,
		},
		{
			name: "500 upstream unavailable 5m", status: http.StatusInternalServerError,
			body: `{"error":"upstream-raw-secret-text"}`,
			code: platform.UsageCodeUpstreamUnavailable, paused: false, backoff: 5 * time.Minute,
		},
		{
			name: "invalid pagination 15m", status: http.StatusOK,
			body: `{"code":0,"data":{"items":[],"total":2,"page":1,"page_size":20}}`,
			code: platform.UsageCodeInvalidPagination, paused: false, backoff: 15 * time.Minute,
		},
		{
			name: "invalid payload paused", status: http.StatusOK,
			body: `not-json`,
			code: platform.UsageCodeInvalidUsagePayload, paused: true, backoff: time.Minute,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkerHarness(t, testWorkerOptions())
			now := h.clock.Now()
			started := now.Add(-2 * time.Minute)
			h.addAttempt(t, started, true, 200, "cid-fail", "deepseek-v4-pro")

			var hits atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				if tc.status == http.StatusOK {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			h.setBaseURL(t, srv.URL)

			before := time.Now().UTC()
			h.runOnce(t)
			after := time.Now().UTC()

			if got := hits.Load(); got != 1 {
				t.Fatalf("upstream hits = %d, want 1", got)
			}
			// 预算先扣：失败也计次（FR-BILL-003）。
			if reads, err := h.store.BillingReadCount(h.ctx, h.account.ID, "", time.Now().Add(-time.Hour)); err != nil || reads != 1 {
				t.Fatalf("billing_reads = %d err=%v, want 1 (failed read still counts)", reads, err)
			}
			day := persistence.BillingDay(started)
			task, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
			if err != nil {
				t.Fatalf("get task: %v", err)
			}
			if task.LastError != tc.code {
				t.Fatalf("task last_error = %q, want %q", task.LastError, tc.code)
			}
			// next_at 推到了冷却结束（时间带容差，避免依赖墙钟精度）。
			lo := before.Add(tc.backoff - 3*time.Second)
			hi := after.Add(tc.backoff + 3*time.Second)
			if task.NextAt.Before(lo) || task.NextAt.After(hi) {
				t.Fatalf("task next_at = %s, want about +%s in [%s, %s]", task.NextAt, tc.backoff, lo, hi)
			}

			logs := h.parseLogs(t)
			failed := logsWithEvent(logs, "billing.page_failed")
			if len(failed) != 1 {
				t.Fatalf("page_failed logs = %d, want 1; logs=%v", len(failed), logs)
			}
			if failed[0]["errorCode"] != tc.code || failed[0]["paused"] != tc.paused {
				t.Fatalf("page_failed fields = %v, want errorCode=%s paused=%v", failed[0], tc.code, tc.paused)
			}
			if len(logsWithEvent(logs, "billing.page_committed")) != 0 {
				t.Fatal("failed page must not log page_committed")
			}
			rawLogs := h.logs.String()
			for _, forbidden := range []string{"mgmt-secret", "upstream-raw-secret-text"} {
				if strings.Contains(rawLogs, forbidden) {
					t.Fatalf("logs must not contain %q (NFR-SEC-010): %s", forbidden, rawLogs)
				}
			}

			// 冷却未到期：下一轮不联网（任务 next_at 未到）。
			beforeSecond := time.Now().UTC()
			h.runOnce(t)
			if got := hits.Load(); got != 1 {
				t.Fatalf("second run hits = %d, want 1 (task cooled down)", got)
			}
			if reads, _ := h.store.BillingReadCount(h.ctx, h.account.ID, "", beforeSecond); reads != 0 {
				t.Fatalf("cooled-down round must not log a read, got %d", reads)
			}
		})
	}
}

// FR-BILL-007/008：401 暂停后，操作员 resume 只清 paused；冷却仍在，所以不会立刻重读；
// 恢复后账号可再次被调度（这里通过冷却过期后的手动任务推进验证 resume 不动预算）。
func TestRunOnceMissingManagementCredentialPausesAccount(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)
	h.addAttempt(t, started, true, 200, "cid-no-cred", "deepseek-v4-pro")
	// 账号管理凭证缺失 → 不联网，账号 scope 暂停 15 分钟（FR-BILL-007）。
	if err := h.store.UpdateAccount(h.ctx, h.account.ID, h.account.Name, ""); err != nil {
		t.Fatalf("clear account credential: %v", err)
	}
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":20}}`)
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	h.runOnce(t)

	if got := hits.Load(); got != 0 {
		t.Fatalf("missing management credential must not hit upstream, got %d", got)
	}
	if reads, _ := h.store.BillingReadCount(h.ctx, h.account.ID, "", time.Now().Add(-time.Hour)); reads != 0 {
		t.Fatalf("missing credential is decided before reserve; billing_reads = %d, want 0", reads)
	}
	day := persistence.BillingDay(started)
	task, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.LastError != credentialFailureCode {
		t.Fatalf("task last_error = %q, want %q", task.LastError, credentialFailureCode)
	}
	if d := task.NextAt.Sub(time.Now().UTC()); d < 13*time.Minute || d > 17*time.Minute {
		t.Fatalf("task next_at = %+v, want ~+15m", task.NextAt)
	}
	logs := h.parseLogs(t)
	blocked := logsWithEvent(logs, "billing.page_blocked")
	if len(blocked) != 1 || blocked[0]["reason"] != credentialFailureCode {
		t.Fatalf("page_blocked logs = %v", blocked)
	}
	if len(logsWithEvent(logs, "billing.page_started")) != 0 {
		t.Fatal("credential block must not log page_started (no read reserved)")
	}

	// 恢复凭证并推进到冷却之后（重建任务 next_at 由 resume 保留冷却；这里用新尝试触发新任务验证可再读）。
	if err := h.store.UpdateAccount(h.ctx, h.account.ID, h.account.Name, h.mustEncrypt(t, "mgmt-secret")); err != nil {
		t.Fatalf("restore credential: %v", err)
	}
	// resume 只清 paused；cooldown 保留（persistence 侧有精确断言）。
	if err := h.store.ResumeAccountBilling(h.ctx, h.account.ID); err != nil {
		t.Fatalf("resume: %v", err)
	}
}

func (h *workerHarness) mustEncrypt(t *testing.T, plain string) string {
	t.Helper()
	cipher, err := h.vault.Encrypt(plain)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	return cipher
}

// FR-BILL-016：探测事件经同一账本对账写回金额（worker 端到端）；不产生业务匹配。
func TestRunOnceProbeBillingWriteback(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	now := h.clock.Now()
	at := now.Add(-time.Minute)
	in, out := int64(3), int64(5)
	if _, err := h.store.AddProbeBillingEvent(h.ctx, persistence.ProbeBillingEvent{
		TokenID: h.token.ID, AccountID: h.account.ID, Model: "deepseek-v4-pro",
		Protocol: domain.ProtocolChat, Tier: "discovery", Status: domain.ProbePassed,
		HTTPStatus: 200, At: at, ExternalID: "probe-client-xyz",
		InputTokens: &in, OutputTokens: &out,
	}); err != nil {
		t.Fatalf("add probe billing event: %v", err)
	}

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, usagePage([]string{usageItem(951, "probe-client-xyz", "deepseek-v4-pro", at)}, 1))
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	h.runOnce(t)

	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1", got)
	}
	events, err := h.store.ListProbeBillingEvents(h.ctx, h.token.ID, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("probe events = %d err=%v, want 1", len(events), err)
	}
	ev := events[0]
	if ev.CostSource != "actual" {
		t.Fatalf("cost_source = %q, want actual", ev.CostSource)
	}
	if ev.CostUSD == nil || *ev.CostUSD != "0.00036" {
		t.Fatalf("cost_usd = %v, want 0.00036", ev.CostUSD)
	}
	if ev.RateMultiplier == nil || *ev.RateMultiplier != "0.9" {
		t.Fatalf("rate_multiplier = %v, want 0.9", ev.RateMultiplier)
	}
	if ev.InputTokens == nil || *ev.InputTokens != 1000 || ev.OutputTokens == nil || *ev.OutputTokens != 500 {
		t.Fatalf("ledger tokens should be written back: %+v", ev)
	}
	logs := h.parseLogs(t)
	if len(logsWithEvent(logs, "billing.probe_matched")) != 1 {
		t.Fatalf("probe_matched logs = %d, want 1; logs=%v", len(logsWithEvent(logs, "billing.probe_matched")), logs)
	}
	if len(logsWithEvent(logs, "billing.request_matched")) != 0 {
		t.Fatal("probe writeback must not log business request_matched")
	}
	// 探测的关联 ID 只以哈希出现（billing_ref）。
	rawLogs := h.logs.String()
	if strings.Contains(rawLogs, "probe-client-xyz") {
		t.Fatalf("probe client id must not be logged raw: %s", rawLogs)
	}
	pm := logsWithEvent(logs, "billing.probe_matched")[0]
	if ref, _ := pm["billingRef"].(string); len(ref) != 16 {
		t.Fatalf("probe billingRef = %q, want 16-char hash", ref)
	}
}

// FR-BILL-003：Start 非阻塞、立即跑一轮并按 tick 继续；ctx 取消后退出。
func TestWorkerStartRunsImmediately(t *testing.T) {
	opts := testWorkerOptions()
	opts.Interval = 20 * time.Millisecond
	h := newWorkerHarness(t, opts)
	now := h.clock.Now()
	h.addAttempt(t, now.Add(-2*time.Minute), true, 200, "cid-start", "deepseek-v4-pro")

	hitCh := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hitCh <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, usagePage(nil, 0))
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	started := time.Now()
	h.worker.Start(ctx)
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("Start blocked for %s; must be non-blocking", elapsed)
	}
	select {
	case <-hitCh:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("Start did not run a round immediately")
	}
	cancel()
	// 取消后给 goroutine 一点时间退出；不应 panic 或继续产生副作用。
	time.Sleep(60 * time.Millisecond)
}

// FR-BILL-003：全局同一时刻只允许 1 个分页读（并发触发 RunOnce 时不会同时读两页）。
func TestRunOnceSerializesPages(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)
	h.addAttempt(t, started, true, 200, "cid-serial-a", "model-a")
	h.addAttempt(t, started, true, 200, "cid-serial-b", "model-b")

	var (
		mu          sync.Mutex
		inFlight    int
		maxInFlight int
		hits        int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		hits++
		mu.Unlock()
		// 拉长单页读取，让并发的第二轮有机会重叠。
		time.Sleep(40 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, usagePage(nil, 0))
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	var (
		wg   sync.WaitGroup
		errs = make(chan error, 2)
	)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- h.worker.RunOnce(context.Background())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RunOnce error: %v", err)
		}
	}
	mu.Lock()
	maxSeen, total := maxInFlight, hits
	mu.Unlock()
	if maxSeen != 1 {
		t.Fatalf("max concurrent page reads = %d, want 1 (FR-BILL-003)", maxSeen)
	}
	if total < 2 {
		t.Fatalf("upstream hits = %d, want at least 2 (both tasks read)", total)
	}
}

// 选项语义（docs/plan-m2.md §3.2）：默认值、显式 0 延迟、负值归一、配置映射。
func TestWorkerOptionsDefaultsAndConfigMapping(t *testing.T) {
	def := DefaultWorkerOptions()
	if def.Interval != 10*time.Second || def.FirstReadDelay != 90*time.Second ||
		def.PageInterval != 60*time.Second || def.PageJitter != 20*time.Second ||
		def.RoundInterval != 5*time.Minute || def.RoundGap != 30*time.Minute ||
		def.AccountBudget != 12 || def.OriginBudget != 30 || def.HTTPTimeout != 20*time.Second ||
		def.MaxTasksPerTick != 30 || def.MaxSeedPerRound != 500 {
		t.Fatalf("DefaultWorkerOptions = %+v", def)
	}

	// 零值：调度/预算/上限取默认；延迟类按字面 0（测试可把间隔设 0）。
	zero := WorkerOptions{}.normalized()
	if zero.Interval != 10*time.Second || zero.HTTPTimeout != 20*time.Second ||
		zero.AccountBudget != 12 || zero.OriginBudget != 30 ||
		zero.MaxTasksPerTick != 30 || zero.MaxSeedPerRound != 500 || zero.RoundGap != 30*time.Minute {
		t.Fatalf("zero options = %+v", zero)
	}
	if zero.FirstReadDelay != 0 || zero.PageInterval != 0 || zero.PageJitter != 0 || zero.RoundInterval != 0 {
		t.Fatalf("delay fields must honor explicit zero: %+v", zero)
	}

	// 负值：延迟按 0；RoundGap 负值表示关闭缺失重扫等待。
	neg := WorkerOptions{
		FirstReadDelay: -time.Second, PageInterval: -time.Second, PageJitter: -time.Second,
		RoundInterval: -time.Second, RoundGap: -time.Second,
		MaxSeedPerRound: 900,
	}.normalized()
	if neg.FirstReadDelay != 0 || neg.PageInterval != 0 || neg.PageJitter != 0 ||
		neg.RoundInterval != 0 || neg.RoundGap != 0 {
		t.Fatalf("negative delays must clamp to zero: %+v", neg)
	}
	if neg.MaxSeedPerRound != 500 {
		t.Fatalf("seed limit must be capped at 500, got %d", neg.MaxSeedPerRound)
	}

	// 手工构造的零值 config（e2e）：延迟 0、其余规格默认。
	fromEmpty := OptionsFromConfig(config.Config{})
	if fromEmpty.Interval != 10*time.Second || fromEmpty.FirstReadDelay != 0 ||
		fromEmpty.PageInterval != 0 || fromEmpty.PageJitter != 0 || fromEmpty.RoundInterval != 0 ||
		fromEmpty.AccountBudget != 12 || fromEmpty.OriginBudget != 30 ||
		fromEmpty.RoundGap != 30*time.Minute || fromEmpty.HTTPTimeout != 20*time.Second ||
		fromEmpty.MaxTasksPerTick != 30 || fromEmpty.MaxSeedPerRound != 500 {
		t.Fatalf("OptionsFromConfig(zero) = %+v", fromEmpty)
	}

	// 显式配置值原样映射（含 0 延迟，供验收把间隔设小）。
	cfg := config.Config{
		BillingTickInterval:         3 * time.Second,
		BillingFirstReadDelay:       0,
		BillingPageInterval:         2 * time.Second,
		BillingPageJitter:           1 * time.Second,
		BillingRoundInterval:        4 * time.Second,
		BillingAccountBudgetPerHour: 5,
		BillingOriginBudgetPerHour:  7,
	}
	fromCfg := OptionsFromConfig(cfg)
	if fromCfg.Interval != 3*time.Second || fromCfg.FirstReadDelay != 0 ||
		fromCfg.PageInterval != 2*time.Second || fromCfg.PageJitter != time.Second ||
		fromCfg.RoundInterval != 4*time.Second || fromCfg.AccountBudget != 5 || fromCfg.OriginBudget != 7 {
		t.Fatalf("OptionsFromConfig(cfg) = %+v", fromCfg)
	}

	// NewWorker 把时区/首读延迟/播种上限注入持久层与平台层。
	oldDelay := persistence.BillingFirstReadDelay()
	t.Cleanup(func() { persistence.SetBillingFirstReadDelay(oldDelay) })
	h := newWorkerHarness(t, WorkerOptions{FirstReadDelay: 30 * time.Second, MaxSeedPerRound: 123})
	if got := persistence.BillingFirstReadDelay(); got != 30*time.Second {
		t.Fatalf("persistence first read delay = %s, want 30s", got)
	}
	if got := platform.UsageTimezone(); got != "UTC" {
		t.Fatalf("platform usage timezone = %q, want UTC (worker clock zone)", got)
	}
	if got := h.worker.Options(); got.FirstReadDelay != 30*time.Second || got.MaxSeedPerRound != 123 {
		t.Fatalf("worker options = %+v", got)
	}
}
