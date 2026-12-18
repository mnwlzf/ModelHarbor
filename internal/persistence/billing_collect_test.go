package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
)

// 账单采集侧契约测试：播种、分页提交、精确匹配、检查点、预算/退避、探测写回、选项。
// 需求：MH-SPEC-07 FR-BILL-001~012/016；docs/plan-m2.md §2/§3。

type billingFixture struct {
	t       *testing.T
	ctx     context.Context
	store   *Store
	site    domain.Site
	account domain.Account
	token   domain.UpstreamToken
}

func newBillingFixture(t *testing.T) *billingFixture {
	t.Helper()
	// 业务时区/首读延迟/播种上限是包级运行时配置：测试内固定并恢复。
	oldLoc := currentBillingLocation()
	oldDelay := BillingFirstReadDelay()
	oldLimit := currentBillingSeedLimit()
	t.Cleanup(func() {
		SetBillingLocation(oldLoc)
		SetBillingFirstReadDelay(oldDelay)
		SetBillingSeedLimit(oldLimit)
	})
	SetBillingLocation(time.UTC)
	SetBillingFirstReadDelay(0)
	SetBillingSeedLimit(billingMaxSeedPerRound)

	store := openTestStore(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{
		Name: "billing-site", Platform: domain.PlatformSub2API,
		BaseURL: "https://up.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "billing-account", Credential: "enc", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	token, err := store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "billing-key", Credential: "enc", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	return &billingFixture{t: t, ctx: ctx, store: store, site: site, account: account, token: token}
}

func (f *billingFixture) newRequest(t *testing.T, status string, started time.Time) int64 {
	t.Helper()
	id, err := f.store.CreateRequest(f.ctx, domain.RequestRecord{
		Status: status, StartedAt: started, Data: domain.RequestData{},
	})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	return id
}

// addAttemptOn 在指定站点/账号/Key 上追加一条尝试记录（proxy_attempts.data 即 AttemptData）。
func (f *billingFixture) addAttemptOn(t *testing.T, siteID, accountID, tokenID, requestID int64,
	seq int, started time.Time, sent bool, data domain.AttemptData) {
	t.Helper()
	data.SiteID = siteID
	data.AccountID = accountID
	if data.UpstreamModel == "" {
		data.UpstreamModel = "deepseek-v4-pro"
	}
	if data.StartedAt == nil {
		s := started
		data.StartedAt = &s
	}
	if data.FinishedAt == nil {
		fin := started
		data.FinishedAt = &fin
	}
	data.UpstreamSent = sent
	if err := f.store.AddAttempt(f.ctx, domain.Attempt{
		RequestID: requestID, Sequence: seq, TokenID: tokenID, Status: "succeeded", Data: data,
	}); err != nil {
		t.Fatalf("add attempt: %v", err)
	}
}

func (f *billingFixture) addAttempt(t *testing.T, requestID int64, seq int, started time.Time,
	sent bool, data domain.AttemptData) {
	t.Helper()
	f.addAttemptOn(t, f.site.ID, f.account.ID, f.token.ID, requestID, seq, started, sent, data)
}

type pendingRow struct {
	RequestID  int64
	Sequence   int
	AccountID  int64
	SiteID     int64
	TokenID    int64
	Origin     string
	UpstreamID string
	Model      string
	Day        string
	QueuedAt   string
	StartedAt  string
	Status     string
	Billing    string
	MatchedAt  sql.NullString
}

func (f *billingFixture) pending(t *testing.T, requestID int64, sequence int) pendingRow {
	t.Helper()
	var p pendingRow
	err := f.store.db.QueryRowContext(f.ctx, `
		SELECT request_id, sequence, account_id, site_id, token_id, origin, upstream_id, model, day,
		       queued_at, started_at, status, billing, matched_at
		FROM billing_pending WHERE request_id=? AND sequence=?`, requestID, sequence).
		Scan(&p.RequestID, &p.Sequence, &p.AccountID, &p.SiteID, &p.TokenID, &p.Origin,
			&p.UpstreamID, &p.Model, &p.Day, &p.QueuedAt, &p.StartedAt, &p.Status, &p.Billing, &p.MatchedAt)
	if err != nil {
		t.Fatalf("read billing_pending(%d,%d): %v", requestID, sequence, err)
	}
	return p
}

func (f *billingFixture) pendingBilling(t *testing.T, requestID int64, sequence int) domain.UpstreamBilling {
	t.Helper()
	p := f.pending(t, requestID, sequence)
	var b domain.UpstreamBilling
	if err := decodeJSON(p.Billing, &b); err != nil {
		t.Fatalf("decode billing JSON %q: %v", p.Billing, err)
	}
	return b
}

func (f *billingFixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := f.store.db.QueryRowContext(f.ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func (f *billingFixture) pendingExists(t *testing.T, requestID int64, sequence int) bool {
	t.Helper()
	var n int
	if err := f.store.db.QueryRowContext(f.ctx,
		`SELECT COUNT(*) FROM billing_pending WHERE request_id=? AND sequence=?`, requestID, sequence).Scan(&n); err != nil {
		t.Fatalf("pending exists: %v", err)
	}
	return n > 0
}

// usageRow 构造一条带完整金额/倍率的上游 usage 行（四段之和 = 标准费用，×倍率 = 实付）。
func usageRow(id int64, at time.Time, clientID, model string) domain.Sub2APIUsageRecord {
	in, out, cacheRead, cacheWrite := int64(1000), int64(500), int64(200), int64(100)
	actual, listed := "0.00036", "0.0004"
	input, output, read, write := "0.0003", "0.0001", "0", "0"
	rate := "0.9"
	return domain.Sub2APIUsageRecord{
		ID: id, RequestID: "client:" + clientID, Model: model, CreatedAt: at.UTC().Format(time.RFC3339Nano),
		InputTokens: &in, OutputTokens: &out, CacheReadTokens: &cacheRead, CacheCreationTokens: &cacheWrite,
		ActualCostUSD: &actual, ListedCostUSD: &listed,
		InputCostUSD: &input, OutputCostUSD: &output,
		CacheReadCostUSD: &read, CacheCreationCostUSD: &write,
		RateMultiplier: &rate,
	}
}

// plainUsageRow 构造一条只有 token、没有金额的 usage 行（检查点/整页重叠用）。
func plainUsageRow(id int64, at time.Time, clientID, model string) domain.Sub2APIUsageRecord {
	in, out := int64(10), int64(5)
	return domain.Sub2APIUsageRecord{
		ID: id, RequestID: "client:" + clientID, Model: model, CreatedAt: at.UTC().Format(time.RFC3339Nano),
		InputTokens: &in, OutputTokens: &out,
	}
}

// usageTime 解析一条 usage 行的创建时间（测试断言用）。
func usageTime(t *testing.T, rec domain.Sub2APIUsageRecord) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, rec.CreatedAt)
	if err != nil {
		t.Fatalf("parse record time %q: %v", rec.CreatedAt, err)
	}
	return at.UTC()
}

// seedProbeTask 通过探测事件建一个 (account, model, day) 扫描任务（无 pending，便于隔离检查点逻辑）。
func (f *billingFixture) seedProbeTask(t *testing.T, model string, at time.Time, externalID string) {
	t.Helper()
	_, err := f.store.AddProbeBillingEvent(f.ctx, ProbeBillingEvent{
		TokenID: f.token.ID, AccountID: f.account.ID, Model: model,
		Protocol: domain.ProtocolChat, Tier: "discovery", Status: domain.ProbePassed,
		HTTPStatus: 200, At: at, ExternalID: externalID,
	})
	if err != nil {
		t.Fatalf("seed probe billing task: %v", err)
	}
}

func testTiming() BillingPageInput {
	return BillingPageInput{Timing: BillingTiming{
		PageInterval:  time.Minute,
		RoundInterval: 5 * time.Minute,
		RoundGap:      30 * time.Minute,
	}}
}

// FR-BILL-001：播种状态分类（pending / unmatchable / expired / not_applicable / detached）
// 与范围（只入 upstreamSent=true 的 sub2api 已完成尝试）。
func TestSeedBillingPendingClassifiesAttempts(t *testing.T) {
	f := newBillingFixture(t)
	SetBillingFirstReadDelay(90 * time.Second)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	started := now.Add(-30 * time.Minute)

	// 1) 正常：有合法 client id、有响应 → pending，模型归一小写，建任务。
	reqPending := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqPending, 1, started, true, domain.AttemptData{
		UpstreamModel: "DeepSeek-V4-Pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-pending",
	})
	// 2) 无 client id 且无响应（Forward 失败/超时）→ unmatchable/upstream_response_missing。
	reqNoResp := f.newRequest(t, domain.RequestUnknown, started)
	f.addAttempt(t, reqNoResp, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-noresp", HTTPStatus: 0,
	})
	// 3) 有响应但上游没给 client id → unmatchable/upstream_client_request_id_missing。
	reqNoID := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqNoID, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-noid", HTTPStatus: 200,
	})
	// 4) 上游明确拒绝 4xx → not_applicable、金额 "0"，且不建任务。
	reqRejected := f.newRequest(t, domain.RequestFailed, started)
	f.addAttempt(t, reqRejected, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-rejected", HTTPStatus: 429, UpstreamClientRequestID: "cid-429",
	})
	// 5) 超过 7 天 → expired。
	reqOld := f.newRequest(t, domain.RequestSucceeded, now.Add(-8*24*time.Hour))
	f.addAttempt(t, reqOld, 1, now.Add(-8*24*time.Hour), true, domain.AttemptData{
		UpstreamModel: "model-old", HTTPStatus: 200, UpstreamClientRequestID: "cid-old",
	})
	// 6) 账号已删（队列里尚未有该尝试）→ detached/account_deleted。
	goneSite, err := f.store.CreateSite(f.ctx, domain.Site{
		Name: "gone-site", Platform: domain.PlatformSub2API, BaseURL: "https://gone.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create gone site: %v", err)
	}
	goneAccount, err := f.store.CreateAccount(f.ctx, domain.Account{SiteID: goneSite.ID, Name: "gone", Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatalf("create gone account: %v", err)
	}
	goneToken, err := f.store.CreateToken(f.ctx, domain.UpstreamToken{AccountID: goneAccount.ID, Name: "gone-key", Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatalf("create gone token: %v", err)
	}
	reqDetached := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttemptOn(t, goneSite.ID, goneAccount.ID, goneToken.ID, reqDetached, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-gone", HTTPStatus: 200, UpstreamClientRequestID: "cid-gone",
	})
	if err := f.store.DeleteAccount(f.ctx, goneAccount.ID); err != nil {
		t.Fatalf("delete account: %v", err)
	}

	// 7) 未发往上游的本地失败 → 不入队（FR-BILL-001）。
	reqLocal := f.newRequest(t, domain.RequestFailed, started)
	f.addAttempt(t, reqLocal, 1, started, false, domain.AttemptData{
		UpstreamModel: "model-local", HTTPStatus: 0, ErrorCode: domain.ReasonRoutingUnavailable,
	})
	// 8) 非 sub2api 站点 → 不入队。
	otherSite, err := f.store.CreateSite(f.ctx, domain.Site{
		Name: "newapi-site", Platform: domain.PlatformNewAPI, BaseURL: "https://newapi.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create new-api site: %v", err)
	}
	otherAccount, err := f.store.CreateAccount(f.ctx, domain.Account{SiteID: otherSite.ID, Name: "newapi", Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatalf("create new-api account: %v", err)
	}
	otherToken, err := f.store.CreateToken(f.ctx, domain.UpstreamToken{AccountID: otherAccount.ID, Name: "newapi-key", Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatalf("create new-api token: %v", err)
	}
	reqOther := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttemptOn(t, otherSite.ID, otherAccount.ID, otherToken.ID, reqOther, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-newapi", HTTPStatus: 200, UpstreamClientRequestID: "cid-newapi",
	})
	// 9) 请求仍在运行 → 不入队。
	reqRunning := f.newRequest(t, domain.RequestRunning, started)
	f.addAttempt(t, reqRunning, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-running", HTTPStatus: 200, UpstreamClientRequestID: "cid-running",
	})

	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// pending：模型归一、upstream_id=client:<id>、billing JSON 的 requestId 同值。
	p := f.pending(t, reqPending, 1)
	if p.Status != domain.BillingStatusPending || p.UpstreamID != "client:cid-pending" || p.Model != "deepseek-v4-pro" {
		t.Fatalf("pending row = %+v", p)
	}
	if p.Day != "2026-12-15" || p.AccountID != f.account.ID || p.SiteID != f.site.ID || p.TokenID != f.token.ID {
		t.Fatalf("pending attribution/day = %+v", p)
	}
	if p.Origin != "https://up.example.com" {
		t.Fatalf("origin = %q", p.Origin)
	}
	if p.MatchedAt.Valid {
		t.Fatalf("unmatched pending must have NULL matched_at, got %q", p.MatchedAt.String)
	}
	b := f.pendingBilling(t, reqPending, 1)
	if b.Status != domain.BillingStatusPending || b.RequestID != "client:cid-pending" || b.Source != domain.BillingSourceSub2APIUsageLog {
		t.Fatalf("pending billing JSON = %+v", b)
	}
	if b.ActualCostUSD != nil || b.ListedCostUSD != nil {
		t.Fatalf("pending row must not carry amounts: %+v", b)
	}
	// 任务：next_at = now + 90s（首读延迟）、active_until = now + 24h、page_size 默认 20。
	task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("task missing: %v", err)
	}
	if got := task.NextAt.Sub(now); got != 90*time.Second {
		t.Fatalf("task next_at = %s, want +90s", got)
	}
	if got := task.ActiveUntil.Sub(now); got != 24*time.Hour {
		t.Fatalf("task active_until = %s, want +24h", got)
	}
	if task.Page != 1 || task.PageSize != 20 || task.Total != -1 {
		t.Fatalf("task cursor = %+v", task)
	}

	// unmatchable（无响应）。
	noResp := f.pending(t, reqNoResp, 1)
	bNoResp := f.pendingBilling(t, reqNoResp, 1)
	if noResp.Status != domain.BillingStatusUnmatchable || noResp.UpstreamID != "" {
		t.Fatalf("no-response row = %+v", noResp)
	}
	if bNoResp.ReconcileError != domain.ReconcileMissingResponse {
		t.Fatalf("no-response reconcileError = %q, want %q", bNoResp.ReconcileError, domain.ReconcileMissingResponse)
	}
	// unmatchable（有响应但缺 client id）。
	noID := f.pending(t, reqNoID, 1)
	bNoID := f.pendingBilling(t, reqNoID, 1)
	if noID.Status != domain.BillingStatusUnmatchable {
		t.Fatalf("no-client-id row status = %q", noID.Status)
	}
	if bNoID.ReconcileError != domain.ReconcileMissingClientID {
		t.Fatalf("no-client-id reconcileError = %q, want %q", bNoID.ReconcileError, domain.ReconcileMissingClientID)
	}

	// not_applicable：金额真实 0、cost_source=explicit_rejection，不建任务。
	rej := f.pending(t, reqRejected, 1)
	bRej := f.pendingBilling(t, reqRejected, 1)
	if rej.Status != domain.BillingStatusNotApplicable {
		t.Fatalf("rejected row status = %q", rej.Status)
	}
	if bRej.ActualCostUSD == nil || *bRej.ActualCostUSD != "0" || bRej.CostSource != domain.CostSourceExplicitReject {
		t.Fatalf("not_applicable billing = %+v", bRej)
	}
	if _, err := f.store.GetBillingTask(f.ctx, f.account.ID, "model-rejected", "2026-12-15"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("not_applicable must not create a task, err=%v", err)
	}

	// expired。
	old := f.pending(t, reqOld, 1)
	bOld := f.pendingBilling(t, reqOld, 1)
	if old.Status != domain.BillingStatusExpired || bOld.ReconcileError != domain.ReconcileWindowExpired {
		t.Fatalf("expired row = %+v billing=%+v", old, bOld)
	}
	if old.Day != "2026-12-07" {
		t.Fatalf("old attempt day = %q, want 2026-12-07", old.Day)
	}
	// detached：账号已删但站点仍在；保留尝试快照里的账号/站点归属。
	det := f.pending(t, reqDetached, 1)
	bDet := f.pendingBilling(t, reqDetached, 1)
	if det.Status != domain.BillingStatusDetached || bDet.ReconcileError != domain.ReconcileAccountDeleted {
		t.Fatalf("detached row = %+v billing=%+v", det, bDet)
	}
	if det.AccountID != goneAccount.ID || det.SiteID != goneSite.ID || det.Origin != "https://gone.example.com" {
		t.Fatalf("detached attribution = %+v", det)
	}

	// 未发往上游 / 非 sub2api / 运行中：完全不入队。
	for _, reqID := range []int64{reqLocal, reqOther, reqRunning} {
		if f.pendingExists(t, reqID, 1) {
			t.Fatalf("attempt %d must not be queued", reqID)
		}
	}
	// 非 pending 状态不建扫描任务（只把 pending 的范围交给 worker）。
	for _, model := range []string{"model-noresp", "model-noid", "model-old", "model-gone"} {
		if _, err := f.store.GetBillingTask(f.ctx, f.account.ID, model, "2026-12-15"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("non-pending model %s must not have a task, err=%v", model, err)
		}
	}

	// 幂等：再播种一轮不新增行、不改任务 next_at（已存在任务只延活动窗口）。
	before := f.count(t, "billing_pending")
	taskBefore, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	if got := f.count(t, "billing_pending"); got != before {
		t.Fatalf("seed must be idempotent: rows %d -> %d", before, got)
	}
	taskAfter, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if !taskAfter.NextAt.Equal(taskBefore.NextAt) {
		t.Fatalf("re-seed must not reset task next_at: %s -> %s", taskBefore.NextAt, taskAfter.NextAt)
	}
}

