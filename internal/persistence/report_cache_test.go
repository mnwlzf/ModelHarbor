package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 缓存与复用报表测试（FR-BILL-029~034）。

func TestCacheReportSavingsAndCosts(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	reqA := f.newRequest(seed.keyID)
	reqB := f.newRequest(seed.keyID)

	// 行 A：输入 200、缓存读 500、缓存写 300、输出 100；费用 0.001/0.0005/0.0015/0.0002。
	// 输入单价 = 0.001/200 = 0.000005；命中省下 = 500×0.000005−0.0005 = 0.002；
	// 写入溢价 = 0.0015−300×0.000005 = 0；净收益 = 0.002。
	f.insertBilling(rptBillingRow{
		requestID: reqA, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-cache", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T01:59:00Z", startedAt: "2026-12-14T02:00:00Z", matchedAt: "2026-12-14T02:01:00Z",
		billing: rptMatchedBilling("0.0032", "0.0032", "0.001", "0.0002", "0.0005", "0.0015", "1", "200", "100", "500", "300"),
	})
	// 行 B：输入 100、缓存读 0、缓存写 100、输出 10；输入费用 0.001（单价 0.00001）、缓存写 0.005。
	// 命中省下 = 0×0.00001−0 = 0；写入溢价 = 0.005−100×0.00001 = 0.004；净收益 = −0.004。
	// 两行合计净收益 = 0.002 − 0.004 = −0.002（负值保留负号，FR-BILL-031）。
	f.insertBilling(rptBillingRow{
		requestID: reqB, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-cache", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T02:59:00Z", startedAt: "2026-12-14T03:00:00Z", matchedAt: "2026-12-14T03:01:00Z",
		billing: rptMatchedBilling("0.0061", "0.0061", "0.001", "0.0001", "0", "0.005", "1", "100", "10", "0", "100"),
	})

	report, err := f.store.CacheReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("CacheReport: %v", err)
	}
	totals := report.Totals
	if totals.Matched != 2 || totals.Unpriced != 0 || totals.Pending != 0 || totals.Unknown != 0 || totals.NotApplicable != 0 || totals.Unreported != 0 {
		t.Errorf("counters = %+v", totals)
	}
	// 命中率分母 = 提示侧三段之和：200+500+300 + 100+0+100 = 1200；输出 110 不进分母。
	if totals.Input != 300 || totals.CacheRead != 500 || totals.CacheCreation != 400 || totals.Output != 110 || totals.Prompt != 1200 {
		t.Errorf("tokens = in %d cr %d cc %d out %d prompt %d, want 300/500/400/110/1200", totals.Input, totals.CacheRead, totals.CacheCreation, totals.Output, totals.Prompt)
	}
	if derefStr(totals.InputCostUSD) != "0.002" || derefStr(totals.OutputCostUSD) != "0.0003" ||
		derefStr(totals.CacheReadCostUSD) != "0.0005" || derefStr(totals.CacheCreationCostUSD) != "0.0065" {
		t.Errorf("segment costs = in %v out %v cr %v cc %v", totals.InputCostUSD, totals.OutputCostUSD, totals.CacheReadCostUSD, totals.CacheCreationCostUSD)
	}
	if derefStr(totals.CacheCostUSD) != "0.007" {
		t.Errorf("cacheCostUsd = %v, want 0.007", totals.CacheCostUSD)
	}
	if derefStr(totals.ListedCostUSD) != "0.0093" {
		t.Errorf("listedCostUsd = %v, want 0.0093", totals.ListedCostUSD)
	}
	if derefStr(totals.GrossSavedUSD) != "0.002" {
		t.Errorf("grossSavedUsd = %v, want 0.002", totals.GrossSavedUSD)
	}
	if derefStr(totals.WritePremiumUSD) != "0.004" {
		t.Errorf("writePremiumUsd = %v, want 0.004", totals.WritePremiumUSD)
	}
	if totals.NetSavedUSD == nil || *totals.NetSavedUSD != "-0.002" {
		t.Errorf("netSavedUsd = %v, want -0.002 (negative kept)", totals.NetSavedUSD)
	}
	if totals.SavingsRows != 2 {
		t.Errorf("savingsRows = %d, want 2", totals.SavingsRows)
	}

	if len(report.Days) != 1 || report.Days[0].Day != "2026-12-14" || report.Days[0].State != domain.ReportDaySettled {
		t.Errorf("days = %+v, want settled 2026-12-14", report.Days)
	}
	if len(report.Models) != 1 || report.Models[0].Kind != "model" || report.Models[0].Name != "m-cache" ||
		report.Models[0].Prompt != 1200 || derefStr(report.Models[0].NetSavedUSD) != "-0.002" {
		t.Errorf("models = %+v", report.Models)
	}
	if len(report.Keys) != 1 || report.Keys[0].Kind != "key" || report.Keys[0].Name != "demo-key" || report.Keys[0].KeyID != seed.keyID {
		t.Errorf("keys = %+v", report.Keys)
	}
	// 缓存报表不返回探测字段：探测事件在 cache 中被忽略（另见 TestCacheExcludesProbe）。
	if report.Freshness.TargetDelaySeconds != 300 {
		t.Errorf("freshness target = %d, want 300", report.Freshness.TargetDelaySeconds)
	}
}

