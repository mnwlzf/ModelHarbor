package billing

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// M4 计费代次隔离（FR-UP-012 / FR-BILL-009；docs/plan-m4.md §8.5）：
// worker 对存储层 ErrManagementChanged 的处理——停止该账号本轮、记录可读原因（
// billing.account_skipped / reason=management_epoch_changed）、不视为内部错误、不重试打转、
// 不写新代次账目、不破坏旧账与旧 pending。
//
// 说明：真实换绑会删除该账号的 billing_tasks；本文件用独立的第二个 SQLite 连接直接递增
// accounts.management_epoch 来构造"任务在读取前/读取中代次已变"的竞态（等价于换绑发生时
// 旧任务已被 worker 取到内存）。

// openHarnessDB 打开同一数据文件的独立连接（只用于测试构造并发换绑/读取状态）。
func openHarnessDB(t *testing.T, h *workerHarness) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(h.dir, "harbor.db"))
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatalf("configure raw db: %v", err)
	}
	return db
}

// bumpAccountEpoch 模拟换绑：账号管理代次 +1。
func bumpAccountEpoch(t *testing.T, db *sql.DB, accountID int64) {
	t.Helper()
	res, err := db.Exec(`UPDATE accounts SET management_epoch=management_epoch+1 WHERE id=?`, accountID)
	if err != nil {
		t.Fatalf("bump management epoch: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("bump epoch rows = %d, err=%v; want 1", n, err)
	}
}

func rawCount(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// addAttemptFor 追加一条可入账单队（upstreamSent=true）的尝试，归属指定账号/上游 Key。
func addAttemptFor(t *testing.T, h *workerHarness, accountID, tokenID int64, started time.Time, clientID, model string) int64 {
	t.Helper()
	reqID, err := h.store.CreateRequest(h.ctx, domain.RequestRecord{
		Status: domain.RequestSucceeded, StartedAt: started, Data: domain.RequestData{},
	})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	finished := started
	data := domain.AttemptData{
		SiteID: h.site.ID, AccountID: accountID, UpstreamModel: model,
		HTTPStatus: 200, UpstreamSent: true,
		StartedAt: &started, FinishedAt: &finished,
		UpstreamClientRequestID: clientID,
	}
	if err := h.store.AddAttempt(h.ctx, domain.Attempt{
		RequestID: reqID, Sequence: 1, TokenID: tokenID, Status: "succeeded", Data: data,
	}); err != nil {
		t.Fatalf("add attempt: %v", err)
	}
	return reqID
}

func epochLogReason(t *testing.T, entry logEntry) string {
	t.Helper()
	reason, _ := entry["reason"].(string)
	return reason
}

// 1) ReserveBillingRead 返回 ErrManagementChanged：旧代次任务不扣预算、不联网，同账号本轮
// 剩余任务直接跳过，其它账号照常补账；不返回内部错误。
func TestRunOnceSkipsStaleManagementEpochAccount(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	db := openHarnessDB(t, h)
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)

	reqA := h.addAttempt(t, started, true, 200, "cid-a", "model-a")
	reqB := h.addAttempt(t, started, true, 200, "cid-b", "model-b")

	// 第二个账号：健康，本轮应继续对账，证明停止只影响代次变化的账号。
	otherAccount, err := h.store.CreateAccount(h.ctx, domain.Account{
		SiteID: h.site.ID, Name: "other-account", Credential: h.mustEncrypt(t, "other-mgmt-secret"), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create other account: %v", err)
	}
	otherToken, err := h.store.CreateToken(h.ctx, domain.UpstreamToken{
		AccountID: otherAccount.ID, Name: "other-token", Credential: h.mustEncrypt(t, "sk-other"), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create other token: %v", err)
	}
	reqC := addAttemptFor(t, h, otherAccount.ID, otherToken.ID, started, "cid-c", "model-c")

	if err := h.store.SeedBillingPending(h.ctx, now); err != nil {
		t.Fatalf("seed billing pending: %v", err)
	}
	day := persistenceDay(started)
	beforeA, err := h.store.GetBillingTask(h.ctx, h.account.ID, "model-a", day)
	if err != nil {
		t.Fatalf("get task model-a: %v", err)
	}

	var hits atomic.Int64
	var mu sync.Mutex
	var fetchedModels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		model := r.URL.Query().Get("model")
		mu.Lock()
		fetchedModels = append(fetchedModels, model)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, usagePage([]string{usageItem(951, "cid-c", model, started)}, 1))
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	// 换绑第一个账号：代次 0 → 1，任务（epoch=0）仍是旧代次。
	bumpAccountEpoch(t, db, h.account.ID)

	if err := h.worker.RunOnce(h.ctx); err != nil {
		t.Fatalf("RunOnce must not treat ErrManagementChanged as an internal error: %v", err)
	}

	// 只对账了其它账号的 model-c 一次；旧代次账号两个任务都没有联网。
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (stale account tasks must not fetch)", got)
	}
	mu.Lock()
	if len(fetchedModels) != 1 || fetchedModels[0] != "model-c" {
		t.Fatalf("fetched models = %v, want [model-c]", fetchedModels)
	}
	mu.Unlock()

	// 旧代次账号未扣预算；其它账号扣了 1 次。
	if reads, err := h.store.BillingReadCount(h.ctx, h.account.ID, "", now.Add(-time.Hour)); err != nil || reads != 0 {
		t.Fatalf("stale account billing_reads = %d, err=%v; want 0", reads, err)
	}
	if reads, err := h.store.BillingReadCount(h.ctx, otherAccount.ID, "", now.Add(-time.Hour)); err != nil || reads != 1 {
		t.Fatalf("other account billing_reads = %d, err=%v; want 1", reads, err)
	}

	// 旧 pending 保持 pending、未匹配；旧任务游标/错误原样。
	for _, reqID := range []int64{reqA, reqB} {
		p, err := h.store.GetBillingPending(h.ctx, reqID, 1)
		if err != nil {
			t.Fatalf("get pending %d: %v", reqID, err)
		}
		if p.Status != domain.BillingStatusPending || p.MatchedAt != nil {
			t.Fatalf("stale pending %d = status %q matchedAt %v; want pending/unmatched", reqID, p.Status, p.MatchedAt)
		}
	}
	if got := rawCount(t, db, `SELECT COUNT(*) FROM billing_matches WHERE account_id=?`, h.account.ID); got != 0 {
		t.Fatalf("stale account billing_matches = %d, want 0", got)
	}
	afterA, err := h.store.GetBillingTask(h.ctx, h.account.ID, "model-a", day)
	if err != nil {
		t.Fatalf("get task model-a after: %v", err)
	}
	if afterA.CursorVersion != beforeA.CursorVersion || afterA.Page != beforeA.Page || !afterA.NextAt.Equal(beforeA.NextAt) || afterA.LastError != "" {
		t.Fatalf("stale task changed: %+v -> %+v", beforeA, afterA)
	}

	// 其它账号正常对账成功。
	if p, err := h.store.GetBillingPending(h.ctx, reqC, 1); err != nil || p.Status != domain.BillingStatusMatched {
		t.Fatalf("other account pending = %+v, err=%v; want matched", p, err)
	}

	logs := h.parseLogs(t)
	skipped := logsWithEvent(logs, "billing.account_skipped")
	if len(skipped) != 1 {
		t.Fatalf("account_skipped logs = %d, want 1; logs=%v", len(skipped), logs)
	}
	if epochLogReason(t, skipped[0]) != managementEpochChangedReason {
		t.Fatalf("account_skipped reason = %q, want %q", epochLogReason(t, skipped[0]), managementEpochChangedReason)
	}
	if accountID, _ := skipped[0]["accountId"].(float64); int64(accountID) != h.account.ID {
		t.Fatalf("account_skipped accountId = %v, want %d", skipped[0]["accountId"], h.account.ID)
	}
	// 同账号第二个任务直接跳过（不重复探测/不重复扣预算）。
	if taskSkipped := logsWithEvent(logs, "billing.task_skipped"); len(taskSkipped) != 1 || epochLogReason(t, taskSkipped[0]) != managementEpochChangedReason {
		t.Fatalf("task_skipped logs = %v, want 1 with reason %q", taskSkipped, managementEpochChangedReason)
	}
	if len(logsWithEvent(logs, "billing.page_started")) != 1 {
		t.Fatalf("page_started logs = %d, want 1 (only other account)", len(logsWithEvent(logs, "billing.page_started")))
	}
	if len(logsWithEvent(logs, "billing.page_failed")) != 0 || len(logsWithEvent(logs, "billing.page_commit_failed")) != 0 {
		t.Fatalf("epoch skip must not log page failures: logs=%v", logs)
	}
	if len(logsWithEvent(logs, "billing.request_matched")) != 1 {
		t.Fatalf("request_matched logs = %d, want 1", len(logsWithEvent(logs, "billing.request_matched")))
	}
}

// 2) 读取期间发生换绑：ApplyBillingPage 返回 ErrManagementChanged → 整页回滚、不写新账、
// 旧 pending 不匹配；本轮停止该账号，下一轮也不联网/不重试打转。
func TestRunOnceEpochChangeDuringReadSkipsApply(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	db := openHarnessDB(t, h)
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)
	reqID := h.addAttempt(t, started, true, 200, "cid-epoch", "deepseek-v4-pro")
	if err := h.store.SeedBillingPending(h.ctx, now); err != nil {
		t.Fatalf("seed billing pending: %v", err)
	}
	day := persistenceDay(started)
	before, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			// 读取进行中发生换绑：代次 0 → 1。
			bumpAccountEpoch(t, db, h.account.ID)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, usagePage([]string{usageItem(952, "cid-epoch", "deepseek-v4-pro", started)}, 1))
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	if err := h.worker.RunOnce(h.ctx); err != nil {
		t.Fatalf("RunOnce must not treat ErrManagementChanged as an internal error: %v", err)
	}

	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1", got)
	}
	// 整页回滚：不写匹配、不写账本、不写实测倍率；旧 pending 与旧任务保持原样。
	if got := rawCount(t, db, `SELECT COUNT(*) FROM billing_matches`); got != 0 {
		t.Fatalf("billing_matches = %d, want 0 (stale page must not be written)", got)
	}
	if got := rawCount(t, db, `SELECT COUNT(*) FROM billing_ledger`); got != 0 {
		t.Fatalf("billing_ledger = %d, want 0 (stale page must not be cached)", got)
	}
	if got := rawCount(t, db, `SELECT COUNT(*) FROM token_log_rates`); got != 0 {
		t.Fatalf("token_log_rates = %d, want 0 (stale page must not record rates)", got)
	}
	p, err := h.store.GetBillingPending(h.ctx, reqID, 1)
	if err != nil || p.Status != domain.BillingStatusPending || p.MatchedAt != nil {
		t.Fatalf("old pending = %+v, err=%v; want pending/unmatched", p, err)
	}
	after, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
	if err != nil {
		t.Fatalf("get task after: %v", err)
	}
	if after.CursorVersion != before.CursorVersion || after.Page != before.Page || !after.NextAt.Equal(before.NextAt) || after.LastError != "" {
		t.Fatalf("stale task changed: %+v -> %+v", before, after)
	}

	logs := h.parseLogs(t)
	skipped := logsWithEvent(logs, "billing.account_skipped")
	if len(skipped) != 1 || epochLogReason(t, skipped[0]) != managementEpochChangedReason {
		t.Fatalf("account_skipped logs = %v, want 1 with reason %q", skipped, managementEpochChangedReason)
	}
	if readID, _ := skipped[0]["readId"].(string); readID == "" {
		t.Fatalf("account_skipped log should carry readId for correlation: %v", skipped[0])
	}
	if len(logsWithEvent(logs, "billing.page_committed")) != 0 {
		t.Fatal("stale page must not log page_committed")
	}
	if len(logsWithEvent(logs, "billing.page_failed")) != 0 {
		t.Fatal("stale page must not log page_failed")
	}
	if len(logsWithEvent(logs, "billing.page_commit_failed")) != 0 {
		t.Fatal("epoch skip is not a storage failure; must not log page_commit_failed")
	}

	// 下一轮：旧任务在 Reserve 处即被拒（不再联网、不再扣预算），返回 nil。
	readsBefore, err := h.store.BillingReadCount(h.ctx, h.account.ID, "", now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("count reads: %v", err)
	}
	if err := h.worker.RunOnce(h.ctx); err != nil {
		t.Fatalf("second RunOnce must not fail: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("second run hits = %d, want 1 (stale task must not refetch)", got)
	}
	readsAfter, err := h.store.BillingReadCount(h.ctx, h.account.ID, "", now.Add(-time.Hour))
	if err != nil || readsAfter != readsBefore {
		t.Fatalf("second run billing_reads = %d, want %d (no new read)", readsAfter, readsBefore)
	}
}

