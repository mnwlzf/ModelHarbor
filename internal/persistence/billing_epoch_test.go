package persistence

import (
	"errors"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
)

// T2 计费代次隔离测试（docs/plan-m4.md §5.5；FR-UP-012 / FR-BILL-009）。

func billingPendingEpoch(t *testing.T, f *billingFixture, requestID int64, sequence int) int64 {
	t.Helper()
	var epoch int64
	if err := f.store.db.QueryRowContext(f.ctx,
		`SELECT account_epoch FROM billing_pending WHERE request_id=? AND sequence=?`, requestID, sequence).Scan(&epoch); err != nil {
		t.Fatalf("read pending epoch(%d,%d): %v", requestID, sequence, err)
	}
	return epoch
}

func billingTaskEpoch(t *testing.T, f *billingFixture, accountID int64, model, day string) int64 {
	t.Helper()
	var epoch int64
	if err := f.store.db.QueryRowContext(f.ctx,
		`SELECT account_epoch FROM billing_tasks WHERE account_id=? AND model=? AND day=?`, accountID, model, day).Scan(&epoch); err != nil {
		t.Fatalf("read task epoch(%d,%s,%s): %v", accountID, model, day, err)
	}
	return epoch
}

func insertLedgerRow(t *testing.T, f *billingFixture, accountID int64, externalID, requestID, model, record string, expires time.Time) {
	t.Helper()
	if _, err := f.store.db.ExecContext(f.ctx, `
		INSERT INTO billing_ledger(account_id, external_id, request_id, model, record, expires_at)
		VALUES(?,?,?,?,?,?)`, accountID, externalID, requestID, model, record, billingTime(expires)); err != nil {
		t.Fatalf("insert ledger row: %v", err)
	}
}

