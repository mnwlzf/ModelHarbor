package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 采集状态与只读不变量测试（FR-BILL-012/018/020）。

func TestBillingSyncAndScopes(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	seed2 := f.seedWithBase("https://up2.example.com", "Second Site", "Second Account", "Second Key", "second-key")
	ctx := context.Background()

	// 任务：一个扫描中（page>1）的 m-scan；一个非扫描、checkpoint_missing 的 m-old；seed2 的 m-other。
	f.insertTask(seed.accountID, "m-scan", "2026-12-15", 2, 50, 120, 3, 7, "2026-12-15T01:10:00Z", "2026-12-15T00:50:00Z", "", false)
	f.insertTask(seed.accountID, "m-old", "2026-12-14", 1, 20, 5, 2, 0, "2026-12-15T01:20:00Z", "2026-12-14T10:00:00Z", "checkpoint_missing", true)
	f.insertTask(seed2.accountID, "m-other", "2026-12-15", 1, 20, -1, 0, 0, "", "", "", false)

	// 暂停门：seed 账号级暂停（带 cooldown）；seed2 同源暂停（无 cooldown）。
	f.insertGate("account:"+itoa(seed.accountID), "", "2026-12-15T01:30:00Z", true, "upstream_unauthorized", 1)
	f.insertGate("origin:https://up2.example.com", "", "", true, "upstream_unavailable", 2)
	// 页大小：seed 设为 50；seed2 未设置 → 默认 20。
	f.insertOptions(seed.accountID, 50)

	sync, err := f.store.BillingSync(ctx, f.now, f.loc, true)
	if err != nil {
		t.Fatalf("BillingSync: %v", err)
	}
	if !sync.Enabled {
		t.Errorf("enabled = false, want true")
	}
	if sync.GeneratedAt != "2026-12-15T09:00:00+08:00" {
		t.Errorf("generatedAt = %q", sync.GeneratedAt)
	}
	if !sync.Freshness.Paused || len(sync.Freshness.PauseReasons) != 2 {
		t.Errorf("freshness paused/reasons = %v/%v, want true with 2 reasons", sync.Freshness.Paused, sync.Freshness.PauseReasons)
	}
	if len(sync.Scopes) != 3 {
		t.Fatalf("scopes = %d, want 3: %+v", len(sync.Scopes), sync.Scopes)
	}
	// 扫描中优先；其次 day DESC、model。
	if sync.Scopes[0].Model != "m-scan" || sync.Scopes[1].Model != "m-other" || sync.Scopes[2].Model != "m-old" {
		t.Errorf("scope order = %q,%q,%q, want m-scan,m-other,m-old", sync.Scopes[0].Model, sync.Scopes[1].Model, sync.Scopes[2].Model)
	}
	scan := sync.Scopes[0]
	if scan.AccountID != seed.accountID || scan.AccountName != "Main Account" || scan.SiteID != seed.siteID || scan.SiteName != "Demo Site" {
		t.Errorf("scan scope names = %+v", scan)
	}
	if scan.Day != "2026-12-15" || scan.Page != 2 || scan.PageSize != 50 || scan.Total != 120 || scan.ScanCount != 3 {
		t.Errorf("scan scope progress = %+v", scan)
	}
	if scan.NextAt == nil || scan.NextAt.Format(time.RFC3339) != "2026-12-15T09:10:00+08:00" {
		t.Errorf("scan nextAt = %v, want 2026-12-15T09:10:00+08:00", scan.NextAt)
	}
	if scan.LastAt == nil || scan.LastAt.Format(time.RFC3339) != "2026-12-15T08:50:00+08:00" {
		t.Errorf("scan lastAt = %v, want 2026-12-15T08:50:00+08:00", scan.LastAt)
	}
	if !scan.Paused || scan.PausedReason != "upstream_unauthorized" {
		t.Errorf("scan paused/reason = %v/%q, want true/upstream_unauthorized", scan.Paused, scan.PausedReason)
	}
	if scan.CooldownUntil == nil || scan.CooldownUntil.Format(time.RFC3339) != "2026-12-15T09:30:00+08:00" {
		t.Errorf("scan cooldownUntil = %v, want 2026-12-15T09:30:00+08:00", scan.CooldownUntil)
	}

	other := sync.Scopes[1]
	if other.AccountID != seed2.accountID || other.Total != -1 || other.NextAt != nil || other.LastAt != nil {
		t.Errorf("other scope = %+v, want account seed2 with total -1 and nil times", other)
	}
	if !other.Paused || other.PausedReason != "upstream_unavailable" {
		t.Errorf("other paused/reason = %v/%q, want true/upstream_unavailable (origin gate)", other.Paused, other.PausedReason)
	}
	if other.CooldownUntil != nil {
		t.Errorf("other cooldownUntil = %v, want nil", other.CooldownUntil)
	}

	old := sync.Scopes[2]
	if old.Model != "m-old" || old.LastError != "checkpoint_missing" || !old.Approximate {
		t.Errorf("old scope = %+v, want lastError checkpoint_missing and approximate true", old)
	}
	if old.NextAt == nil || old.NextAt.Format(time.RFC3339) != "2026-12-15T09:20:00+08:00" {
		t.Errorf("old nextAt = %v", old.NextAt)
	}

	// 账号作用域：只列该账号任务，带 options 与暂停信息。
	scopes, err := f.store.BillingAccountScopes(ctx, seed.accountID, f.now, f.loc)
	if err != nil {
		t.Fatalf("BillingAccountScopes: %v", err)
	}
	if scopes.AccountID != seed.accountID || scopes.AccountName != "Main Account" {
		t.Errorf("account scopes identity = %+v", scopes)
	}
	if scopes.Options.PageSize != 50 {
		t.Errorf("options.pageSize = %d, want 50", scopes.Options.PageSize)
	}
	if !scopes.Paused || scopes.PausedReason != "upstream_unauthorized" {
		t.Errorf("account paused/reason = %v/%q", scopes.Paused, scopes.PausedReason)
	}
	if scopes.CooldownUntil == nil || scopes.CooldownUntil.Format(time.RFC3339) != "2026-12-15T09:30:00+08:00" {
		t.Errorf("account cooldownUntil = %v", scopes.CooldownUntil)
	}
	if len(scopes.Scopes) != 2 || scopes.Scopes[0].Model != "m-scan" || scopes.Scopes[1].Model != "m-old" {
		t.Errorf("account scopes = %+v, want m-scan then m-old", scopes.Scopes)
	}

	scopes2, err := f.store.BillingAccountScopes(ctx, seed2.accountID, f.now, f.loc)
	if err != nil {
		t.Fatalf("BillingAccountScopes(seed2): %v", err)
	}
	if scopes2.Options.PageSize != 20 {
		t.Errorf("seed2 options.pageSize = %d, want default 20", scopes2.Options.PageSize)
	}
	if !scopes2.Paused || scopes2.PausedReason != "upstream_unavailable" || scopes2.CooldownUntil != nil {
		t.Errorf("seed2 paused/reason/cooldown = %v/%q/%v", scopes2.Paused, scopes2.PausedReason, scopes2.CooldownUntil)
	}
	if len(scopes2.Scopes) != 1 || scopes2.Scopes[0].Model != "m-other" || scopes2.Scopes[0].PageSize != 20 {
		t.Errorf("seed2 scopes = %+v", scopes2.Scopes)
	}

	// 账号不存在 → ErrNotFound（handler 映射 404 account_not_found）。
	if _, err := f.store.BillingAccountScopes(ctx, 99999, f.now, f.loc); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing account err = %v, want ErrNotFound", err)
	}

	// workers 关闭时 enabled=false，数据仍可读。
	disabled, err := f.store.BillingSync(ctx, f.now, f.loc, false)
	if err != nil {
		t.Fatalf("BillingSync(disabled): %v", err)
	}
	if disabled.Enabled {
		t.Errorf("enabled = true, want false when workers disabled")
	}
	if len(disabled.Scopes) != 3 {
		t.Errorf("disabled scopes = %d, want 3 (readable regardless)", len(disabled.Scopes))
	}
}