// 3) 读取失败落库前发生换绑：BillingReadFailed 返回 ErrManagementChanged → 不把失败/暂停/
// 冷却写进新代次的门与任务，不把它当成 storage_error；不重试打转。
func TestRunOnceEpochChangeDuringFailedReadSkipsFailureWrite(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	db := openHarnessDB(t, h)
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)
	h.addAttempt(t, started, true, 200, "cid-epoch-fail", "deepseek-v4-pro")
	if err := h.store.SeedBillingPending(h.ctx, now); err != nil {
		t.Fatalf("seed billing pending: %v", err)
	}
	day := persistenceDay(started)
	before, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			bumpAccountEpoch(t, db, h.account.ID)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":"upstream-raw-secret-text"}`)
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	if err := h.worker.RunOnce(h.ctx); err != nil {
		t.Fatalf("RunOnce must not treat ErrManagementChanged as an internal error: %v", err)
	}

	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1", got)
	}
	// 失败状态未落库：没有暂停/冷却/错误原因；任务 next_at/last_error 保持原样。
	if got := rawCount(t, db, `SELECT COUNT(*) FROM billing_gates WHERE paused<>0 OR last_error<>''`); got != 0 {
		t.Fatalf("billing_gates with pause/error = %d, want 0 (stale failure must not write gates)", got)
	}
	after, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
	if err != nil {
		t.Fatalf("get task after: %v", err)
	}
	if after.LastError != "" || after.CursorVersion != before.CursorVersion || !after.NextAt.Equal(before.NextAt) {
		t.Fatalf("stale failure changed task: %+v -> %+v", before, after)
	}

	logs := h.parseLogs(t)
	skipped := logsWithEvent(logs, "billing.account_skipped")
	if len(skipped) != 1 || epochLogReason(t, skipped[0]) != managementEpochChangedReason {
		t.Fatalf("account_skipped logs = %v, want 1 with reason %q", skipped, managementEpochChangedReason)
	}
	if len(logsWithEvent(logs, "billing.page_failed")) != 0 {
		t.Fatal("epoch skip must not log page_failed")
	}
	if len(logsWithEvent(logs, "billing.failure_state_persist_failed")) != 0 {
		t.Fatal("epoch skip is not a storage failure; must not log failure_state_persist_failed")
	}
	rawLogs := h.logs.String()
	if strings.Contains(rawLogs, "upstream-raw-secret-text") {
		t.Fatalf("logs must not contain upstream body (NFR-SEC-010): %s", rawLogs)
	}

	// 下一轮不联网、不再扣预算。
	if err := h.worker.RunOnce(h.ctx); err != nil {
		t.Fatalf("second RunOnce must not fail: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("second run hits = %d, want 1", got)
	}
}