// FR-BILL-001：每轮播种上限可调低（默认 500），且逐轮推进不丢尝试。
func TestSeedBillingPendingLimit(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Minute)
	SetBillingSeedLimit(1)

	reqs := make([]int64, 0, 3)
	for i := 0; i < 3; i++ {
		reqID := f.newRequest(t, domain.RequestSucceeded, started)
		f.addAttempt(t, reqID, 1, started, true, domain.AttemptData{
			UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200,
			UpstreamClientRequestID: fmt.Sprintf("cid-limit-%d", i),
		})
		reqs = append(reqs, reqID)
	}
	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if got := f.count(t, "billing_pending"); got != 1 {
		t.Fatalf("first seed rows = %d, want 1 (limit)", got)
	}
	for i := 0; i < 3; i++ {
		if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
			t.Fatalf("seed round %d: %v", i, err)
		}
	}
	if got := f.count(t, "billing_pending"); got != 3 {
		t.Fatalf("all attempts should be queued after rounds, got %d", got)
	}
}

// FR-BILL-001：跨两个业务日的尝试各建一条任务；pending.day 取发起时间所在业务日。
func TestSeedBillingPendingCrossBusinessDayCreatesTwoTasks(t *testing.T) {
	f := newBillingFixture(t)
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	SetBillingLocation(loc)

	// 2026-12-15 23:30 +08 发起，2026-12-16 00:30 +08 完成。
	started := time.Date(2026, 12, 15, 23, 30, 0, 0, loc)
	finished := time.Date(2026, 12, 16, 0, 30, 0, 0, loc)
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, loc)
	reqID := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqID, 1, started, true, domain.AttemptData{
		UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200,
		UpstreamClientRequestID: "cid-cross-day", FinishedAt: &finished,
	})
	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("seed: %v", err)
	}
	p := f.pending(t, reqID, 1)
	if p.Day != "2026-12-15" {
		t.Fatalf("pending day = %q, want started day 2026-12-15", p.Day)
	}
	for _, day := range []string{"2026-12-15", "2026-12-16"} {
		task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", day)
		if err != nil {
			t.Fatalf("task for %s missing: %v", day, err)
		}
		if task.Page != 1 || task.Total != -1 {
			t.Fatalf("task %s cursor = %+v", day, task)
		}
	}
}

// FR-BILL-001：既有 pending 行超过 7 天由播种清理为 expired（无需等扫描）。
func TestSeedBillingPendingExpiresExistingPending(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	started := now.Add(-30 * time.Minute)
	reqID := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqID, 1, started, true, domain.AttemptData{
		UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-expire-later",
	})
	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if p := f.pending(t, reqID, 1); p.Status != domain.BillingStatusPending {
		t.Fatalf("status = %q, want pending", p.Status)
	}

	later := now.Add(8 * 24 * time.Hour)
	if err := f.store.SeedBillingPending(f.ctx, later); err != nil {
		t.Fatalf("seed later: %v", err)
	}
	p := f.pending(t, reqID, 1)
	if p.Status != domain.BillingStatusExpired {
		t.Fatalf("status after 7d = %q, want expired", p.Status)
	}
	b := f.pendingBilling(t, reqID, 1)
	if b.Status != domain.BillingStatusExpired || b.ReconcileError != domain.ReconcileWindowExpired {
		t.Fatalf("expired billing JSON = %+v", b)
	}
	if b.RequestID != "client:cid-expire-later" {
		t.Fatalf("expired row must keep requestId, got %q", b.RequestID)
	}
	// 过期行不再产生扫描任务（即使任务还在活动窗口内，也没有 pending 行撑着）。
	tasks, err := f.store.DueBillingTasks(f.ctx, later, 30)
	if err != nil {
		t.Fatalf("due tasks: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("expired pending must not keep tasks due: %+v", tasks)
	}
}