// TestBillingFreshnessNoGates：无暂停门时 paused=false、pauseReasons 为空数组（非 null）。
func TestBillingFreshnessNoGates(t *testing.T) {
	f := newReportFixture(t)
	_ = f.seedDefault()
	sync, err := f.store.BillingSync(context.Background(), f.now, f.loc, true)
	if err != nil {
		t.Fatalf("BillingSync: %v", err)
	}
	if sync.Freshness.Paused {
		t.Errorf("paused = true, want false")
	}
	if sync.Freshness.PauseReasons == nil || len(sync.Freshness.PauseReasons) != 0 {
		t.Errorf("pauseReasons = %#v, want empty non-nil slice", sync.Freshness.PauseReasons)
	}
	if sync.Freshness.PendingRows != 0 || sync.Freshness.OldestPendingMinutes != nil || sync.Freshness.LastMatchedAt != nil ||
		sync.Freshness.LastHeartbeatAt != nil || sync.Freshness.NextQueryAt != nil {
		t.Errorf("freshness = %+v, want all unknown fields nil with pending 0", sync.Freshness)
	}
	if sync.Freshness.TargetDelaySeconds != 300 {
		t.Errorf("targetDelaySeconds = %d, want 300", sync.Freshness.TargetDelaySeconds)
	}
	if sync.Scopes == nil || len(sync.Scopes) != 0 {
		t.Errorf("scopes = %#v, want empty non-nil slice", sync.Scopes)
	}
}