// 4) 凭证缺失 + 换绑：BillingReadFailed 同样返回 ErrManagementChanged → 不写账号暂停门，
// 旧任务保持原样；本轮记录 account_skipped 而非 storage_error。
func TestRunOnceStaleEpochWithMissingCredentialSkipsWithoutPause(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	db := openHarnessDB(t, h)
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)
	h.addAttempt(t, started, true, 200, "cid-no-cred", "deepseek-v4-pro")
	if err := h.store.SeedBillingPending(h.ctx, now); err != nil {
		t.Fatalf("seed billing pending: %v", err)
	}
	day := persistenceDay(started)
	before, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	// 凭证缺失 + 换绑：旧代次任务的"暂停 15 分钟"不得写入新代次。
	if err := h.store.UpdateAccount(h.ctx, h.account.ID, h.account.Name, ""); err != nil {
		t.Fatalf("clear account credential: %v", err)
	}
	bumpAccountEpoch(t, db, h.account.ID)

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":20}}`)
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	if err := h.worker.RunOnce(h.ctx); err != nil {
		t.Fatalf("RunOnce must not treat ErrManagementChanged as an internal error: %v", err)
	}

	if got := hits.Load(); got != 0 {
		t.Fatalf("upstream hits = %d, want 0 (credential missing decided before network)", got)
	}
	if reads, err := h.store.BillingReadCount(h.ctx, h.account.ID, "", now.Add(-time.Hour)); err != nil || reads != 0 {
		t.Fatalf("billing_reads = %d, err=%v; want 0", reads, err)
	}
	if got := rawCount(t, db, `SELECT COUNT(*) FROM billing_gates WHERE paused<>0 OR last_error<>''`); got != 0 {
		t.Fatalf("billing_gates with pause/error = %d, want 0 (stale failure must not pause new epoch)", got)
	}
	after, err := h.store.GetBillingTask(h.ctx, h.account.ID, "deepseek-v4-pro", day)
	if err != nil {
		t.Fatalf("get task after: %v", err)
	}
	if after.LastError != before.LastError || after.CursorVersion != before.CursorVersion || !after.NextAt.Equal(before.NextAt) {
		t.Fatalf("stale failure changed task: %+v -> %+v", before, after)
	}
	logs := h.parseLogs(t)
	skipped := logsWithEvent(logs, "billing.account_skipped")
	if len(skipped) != 1 || epochLogReason(t, skipped[0]) != managementEpochChangedReason {
		t.Fatalf("account_skipped logs = %v, want 1 with reason %q", skipped, managementEpochChangedReason)
	}
	if len(logsWithEvent(logs, "billing.failure_state_persist_failed")) != 0 {
		t.Fatal("must not log failure_state_persist_failed for epoch skip")
	}
}