// TestBillingEpochSeedMatchAndTaskIsolation 覆盖 §5.5：
// 播种按代次过滤并写 account_epoch、任务写当前代次、匹配按 (account, external_id, epoch)
// 且要求 pending 代次==当前代次、旧任务在 Reserve/Apply/ReadFailed 返回 ErrManagementChanged。
func TestBillingEpochSeedMatchAndTaskIsolation(t *testing.T) {
	f := newBillingFixture(t)
	ctx := f.ctx
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	started := now.Add(-2 * time.Minute)
	accID := f.account.ID

	// 代次 0：三条尝试（model-a / model-old）。
	reqA := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqA, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-a", HTTPStatus: 200, UpstreamClientRequestID: "cid-a",
	})
	reqOld := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqOld, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-old", HTTPStatus: 200, UpstreamClientRequestID: "cid-old",
	})
	if err := f.store.SeedBillingPending(ctx, now); err != nil {
		t.Fatalf("seed epoch 0: %v", err)
	}
	if got := billingPendingEpoch(t, f, reqA, 1); got != 0 {
		t.Fatalf("pending epoch = %d, want 0", got)
	}
	taskA, err := f.store.GetBillingTask(ctx, accID, "model-a", "2026-12-15")
	if err != nil {
		t.Fatalf("task model-a: %v", err)
	}
	if taskA.AccountEpoch != 0 || taskA.Page != 1 || taskA.CursorVersion != 1 {
		t.Fatalf("task after first seed = %+v", taskA)
	}
	if got := billingTaskEpoch(t, f, accID, "model-a", "2026-12-15"); got != 0 {
		t.Fatalf("task epoch column = %d, want 0", got)
	}

	// 换绑：账号代次 0 → 1。
	if _, err := f.store.db.ExecContext(ctx, `UPDATE accounts SET management_epoch=1 WHERE id=?`, accID); err != nil {
		t.Fatalf("bump epoch: %v", err)
	}

	// 旧代次（0，含缺省）的迟到尝试不得播种。
	reqLate := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqLate, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-late", HTTPStatus: 200, UpstreamClientRequestID: "cid-late", ManagementEpoch: 0,
	})
	// 新代次尝试：model-a 复用既有任务；model-b 新建任务。
	reqEpoch1 := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqEpoch1, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-a", HTTPStatus: 200, UpstreamClientRequestID: "cid-a", ManagementEpoch: 1,
	})
	reqB := f.newRequest(t, domain.RequestSucceeded, started)
	f.addAttempt(t, reqB, 1, started, true, domain.AttemptData{
		UpstreamModel: "model-b", HTTPStatus: 200, UpstreamClientRequestID: "cid-b", ManagementEpoch: 1,
	})
	if err := f.store.SeedBillingPending(ctx, now); err != nil {
		t.Fatalf("seed epoch 1: %v", err)
	}
	if f.pendingExists(t, reqLate, 1) {
		t.Fatal("late attempt from old management epoch must not be seeded")
	}
	if _, err := f.store.GetBillingTask(ctx, accID, "model-late", "2026-12-15"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("late attempt must not create task, err=%v", err)
	}
	if !f.pendingExists(t, reqEpoch1, 1) {
		t.Fatal("current-epoch attempt was not seeded")
	}
	if got := billingPendingEpoch(t, f, reqEpoch1, 1); got != 1 {
		t.Fatalf("new pending epoch = %d, want 1", got)
	}
	// 既有任务（代次 0）在新代次播种时重置游标并改挂当前代次。
	taskA, err = f.store.GetBillingTask(ctx, accID, "model-a", "2026-12-15")
	if err != nil {
		t.Fatalf("task model-a after reseed: %v", err)
	}
	if taskA.AccountEpoch != 1 || taskA.Page != 1 || taskA.Total != -1 || taskA.CursorVersion != 2 {
		t.Fatalf("task after epoch switch = %+v", taskA)
	}
	if got := billingTaskEpoch(t, f, accID, "model-b", "2026-12-15"); got != 1 {
		t.Fatalf("new task epoch = %d, want 1", got)
	}

	// 匹配：同一 (account, upstream_id, model) 下旧代次 pending 不参与；
	// 新代次 pending 命中并写 account_epoch=1。
	insertLedgerRow(t, f, accID, "7001", "client:cid-a", "model-a",
		`{"ActualCostUSD":"0.001","ListedCostUSD":"0.002","RateMultiplier":"0.5"}`, now.Add(time.Hour))
	if _, err := f.store.MatchCachedBilling(ctx, now); err != nil {
		t.Fatalf("match cached billing: %v", err)
	}
	var matchEpoch int64
	var matchRequest int64
	if err := f.store.db.QueryRowContext(ctx,
		`SELECT request_id, account_epoch FROM billing_matches WHERE account_id=? AND external_id='7001'`, accID).
		Scan(&matchRequest, &matchEpoch); err != nil {
		t.Fatalf("read billing_matches: %v", err)
	}
	if matchRequest != reqEpoch1 || matchEpoch != 1 {
		t.Fatalf("match = request %d epoch %d, want %d/1", matchRequest, matchEpoch, reqEpoch1)
	}
	if p := f.pending(t, reqEpoch1, 1); p.Status != domain.BillingStatusMatched {
		t.Fatalf("new-epoch pending status = %q, want matched", p.Status)
	}
	if p := f.pending(t, reqA, 1); p.Status != domain.BillingStatusPending {
		t.Fatalf("old-epoch pending status = %q, want pending (untouched)", p.Status)
	}

	// 旧代次 pending 即使只有一个，也不得以当前代次匹配（旧账不写入新代次）。
	insertLedgerRow(t, f, accID, "7002", "client:cid-old", "model-old",
		`{"ActualCostUSD":"0.002","ListedCostUSD":"0.002","RateMultiplier":"1"}`, now.Add(time.Hour))
	if _, err := f.store.MatchCachedBilling(ctx, now); err != nil {
		t.Fatalf("match old epoch: %v", err)
	}
	if p := f.pending(t, reqOld, 1); p.Status != domain.BillingStatusPending {
		t.Fatalf("old-epoch pending matched across epochs: %q", p.Status)
	}
	var oldMatches int
	if err := f.store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM billing_matches WHERE request_id=?`, reqOld).Scan(&oldMatches); err != nil || oldMatches != 0 {
		t.Fatalf("old-epoch match rows = %d, err=%v; want 0", oldMatches, err)
	}

	// 旧任务写入前校验代次：账号 1 → 2 后，代次 1 的任务被拒绝且不改库。
	if _, err := f.store.db.ExecContext(ctx, `UPDATE accounts SET management_epoch=2 WHERE id=?`, accID); err != nil {
		t.Fatalf("bump epoch 2: %v", err)
	}
	taskStale, err := f.store.GetBillingTask(ctx, accID, "model-a", "2026-12-15")
	if err != nil || taskStale.AccountEpoch != 1 {
		t.Fatalf("stale task = %+v, %v", taskStale, err)
	}
	// DueBillingTasks 仍选中任务（交由 worker 识别代次变化），并携带任务代次。
	due, err := f.store.DueBillingTasks(ctx, now, 30)
	if err != nil {
		t.Fatalf("due tasks: %v", err)
	}
	foundDue := false
	for _, task := range due {
		if task.AccountID == accID && task.Model == "model-a" && task.Day == "2026-12-15" {
			foundDue = true
			if task.AccountEpoch != 1 {
				t.Fatalf("due task epoch = %d, want 1", task.AccountEpoch)
			}
		}
	}
	if !foundDue {
		t.Fatalf("stale task not returned by DueBillingTasks: %+v", due)
	}
	if accepted, err := f.store.ReserveBillingRead(ctx, taskStale, now, 0, 0, 12, 30); !errors.Is(err, ErrManagementChanged) || accepted {
		t.Fatalf("ReserveBillingRead stale = %v, %v; want false, ErrManagementChanged", accepted, err)
	}
	if _, err := f.store.ApplyBillingPage(ctx, taskStale, nil, 0, now, testTiming()); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("ApplyBillingPage stale err = %v, want ErrManagementChanged", err)
	}
	if err := f.store.BillingReadFailed(ctx, taskStale, now, platform.UsageCodeUpstreamUnavailable, 0, false); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("BillingReadFailed stale err = %v, want ErrManagementChanged", err)
	}
	// 被拒绝的写入不得留下读取审计/门/游标变化。
	var reads, gates int
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_reads`).Scan(&reads); err != nil || reads != 0 {
		t.Fatalf("stale reserve wrote billing_reads: %d, %v", reads, err)
	}
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_gates`).Scan(&gates); err != nil || gates != 0 {
		t.Fatalf("stale failure wrote billing_gates: %d, %v", gates, err)
	}
	taskAfter, _ := f.store.GetBillingTask(ctx, accID, "model-a", "2026-12-15")
	if taskAfter.CursorVersion != taskStale.CursorVersion || taskAfter.Page != taskStale.Page || !taskAfter.NextAt.Equal(taskStale.NextAt) {
		t.Fatalf("stale writes changed task: %+v -> %+v", taskStale, taskAfter)
	}
}

// TestDetachAccountBilling 覆盖 §5.5 DetachAccountBilling：未完成补账终态 detached、
// 删除账本/任务/账号门、保留已匹配费用与历史请求、不影响其他账号与同源门。
func TestDetachAccountBilling(t *testing.T) {
	f := newBillingFixture(t)
	ctx := f.ctx
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	accID := f.account.ID
	otherAcc, err := f.store.CreateAccount(ctx, domain.Account{
		SiteID: f.site.ID, Name: "other-account", Credential: "enc", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create other account: %v", err)
	}

	// 直接布置待对账/已匹配/已隔离行、账本、任务、门与匹配记录。
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_pending(request_id, sequence, account_id, site_id, token_id, origin, upstream_id, model, day, queued_at, status, billing, matched_at)
		VALUES
			(1,1,?,?,0,'https://up.example.com','client:p1','m','2026-12-15','2026-12-15T10:00:00Z','pending','{"status":"pending"}',NULL),
			(2,1,?,?,0,'https://up.example.com','client:p2','m','2026-12-15','2026-12-15T10:00:00Z','paused','{"status":"paused"}',NULL),
			(3,1,?,?,0,'https://up.example.com','client:p3','m','2026-12-15','2026-12-15T10:00:00Z','matched','{"status":"matched","actualCostUsd":"0.1"}','2026-12-15T10:05:00Z'),
			(4,1,?,?,0,'https://up.example.com','client:p4','m','2026-12-15','2026-12-15T10:00:00Z','detached','{"status":"detached","reconcileError":"account_deleted"}',NULL),
			(5,1,?,?,0,'https://up.example.com','client:p5','m','2026-12-15','2026-12-15T10:00:00Z','pending','{"status":"pending"}',NULL)`,
		accID, f.site.ID, accID, f.site.ID, accID, f.site.ID, accID, f.site.ID, otherAcc.ID, f.site.ID); err != nil {
		t.Fatalf("insert billing pending: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_ledger(account_id, external_id, request_id, model, record, expires_at) VALUES
			(?, 'e1', 'client:x', 'm', '{}', '2030-01-01T00:00:00Z'),
			(?, 'e2', 'client:y', 'm', '{}', '2030-01-01T00:00:00Z')`, accID, otherAcc.ID); err != nil {
		t.Fatalf("insert ledger: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_tasks(account_id, model, day, next_at, active_until) VALUES
			(?, 'm', '2026-12-15', '2026-12-15T12:00:00Z', '2026-12-16T12:00:00Z'),
			(?, 'm', '2026-12-15', '2026-12-15T12:00:00Z', '2026-12-16T12:00:00Z')`, accID, otherAcc.ID); err != nil {
		t.Fatalf("insert tasks: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_gates(scope, next_at) VALUES
			(?, '2026-12-15T12:00:00Z'),
			('origin:https://up.example.com', '2026-12-15T12:00:00Z'),
			(?, '2026-12-15T12:00:00Z')`, billingAccountScope(accID), billingAccountScope(otherAcc.ID)); err != nil {
		t.Fatalf("insert gates: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_matches(request_id, sequence, account_id, external_id, matched_at, account_epoch)
		VALUES(3,1,?,'e3','2026-12-15T10:00:00Z',0)`, accID); err != nil {
		t.Fatalf("insert match: %v", err)
	}

	if err := f.store.DetachAccountBilling(ctx, accID, "management_identity_changed"); err != nil {
		t.Fatalf("DetachAccountBilling: %v", err)
	}

	for _, reqID := range []int64{1, 2} {
		p := f.pending(t, reqID, 1)
		if p.Status != domain.BillingStatusDetached {
			t.Fatalf("pending %d status = %q, want detached", reqID, p.Status)
		}
		b := f.pendingBilling(t, reqID, 1)
		if b.Status != domain.BillingStatusDetached || b.ReconcileError != "management_identity_changed" {
			t.Fatalf("pending %d billing = %+v", reqID, b)
		}
	}
	// 已匹配与已隔离行保留原样。
	if p := f.pending(t, 3, 1); p.Status != domain.BillingStatusMatched || !p.MatchedAt.Valid {
		t.Fatalf("matched pending changed: %+v", p)
	}
	if b := f.pendingBilling(t, 3, 1); b.Status != domain.BillingStatusMatched || b.ActualCostUSD == nil || *b.ActualCostUSD != "0.1" {
		t.Fatalf("matched billing changed: %+v", b)
	}
	if p := f.pending(t, 4, 1); p.Status != domain.BillingStatusDetached || f.pendingBilling(t, 4, 1).ReconcileError != "account_deleted" {
		t.Fatalf("pre-detached pending changed: %+v", p)
	}
	// 其他账号不受影响。
	if p := f.pending(t, 5, 1); p.Status != domain.BillingStatusPending {
		t.Fatalf("other account pending changed: %+v", p)
	}
	// 账本/任务/账号门删除；其他账号与同源门保留。
	countWhere := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := f.store.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", query, err)
		}
		return n
	}
	if n := countWhere(`SELECT COUNT(*) FROM billing_ledger WHERE account_id=?`, accID); n != 0 {
		t.Fatalf("detached account ledger rows = %d", n)
	}
	if n := countWhere(`SELECT COUNT(*) FROM billing_ledger WHERE account_id=?`, otherAcc.ID); n != 1 {
		t.Fatalf("other account ledger rows = %d, want 1", n)
	}
	if n := countWhere(`SELECT COUNT(*) FROM billing_tasks WHERE account_id=?`, accID); n != 0 {
		t.Fatalf("detached account task rows = %d", n)
	}
	if n := countWhere(`SELECT COUNT(*) FROM billing_tasks WHERE account_id=?`, otherAcc.ID); n != 1 {
		t.Fatalf("other account task rows = %d, want 1", n)
	}
	if n := countWhere(`SELECT COUNT(*) FROM billing_gates WHERE scope=?`, billingAccountScope(accID)); n != 0 {
		t.Fatalf("detached account gate rows = %d", n)
	}
	if n := countWhere(`SELECT COUNT(*) FROM billing_gates WHERE scope=?`, billingAccountScope(otherAcc.ID)); n != 1 {
		t.Fatalf("other account gate rows = %d, want 1", n)
	}
	if n := countWhere(`SELECT COUNT(*) FROM billing_gates WHERE scope='origin:https://up.example.com'`); n != 1 {
		t.Fatalf("origin gate rows = %d, want 1", n)
	}
	// 已匹配账单保留供审计。
	if n := countWhere(`SELECT COUNT(*) FROM billing_matches WHERE account_id=?`, accID); n != 1 {
		t.Fatalf("billing_matches rows = %d, want 1", n)
	}
	_ = now

	// 幂等：没有可隔离行时再次调用不报错且不改变已匹配行。
	if err := f.store.DetachAccountBilling(ctx, accID, "management_identity_changed"); err != nil {
		t.Fatalf("second DetachAccountBilling: %v", err)
	}
	if p := f.pending(t, 3, 1); p.Status != domain.BillingStatusMatched {
		t.Fatalf("idempotent detach changed matched pending: %+v", p)
	}
}