// FR-BILL-006/012/013：精确 ID 匹配后写 matches、billing JSON（Derived 费用与 costCheck）、
// matched_at、删账本缓存、写 token_log_rates。
func TestApplyBillingPageMatchesAndWritesEvidence(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Minute)
	reqID := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqID, 1, started, true, domain.AttemptData{
		UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-match",
	})
	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("seed: %v", err)
	}
	task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("task missing: %v", err)
	}
	rec := usageRow(101, now.Add(-5*time.Minute), "cid-match", "DeepSeek-V4-Pro")
	out, err := f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{rec}, 1, now, testTiming())
	if err != nil {
		t.Fatalf("apply page: %v", err)
	}
	if len(out.Matched) != 1 {
		t.Fatalf("matched = %d, want 1", len(out.Matched))
	}
	if out.Task.Page != 1 || out.Task.Total != -1 || out.Task.ScanCount != 1 {
		t.Fatalf("round should complete: %+v", out.Task)
	}
	if out.Task.CheckpointID != 101 || out.Task.CheckpointHit {
		t.Fatalf("first round should advance checkpoint to head without a hit: %+v", out.Task)
	}
	if out.Task.LastError != "" {
		t.Fatalf("unexpected lastError %q", out.Task.LastError)
	}

	p := f.pending(t, reqID, 1)
	if p.Status != domain.BillingStatusMatched {
		t.Fatalf("pending status = %q, want matched", p.Status)
	}
	if !p.MatchedAt.Valid || p.MatchedAt.String != billingTime(now) {
		t.Fatalf("matched_at = %v, want %q", p.MatchedAt, billingTime(now))
	}
	b := f.pendingBilling(t, reqID, 1)
	if b.Status != domain.BillingStatusMatched || b.RequestID != "client:cid-match" {
		t.Fatalf("matched billing JSON = %+v", b)
	}
	if b.ActualCostUSD == nil || *b.ActualCostUSD != "0.00036" {
		t.Fatalf("actualCostUsd = %v, want 0.00036", b.ActualCostUSD)
	}
	requestRows, err := f.store.ListRequests(f.ctx, domain.RequestFilter{Page: 1, PageSize: 20})
	if err != nil || len(requestRows) != 1 {
		t.Fatalf("list reconciled request: rows=%d err=%v", len(requestRows), err)
	}
	if requestRows[0].UpstreamActualCostUSD == nil || *requestRows[0].UpstreamActualCostUSD != "0.00036" {
		t.Fatalf("request upstream actual cost = %v, want 0.00036", requestRows[0].UpstreamActualCostUSD)
	}
	detailRecord, err := f.store.GetRequest(f.ctx, reqID)
	if err != nil || detailRecord.UpstreamActualCostUSD == nil || *detailRecord.UpstreamActualCostUSD != "0.00036" {
		t.Fatalf("request detail upstream actual cost = %v, err=%v", detailRecord.UpstreamActualCostUSD, err)
	}
	if b.ListedCostUSD == nil || *b.ListedCostUSD != "0.0004" {
		t.Fatalf("listedCostUsd = %v, want 0.0004", b.ListedCostUSD)
	}
	if b.RateMultiplier == nil || *b.RateMultiplier != "0.9" {
		t.Fatalf("rateMultiplier = %v", b.RateMultiplier)
	}
	if b.CostSource != domain.CostSourceActual {
		t.Fatalf("costSource = %q, want actual", b.CostSource)
	}
	if b.CostCheck != domain.CostCheckOK {
		t.Fatalf("costCheck = %q, want ok", b.CostCheck)
	}
	if b.InputTokens == nil || *b.InputTokens != 1000 || b.OutputTokens == nil || *b.OutputTokens != 500 ||
		b.CacheReadTokens == nil || *b.CacheReadTokens != 200 || b.CacheCreationTokens == nil || *b.CacheCreationTokens != 100 {
		t.Fatalf("tokens = %+v", b)
	}
	if b.InputCostUSD == nil || *b.InputCostUSD != "0.0003" || b.OutputCostUSD == nil || *b.OutputCostUSD != "0.0001" {
		t.Fatalf("component costs = %+v", b)
	}

	// billing_matches：唯一一行，external_id 为上游 usage 行 ID，matched_at 同值。
	var matchCount int
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM billing_matches WHERE request_id=? AND sequence=?`, reqID, 1).Scan(&matchCount); err != nil {
		t.Fatalf("count matches: %v", err)
	}
	if matchCount != 1 {
		t.Fatalf("billing_matches rows = %d, want 1", matchCount)
	}
	var extID, matchedAt string
	var matchAccount int64
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT account_id, external_id, matched_at FROM billing_matches WHERE request_id=? AND sequence=?`, reqID, 1).Scan(&matchAccount, &extID, &matchedAt); err != nil {
		t.Fatalf("read match: %v", err)
	}
	if matchAccount != f.account.ID || extID != "101" || matchedAt != billingTime(now) {
		t.Fatalf("match row = account %d external %q matched_at %q", matchAccount, extID, matchedAt)
	}

	// 匹配成功后删除账本缓存行。
	if got := f.count(t, "billing_ledger"); got != 0 {
		t.Fatalf("billing_ledger rows after match = %d, want 0", got)
	}

	// token_log_rates：写入实测倍率（rate=0.9，occurred_at=尝试发起时间，request_id=下游请求 ID）。
	var rate, occurredAt, rateMatchedAt string
	var tokenID, rateRequestID int64
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT token_id, rate, occurred_at, matched_at, request_id FROM token_log_rates`).
		Scan(&tokenID, &rate, &occurredAt, &rateMatchedAt, &rateRequestID); err != nil {
		t.Fatalf("read token_log_rates: %v", err)
	}
	if tokenID != f.token.ID || rate != "0.9" || occurredAt != billingTime(started) || rateMatchedAt != billingTime(now) || rateRequestID != reqID {
		t.Fatalf("token_log_rates row = token %d rate %q occurred %q matched %q request %d", tokenID, rate, occurredAt, rateMatchedAt, rateRequestID)
	}

	// 重复读回同一页：不得重复匹配、不得重新缓存（尚未匹配条件 + matches 守卫）。
	recAgain := plainUsageRow(101, now.Add(-5*time.Minute), "cid-match", "deepseek-v4-pro")
	taskAfter, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	out2, err := f.store.ApplyBillingPage(f.ctx, taskAfter, []domain.Sub2APIUsageRecord{recAgain}, 1, now, testTiming())
	if err != nil {
		t.Fatalf("apply page again: %v", err)
	}
	if len(out2.Matched) != 0 {
		t.Fatalf("already matched pending must not match twice: %+v", out2.Matched)
	}
	if got := f.count(t, "billing_ledger"); got != 0 {
		t.Fatalf("matched row must not be re-cached: ledger rows = %d", got)
	}
	if got := f.count(t, "billing_matches"); got != 1 {
		t.Fatalf("billing_matches rows = %d, want 1", got)
	}
}

// FR-BILL-013：匹配行按恒等式补全（Derived）并校验 costCheck；上游报出的金额永不被改写；
// 仍无实际费用时退回 quota 换算并标 quota_derived；缺倍率时用 actual÷listed 作实测倍率。
func TestMatchedBillingDerivationAndCostCheck(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	str := func(s string) *string { return &s }
	in, out := int64(1000), int64(500)
	baseRec := func(id int64, clientID string) domain.Sub2APIUsageRecord {
		return domain.Sub2APIUsageRecord{
			ID: id, RequestID: "client:" + clientID, Model: "deepseek-v4-pro",
			CreatedAt:    now.Add(-5 * time.Minute).Format(time.RFC3339Nano),
			InputTokens:  &in,
			OutputTokens: &out,
		}
	}
	runCase := func(t *testing.T, mutate func(*domain.Sub2APIUsageRecord)) (domain.UpstreamBilling, int, string) {
		t.Helper()
		f := newBillingFixture(t)
		started := now.Add(-10 * time.Minute)
		reqID := f.newRequest(t, domain.RequestSucceeded, started)
		f.addAttempt(t, reqID, 1, started, true, domain.AttemptData{
			UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-derive",
		})
		if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
			t.Fatalf("seed: %v", err)
		}
		task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
		if err != nil {
			t.Fatalf("task: %v", err)
		}
		rec := baseRec(1001, "cid-derive")
		mutate(&rec)
		outcome, err := f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{rec}, 1, now, testTiming())
		if err != nil {
			t.Fatalf("apply page: %v", err)
		}
		if len(outcome.Matched) != 1 {
			t.Fatalf("matched = %d, want 1", len(outcome.Matched))
		}
		b := f.pendingBilling(t, reqID, 1)
		var rateRows int
		var rateText string
		if err := f.store.db.QueryRowContext(f.ctx, `SELECT COUNT(*), COALESCE(MAX(rate),'') FROM token_log_rates`).Scan(&rateRows, &rateText); err != nil {
			t.Fatalf("read token_log_rates: %v", err)
		}
		return b, rateRows, rateText
	}

	// 1) listed 与 actual 都缺：由四段之和补 listed、由 listed × rate 补 actual，标 rate_derived。
	b, rateRows, rateText := runCase(t, func(rec *domain.Sub2APIUsageRecord) {
		rec.InputCostUSD = str("0.0003")
		rec.OutputCostUSD = str("0.0001")
		rec.CacheReadCostUSD = str("0")
		rec.CacheCreationCostUSD = str("0")
		rec.RateMultiplier = str("0.9")
	})
	if b.ListedCostUSD == nil || *b.ListedCostUSD != "0.0004" {
		t.Fatalf("derived listedCostUsd = %v, want 0.0004", b.ListedCostUSD)
	}
	if b.ActualCostUSD == nil || *b.ActualCostUSD != "0.00036" {
		t.Fatalf("derived actualCostUsd = %v, want 0.00036", b.ActualCostUSD)
	}
	if b.CostSource != domain.CostSourceRateDerived {
		t.Fatalf("costSource = %q, want rate_derived", b.CostSource)
	}
	if b.CostCheck != domain.CostCheckOK {
		t.Fatalf("costCheck = %q, want ok", b.CostCheck)
	}
	if rateRows != 1 || rateText != "0.9" {
		t.Fatalf("token_log_rates = %d rows rate %q, want 1/0.9", rateRows, rateText)
	}

	// 2) actual 与 listed×rate 不一致：保留上游原值，costCheck=rate_mismatch。
	b, _, _ = runCase(t, func(rec *domain.Sub2APIUsageRecord) {
		rec.InputCostUSD = str("0.0003")
		rec.OutputCostUSD = str("0.0001")
		rec.CacheReadCostUSD = str("0")
		rec.CacheCreationCostUSD = str("0")
		rec.ListedCostUSD = str("0.0004")
		rec.ActualCostUSD = str("0.0005")
		rec.RateMultiplier = str("0.9")
	})
	if b.ActualCostUSD == nil || *b.ActualCostUSD != "0.0005" {
		t.Fatalf("upstream actual must not be rewritten: %v", b.ActualCostUSD)
	}
	if b.CostSource != domain.CostSourceActual {
		t.Fatalf("costSource = %q, want actual", b.CostSource)
	}
	if b.CostCheck != domain.CostCheckRateMismatch {
		t.Fatalf("costCheck = %q, want rate_mismatch", b.CostCheck)
	}

	// 3) 四段之和 ≠ listed：costCheck=components_mismatch。
	b, _, _ = runCase(t, func(rec *domain.Sub2APIUsageRecord) {
		rec.InputCostUSD = str("0.0003")
		rec.OutputCostUSD = str("0.0001")
		rec.CacheReadCostUSD = str("0")
		rec.CacheCreationCostUSD = str("0")
		rec.ListedCostUSD = str("0.0005")
		rec.ActualCostUSD = str("0.00045")
		rec.RateMultiplier = str("0.9")
	})
	if b.CostCheck != domain.CostCheckComponentsMismatch {
		t.Fatalf("costCheck = %q, want components_mismatch", b.CostCheck)
	}

	// 4) 没有任何费用字段但有 quota：退回 quota 换算（quota ÷ 500000），标 quota_derived。
	b, rateRows, _ = runCase(t, func(rec *domain.Sub2APIUsageRecord) {
		rec.QuotaUnits = ptrInt64(250)
	})
	if b.ActualCostUSD == nil || *b.ActualCostUSD != "0.0005" {
		t.Fatalf("quota-derived actualCostUsd = %v, want 0.0005", b.ActualCostUSD)
	}
	if b.CostSource != domain.CostSourceQuotaDerived {
		t.Fatalf("costSource = %q, want quota_derived", b.CostSource)
	}
	if b.CostCheck != domain.CostCheckIncomplete {
		t.Fatalf("costCheck = %q, want incomplete", b.CostCheck)
	}
	if rateRows != 0 {
		t.Fatalf("quota-only row has no rate evidence, got %d token_log_rates rows", rateRows)
	}

	// 5) 缺 rate_multiplier 时用 actual ÷ listed 作为实测倍率证据。
	b, rateRows, rateText = runCase(t, func(rec *domain.Sub2APIUsageRecord) {
		rec.InputCostUSD = str("0.0003")
		rec.OutputCostUSD = str("0.0001")
		rec.CacheReadCostUSD = str("0")
		rec.CacheCreationCostUSD = str("0")
		rec.ListedCostUSD = str("0.0004")
		rec.ActualCostUSD = str("0.00036")
	})
	if b.CostSource != domain.CostSourceActual {
		t.Fatalf("costSource = %q, want actual", b.CostSource)
	}
	if b.RateMultiplier != nil {
		t.Fatalf("rateMultiplier must stay nil when upstream omitted it, got %q", *b.RateMultiplier)
	}
	if rateRows != 1 || rateText != "0.9" {
		t.Fatalf("ratio rate evidence = %d rows %q, want 1/0.9", rateRows, rateText)
	}
}

// FR-BILL-006：多条 pending 或唯一账本不成立时不匹配（保留缓存，不猜测）。
func TestMatchRequiresSinglePendingAndSingleLedger(t *testing.T) {
	t.Run("multiple pending", func(t *testing.T) {
		f := newBillingFixture(t)
		now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		started := now.Add(-10 * time.Minute)
		// 同一 (account, client id, model) 出现两条 pending（例如一次重试复用了关联 ID）。
		req1 := f.newRequest(t, domain.RequestSucceeded, started)
		f.addAttempt(t, req1, 1, started, true, domain.AttemptData{
			UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-dup",
		})
		req2 := f.newRequest(t, domain.RequestSucceeded, started)
		f.addAttempt(t, req2, 1, started, true, domain.AttemptData{
			UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-dup",
		})
		if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
			t.Fatalf("seed: %v", err)
		}
		task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
		if err != nil {
			t.Fatalf("task: %v", err)
		}
		rec := usageRow(201, now.Add(-5*time.Minute), "cid-dup", "deepseek-v4-pro")
		out, err := f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{rec}, 1, now, testTiming())
		if err != nil {
			t.Fatalf("apply page: %v", err)
		}
		if len(out.Matched) != 0 {
			t.Fatalf("multiple pending must not match, got %+v", out.Matched)
		}
		if f.pending(t, req1, 1).Status != domain.BillingStatusPending || f.pending(t, req2, 1).Status != domain.BillingStatusPending {
			t.Fatal("both pending rows must stay pending")
		}
		if got := f.count(t, "billing_ledger"); got != 1 {
			t.Fatalf("unmatched ledger row should stay cached, got %d", got)
		}
	})

	t.Run("two ledger rows for one request", func(t *testing.T) {
		f := newBillingFixture(t)
		now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		started := now.Add(-10 * time.Minute)
		reqID := f.newRequest(t, domain.RequestSucceeded, started)
		f.addAttempt(t, reqID, 1, started, true, domain.AttemptData{
			UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-two-ledger",
		})
		if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
			t.Fatalf("seed: %v", err)
		}
		task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
		if err != nil {
			t.Fatalf("task: %v", err)
		}
		// 两行上游记录都带同一个 client:<id>（例如上游把一次调用拆成两条账单）。
		newer := usageRow(302, now.Add(-4*time.Minute), "cid-two-ledger", "deepseek-v4-pro")
		older := usageRow(301, now.Add(-6*time.Minute), "cid-two-ledger", "deepseek-v4-pro")
		out, err := f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{newer, older}, 2, now, testTiming())
		if err != nil {
			t.Fatalf("apply page: %v", err)
		}
		if len(out.Matched) != 0 {
			t.Fatalf("ambiguous ledger must not match, got %+v", out.Matched)
		}
		if got := f.pending(t, reqID, 1); got.Status != domain.BillingStatusPending {
			t.Fatalf("pending status = %q, want pending", got.Status)
		}
		if got := f.count(t, "billing_ledger"); got != 2 {
			t.Fatalf("ledger rows = %d, want 2", got)
		}
		if got := f.count(t, "billing_matches"); got != 0 {
			t.Fatalf("billing_matches = %d, want 0", got)
		}
	})

	t.Run("conflicted ledger row never matches", func(t *testing.T) {
		f := newBillingFixture(t)
		now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		started := now.Add(-10 * time.Minute)
		reqID := f.newRequest(t, domain.RequestSucceeded, started)
		f.addAttempt(t, reqID, 1, started, true, domain.AttemptData{
			UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-conflict",
		})
		if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
			t.Fatalf("seed: %v", err)
		}
		task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
		if err != nil {
			t.Fatalf("task: %v", err)
		}
		// 同一外部行 ID 先被另一请求占用（第 1 页），随后又以 cid-conflict 出现（第 2 页）→
		// 标 conflicted、保留旧值、不参与匹配。
		first := usageRow(401, now.Add(-6*time.Minute), "cid-other", "deepseek-v4-pro")
		if _, err := f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{first}, 1, now, testTiming()); err != nil {
			t.Fatalf("apply page1: %v", err)
		}
		task, _ = f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
		second := usageRow(401, now.Add(-5*time.Minute), "cid-conflict", "deepseek-v4-pro")
		out, err := f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{second}, 1, now.Add(time.Minute), testTiming())
		if err != nil {
			t.Fatalf("apply page2: %v", err)
		}
		if len(out.Matched) != 0 {
			t.Fatalf("conflicted ledger must not match, got %+v", out.Matched)
		}
		outcome, err := f.store.MatchCachedBilling(f.ctx, now.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("match cached: %v", err)
		}
		if len(outcome.Matched) != 0 {
			t.Fatalf("conflicted ledger must not match locally either, got %+v", outcome.Matched)
		}
		var conflicted int
		if err := f.store.db.QueryRowContext(f.ctx, `SELECT conflicted FROM billing_ledger WHERE account_id=? AND external_id='401'`, f.account.ID).Scan(&conflicted); err != nil {
			t.Fatalf("read conflicted: %v", err)
		}
		if conflicted != 1 {
			t.Fatalf("conflicted = %d, want 1", conflicted)
		}
		if got := f.pending(t, reqID, 1); got.Status != domain.BillingStatusPending {
			t.Fatalf("pending status = %q, want pending", got.Status)
		}
	})
}

// FR-BILL-004/005：页几何/行级严格校验拒绝整页；游标 CAS 冲突回滚。
func TestApplyBillingPageRejectsInvalidPagesAndCASConflict(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	f.seedProbeTask(t, "deepseek-v4-pro", now.Add(-time.Minute), "probe-invalid")
	task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("task: %v", err)
	}
	at := now.Add(-5 * time.Minute)
	good := plainUsageRow(501, at, "cid-a", "deepseek-v4-pro")

	cases := []struct {
		name    string
		page    int
		total   int
		records []domain.Sub2APIUsageRecord
	}{
		{name: "page zero", page: 0, total: 0, records: nil},
		{name: "short page", page: 1, total: 2, records: nil},
		{name: "len exceeds page size", page: 1, total: 21, records: make([]domain.Sub2APIUsageRecord, 21)},
		{name: "negative total", page: 1, total: -1, records: nil},
		{
			name: "model mismatch", page: 1, total: 1,
			records: []domain.Sub2APIUsageRecord{plainUsageRow(502, at, "cid-b", "other-model")},
		},
		{
			name: "business day mismatch", page: 1, total: 1,
			records: []domain.Sub2APIUsageRecord{plainUsageRow(503, at.Add(-24*time.Hour), "cid-c", "deepseek-v4-pro")},
		},
		{
			name: "ascending order", page: 1, total: 2,
			records: []domain.Sub2APIUsageRecord{
				plainUsageRow(504, at.Add(-2*time.Minute), "cid-d", "deepseek-v4-pro"),
				plainUsageRow(505, at.Add(-time.Minute), "cid-e", "deepseek-v4-pro"),
			},
		},
		{
			name: "duplicate id", page: 1, total: 2,
			records: []domain.Sub2APIUsageRecord{
				plainUsageRow(506, at, "cid-f", "deepseek-v4-pro"),
				plainUsageRow(506, at.Add(-time.Minute), "cid-g", "deepseek-v4-pro"),
			},
		},
		{
			name: "bad created_at", page: 1, total: 1,
			records: []domain.Sub2APIUsageRecord{{
				ID: 507, RequestID: "client:cid-h", Model: "deepseek-v4-pro", CreatedAt: "not-a-time",
				InputTokens: ptrInt64(1), OutputTokens: ptrInt64(1),
			}},
		},
		{
			name: "non-positive id", page: 1, total: 1,
			records: []domain.Sub2APIUsageRecord{plainUsageRow(0, at, "cid-i", "deepseek-v4-pro")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			taskCopy := task
			taskCopy.Page = tc.page
			_, err := f.store.ApplyBillingPage(f.ctx, taskCopy, tc.records, tc.total, now, testTiming())
			if !errors.Is(err, ErrBillingInvalidPage) {
				t.Fatalf("err = %v, want ErrBillingInvalidPage", err)
			}
		})
	}
	// 全部非法页都不得改动任何状态。
	if got := f.count(t, "billing_ledger"); got != 0 {
		t.Fatalf("invalid pages must not cache ledger rows, got %d", got)
	}
	after, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil || after.CursorVersion != task.CursorVersion || after.Page != task.Page || !after.NextAt.Equal(task.NextAt) {
		t.Fatalf("invalid pages must not move cursor: %+v err=%v", after, err)
	}

	// CAS 冲突：任务在读取后被并发修改（如操作员改页大小）→ 提交整页回滚。
	res, err := f.store.db.ExecContext(f.ctx, `UPDATE billing_tasks SET cursor_version=cursor_version+1 WHERE account_id=? AND model=? AND day=?`,
		f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("bump cursor: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("bump cursor affected %d rows", n)
	}
	_, err = f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{good}, 1, now, testTiming())
	if !errors.Is(err, ErrBillingCursorConflict) {
		t.Fatalf("err = %v, want ErrBillingCursorConflict", err)
	}
	if got := f.count(t, "billing_ledger"); got != 0 {
		t.Fatalf("conflicted page must roll back ledger cache, got %d", got)
	}
}

// 构造 n 条严格倒序的 usage 行：id 从 baseID+n-1（最新）到 baseID（最旧），时间每分钟递减。
func paginatedUsageRows(baseID int64, newestAt time.Time, n int, model string) []domain.Sub2APIUsageRecord {
	rows := make([]domain.Sub2APIUsageRecord, 0, n)
	for i := 0; i < n; i++ {
		id := baseID + int64(n-1-i)
		at := newestAt.Add(-time.Duration(i) * time.Minute)
		rows = append(rows, plainUsageRow(id, at, fmt.Sprintf("cid-row-%d", id), model))
	}
	return rows
}

// FR-BILL-005：检查点命中（(time,id) 双字段相等）→ 单调前进到冻结头部、scan_count+1、
// 回到第 1 页、下一轮 +RoundInterval。
func TestCheckpointHitAndAdvance(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	base := now.Add(-2 * time.Hour)
	f.seedProbeTask(t, "deepseek-v4-pro", base, "probe-checkpoint")
	task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("task: %v", err)
	}

	// 第一轮：25 行、页大小 20 → 第 1 页 20 行，第 2 页 5 行到末页 → 完成，检查点=冻结头部=最新行。
	round1 := paginatedUsageRows(1001, base.Add(30*time.Minute), 25, "deepseek-v4-pro")
	out, err := f.store.ApplyBillingPage(f.ctx, task, round1[:20], 25, now, testTiming())
	if err != nil {
		t.Fatalf("round1 page1: %v", err)
	}
	if out.Task.Page != 2 || out.Task.Total != 25 || out.Task.HeadID != 1025 {
		t.Fatalf("after round1 page1: %+v", out.Task)
	}
	if out.Task.CheckpointID != 0 {
		t.Fatalf("checkpoint must not advance before round completes: %d", out.Task.CheckpointID)
	}
	task, _ = f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	out, err = f.store.ApplyBillingPage(f.ctx, task, round1[20:], 25, now.Add(time.Minute), testTiming())
	if err != nil {
		t.Fatalf("round1 page2: %v", err)
	}
	if out.Task.Page != 1 || out.Task.Total != -1 || out.Task.ScanCount != 1 {
		t.Fatalf("round1 should complete: %+v", out.Task)
	}
	if out.Task.CheckpointID != 1025 || !out.Task.CheckpointTime.Equal(usageTime(t, round1[0])) {
		t.Fatalf("checkpoint = (%s,%d), want newest row (time,%d)", out.Task.CheckpointTime, out.Task.CheckpointID, 1025)
	}
	if got := out.Task.NextAt.Sub(now.Add(time.Minute)); got != 5*time.Minute {
		t.Fatalf("next_at after round = +%s, want +5m", got)
	}
	if out.Task.HeadID != 0 {
		t.Fatalf("head must reset after completed round, got %d", out.Task.HeadID)
	}

	// 第二轮：头部新增 20 行（新 id 2001..2020），旧行整体后移 → 第 1 页全是新行（不含旧检查点），
	// 第 2 页以旧检查点 1025 开头 → 命中；检查点前进到新头部 2020。
	task, _ = f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	newRows := paginatedUsageRows(2001, base.Add(60*time.Minute), 20, "deepseek-v4-pro")
	// 新行时间必须全部晚于旧行最新时间；上面 newestAt=+60m，依次递减 1 分钟，仍在旧行之上。
	total := 45
	out, err = f.store.ApplyBillingPage(f.ctx, task, newRows, total, now.Add(6*time.Minute), testTiming())
	if err != nil {
		t.Fatalf("round2 page1: %v", err)
	}
	if out.Task.Page != 2 || out.Task.CheckpointID != 1025 {
		t.Fatalf("round2 page1 must keep old checkpoint and continue: %+v", out.Task)
	}
	// 第 2 页 = 旧行 1025..1006（20 行），以命中检查点 1025 开头。
	task, _ = f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	page2 := round1[:20]
	out, err = f.store.ApplyBillingPage(f.ctx, task, page2, total, now.Add(7*time.Minute), testTiming())
	if err != nil {
		t.Fatalf("round2 page2: %v", err)
	}
	if !out.Task.CheckpointHit {
		t.Fatal("checkpoint hit must be recorded")
	}
	if out.Task.Page != 1 || out.Task.Total != -1 || out.Task.ScanCount != 2 {
		t.Fatalf("round2 should complete on hit: %+v", out.Task)
	}
	if out.Task.CheckpointID != 2020 {
		t.Fatalf("checkpoint must advance to new frozen head 2020, got %d", out.Task.CheckpointID)
	}
	if !out.Task.CheckpointTime.Equal(usageTime(t, newRows[0])) {
		t.Fatalf("checkpoint time = %s, want %s", out.Task.CheckpointTime, usageTime(t, newRows[0]))
	}
	if out.Task.HeadID != 0 {
		t.Fatalf("head must reset, got %d", out.Task.HeadID)
	}
	if out.Task.LastError != "" {
		t.Fatalf("lastError = %q, want empty", out.Task.LastError)
	}
}

// FR-BILL-005：到末页仍没命中旧检查点 → checkpoint_missing、+RoundGap、保留旧检查点。
func TestCheckpointMissing(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	base := now.Add(-2 * time.Hour)
	f.seedProbeTask(t, "deepseek-v4-pro", base, "probe-missing")
	task, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")

	// 第一轮建立检查点（5 行一页到末页）。
	round1 := paginatedUsageRows(3001, base.Add(10*time.Minute), 5, "deepseek-v4-pro")
	out, err := f.store.ApplyBillingPage(f.ctx, task, round1, 5, now, testTiming())
	if err != nil {
		t.Fatalf("round1: %v", err)
	}
	if out.Task.CheckpointID != 3005 {
		t.Fatalf("checkpoint = %d, want 3005", out.Task.CheckpointID)
	}

	// 第二轮：最新行（含检查点 3005）被上游删除，只剩更旧的 4 行 → 到末页未命中。
	task, _ = f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	older := []domain.Sub2APIUsageRecord{
		plainUsageRow(3001, base.Add(6*time.Minute), "cid-row-3001", "deepseek-v4-pro"),
		plainUsageRow(3000, base.Add(5*time.Minute), "cid-row-3000", "deepseek-v4-pro"),
		plainUsageRow(2999, base.Add(4*time.Minute), "cid-row-2999", "deepseek-v4-pro"),
		plainUsageRow(2998, base.Add(3*time.Minute), "cid-row-2998", "deepseek-v4-pro"),
	}
	out, err = f.store.ApplyBillingPage(f.ctx, task, older, 4, now.Add(6*time.Minute), testTiming())
	if err != nil {
		t.Fatalf("round2: %v", err)
	}
	if out.Task.LastError != "checkpoint_missing" {
		t.Fatalf("lastError = %q, want checkpoint_missing", out.Task.LastError)
	}
	if out.Task.Page != 1 || out.Task.Total != -1 || !out.Task.Approximate {
		t.Fatalf("checkpoint_missing state = %+v", out.Task)
	}
	if out.Task.CheckpointID != 3005 {
		t.Fatalf("old checkpoint must be preserved, got %d", out.Task.CheckpointID)
	}
	if got := out.Task.NextAt.Sub(now.Add(6 * time.Minute)); got != 30*time.Minute {
		t.Fatalf("next_at after checkpoint_missing = +%s, want +30m", got)
	}
	if out.Task.ScanCount != 1 {
		t.Fatalf("scan_count must not advance without a certified round: %d", out.Task.ScanCount)
	}
}

// FR-BILL-005：总数变少且未命中 → 重开本轮并标 approximate（检查点不变）。
func TestTotalShrinkResetsRound(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	base := now.Add(-2 * time.Hour)
	f.seedProbeTask(t, "deepseek-v4-pro", base, "probe-drift")
	task, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")

	rows := paginatedUsageRows(4001, base.Add(40*time.Minute), 25, "deepseek-v4-pro")
	out, err := f.store.ApplyBillingPage(f.ctx, task, rows[:20], 25, now, testTiming())
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if out.Task.Page != 2 || out.Task.Total != 25 || out.Task.HeadID != 4025 {
		t.Fatalf("after page1: %+v", out.Task)
	}

	// 第 2 页期间总数从 25 缩到 23（删除最旧 2 行），且未命中检查点 → drift。
	task, _ = f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	page2 := rows[20:23] // 4021..? 取最旧 5 行中的 3 行；顺序保持倒序
	out, err = f.store.ApplyBillingPage(f.ctx, task, page2, 23, now.Add(time.Minute), testTiming())
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if out.Task.Page != 1 || out.Task.Total != -1 || !out.Task.Approximate {
		t.Fatalf("drift must reopen the round and mark approximate: %+v", out.Task)
	}
	if out.Task.HeadID != 0 {
		t.Fatalf("head must reset on drift, got %d", out.Task.HeadID)
	}
	if out.Task.CheckpointID != 0 {
		t.Fatalf("drift without hit must not advance checkpoint, got %d", out.Task.CheckpointID)
	}
	if out.Task.ScanCount != 0 {
		t.Fatalf("drift round is not certified: scan_count = %d", out.Task.ScanCount)
	}
	if got := out.Task.NextAt.Sub(now.Add(time.Minute)); got != time.Minute {
		t.Fatalf("next_at after drift = +%s, want page interval", got)
	}
}

// FR-BILL-005：整页重叠（新行插在头部导致第 2 页与第 1 页完全重复）→ 只标 approximate，
// 不重开本轮，继续向更旧的页扫。
func TestWholePageOverlapMarksApproximateOnly(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	base := now.Add(-2 * time.Hour)
	f.seedProbeTask(t, "deepseek-v4-pro", base, "probe-overlap")
	task, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")

	rows := paginatedUsageRows(5001, base.Add(40*time.Minute), 40, "deepseek-v4-pro")
	// total=60（页大小 20）：第 1 页 20 行、第 2 页 20 行，第 2 页不是末页（2*20 < 60）。
	out, err := f.store.ApplyBillingPage(f.ctx, task, rows[:20], 60, now, testTiming())
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if out.LastPosition == nil || out.LastPosition.ID != rows[19].ID {
		t.Fatalf("last position = %+v, want oldest row of page 1 (%d)", out.LastPosition, rows[19].ID)
	}
	page1Last := *out.LastPosition

	// 第 2 页与第 1 页完全相同（偏移被新插入顶掉）→ 没有比上一页最旧位置更旧的进展。
	task, _ = f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	in := testTiming()
	in.PreviousLast = &page1Last
	out, err = f.store.ApplyBillingPage(f.ctx, task, rows[:20], 60, now.Add(time.Minute), in)
	if err != nil {
		t.Fatalf("page2 overlap: %v", err)
	}
	if !out.Task.Approximate {
		t.Fatal("whole-page overlap must mark approximate (FR-BILL-005)")
	}
	if out.Task.Page != 3 || out.Task.Total != 60 {
		t.Fatalf("overlap must not reopen the round: %+v", out.Task)
	}
	if out.Task.HeadID != 5040 {
		t.Fatalf("head must stay frozen at %d, got %d", 5040, out.Task.HeadID)
	}
	if out.Task.LastError != "" {
		t.Fatalf("overlap is not an error, lastError = %q", out.Task.LastError)
	}

	// 正常推进的下一页（更旧的行）不标 approximate。
	f2 := newBillingFixture(t)
	f2.seedProbeTask(t, "deepseek-v4-pro", base, "probe-progress")
	task2, _ := f2.store.GetBillingTask(f2.ctx, f2.account.ID, "deepseek-v4-pro", "2026-12-15")
	out2, err := f2.store.ApplyBillingPage(f2.ctx, task2, rows[:20], 60, now, testTiming())
	if err != nil {
		t.Fatalf("progress page1: %v", err)
	}
	prev := *out2.LastPosition
	task2, _ = f2.store.GetBillingTask(f2.ctx, f2.account.ID, "deepseek-v4-pro", "2026-12-15")
	in2 := testTiming()
	in2.PreviousLast = &prev
	out2, err = f2.store.ApplyBillingPage(f2.ctx, task2, rows[20:], 60, now.Add(time.Minute), in2)
	if err != nil {
		t.Fatalf("progress page2: %v", err)
	}
	if out2.Task.Approximate {
		t.Fatal("normal progress must not be marked approximate")
	}
	if out2.Task.Page != 3 || out2.Task.Total != 60 || out2.Task.LastError != "" {
		t.Fatalf("normal progress page2 = %+v", out2.Task)
	}
}

// FR-BILL-003：先写 billing_reads 再放行联网；预算不足只推 next_at（不新增读取、不算错误）。
func TestReserveBillingReadBudgets(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	f.seedProbeTask(t, "deepseek-v4-pro", now.Add(-time.Hour), "probe-budget")
	task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("task: %v", err)
	}

	// 第 1 次：放行并写入一条读取审计；两个门的 next_at 推进 now+pageGap+jitter。
	accepted, err := f.store.ReserveBillingRead(f.ctx, task, now, time.Minute, 5*time.Second, 2, 30)
	if err != nil || !accepted {
		t.Fatalf("first reserve = %v, %v; want accepted", accepted, err)
	}
	if got := f.count(t, "billing_reads"); got != 1 {
		t.Fatalf("billing_reads = %d, want 1", got)
	}
	var originNext, accountNext string
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT next_at FROM billing_gates WHERE scope=?`, "origin:https://up.example.com").Scan(&originNext); err != nil {
		t.Fatalf("read origin gate: %v", err)
	}
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT next_at FROM billing_gates WHERE scope=?`, billingAccountScope(f.account.ID)).Scan(&accountNext); err != nil {
		t.Fatalf("read account gate: %v", err)
	}
	if want := billingTime(now.Add(65 * time.Second)); originNext != want || accountNext != want {
		t.Fatalf("gate next_at = %q/%q, want %q", originNext, accountNext, want)
	}

	// 门在生效期间（next_at 未到）：拒绝且不新增读取。
	accepted, err = f.store.ReserveBillingRead(f.ctx, task, now.Add(30*time.Second), 0, 0, 2, 30)
	if err != nil || accepted {
		t.Fatalf("reserve before gate passes = %v, %v; want blocked", accepted, err)
	}
	if got := f.count(t, "billing_reads"); got != 1 {
		t.Fatalf("blocked reserve must not log a read, got %d", got)
	}

	// 第 2 次（门到期后，pageGap=0）：放行；此时账号预算 2 已用满。
	second := now.Add(2 * time.Minute)
	accepted, err = f.store.ReserveBillingRead(f.ctx, task, second, 0, 0, 2, 30)
	if err != nil || !accepted {
		t.Fatalf("second reserve = %v, %v; want accepted", accepted, err)
	}
	if got := f.count(t, "billing_reads"); got != 2 {
		t.Fatalf("billing_reads = %d, want 2", got)
	}

	// 第 3 次：账号预算已满 → 拒绝、不新增读取行；任务 next_at 推到「本小时首读 + 3600s」。
	third := now.Add(4 * time.Minute)
	accepted, err = f.store.ReserveBillingRead(f.ctx, task, third, 0, 0, 2, 30)
	if err != nil || accepted {
		t.Fatalf("third reserve = %v, %v; want waiting", accepted, err)
	}
	if got := f.count(t, "billing_reads"); got != 2 {
		t.Fatalf("budget waiting must not log a read, got %d", got)
	}
	// 本小时首读 = now（第 1 次），push = now + 1h。
	pushed, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if want := now.Add(time.Hour); !pushed.NextAt.Equal(want) {
		t.Fatalf("task next_at = %s, want %s (first read + 3600s)", pushed.NextAt, want)
	}
	if got := pushed.LastError; got != "" {
		t.Fatalf("budget waiting is not an error, last_error = %q", got)
	}
	// 账号门也被推到同一时刻。
	var pushedGate string
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT next_at FROM billing_gates WHERE scope=?`, billingAccountScope(f.account.ID)).Scan(&pushedGate); err != nil {
		t.Fatalf("read pushed gate: %v", err)
	}
	if pushedGate != billingTime(now.Add(time.Hour)) {
		t.Fatalf("account gate next_at = %q, want %q", pushedGate, billingTime(now.Add(time.Hour)))
	}

	// 读取审计超过 48h 会在放行时被清理。
	old := now.Add(-49 * time.Hour)
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO billing_reads(origin, account_id, at) VALUES(?,?,?)`,
		"https://up.example.com", f.account.ID, billingTime(old)); err != nil {
		t.Fatalf("insert old read: %v", err)
	}
	accepted, err = f.store.ReserveBillingRead(f.ctx, task, now.Add(2*time.Hour), 0, 0, 10, 30)
	if err != nil || !accepted {
		t.Fatalf("reserve after budget window = %v, %v", accepted, err)
	}
	var oldCount int
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM billing_reads WHERE at < ?`, billingTime(now.Add(-48*time.Hour))).Scan(&oldCount); err != nil {
		t.Fatalf("count old reads: %v", err)
	}
	if oldCount != 0 {
		t.Fatalf("reads older than 48h must be pruned, got %d", oldCount)
	}
}