// 5) 旧代次 pending 不参与匹配（FR-BILL-009）：账本里有对应 usage 行、账号代次已变，
// 旧 pending 保持 pending、不写 billing_matches / token_log_rates；旧任务被跳过不联网。
func TestRunOnceDoesNotMatchStaleEpochPending(t *testing.T) {
	h := newWorkerHarness(t, testWorkerOptions())
	db := openHarnessDB(t, h)
	now := h.clock.Now()
	started := now.Add(-2 * time.Minute)
	reqID := h.addAttempt(t, started, true, 200, "cid-stale", "model-stale")
	if err := h.store.SeedBillingPending(h.ctx, now); err != nil {
		t.Fatalf("seed billing pending: %v", err)
	}
	// 换绑：账号代次 0 → 1；旧 pending 仍是代次 0。
	bumpAccountEpoch(t, db, h.account.ID)
	expires := now.Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := db.Exec(`INSERT INTO billing_ledger(account_id, external_id, request_id, model, record, expires_at)
		VALUES(?,?,?,?,?,?)`, h.account.ID, "7001", "client:cid-stale", "model-stale",
		`{"ActualCostUSD":"0.001","ListedCostUSD":"0.002","RateMultiplier":"0.5"}`, expires); err != nil {
		t.Fatalf("insert billing ledger: %v", err)
	}

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":20}}`)
	}))
	t.Cleanup(srv.Close)
	h.setBaseURL(t, srv.URL)

	if err := h.worker.RunOnce(h.ctx); err != nil {
		t.Fatalf("RunOnce must not fail: %v", err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("upstream hits = %d, want 0 (stale task skipped at reserve)", got)
	}
	if got := rawCount(t, db, `SELECT COUNT(*) FROM billing_matches WHERE account_id=?`, h.account.ID); got != 0 {
		t.Fatalf("billing_matches = %d, want 0 (stale pending must not match current epoch)", got)
	}
	if got := rawCount(t, db, `SELECT COUNT(*) FROM token_log_rates`); got != 0 {
		t.Fatalf("token_log_rates = %d, want 0", got)
	}
	if got := rawCount(t, db, `SELECT COUNT(*) FROM billing_ledger WHERE account_id=? AND external_id='7001'`, h.account.ID); got != 1 {
		t.Fatalf("billing_ledger = %d, want 1 (unmatched ledger row preserved)", got)
	}
	p, err := h.store.GetBillingPending(h.ctx, reqID, 1)
	if err != nil || p.Status != domain.BillingStatusPending || p.MatchedAt != nil {
		t.Fatalf("stale pending = %+v, err=%v; want pending/unmatched", p, err)
	}
	logs := h.parseLogs(t)
	if skipped := logsWithEvent(logs, "billing.account_skipped"); len(skipped) != 1 {
		t.Fatalf("account_skipped logs = %d, want 1; logs=%v", len(skipped), logs)
	}
}

// persistenceDay 是业务日口径（与 worker/persistence 共用 BillingDay）。
func persistenceDay(at time.Time) string {
	return persistence.BillingDay(at)
}