// TestCacheUnreportedUnpricedAndCounters：unreported/unpriced/pending/unknown/notApplicable 与 null 语义。
func TestCacheUnreportedUnpricedAndCounters(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()

	// U1：已 matched 且有金额，但 cacheReadTokens 缺失 → unreported；净收益不参与。
	// 费用：input 0.001、cacheRead 0.0005、cacheCreation 缺失、output 缺失。
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:00:00Z",
		billing: rptMatchedBilling("0.0015", "0.0015", "0.001", "", "0.0005", "", "1", "100", "", "", "50"),
	})
	// U2：已 matched 但无金额（unpriced）；token 仍计入；提示侧三段齐全 → 不算 unreported。
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:05:00Z",
		billing: domain.UpstreamBilling{
			InputTokens: rptI64(30), OutputTokens: rptI64(5), CacheReadTokens: rptI64(20), CacheCreationTokens: rptI64(10),
			CostSource: domain.CostSourceActual,
		},
	})
	// 2026-12-13：pending 与 not_applicable。
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-13", status: domain.BillingStatusPending, queuedAt: "2026-12-13T02:00:00Z",
	})
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-13", status: domain.BillingStatusNotApplicable, queuedAt: "2026-12-13T03:00:00Z",
		billing: domain.UpstreamBilling{ActualCostUSD: rptStr("0"), InputTokens: rptI64(99), CostSource: domain.CostSourceExplicitReject},
	})
	// 2026-12-12：expired → unknown，不贡献 token 与金额。
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-12", status: domain.BillingStatusExpired, queuedAt: "2026-12-12T02:00:00Z",
		billing: domain.UpstreamBilling{InputTokens: rptI64(777)},
	})

	report, err := f.store.CacheReport(context.Background(), ReportFilter{Start: "2026-12-12", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("CacheReport: %v", err)
	}
	totals := report.Totals
	if totals.Matched != 1 || totals.Unpriced != 1 || totals.Pending != 1 || totals.Unknown != 1 || totals.NotApplicable != 1 || totals.Unreported != 1 {
		t.Errorf("counters = matched %d unpriced %d pending %d unknown %d notApplicable %d unreported %d, want 1/1/1/1/1/1",
			totals.Matched, totals.Unpriced, totals.Pending, totals.Unknown, totals.NotApplicable, totals.Unreported)
	}
	// U1 已知 token（100/0/50/0）+ U2（30/20/10/5）；not_applicable 与 expired 的 token 不计。
	if totals.Input != 130 || totals.CacheRead != 20 || totals.CacheCreation != 60 || totals.Output != 5 || totals.Prompt != 210 {
		t.Errorf("tokens = in %d cr %d cc %d out %d prompt %d, want 130/20/60/5/210", totals.Input, totals.CacheRead, totals.CacheCreation, totals.Output, totals.Prompt)
	}
	if derefStr(totals.InputCostUSD) != "0.001" {
		t.Errorf("inputCostUsd = %v, want 0.001", totals.InputCostUSD)
	}
	if derefStr(totals.CacheReadCostUSD) != "0.0005" {
		t.Errorf("cacheReadCostUsd = %v, want 0.0005", totals.CacheReadCostUSD)
	}
	if totals.CacheCreationCostUSD != nil {
		t.Errorf("cacheCreationCostUsd = %v, want nil (not reported)", *totals.CacheCreationCostUSD)
	}
	if totals.OutputCostUSD != nil {
		t.Errorf("outputCostUsd = %v, want nil", *totals.OutputCostUSD)
	}
	// cacheCostUsd = 已有缓存段之和：只有 cacheRead 0.0005。
	if derefStr(totals.CacheCostUSD) != "0.0005" {
		t.Errorf("cacheCostUsd = %v, want 0.0005", totals.CacheCostUSD)
	}
	if derefStr(totals.ListedCostUSD) != "0.0015" {
		t.Errorf("listedCostUsd = %v, want 0.0015", totals.ListedCostUSD)
	}
	// 没有净收益参与行：三者为 null（未知），不是 0。
	if totals.GrossSavedUSD != nil || totals.WritePremiumUSD != nil || totals.NetSavedUSD != nil || totals.SavingsRows != 0 {
		t.Errorf("savings = %v/%v/%v rows %d, want nil/nil/nil rows 0", totals.GrossSavedUSD, totals.WritePremiumUSD, totals.NetSavedUSD, totals.SavingsRows)
	}

	// 每日状态：12-12 有 unknown → partial；12-13 有 pending → partial；12-14 settled。
	wantStates := map[string]string{
		"2026-12-12": domain.ReportDayPartial,
		"2026-12-13": domain.ReportDayPartial,
		"2026-12-14": domain.ReportDaySettled,
	}
	for _, d := range report.Days {
		if want := wantStates[d.Day]; d.State != want {
			t.Errorf("day %s state = %q, want %q", d.Day, d.State, want)
		}
	}
	// 12-13 的 not_applicable 行 token 不计入该日。
	for _, d := range report.Days {
		if d.Day == "2026-12-13" && (d.Prompt != 0 || d.Input != 0 || d.InputCostUSD != nil) {
			t.Errorf("day 12-13 = %+v, want no token/money contribution", d)
		}
	}
}