// FR-BILL-003：同源小时预算（默认 30 次）由同一站点的所有账号共享；不足时同源门与任务
// next_at 一起推到「本小时首读 + 3600s」，且不新增读取审计。
func TestReserveBillingReadOriginBudget(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	// 同一站点下的第二个账号/Key。
	account2, err := f.store.CreateAccount(f.ctx, domain.Account{
		SiteID: f.site.ID, Name: "billing-account-2", Credential: "enc", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create second account: %v", err)
	}
	token2, err := f.store.CreateToken(f.ctx, domain.UpstreamToken{
		AccountID: account2.ID, Name: "billing-key-2", Credential: "enc", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create second token: %v", err)
	}
	// 两个账号各有一条探测任务（无 pending）。
	if _, err := f.store.AddProbeBillingEvent(f.ctx, ProbeBillingEvent{
		TokenID: f.token.ID, AccountID: f.account.ID, Model: "model-a",
		Protocol: domain.ProtocolChat, Tier: "discovery", Status: domain.ProbePassed,
		HTTPStatus: 200, At: now.Add(-time.Hour), ExternalID: "probe-origin-a",
	}); err != nil {
		t.Fatalf("probe event 1: %v", err)
	}
	if _, err := f.store.AddProbeBillingEvent(f.ctx, ProbeBillingEvent{
		TokenID: token2.ID, AccountID: account2.ID, Model: "model-b",
		Protocol: domain.ProtocolChat, Tier: "discovery", Status: domain.ProbePassed,
		HTTPStatus: 200, At: now.Add(-time.Hour), ExternalID: "probe-origin-b",
	}); err != nil {
		t.Fatalf("probe event 2: %v", err)
	}
	task1, err := f.store.GetBillingTask(f.ctx, f.account.ID, "model-a", "2026-12-15")
	if err != nil {
		t.Fatalf("task 1: %v", err)
	}
	task2, err := f.store.GetBillingTask(f.ctx, account2.ID, "model-b", "2026-12-15")
	if err != nil {
		t.Fatalf("task 2: %v", err)
	}

	// 同源预算=1：账号 1 放行；账号 2 虽账号预算未满，但同源已满 → 等待。
	accepted, err := f.store.ReserveBillingRead(f.ctx, task1, now, 0, 0, 12, 1)
	if err != nil || !accepted {
		t.Fatalf("first origin read = %v, %v; want accepted", accepted, err)
	}
	accepted, err = f.store.ReserveBillingRead(f.ctx, task2, now.Add(time.Second), 0, 0, 12, 1)
	if err != nil || accepted {
		t.Fatalf("second origin read = %v, %v; want waiting", accepted, err)
	}
	reads, err := f.store.BillingReadCount(f.ctx, 0, "https://up.example.com", now.Add(-time.Hour))
	if err != nil || reads != 1 {
		t.Fatalf("origin billing_reads = %d err=%v, want 1", reads, err)
	}
	pushed, err := f.store.GetBillingTask(f.ctx, account2.ID, "model-b", "2026-12-15")
	if err != nil {
		t.Fatalf("get task 2: %v", err)
	}
	if want := now.Add(time.Hour); !pushed.NextAt.Equal(want) {
		t.Fatalf("waiting task next_at = %s, want %s", pushed.NextAt, want)
	}
	var originNext string
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT next_at FROM billing_gates WHERE scope=?`, "origin:https://up.example.com").Scan(&originNext); err != nil {
		t.Fatalf("read origin gate: %v", err)
	}
	if originNext != billingTime(now.Add(time.Hour)) {
		t.Fatalf("origin gate next_at = %q, want %q", originNext, billingTime(now.Add(time.Hour)))
	}
}

// FR-BILL-007/008：失败退避分档与 scope；401 暂停账号；resume 只清 account:<id> 的 paused。
func TestBillingReadFailedBackoffScopesAndResume(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	f.seedProbeTask(t, "deepseek-v4-pro", now.Add(-time.Hour), "probe-fail")
	task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("task: %v", err)
	}

	// 上游不可达：同源 scope，5/10/20/40/80/160 分钟阶梯。
	wantBackoff := []time.Duration{5, 10, 20, 40, 80, 160}
	for i, want := range wantBackoff {
		at := now.Add(time.Duration(i) * 24 * time.Hour)
		if err := f.store.BillingReadFailed(f.ctx, task, at, platform.UsageCodeUpstreamUnavailable, 0, false); err != nil {
			t.Fatalf("failure %d: %v", i, err)
		}
		var cooldown string
		var paused, failures int
		var lastErr string
		if err := f.store.db.QueryRowContext(f.ctx, `SELECT cooldown, paused, last_error, failures FROM billing_gates WHERE scope=?`,
			"origin:https://up.example.com").Scan(&cooldown, &paused, &lastErr, &failures); err != nil {
			t.Fatalf("read origin gate: %v", err)
		}
		if paused != 0 || lastErr != platform.UsageCodeUpstreamUnavailable || failures != i+1 {
			t.Fatalf("failure %d gate = paused %d lastError %q failures %d", i, paused, lastErr, failures)
		}
		if got := parseBillingTime(cooldown).Sub(at); got != want*time.Minute {
			t.Fatalf("failure %d cooldown = +%s, want +%s", i, got, want*time.Minute)
		}
		taskNow, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
		if err != nil {
			t.Fatalf("get task: %v", err)
		}
		if got := taskNow.NextAt.Sub(at); got != want*time.Minute {
			t.Fatalf("failure %d task next_at = +%s, want +%s", i, got, want*time.Minute)
		}
		if taskNow.LastError != platform.UsageCodeUpstreamUnavailable {
			t.Fatalf("failure %d task last_error = %q", i, taskNow.LastError)
		}
	}

	// 401：账号 scope、paused=1、15 分钟。
	at401 := now.Add(10 * 24 * time.Hour)
	if err := f.store.BillingReadFailed(f.ctx, task, at401, platform.UsageCodeUpstreamUnauthorized, 15*time.Minute, true); err != nil {
		t.Fatalf("401 failure: %v", err)
	}
	var cooldown string
	var paused int
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT cooldown, paused FROM billing_gates WHERE scope=?`, billingAccountScope(f.account.ID)).Scan(&cooldown, &paused); err != nil {
		t.Fatalf("read account gate: %v", err)
	}
	if paused != 1 || !parseBillingTime(cooldown).Equal(at401.Add(15*time.Minute)) {
		t.Fatalf("401 gate = paused %d cooldown %q", paused, cooldown)
	}
	// 同源门不受 401 影响（仍是上一次不可达留下的状态）。
	var originPaused int
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT paused FROM billing_gates WHERE scope=?`, "origin:https://up.example.com").Scan(&originPaused); err != nil {
		t.Fatalf("read origin gate: %v", err)
	}
	if originPaused != 0 {
		t.Fatalf("401 must not pause the origin, got paused=%d", originPaused)
	}

	// 403：同源 scope、paused=1、1 小时。
	at403 := now.Add(11 * 24 * time.Hour)
	if err := f.store.BillingReadFailed(f.ctx, task, at403, platform.UsageCodeUpstreamForbidden, time.Hour, true); err != nil {
		t.Fatalf("403 failure: %v", err)
	}
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT cooldown, paused FROM billing_gates WHERE scope=?`, "origin:https://up.example.com").Scan(&cooldown, &paused); err != nil {
		t.Fatalf("read origin gate: %v", err)
	}
	if paused != 1 || !parseBillingTime(cooldown).Equal(at403.Add(time.Hour)) {
		t.Fatalf("403 gate = paused %d cooldown %q", paused, cooldown)
	}

	// 小时预算（已有读取）与失败计数在 resume 后必须保留。
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO billing_reads(origin, account_id, at) VALUES(?,?,?)`,
		"https://up.example.com", f.account.ID, billingTime(at403)); err != nil {
		t.Fatalf("insert read: %v", err)
	}
	var failuresBefore int
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT failures FROM billing_gates WHERE scope=?`, billingAccountScope(f.account.ID)).Scan(&failuresBefore); err != nil {
		t.Fatalf("read failures: %v", err)
	}

	// resume：只清 account:<id> 的 paused 与原因；保留 cooldown、failures、reads、同源门。
	if err := f.store.ResumeAccountBilling(f.ctx, f.account.ID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	var accPaused, accFailures int
	var accReason string
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT cooldown, paused, last_error, failures FROM billing_gates WHERE scope=?`, billingAccountScope(f.account.ID)).
		Scan(&cooldown, &accPaused, &accReason, &accFailures); err != nil {
		t.Fatalf("read resumed account gate: %v", err)
	}
	if accPaused != 0 || accReason != "" {
		t.Fatalf("resume must clear paused and pause reason: paused=%d reason=%q", accPaused, accReason)
	}
	if !parseBillingTime(cooldown).Equal(at401.Add(15 * time.Minute)) {
		t.Fatalf("resume must keep cooldown, got %q", cooldown)
	}
	if accFailures != failuresBefore {
		t.Fatalf("resume must keep failures: %d -> %d", failuresBefore, accFailures)
	}
	if got := f.count(t, "billing_reads"); got != 1 {
		t.Fatalf("resume must keep hourly reads, got %d", got)
	}
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT paused FROM billing_gates WHERE scope=?`, "origin:https://up.example.com").Scan(&paused); err != nil {
		t.Fatalf("read origin gate: %v", err)
	}
	if paused != 1 {
		t.Fatalf("resume must not clear origin pause, got paused=%d", paused)
	}
	// 幂等：再次 resume 不报错、不改变状态。
	if err := f.store.ResumeAccountBilling(f.ctx, f.account.ID); err != nil {
		t.Fatalf("second resume: %v", err)
	}
	if err := f.store.ResumeAccountBilling(f.ctx, 999999); err != nil {
		t.Fatalf("resume unknown account must be idempotent no-op: %v", err)
	}
}