// TestRenewalKeepsBillingAndEpoch 覆盖 §5.3：同用户续期（UserID>0）不清账、不动代次，
// 未完成补账与任务保持原样（只有无法验证的换绑才隔离补账）。
func TestRenewalKeepsBillingAndEpoch(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	exp := f.now.Add(time.Hour).UnixMilli()
	accID, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "old-access", "old-refresh", &exp, mgmtI64(42), f.now)
	if err != nil {
		t.Fatalf("create session account: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_pending(request_id, sequence, account_id, site_id, token_id, origin, upstream_id, model, day, queued_at, status, billing)
		VALUES(21,1,?,?,0,'https://up.example.com','client:p21','m','2026-12-15','2026-12-15T10:00:00Z','pending','{"status":"pending"}')`,
		accID, f.site.ID); err != nil {
		t.Fatalf("insert pending: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_tasks(account_id, model, day, next_at, active_until)
		VALUES(?, 'm', '2026-12-15', '2026-12-15T12:00:00Z', '2026-12-16T12:00:00Z')`, accID); err != nil {
		t.Fatalf("insert task: %v", err)
	}
	outcome, err := f.store.RotateAccountCredential(ctx, accID, CredentialRotation{
		Access: "new-access", Refresh: "new-refresh", UserID: 42, OldAccess: "old-access",
	}, f.now)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if outcome.Epoch != 0 || outcome.RefreshToken != "stored" {
		t.Fatalf("renew outcome = %+v", outcome)
	}
	var pendingStatus string
	if err := f.store.db.QueryRowContext(ctx,
		`SELECT status FROM billing_pending WHERE request_id=21 AND sequence=1`).Scan(&pendingStatus); err != nil {
		t.Fatalf("read pending: %v", err)
	}
	if pendingStatus != domain.BillingStatusPending {
		t.Fatalf("renewal detached pending: status=%q", pendingStatus)
	}
	var tasks int
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_tasks WHERE account_id=?`, accID).Scan(&tasks); err != nil || tasks != 1 {
		t.Fatalf("renewal removed tasks: %d, %v", tasks, err)
	}
	if got, err := f.store.AccountEpoch(ctx, accID); err != nil || got != 0 {
		t.Fatalf("renewal changed epoch: %d, %v", got, err)
	}
}

// TestRotateAccountCredentialDetachesBilling 覆盖换绑事务内调账隔离 + 代次 +1：
// 旧 pending 终态 detached、账本/任务/账号门清空、已匹配费用保留、旧任务被拒。
func TestRotateAccountCredentialDetachesBilling(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	exp := f.now.Add(time.Hour).UnixMilli()
	accID, err := f.store.CreateSessionAccount(ctx, f.site.ID, "sess", "old-access", "old-refresh", &exp, mgmtI64(42), f.now)
	if err != nil {
		t.Fatalf("create session account: %v", err)
	}
	// 布置该账号的未完成/已匹配补账。
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_pending(request_id, sequence, account_id, site_id, token_id, origin, upstream_id, model, day, queued_at, status, billing, matched_at)
		VALUES
			(11,1,?,?,0,'https://up.example.com','client:p11','m','2026-12-15','2026-12-15T10:00:00Z','pending','{"status":"pending"}',NULL),
			(12,1,?,?,0,'https://up.example.com','client:p12','m','2026-12-15','2026-12-15T10:00:00Z','matched','{"status":"matched","actualCostUsd":"0.05"}','2026-12-15T10:05:00Z')`,
		accID, f.site.ID, accID, f.site.ID); err != nil {
		t.Fatalf("insert pending: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_ledger(account_id, external_id, request_id, model, record, expires_at)
		VALUES(?, 'e11', 'client:x', 'm', '{}', '2030-01-01T00:00:00Z')`, accID); err != nil {
		t.Fatalf("insert ledger: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_tasks(account_id, model, day, next_at, active_until)
		VALUES(?, 'm', '2026-12-15', '2026-12-15T12:00:00Z', '2026-12-16T12:00:00Z')`, accID); err != nil {
		t.Fatalf("insert task: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_gates(scope, next_at) VALUES(?, '2026-12-15T12:00:00Z')`, billingAccountScope(accID)); err != nil {
		t.Fatalf("insert gate: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO billing_matches(request_id, sequence, account_id, external_id, matched_at, account_epoch)
		VALUES(12,1,?,'e12','2026-12-15T10:00:00Z',0)`, accID); err != nil {
		t.Fatalf("insert match: %v", err)
	}
	// 换绑前取一个旧代次任务，换绑后必须被拒绝。
	oldTask := BillingTask{
		AccountID: accID, Model: "m", Day: "2026-12-15", AccountEpoch: 0,
		Origin: "https://up.example.com", Page: 1, PageSize: 20, Total: -1, CursorVersion: 1,
	}

	outcome, err := f.store.RotateAccountCredential(ctx, accID, CredentialRotation{
		Access: "new-access", UserID: 0, OldAccess: "old-access",
	}, f.now)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if outcome.Epoch != 1 || outcome.RefreshToken != "cleared" {
		t.Fatalf("outcome = %+v", outcome)
	}
	// 未完成补账 → detached + 原因；已匹配行与匹配记录保留。
	var pendingStatus, pendingBilling string
	if err := f.store.db.QueryRowContext(ctx,
		`SELECT status, billing FROM billing_pending WHERE request_id=11 AND sequence=1`).Scan(&pendingStatus, &pendingBilling); err != nil {
		t.Fatalf("read pending 11: %v", err)
	}
	if pendingStatus != domain.BillingStatusDetached || !strings.Contains(pendingBilling, `"status":"detached"`) || !strings.Contains(pendingBilling, `"reconcileError":"management_identity_changed"`) {
		t.Fatalf("pending 11 = %q / %s", pendingStatus, pendingBilling)
	}
	var matchedStatus, matchedBilling, matchedAt string
	if err := f.store.db.QueryRowContext(ctx,
		`SELECT status, billing, matched_at FROM billing_pending WHERE request_id=12 AND sequence=1`).Scan(&matchedStatus, &matchedBilling, &matchedAt); err != nil {
		t.Fatalf("read pending 12: %v", err)
	}
	if matchedStatus != domain.BillingStatusMatched || !strings.Contains(matchedBilling, `"actualCostUsd":"0.05"`) || matchedAt == "" {
		t.Fatalf("matched pending 12 changed: %q / %s / %q", matchedStatus, matchedBilling, matchedAt)
	}
	var matches, ledger, tasks, gates int
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_matches WHERE account_id=?`, accID).Scan(&matches); err != nil || matches != 1 {
		t.Fatalf("billing_matches = %d, %v; want 1", matches, err)
	}
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_ledger WHERE account_id=?`, accID).Scan(&ledger); err != nil || ledger != 0 {
		t.Fatalf("billing_ledger = %d, %v; want 0", ledger, err)
	}
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_tasks WHERE account_id=?`, accID).Scan(&tasks); err != nil || tasks != 0 {
		t.Fatalf("billing_tasks = %d, %v; want 0", tasks, err)
	}
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_gates WHERE scope=?`, billingAccountScope(accID)).Scan(&gates); err != nil || gates != 0 {
		t.Fatalf("billing_gates = %d, %v; want 0", gates, err)
	}
	// 旧任务在换绑后写入 → ErrManagementChanged。
	now := f.now.Add(time.Minute)
	if accepted, err := f.store.ReserveBillingRead(ctx, oldTask, now, 0, 0, 12, 30); !errors.Is(err, ErrManagementChanged) || accepted {
		t.Fatalf("ReserveBillingRead old task = %v, %v; want ErrManagementChanged", accepted, err)
	}
	if _, err := f.store.ApplyBillingPage(ctx, oldTask, nil, 0, now, testTiming()); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("ApplyBillingPage old task err = %v, want ErrManagementChanged", err)
	}
	if err := f.store.BillingReadFailed(ctx, oldTask, now, platform.UsageCodeUpstreamUnavailable, 0, false); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("BillingReadFailed old task err = %v, want ErrManagementChanged", err)
	}
}