// TestCacheExcludesProbe：探测调用不进入缓存报表（FR-BILL-033）。
func TestCacheExcludesProbe(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	// 2026-12-13 只有探测；2026-12-14 有业务行。
	f.insertProbe(rptProbeRow{
		tokenID: seed.tokenID, accountID: seed.accountID, model: "m1",
		at: "2026-12-13T04:00:00Z", costUSD: rptStr("0.01"), costSource: domain.CostSourceActual,
		input: rptI64(500), output: rptI64(100), cacheRead: rptI64(400), cacheWrite: rptI64(100),
	})
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:00:00Z",
		billing: rptMatchedBilling("0.001", "0.001", "0.001", "0", "0", "0", "1", "100", "0", "0", "0"),
	})
	report, err := f.store.CacheReport(context.Background(), ReportFilter{Start: "2026-12-12", End: "2026-12-15"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("CacheReport: %v", err)
	}
	if report.Totals.Input != 100 || report.Totals.CacheRead != 0 || report.Totals.CacheCreation != 0 || report.Totals.Prompt != 100 {
		t.Errorf("tokens = %+v, want only the business row (probe excluded)", report.Totals)
	}
	if report.Totals.Matched != 1 {
		t.Errorf("matched = %d, want 1", report.Totals.Matched)
	}
	want := map[string]string{
		"2026-12-12": domain.ReportDayEmpty,
		"2026-12-13": domain.ReportDayEmpty, // 只有探测 → 缓存页无业务记录 → empty
		"2026-12-14": domain.ReportDaySettled,
		"2026-12-15": domain.ReportDayToday,
	}
	for _, d := range report.Days {
		if d.State != want[d.Day] {
			t.Errorf("day %s state = %q, want %q", d.Day, d.State, want[d.Day])
		}
	}
	// 空日：token 0、金额 null（不是 0）。
	for _, d := range report.Days {
		if d.Day == "2026-12-13" {
			if d.Prompt != 0 || d.InputCostUSD != nil || d.GrossSavedUSD != nil || d.NetSavedUSD != nil {
				t.Errorf("probe-only day = %+v, want zero tokens and nil amounts", d)
			}
		}
	}
}

func TestCacheGroupsSortingAndDimensions(t *testing.T) {
	f := newReportFixture(t)
	seedA := f.seedNamed("Site A", "Acct A", "Key A", "key-a")
	seedB := f.seedWithBase("https://up2.example.com", "Site B", "Acct B", "Key B", "key-b")
	// seedA：提示侧 100（输入 100）；seedB：提示侧 300（输入 300）。
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seedA.keyID), sequence: 1, accountID: seedA.accountID, siteID: seedA.siteID, tokenID: seedA.tokenID,
		model: "model-a", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:00:00Z",
		billing: rptMatchedBilling("0.001", "0.001", "0.001", "0", "0", "0", "1", "100", "0", "0", "0"),
	})
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seedB.keyID), sequence: 1, accountID: seedB.accountID, siteID: seedB.siteID, tokenID: seedB.tokenID,
		model: "model-b", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T03:00:00Z",
		billing: rptMatchedBilling("0.003", "0.003", "0.003", "0", "0", "0", "1", "300", "0", "0", "0"),
	})
	report, err := f.store.CacheReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("CacheReport: %v", err)
	}
	// 组排序：prompt 降序 → B 在 A 前。
	if len(report.Sites) != 2 || report.Sites[0].Name != "Site B" || report.Sites[1].Name != "Site A" {
		t.Errorf("sites order = %+v, want Site B then Site A", report.Sites)
	}
	if len(report.Models) != 2 || report.Models[0].Name != "model-b" || report.Models[1].Name != "model-a" {
		t.Errorf("models order = %+v, want model-b then model-a", report.Models)
	}
	siteB := report.Sites[0]
	if siteB.Kind != "site" || siteB.ID != seedB.siteID || siteB.SiteID != seedB.siteID || siteB.Prompt != 300 {
		t.Errorf("site B group = %+v", siteB)
	}
	acctB := report.Accounts[0]
	if acctB.Kind != "account" || acctB.ID != seedB.accountID || acctB.AccountID != seedB.accountID ||
		acctB.SiteID != seedB.siteID || acctB.Detail != "Site B" || acctB.Name != "Acct B" {
		t.Errorf("account B group = %+v", acctB)
	}
	tokenB := report.Tokens[0]
	if tokenB.Kind != "token" || tokenB.ID != seedB.tokenID || tokenB.TokenID != seedB.tokenID ||
		tokenB.AccountID != seedB.accountID || tokenB.SiteID != seedB.siteID ||
		tokenB.Detail != "Site B / Acct B" || tokenB.Name != "Key B" {
		t.Errorf("token B group = %+v", tokenB)
	}
	keyB := report.Keys[0]
	if keyB.Kind != "key" || keyB.ID != seedB.keyID || keyB.KeyID != seedB.keyID || keyB.SiteID != seedB.siteID ||
		keyB.Name != "key-b" || keyB.Detail != "sk-key-b" {
		t.Errorf("key B group = %+v", keyB)
	}
	// 模型组没有层级 id。
	if report.Models[0].ID != 0 || report.Models[0].SiteID != 0 || report.Models[0].AccountID != 0 ||
		report.Models[0].TokenID != 0 || report.Models[0].KeyID != 0 {
		t.Errorf("model group ids = %+v, want all 0", report.Models[0])
	}
}