// TestResumeAccountBillingClearsOnlyPaused：只清 account:<id> 的 paused，保留 cooldown 与同源暂停（FR-BILL-008）。
func TestResumeAccountBillingClearsOnlyPaused(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	ctx := context.Background()
	f.insertGate("account:"+itoa(seed.accountID), "", "2026-12-15T01:30:00Z", true, "upstream_unauthorized", 1)
	f.insertOptions(seed.accountID, 20)
	// 同源门也处于暂停（同源退避），恢复账号不应清同源门。
	f.insertGate("origin:https://up.example.com", "", "", true, "upstream_unavailable", 3)

	if err := f.store.ResumeAccountBilling(ctx, seed.accountID); err != nil {
		t.Fatalf("ResumeAccountBilling: %v", err)
	}
	scopes, err := f.store.BillingAccountScopes(ctx, seed.accountID, f.now, f.loc)
	if err != nil {
		t.Fatalf("BillingAccountScopes: %v", err)
	}
	// 账号级暂停已清；同源暂停仍让账号保持 paused，且原因变为同源原因；cooldown 保留。
	if !scopes.Paused || scopes.PausedReason != "upstream_unavailable" {
		t.Errorf("after resume paused/reason = %v/%q, want true/upstream_unavailable (origin gate kept)", scopes.Paused, scopes.PausedReason)
	}
	if scopes.CooldownUntil == nil || scopes.CooldownUntil.Format(time.RFC3339) != "2026-12-15T09:30:00+08:00" {
		t.Errorf("cooldownUntil = %v, want preserved 2026-12-15T09:30:00+08:00", scopes.CooldownUntil)
	}
	var paused int
	var lastErr string
	if err := f.store.db.QueryRowContext(ctx, `SELECT paused, last_error FROM billing_gates WHERE scope=?`, "account:"+itoa(seed.accountID)).Scan(&paused, &lastErr); err != nil {
		t.Fatalf("read account gate: %v", err)
	}
	if paused != 0 || lastErr != "" {
		t.Errorf("account gate after resume = paused %d last_error %q, want 0/''", paused, lastErr)
	}
	var cooldown string
	if err := f.store.db.QueryRowContext(ctx, `SELECT cooldown FROM billing_gates WHERE scope=?`, "account:"+itoa(seed.accountID)).Scan(&cooldown); err != nil {
		t.Fatalf("read account cooldown: %v", err)
	}
	if cooldown != "2026-12-15T01:30:00Z" {
		t.Errorf("account gate cooldown = %q, want preserved", cooldown)
	}
}