// FR-BILL-011：页大小默认 20、仅 20/50/100；值变化才重置该账号任务；非法值 → invalid_page_size。
func TestBillingOptionsGetSetReset(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	if got, err := f.store.GetBillingOptions(f.ctx, f.account.ID); err != nil || got != 20 {
		t.Fatalf("default options = %d, %v; want 20", got, err)
	}
	// 建一个任务并把它推进到第 2 页 + 检查点，模拟进行中的一轮。
	started := now.Add(-10 * time.Minute)
	reqID := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqID, 1, started, true, domain.AttemptData{
		UpstreamModel: "deepseek-v4-pro", HTTPStatus: 200, UpstreamClientRequestID: "cid-options",
	})
	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("seed: %v", err)
	}
	task, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	rows := paginatedUsageRows(6001, now.Add(-5*time.Minute), 25, "deepseek-v4-pro")
	out, err := f.store.ApplyBillingPage(f.ctx, task, rows[:20], 25, now, testTiming())
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if out.Task.Page != 2 || out.Task.HeadID != 6025 {
		t.Fatalf("setup round not in progress: %+v", out.Task)
	}
	// 设置检查点，确认重置会清 checkpoint_*。
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE billing_tasks SET checkpoint_time=?, checkpoint_id=?, checkpoint_hit=1 WHERE account_id=? AND model=? AND day=?`,
		billingTime(now), 6025, f.account.ID, "deepseek-v4-pro", "2026-12-15"); err != nil {
		t.Fatalf("set checkpoint: %v", err)
	}
	before, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")

	// 非法页大小：返回 invalid_page_size，选项与任务均不变。
	err = f.store.SetBillingOptions(f.ctx, f.account.ID, 30)
	var invalid *domain.ValidationError
	if !errors.As(err, &invalid) || invalid.Code != domain.CodeInvalidPageSize {
		t.Fatalf("invalid page size err = %v, want invalid_page_size", err)
	}
	if got, _ := f.store.GetBillingOptions(f.ctx, f.account.ID); got != 20 {
		t.Fatalf("invalid page size must not change options, got %d", got)
	}
	if after, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15"); after.CursorVersion != before.CursorVersion {
		t.Fatalf("invalid page size must not reset tasks")
	}

	// 改为 50：重置该账号任务（page=1,total=-1,head=0,checkpoint_*=0,cursor_version+1,page_size=50）。
	if err := f.store.SetBillingOptions(f.ctx, f.account.ID, 50); err != nil {
		t.Fatalf("set 50: %v", err)
	}
	if got, _ := f.store.GetBillingOptions(f.ctx, f.account.ID); got != 50 {
		t.Fatalf("options after set = %d, want 50", got)
	}
	after, err := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if after.Page != 1 || after.Total != -1 || after.HeadID != 0 || after.HeadTime != (time.Time{}) {
		t.Fatalf("task cursor not reset: %+v", after)
	}
	if after.CheckpointID != 0 || !after.CheckpointTime.IsZero() || after.CheckpointHit {
		t.Fatalf("checkpoint not reset: %+v", after)
	}
	if after.CursorVersion != before.CursorVersion+1 {
		t.Fatalf("cursor_version = %d, want %d", after.CursorVersion, before.CursorVersion+1)
	}
	if after.PageSize != 50 {
		t.Fatalf("task page_size = %d, want 50", after.PageSize)
	}

	// 相同值再次设置：幂等、不重置游标。
	if err := f.store.SetBillingOptions(f.ctx, f.account.ID, 50); err != nil {
		t.Fatalf("set 50 again: %v", err)
	}
	same, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "deepseek-v4-pro", "2026-12-15")
	if same.CursorVersion != after.CursorVersion {
		t.Fatalf("same page size must not bump cursor: %d -> %d", after.CursorVersion, same.CursorVersion)
	}

	// 新播种的任务沿用账号页大小。
	reqNew := f.newRequest(t, domain.RequestSucceeded, now.Add(-time.Minute))
	f.addAttempt(t, reqNew, 1, now.Add(-time.Minute), true, domain.AttemptData{
		UpstreamModel: "another-model", HTTPStatus: 200, UpstreamClientRequestID: "cid-options-2",
	})
	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("seed after option: %v", err)
	}
	newTask, err := f.store.GetBillingTask(f.ctx, f.account.ID, "another-model", "2026-12-15")
	if err != nil {
		t.Fatalf("new task: %v", err)
	}
	if newTask.PageSize != 50 {
		t.Fatalf("new task page_size = %d, want 50", newTask.PageSize)
	}
}

// FR-BILL-016：探测事件写入关联列并建任务；账本命中写回金额/倍率/actual；
// 未命中或金额未知不写 0；不产生 billing_pending/billing_matches；非 sub2api 不建任务。
func TestProbeBillingWritebackAndTask(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	in, out := int64(3), int64(5)

	// 探测事件：上游目录大小写模型 + 原始 client id；首读延迟用默认 90s。
	SetBillingFirstReadDelay(90 * time.Second)
	eventID, err := f.store.AddProbeBillingEvent(f.ctx, ProbeBillingEvent{
		TokenID: f.token.ID, AccountID: f.account.ID, Model: "GPT-Test",
		Protocol: domain.ProtocolChat, Tier: "discovery", Status: domain.ProbePassed,
		HTTPStatus: 200, At: now, ExternalID: "probe-cid-1",
		InputTokens: &in, OutputTokens: &out,
	})
	if err != nil {
		t.Fatalf("add probe event: %v", err)
	}
	events, err := f.store.ListProbeBillingEvents(f.ctx, f.token.ID, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("probe events = %d, err=%v", len(events), err)
	}
	ev := events[0]
	if ev.ID != eventID || ev.AccountID != f.account.ID || ev.ExternalID != "probe-cid-1" || ev.Model != "GPT-Test" {
		t.Fatalf("probe event = %+v", ev)
	}
	if ev.CostSource != "" || ev.CostUSD != nil || ev.RateMultiplier != nil {
		t.Fatalf("probe event must start unpriced: %+v", ev)
	}
	// 任务：模型小写、next_at=+90s、active_until=+24h。
	task, err := f.store.GetBillingTask(f.ctx, f.account.ID, "gpt-test", "2026-12-15")
	if err != nil {
		t.Fatalf("probe task missing: %v", err)
	}
	if got := task.NextAt.Sub(now); got != 90*time.Second {
		t.Fatalf("probe task next_at = +%s, want +90s", got)
	}
	if got := task.ActiveUntil.Sub(now); got != 24*time.Hour {
		t.Fatalf("probe task active_until = +%s, want +24h", got)
	}
	if got := f.count(t, "billing_pending"); got != 0 {
		t.Fatalf("probe must not create billing_pending rows, got %d", got)
	}

	// 账本页：上游 usage 行 request_id=client:probe-cid-1，模型小写；带实际金额与四段 token。
	rec := usageRow(701, now.Add(-time.Minute), "probe-cid-1", "gpt-test")
	rec.CacheReadTokens = ptrInt64(20)
	rec.CacheCreationTokens = ptrInt64(10)
	outcome, err := f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{rec}, 1, now, testTiming())
	if err != nil {
		t.Fatalf("apply probe page: %v", err)
	}
	if len(outcome.Matched) != 0 {
		t.Fatalf("probe event must not produce business matches: %+v", outcome.Matched)
	}
	if len(outcome.ProbeMatched) != 1 || !outcome.ProbeMatched[0].CostPresent {
		t.Fatalf("probe matched = %+v, want 1 with cost", outcome.ProbeMatched)
	}
	events, _ = f.store.ListProbeBillingEvents(f.ctx, f.token.ID, 10)
	ev = events[0]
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
		t.Fatalf("tokens should be filled from ledger: %+v", ev)
	}
	if ev.CacheRead == nil || *ev.CacheRead != 20 || ev.CacheCreation == nil || *ev.CacheCreation != 10 {
		t.Fatalf("cache tokens should be filled from ledger: %+v", ev)
	}
	if got := f.count(t, "billing_pending"); got != 0 {
		t.Fatalf("probe match must not create billing_pending rows, got %d", got)
	}
	if got := f.count(t, "billing_matches"); got != 0 {
		t.Fatalf("probe match must not create billing_matches rows, got %d", got)
	}
	if got := f.count(t, "token_log_rates"); got != 0 {
		t.Fatalf("probe match must not write token_log_rates (no upstream key), got %d", got)
	}

	// 再匹配一次（同 tick 的 MatchCachedBilling）：事件已标记 actual，不重复写。
	again, err := f.store.MatchCachedBilling(f.ctx, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("match cached: %v", err)
	}
	if len(again.ProbeMatched) != 0 {
		t.Fatalf("probe event must not be re-matched: %+v", again.ProbeMatched)
	}

	// 第二类：账本命中但没有任何金额 → cost_source='actual'、cost_usd 保持 NULL（未知不写 0）。
	_, err = f.store.AddProbeBillingEvent(f.ctx, ProbeBillingEvent{
		TokenID: f.token.ID, AccountID: f.account.ID, Model: "gpt-test",
		Protocol: domain.ProtocolChat, Tier: "discovery", Status: domain.ProbePassed,
		HTTPStatus: 200, At: now, ExternalID: "probe-cid-2",
	})
	if err != nil {
		t.Fatalf("add second probe event: %v", err)
	}
	task, _ = f.store.GetBillingTask(f.ctx, f.account.ID, "gpt-test", "2026-12-15")
	noCost := plainUsageRow(702, now.Add(-2*time.Minute), "probe-cid-2", "gpt-test")
	outcome, err = f.store.ApplyBillingPage(f.ctx, task, []domain.Sub2APIUsageRecord{noCost}, 1, now.Add(time.Minute), testTiming())
	if err != nil {
		t.Fatalf("apply no-cost page: %v", err)
	}
	if len(outcome.ProbeMatched) != 1 || outcome.ProbeMatched[0].CostPresent {
		t.Fatalf("no-cost probe match = %+v, want matched without cost", outcome.ProbeMatched)
	}
	events, _ = f.store.ListProbeBillingEvents(f.ctx, f.token.ID, 10)
	for _, row := range events {
		if row.ExternalID == "probe-cid-2" {
			if row.CostSource != "actual" {
				t.Fatalf("ledger hit must mark actual even when amount unknown: %q", row.CostSource)
			}
			if row.CostUSD != nil {
				t.Fatalf("unknown amount must stay NULL, got %q", *row.CostUSD)
			}
			if row.InputTokens == nil || *row.InputTokens != 10 {
				t.Fatalf("tokens must still be recorded: %+v", row)
			}
		}
	}

	// 第三类：账本里根本没有该行 → 保持 cost_source=''（计数但不写金额）。
	_, err = f.store.AddProbeBillingEvent(f.ctx, ProbeBillingEvent{
		TokenID: f.token.ID, AccountID: f.account.ID, Model: "gpt-test",
		Protocol: domain.ProtocolChat, Tier: "discovery", Status: domain.ProbePassed,
		HTTPStatus: 200, At: now, ExternalID: "probe-cid-unmatched",
	})
	if err != nil {
		t.Fatalf("add unmatched probe event: %v", err)
	}
	if _, err := f.store.MatchCachedBilling(f.ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("match cached: %v", err)
	}
	events, _ = f.store.ListProbeBillingEvents(f.ctx, f.token.ID, 10)
	for _, row := range events {
		if row.ExternalID == "probe-cid-unmatched" {
			if row.CostSource != "" || row.CostUSD != nil {
				t.Fatalf("unmatched probe must stay unpriced: %+v", row)
			}
		}
	}

	// 非 sub2api 站点：探测事件照写，但不建对账任务（New API 账单未适配）。
	newapiSite, err := f.store.CreateSite(f.ctx, domain.Site{
		Name: "newapi-probe-site", Platform: domain.PlatformNewAPI, BaseURL: "https://newapi.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create new-api site: %v", err)
	}
	newapiAccount, err := f.store.CreateAccount(f.ctx, domain.Account{SiteID: newapiSite.ID, Name: "newapi-acc", Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatalf("create new-api account: %v", err)
	}
	if _, err := f.store.AddProbeBillingEvent(f.ctx, ProbeBillingEvent{
		TokenID: 0, AccountID: newapiAccount.ID, Model: "newapi-model",
		Protocol: domain.ProtocolChat, Tier: "discovery", Status: domain.ProbePassed,
		HTTPStatus: 200, At: now, ExternalID: "probe-cid-newapi",
	}); err != nil {
		t.Fatalf("add new-api probe event: %v", err)
	}
	if _, err := f.store.GetBillingTask(f.ctx, newapiAccount.ID, "newapi-model", "2026-12-15"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-sub2api probe must not create a billing task, err=%v", err)
	}
}

// FR-BILL-003/005：到期任务筛选（启用/活动窗口/pending 支撑/进行中一轮）与排序。
func TestDueBillingTasksFiltersAndOrder(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	started := now.Add(-20 * time.Minute)

	// 任务 A：业务 pending 支撑（next_at=now，delay 0）。
	reqA := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqA, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-a", HTTPStatus: 200, UpstreamClientRequestID: "cid-a",
	})
	// 任务 B：探测任务（active_until 24h，无 pending 也到期）。
	f.seedProbeTask(t, "model-b", now, "probe-b")
	// 任务 C：探测任务但已过活动窗口且无 pending → 不应到期。
	f.seedProbeTask(t, "model-c", now.Add(-25*time.Hour), "probe-c")
	// 任务 D：探测任务，但 next_at 未到 → 不应到期。
	SetBillingFirstReadDelay(10 * time.Minute)
	f.seedProbeTask(t, "model-d", now, "probe-d")
	SetBillingFirstReadDelay(0)
	if err := f.store.SeedBillingPending(f.ctx, now); err != nil {
		t.Fatalf("seed: %v", err)
	}

	due, err := f.store.DueBillingTasks(f.ctx, now, 30)
	if err != nil {
		t.Fatalf("due: %v", err)
	}
	gotModels := map[string]bool{}
	for _, task := range due {
		gotModels[task.Model] = true
	}
	if !gotModels["model-a"] || !gotModels["model-b"] {
		t.Fatalf("due tasks must include model-a (pending) and model-b (probe active): %+v", gotModels)
	}
	if gotModels["model-c"] || gotModels["model-d"] {
		t.Fatalf("expired-active / future probe tasks must not be due: %+v", gotModels)
	}

	// 账号停用（运行时判定，不级联写库）→ 任务不再被选中；重新启用后恢复。
	if err := f.store.SetAccountEnabled(f.ctx, f.account.ID, false); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	if due, _ := f.store.DueBillingTasks(f.ctx, now, 30); len(due) != 0 {
		t.Fatalf("disabled account tasks must not be due: %+v", due)
	}
	if err := f.store.SetAccountEnabled(f.ctx, f.account.ID, true); err != nil {
		t.Fatalf("enable account: %v", err)
	}

	// 进行中的一轮（page>1）优先于新任务（下一轮已到 next_at = now + PageInterval）。
	later := now.Add(2 * time.Minute)
	taskA, _ := f.store.GetBillingTask(f.ctx, f.account.ID, "model-a", "2026-12-15")
	rows := paginatedUsageRows(8001, now.Add(-5*time.Minute), 21, "model-a")
	if _, err := f.store.ApplyBillingPage(f.ctx, taskA, rows[:20], 21, now, testTiming()); err != nil {
		t.Fatalf("advance task a: %v", err)
	}
	due, err = f.store.DueBillingTasks(f.ctx, later, 30)
	if err != nil {
		t.Fatalf("due after advance: %v", err)
	}
	if len(due) == 0 || due[0].Model != "model-a" || due[0].Page != 2 {
		t.Fatalf("in-progress task must come first, got %+v", due)
	}
	// limit 生效。
	limited, err := f.store.DueBillingTasks(f.ctx, later, 1)
	if err != nil || len(limited) != 1 {
		t.Fatalf("limit 1 => %d tasks, err=%v", len(limited), err)
	}
}

// FR-BILL-003/007：清理过期账本、缓存上限外行与 48h 前读取审计。
func TestCleanupBilling(t *testing.T) {
	f := newBillingFixture(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	// 过期账本行 + 未过期账本行。
	if _, err := f.store.db.ExecContext(f.ctx, `
		INSERT INTO billing_ledger(account_id, external_id, request_id, model, record, expires_at)
		VALUES(?,?,?,?,?,?), (?,?,?,?,?,?)`,
		f.account.ID, "1", "client:cid-old", "m", "{}", billingTime(now.Add(-time.Minute)),
		f.account.ID, "2", "client:cid-fresh", "m", "{}", billingTime(now.Add(time.Hour))); err != nil {
		t.Fatalf("insert ledger: %v", err)
	}
	// 49h 前与 1h 前的读取审计。
	for _, at := range []time.Time{now.Add(-49 * time.Hour), now.Add(-time.Hour)} {
		if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO billing_reads(origin, account_id, at) VALUES(?,?,?)`,
			"https://up.example.com", f.account.ID, billingTime(at)); err != nil {
			t.Fatalf("insert read: %v", err)
		}
	}
	if err := f.store.CleanupBilling(f.ctx, now); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if got := f.count(t, "billing_ledger"); got != 1 {
		t.Fatalf("ledger rows after cleanup = %d, want 1 fresh row", got)
	}
	if got := f.count(t, "billing_reads"); got != 1 {
		t.Fatalf("billing_reads after cleanup = %d, want 1 recent row", got)
	}
}