func TestCacheTrendWindowAndLimit(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	// 2026-12-09..2026-12-15 每天一条已对账行。
	for i := 0; i < 7; i++ {
		day := time.Date(2026, 12, 9+i, 0, 0, 0, 0, f.loc).Format("2006-01-02")
		started := time.Date(2026, 12, 9+i, 2, 0, 0, 0, time.UTC)
		f.insertBilling(rptBillingRow{
			requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
			model: "m-trend", day: day, status: domain.BillingStatusMatched, matchedAt: FormatTime(started),
			billing: rptMatchedBilling("0.00001", "0.00001", "0.00001", "0", "0", "0", "1", "10", "0", "0", "0"),
		})
	}
	ctx := context.Background()
	window := ReportFilter{Start: "2026-12-09", End: "2026-12-15"}

	// limit=3：窗口内最近 3 天（12-13、12-14、12-15），按日期升序；window 仍是完整窗口。
	trend, err := f.store.CacheTrend(ctx, window, f.now, f.loc, 3)
	if err != nil {
		t.Fatalf("CacheTrend: %v", err)
	}
	if len(trend.Days) != 3 {
		t.Fatalf("days = %d, want 3", len(trend.Days))
	}
	wantDays := []string{"2026-12-13", "2026-12-14", "2026-12-15"}
	for i, want := range wantDays {
		if trend.Days[i].Day != want {
			t.Errorf("trend day[%d] = %q, want %q", i, trend.Days[i].Day, want)
		}
	}
	if trend.Days[2].State != domain.ReportDayToday {
		t.Errorf("last trend day state = %q, want today", trend.Days[2].State)
	}
	if trend.Window.Start != "2026-12-09" || trend.Window.End != "2026-12-15" || trend.Window.Days != 7 {
		t.Errorf("trend window = %+v, want full 2026-12-09..2026-12-15 7 days", trend.Window)
	}
	for _, d := range trend.Days {
		if d.Matched != 1 || d.Prompt != 10 {
			t.Errorf("trend day %s = %+v, want matched 1 prompt 10", d.Day, d)
		}
	}

	// 默认上限 31 > 7 天：返回全部 7 天。
	all, err := f.store.CacheTrend(ctx, window, f.now, f.loc, ReportDefaultTrendLimit)
	if err != nil {
		t.Fatalf("CacheTrend default: %v", err)
	}
	if len(all.Days) != 7 || all.Days[0].Day != "2026-12-09" || all.Days[6].Day != "2026-12-15" {
		t.Errorf("default trend = %d days %q..%q, want 7 days 12-09..12-15", len(all.Days), all.Days[0].Day, all.Days[len(all.Days)-1].Day)
	}

	// limit 越界 → ErrReportInvalidLimit。
	for _, limit := range []int{0, -1, 101} {
		if _, err := f.store.CacheTrend(ctx, window, f.now, f.loc, limit); !errors.Is(err, ErrReportInvalidLimit) {
			t.Errorf("limit %d err = %v, want ErrReportInvalidLimit", limit, err)
		}
	}
	// limit=100 合法。
	if _, err := f.store.CacheTrend(ctx, window, f.now, f.loc, 100); err != nil {
		t.Errorf("limit 100 rejected: %v", err)
	}
}