// TestReportsDoNotWriteBillingReads：三类报表与采集状态读取不写 billing_reads、不改账本/任务/门（FR-BILL-020）。
func TestReportsDoNotWriteBillingReads(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	ctx := context.Background()

	// 数据：一条已对账、一条待补账、一个探测、任务/门/选项/读取记录。
	f.insertBilling(rptBillingRow{
		requestID: req, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-ro", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T01:59:00Z", startedAt: "2026-12-14T02:00:00Z", matchedAt: "2026-12-14T02:01:00Z",
		billing: rptMatchedBilling("0.001", "0.001", "0.001", "0", "0", "0", "1", "100", "0", "0", "0"),
	})
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-ro", day: "2026-12-14", status: domain.BillingStatusPending, queuedAt: "2026-12-14T03:00:00Z",
	})
	f.insertProbe(rptProbeRow{
		tokenID: seed.tokenID, accountID: seed.accountID, model: "m-ro",
		at: "2026-12-14T04:00:00Z", costUSD: rptStr("0.01"), costSource: domain.CostSourceActual,
		input: rptI64(10), output: rptI64(2),
	})
	f.insertTask(seed.accountID, "m-ro", "2026-12-14", 2, 20, 10, 1, 3, "2026-12-15T01:10:00Z", "2026-12-15T00:50:00Z", "", false)
	f.insertGate("account:"+itoa(seed.accountID), "", "2026-12-15T01:30:00Z", true, "upstream_unauthorized", 1)
	f.insertOptions(seed.accountID, 20)
	// 两条历史读取记录：报表读取后必须仍是 2 条。
	f.exec(`INSERT INTO billing_reads(origin,account_id,at) VALUES(?,?,?)`, "https://up.example.com", seed.accountID, "2026-12-15T00:00:00Z")
	f.exec(`INSERT INTO billing_reads(origin,account_id,at) VALUES(?,?,?)`, "https://up.example.com", seed.accountID, "2026-12-15T00:10:00Z")

	snapshot := func() map[string]int {
		out := map[string]int{}
		for _, table := range []string{"billing_reads", "billing_pending", "billing_tasks", "billing_gates", "billing_options"} {
			var n int
			if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			out[table] = n
		}
		return out
	}
	before := snapshot()
	if before["billing_reads"] != 2 {
		t.Fatalf("billing_reads before = %d, want 2", before["billing_reads"])
	}

	window := ReportFilter{Start: "2026-12-14", End: "2026-12-15"}
	if _, err := f.store.ConsumptionReport(ctx, window, f.now, f.loc); err != nil {
		t.Fatalf("ConsumptionReport: %v", err)
	}
	if _, err := f.store.ConsumptionRecords(ctx, window, f.now, f.loc, 1, 20); err != nil {
		t.Fatalf("ConsumptionRecords: %v", err)
	}
	if _, err := f.store.PricingReport(ctx, window, f.now, f.loc); err != nil {
		t.Fatalf("PricingReport: %v", err)
	}
	if _, err := f.store.PricingRecords(ctx, window, f.now, f.loc, 1, 20); err != nil {
		t.Fatalf("PricingRecords: %v", err)
	}
	if _, err := f.store.PricingSeries(ctx, ReportFilter{Start: "2026-12-14", End: "2026-12-15", Model: "m-ro"}, f.now, f.loc); err != nil {
		t.Fatalf("PricingSeries: %v", err)
	}
	if _, err := f.store.CacheReport(ctx, window, f.now, f.loc); err != nil {
		t.Fatalf("CacheReport: %v", err)
	}
	if _, err := f.store.CacheTrend(ctx, window, f.now, f.loc, 31); err != nil {
		t.Fatalf("CacheTrend: %v", err)
	}
	if _, err := f.store.BillingSync(ctx, f.now, f.loc, true); err != nil {
		t.Fatalf("BillingSync: %v", err)
	}
	if _, err := f.store.BillingAccountScopes(ctx, seed.accountID, f.now, f.loc); err != nil {
		t.Fatalf("BillingAccountScopes: %v", err)
	}
	if err := f.store.BillingAccountExists(ctx, seed.accountID); err != nil {
		t.Fatalf("BillingAccountExists: %v", err)
	}

	after := snapshot()
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s changed by read-only report calls: %d → %d", table, n, after[table])
		}
	}
}

func TestBillingAccountExists(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	ctx := context.Background()
	if err := f.store.BillingAccountExists(ctx, seed.accountID); err != nil {
		t.Errorf("existing account err = %v, want nil", err)
	}
	if err := f.store.BillingAccountExists(ctx, 424242); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing account err = %v, want ErrNotFound", err)
	}
	if err := f.store.BillingAccountExists(ctx, 0); !errors.Is(err, ErrReportInvalidFilter) {
		t.Errorf("zero id err = %v, want ErrReportInvalidFilter", err)
	}
}
