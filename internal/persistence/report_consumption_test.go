package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 金额与消费报表测试（FR-BILL-013~020）。

func TestConsumptionReportExactSumUnknownsAndNotApplicable(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	reqA := f.newRequest(seed.keyID)
	reqB := f.newRequest(seed.keyID)
	reqC := f.newRequest(seed.keyID)
	reqD := f.newRequest(seed.keyID)
	reqE := f.newRequest(seed.keyID)

	// 两笔已对账金额：0.0002663967 + 0.0000000001 = 0.0002663968（FR-BILL-019 极小值精确求和）。
	f.insertBilling(rptBillingRow{
		requestID: reqA, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "deepseek-v4-pro", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T01:59:00Z", startedAt: "2026-12-14T01:59:00Z", matchedAt: "2026-12-14T02:00:00Z",
		billing: rptMatchedBilling("0.0002663967", "0.0002663967", "0.0002", "0.0000663967", "0", "0", "1", "10", "5", "0", "0"),
	})
	f.insertBilling(rptBillingRow{
		requestID: reqA, sequence: 2, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "deepseek-v4-pro", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T02:04:00Z", startedAt: "2026-12-14T02:04:00Z", matchedAt: "2026-12-14T02:05:00Z",
		billing: rptMatchedBilling("0.0000000001", "0.0000000001", "0.0000000001", "0", "0", "0", "1", "1", "0", "0", "0"),
	})
	// 待补账：不参与金额合计。
	f.insertBilling(rptBillingRow{
		requestID: reqB, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "deepseek-v4-pro", day: "2026-12-14", status: domain.BillingStatusPending,
		queuedAt: "2026-12-14T03:00:00Z",
	})
	// 过期：无法对账 → unknown。
	f.insertBilling(rptBillingRow{
		requestID: reqC, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "deepseek-v4-pro", day: "2026-12-14", status: domain.BillingStatusExpired,
		queuedAt: "2026-12-14T03:01:00Z",
		billing:  domain.UpstreamBilling{ReconcileError: domain.ReconcileWindowExpired},
	})
	// 已 matched 但缺金额：不进合计、不补 0、计入 unknown（其 token 也不进金额口径 token 合计）。
	f.insertBilling(rptBillingRow{
		requestID: reqD, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "deepseek-v4-pro", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T03:02:00Z", matchedAt: "2026-12-14T03:03:00Z",
		billing: domain.UpstreamBilling{InputTokens: rptI64(5), OutputTokens: rptI64(1)},
	})
	// 明确拒绝：记 0 但不进金额合计、不计入 matched、不进覆盖度分母。
	f.insertBilling(rptBillingRow{
		requestID: reqE, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "deepseek-v4-pro", day: "2026-12-14", status: domain.BillingStatusNotApplicable,
		queuedAt: "2026-12-14T03:03:00Z",
		billing:  rptMatchedBilling("0", "0", "0", "0", "0", "0", "1", "0", "0", "0", "0"),
	})

	filter := ReportFilter{Start: "2026-12-14", End: "2026-12-14"}
	report, err := f.store.ConsumptionReport(context.Background(), filter, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport: %v", err)
	}

	totals := report.Totals
	if got := derefStr(totals.ActualUSD); got != "0.0002663968" {
		t.Errorf("actualUsd = %q, want 0.0002663968", got)
	}
	if got := derefStr(totals.ListedUSD); got != "0.0002663968" {
		t.Errorf("listedUsd = %q, want 0.0002663968", got)
	}
	if got := derefStr(totals.CombinedActualUSD); got != "0.0002663968" {
		t.Errorf("combinedActualUsd = %q, want 0.0002663968", got)
	}
	if got := derefStr(totals.CombinedListedUSD); got != "0.0002663968" {
		t.Errorf("combinedListedUsd = %q, want 0.0002663968", got)
	}
	if got := derefStr(totals.InputCostUSD); got != "0.0002000001" {
		t.Errorf("inputCostUsd = %q, want 0.0002000001", got)
	}
	if got := derefStr(totals.OutputCostUSD); got != "0.0000663967" {
		t.Errorf("outputCostUsd = %q, want 0.0000663967", got)
	}
	// 真实 0 必须输出 "0"，不能是 null。
	if totals.CacheReadCostUSD == nil || *totals.CacheReadCostUSD != "0" {
		t.Errorf("cacheReadCostUsd = %v, want real zero \"0\"", totals.CacheReadCostUSD)
	}
	if totals.CacheCreationCostUSD == nil || *totals.CacheCreationCostUSD != "0" {
		t.Errorf("cacheCreationCostUsd = %v, want real zero \"0\"", totals.CacheCreationCostUSD)
	}
	if totals.Matched != 2 {
		t.Errorf("matched = %d, want 2", totals.Matched)
	}
	if totals.Requests != 1 {
		t.Errorf("requests = %d, want 1 (two attempts of one downstream request)", totals.Requests)
	}
	if totals.Pending != 1 {
		t.Errorf("pending = %d, want 1", totals.Pending)
	}
	if totals.Unknown != 2 {
		t.Errorf("unknown = %d, want 2 (expired + matched-without-amount)", totals.Unknown)
	}
	if totals.NotApplicable != 1 {
		t.Errorf("notApplicable = %d, want 1", totals.NotApplicable)
	}
	// token 合计只含拿到金额的业务行：10+1=11（matched 缺金额行的 5 个 token 不计入）。
	if totals.Input != 11 || totals.Output != 5 || totals.CacheRead != 0 || totals.CacheCreation != 0 {
		t.Errorf("tokens = in:%d out:%d cr:%d cc:%d, want 11/5/0/0", totals.Input, totals.Output, totals.CacheRead, totals.CacheCreation)
	}
	// 没有探测：probe 全 0，combined == actual。
	if totals.Probe.Calls != 0 || totals.Probe.Unpriced != 0 || totals.Probe.ActualUSD != nil || totals.Probe.ListedUSD != nil {
		t.Errorf("probe = %+v, want zero slice with nil amounts", totals.Probe)
	}
	// quotaUnits 未出现 → null（未知不补 0）。
	if totals.QuotaUnits != nil {
		t.Errorf("quotaUnits = %v, want nil", *totals.QuotaUnits)
	}
	// 覆盖度分母 = matched + pending + unknown = 2+1+2 = 5；notApplicable 不进分母。
	if totals.Matched+totals.Pending+totals.Unknown != 5 {
		t.Errorf("coverage denominator = %d, want 5", totals.Matched+totals.Pending+totals.Unknown)
	}

	if len(report.Days) != 1 || report.Days[0].Day != "2026-12-14" {
		t.Fatalf("days = %+v, want one day 2026-12-14", report.Days)
	}
	if report.Days[0].State != domain.ReportDayPartial {
		t.Errorf("day state = %q, want partial (has pending/unknown)", report.Days[0].State)
	}
	if report.Days[0].ActualUSD == nil || *report.Days[0].ActualUSD != "0.0002663968" {
		t.Errorf("day actualUsd = %v, want 0.0002663968", report.Days[0].ActualUSD)
	}

	if report.Window.Start != "2026-12-14" || report.Window.End != "2026-12-14" || report.Window.Days != 1 || report.Window.TimeZone != "Asia/Shanghai" {
		t.Errorf("window = %+v", report.Window)
	}
	if report.GeneratedAt != "2026-12-15T09:00:00+08:00" {
		t.Errorf("generatedAt = %q, want 2026-12-15T09:00:00+08:00", report.GeneratedAt)
	}
	// 维度：一个站点/账号/上游 Key/分发 Key/模型。
	if len(report.Sites) != 1 || report.Sites[0].Kind != "site" || report.Sites[0].Name != "Demo Site" || report.Sites[0].ID != seed.siteID {
		t.Errorf("sites = %+v", report.Sites)
	}
	if len(report.Models) != 1 || report.Models[0].Kind != "model" || report.Models[0].Name != "deepseek-v4-pro" {
		t.Errorf("models = %+v", report.Models)
	}
	if len(report.Keys) != 1 || report.Keys[0].Kind != "key" || report.Keys[0].Name != "demo-key" || report.Keys[0].KeyID != seed.keyID {
		t.Errorf("keys = %+v", report.Keys)
	}
	if report.Keys[0].Detail != "sk-demo-key" {
		t.Errorf("key detail = %q, want prefix sk-demo-key", report.Keys[0].Detail)
	}
}

// TestConsumptionSegmentUnknownNotZero：四段费用任一行缺该段 → 该段合计 null，不补 0（FR-BILL-013）。
func TestConsumptionSegmentUnknownNotZero(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req1 := f.newRequest(seed.keyID)
	req2 := f.newRequest(seed.keyID)
	// 行 1 四段齐全。
	f.insertBilling(rptBillingRow{
		requestID: req1, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:00:00Z",
		billing: rptMatchedBilling("0.3", "0.3", "0.1", "0.1", "0.05", "0.05", "1", "10", "10", "10", "10"),
	})
	// 行 2 缺 cacheCreationCost（其余齐全）：cacheCreationCostUsd 必须为 null，其它段照常求和。
	b := rptMatchedBilling("0.2", "0.2", "0.1", "0.1", "0.0", "", "1", "10", "10", "10", "10")
	f.insertBilling(rptBillingRow{
		requestID: req2, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:01:00Z",
		billing: b,
	})
	report, err := f.store.ConsumptionReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport: %v", err)
	}
	// 合计金额仍是已知值之和（未知金额不参与，但缺段不改变总额）。
	if got := derefStr(report.Totals.ActualUSD); got != "0.5" {
		t.Errorf("actualUsd = %q, want 0.5", got)
	}
	if got := derefStr(report.Totals.InputCostUSD); got != "0.2" {
		t.Errorf("inputCostUsd = %q, want 0.2", got)
	}
	if got := derefStr(report.Totals.OutputCostUSD); got != "0.2" {
		t.Errorf("outputCostUsd = %q, want 0.2", got)
	}
	if report.Totals.CacheReadCostUSD == nil || *report.Totals.CacheReadCostUSD != "0.05" {
		t.Errorf("cacheReadCostUsd = %v, want 0.05", report.Totals.CacheReadCostUSD)
	}
	if report.Totals.CacheCreationCostUSD != nil {
		t.Errorf("cacheCreationCostUsd = %q, want nil (one row missing this segment)", *report.Totals.CacheCreationCostUSD)
	}
}

// TestConsumptionQuotaDerivedAndUnits：quota_derived 单独计数，quotaUnits 求和（未知为 null）。
func TestConsumptionQuotaDerivedAndUnits(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	b := rptMatchedBilling("0.25", "0.25", "0.25", "0", "0", "0", "1", "100", "0", "0", "0")
	b.CostSource = domain.CostSourceQuotaDerived
	b.QuotaUnits = rptI64(1000000)
	f.insertBilling(rptBillingRow{
		requestID: req, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:00:00Z",
		billing: b,
	})
	report, err := f.store.ConsumptionReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport: %v", err)
	}
	if report.Totals.QuotaDerived != 1 {
		t.Errorf("quotaDerived = %d, want 1", report.Totals.QuotaDerived)
	}
	if report.Totals.QuotaUnits == nil || *report.Totals.QuotaUnits != 1000000 {
		t.Errorf("quotaUnits = %v, want 1000000", report.Totals.QuotaUnits)
	}
	if report.Totals.Matched != 1 {
		t.Errorf("matched = %d, want 1", report.Totals.Matched)
	}
}

func TestConsumptionReportProbeMergeAndKeyFilter(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	// 业务金额 0.5（模型小写归并后为 deepseek-v4-pro）。
	f.insertBilling(rptBillingRow{
		requestID: req, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "deepseek-v4-pro", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:00:00Z",
		billing: rptMatchedBilling("0.5", "0.5", "0.5", "0", "0", "0", "1", "100", "0", "0", "0"),
	})
	// 探测 1：有金额（0.25），模型大小写与账本不同（应归并）。
	f.insertProbe(rptProbeRow{
		tokenID: seed.tokenID, accountID: seed.accountID, model: "DeepSeek-V4-Pro",
		at: "2026-12-14T04:00:00Z", costUSD: rptStr("0.25"), costSource: domain.CostSourceActual,
		input: rptI64(20), output: rptI64(10), cacheRead: rptI64(5), cacheWrite: rptI64(2),
	})
	// 探测 2：无金额（只计 token，unpriced）。
	f.insertProbe(rptProbeRow{
		tokenID: seed.tokenID, accountID: seed.accountID, model: "deepseek-v4-pro",
		at: "2026-12-14T05:00:00Z", costSource: "",
		input: rptI64(7), output: rptI64(3),
	})
	// 探测 3：另一模型（验证 model 过滤）。
	f.insertProbe(rptProbeRow{
		tokenID: seed.tokenID, accountID: seed.accountID, model: "other-model",
		at: "2026-12-14T05:30:00Z", costUSD: rptStr("0.1"), costSource: domain.CostSourceActual,
		input: rptI64(1), output: rptI64(1),
	})

	ctx := context.Background()
	window := ReportFilter{Start: "2026-12-14", End: "2026-12-14"}

	// 1) 无 keyId 过滤：探测并入合计与 site/account/token/model 维度；keys 恒 0。
	report, err := f.store.ConsumptionReport(ctx, window, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport: %v", err)
	}
	totals := report.Totals
	if got := derefStr(totals.ActualUSD); got != "0.5" {
		t.Errorf("actualUsd = %q, want 0.5 (business only)", got)
	}
	if got := derefStr(totals.Probe.ActualUSD); got != "0.35" {
		t.Errorf("probe.actualUsd = %q, want 0.35", got)
	}
	if totals.Probe.ListedUSD != nil {
		t.Errorf("probe.listedUsd = %q, want nil", *totals.Probe.ListedUSD)
	}
	if totals.Probe.Calls != 3 || totals.Probe.Unpriced != 1 {
		t.Errorf("probe calls/unpriced = %d/%d, want 3/1", totals.Probe.Calls, totals.Probe.Unpriced)
	}
	if totals.Probe.Input != 28 || totals.Probe.Output != 14 || totals.Probe.CacheRead != 5 || totals.Probe.CacheCreation != 2 {
		t.Errorf("probe tokens = %d/%d/%d/%d, want 28/14/5/2", totals.Probe.Input, totals.Probe.Output, totals.Probe.CacheRead, totals.Probe.CacheCreation)
	}
	if got := derefStr(totals.CombinedActualUSD); got != "0.85" {
		t.Errorf("combinedActualUsd = %q, want 0.85", got)
	}
	if got := derefStr(totals.CombinedListedUSD); got != "0.5" {
		t.Errorf("combinedListedUsd = %q, want 0.5 (probe listed unknown excluded)", got)
	}
	// 业务计数不因探测变化。
	if totals.Matched != 1 || totals.Requests != 1 {
		t.Errorf("matched/requests = %d/%d, want 1/1", totals.Matched, totals.Requests)
	}
	// 四段费用只含业务侧。
	if got := derefStr(totals.InputCostUSD); got != "0.5" {
		t.Errorf("inputCostUsd = %q, want 0.5 (business only)", got)
	}

	if len(report.Sites) != 1 || derefStr(report.Sites[0].CombinedActualUSD) != "0.85" || report.Sites[0].Probe.Calls != 3 {
		t.Errorf("site group = %+v, want combined 0.85 probe 3", report.Sites)
	}
	if len(report.Accounts) != 1 || derefStr(report.Accounts[0].CombinedActualUSD) != "0.85" {
		t.Errorf("account group combined = %v, want 0.85", report.Accounts)
	}
	if len(report.Tokens) != 1 || derefStr(report.Tokens[0].CombinedActualUSD) != "0.85" {
		t.Errorf("token group combined = %v, want 0.85", report.Tokens)
	}
	// keys 维度恒为业务口径。
	if len(report.Keys) != 1 || derefStr(report.Keys[0].CombinedActualUSD) != "0.5" || report.Keys[0].Probe.Calls != 0 {
		t.Errorf("key group = %+v, want combined 0.5 probe 0", report.Keys)
	}
	// models：deepseek 合并探测 0.75；other-model 仅探测 0.1（actualUsd null，combined 0.1）。
	if len(report.Models) != 2 {
		t.Fatalf("models = %d, want 2: %+v", len(report.Models), report.Models)
	}
	byModel := map[string]domain.ConsumptionGroup{}
	for _, m := range report.Models {
		byModel[m.Name] = m
	}
	ds := byModel["deepseek-v4-pro"]
	if derefStr(ds.ActualUSD) != "0.5" || derefStr(ds.CombinedActualUSD) != "0.75" || ds.Probe.Calls != 2 || ds.Probe.Unpriced != 1 {
		t.Errorf("deepseek model group = %+v", ds)
	}
	other := byModel["other-model"]
	if other.ActualUSD != nil {
		t.Errorf("other-model actualUsd = %q, want nil (probe-only group)", *other.ActualUSD)
	}
	if derefStr(other.CombinedActualUSD) != "0.1" || other.Probe.Calls != 1 {
		t.Errorf("other-model group = %+v, want combined 0.1 probe 1", other)
	}

	// 2) model 过滤：探测按同模型（小写）参与。
	modelFiltered, err := f.store.ConsumptionReport(ctx, ReportFilter{Start: "2026-12-14", End: "2026-12-14", Model: "DeepSeek-V4-Pro"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport(model): %v", err)
	}
	if got := derefStr(modelFiltered.Totals.Probe.ActualUSD); got != "0.25" {
		t.Errorf("model-filtered probe.actualUsd = %q, want 0.25", got)
	}
	if modelFiltered.Totals.Probe.Calls != 2 || modelFiltered.Totals.Probe.Unpriced != 1 {
		t.Errorf("model-filtered probe calls/unpriced = %d/%d, want 2/1", modelFiltered.Totals.Probe.Calls, modelFiltered.Totals.Probe.Unpriced)
	}
	if got := derefStr(modelFiltered.Totals.CombinedActualUSD); got != "0.75" {
		t.Errorf("model-filtered combined = %q, want 0.75", got)
	}
	if len(modelFiltered.Models) != 1 || modelFiltered.Models[0].Name != "deepseek-v4-pro" {
		t.Errorf("model-filtered models = %+v", modelFiltered.Models)
	}

	// 3) keyId 过滤：探测整段不参与（probe 全 0，combined == actual，业务金额不变）。
	keyFiltered, err := f.store.ConsumptionReport(ctx, ReportFilter{Start: "2026-12-14", End: "2026-12-14", KeyID: seed.keyID}, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport(keyId): %v", err)
	}
	kt := keyFiltered.Totals
	if kt.Probe.Calls != 0 || kt.Probe.Unpriced != 0 || kt.Probe.ActualUSD != nil || kt.Probe.ListedUSD != nil {
		t.Errorf("key-filtered probe = %+v, want all zero/nil", kt.Probe)
	}
	if kt.Probe.Input != 0 || kt.Probe.Output != 0 || kt.Probe.CacheRead != 0 || kt.Probe.CacheCreation != 0 {
		t.Errorf("key-filtered probe tokens = %+v, want zeros", kt.Probe)
	}
	if got := derefStr(kt.ActualUSD); got != "0.5" {
		t.Errorf("key-filtered actualUsd = %q, want 0.5", got)
	}
	if got := derefStr(kt.CombinedActualUSD); got != "0.5" {
		t.Errorf("key-filtered combined = %q, want 0.5 (== actual)", got)
	}
	if len(keyFiltered.Keys) != 1 || derefStr(keyFiltered.Keys[0].CombinedActualUSD) != "0.5" || keyFiltered.Keys[0].Probe.Calls != 0 {
		t.Errorf("key-filtered key group = %+v", keyFiltered.Keys)
	}
}

// TestConsumptionProbeOnlyDayNotEmpty：只有探测花费的一天不是 empty（FR-BILL-018）。
func TestConsumptionProbeOnlyDayNotEmpty(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	// 2026-12-13 只有探测，没有业务行；2026-12-14 有业务行。
	f.insertProbe(rptProbeRow{
		tokenID: seed.tokenID, accountID: seed.accountID, model: "deepseek-v4-pro",
		at: "2026-12-13T04:00:00Z", costUSD: rptStr("0.01"), costSource: domain.CostSourceActual,
		input: rptI64(10), output: rptI64(2),
	})
	req := f.newRequest(seed.keyID)
	f.insertBilling(rptBillingRow{
		requestID: req, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "deepseek-v4-pro", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:00:00Z",
		billing: rptMatchedBilling("0.5", "0.5", "0.5", "0", "0", "0", "1", "100", "0", "0", "0"),
	})
	report, err := f.store.ConsumptionReport(context.Background(), ReportFilter{Start: "2026-12-13", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport: %v", err)
	}
	if len(report.Days) != 2 {
		t.Fatalf("days = %d, want 2", len(report.Days))
	}
	probeOnly := report.Days[0]
	if probeOnly.Day != "2026-12-13" {
		t.Fatalf("days[0] = %q, want 2026-12-13", probeOnly.Day)
	}
	if probeOnly.State != domain.ReportDaySettled {
		t.Errorf("probe-only day state = %q, want settled (not empty)", probeOnly.State)
	}
	if probeOnly.Probe.Calls != 1 || derefStr(probeOnly.Probe.ActualUSD) != "0.01" {
		t.Errorf("probe-only day probe = %+v", probeOnly.Probe)
	}
	if probeOnly.ActualUSD != nil || probeOnly.Matched != 0 {
		t.Errorf("probe-only day business = actual %v matched %d, want nil/0", probeOnly.ActualUSD, probeOnly.Matched)
	}
	if probeOnly.CombinedActualUSD == nil || *probeOnly.CombinedActualUSD != "0.01" {
		t.Errorf("probe-only day combined = %v, want 0.01", probeOnly.CombinedActualUSD)
	}
	if report.Days[1].State != domain.ReportDaySettled {
		t.Errorf("matched day state = %q, want settled", report.Days[1].State)
	}
}

func TestConsumptionReportDaysStatesAndFreshness(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	// 第二个站点/账号/Key：用不同 origin 验证同源暂停门。
	seed2 := f.seedWithBase("https://up2.example.com", "Second Site", "Second Account", "Second Key", "second-key")

	// 2026-12-12 已结清；2026-12-13 无记录；2026-12-14 有待补账；2026-12-15 今日。
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-12", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-12T02:00:00Z", matchedAt: "2026-12-12T02:05:00Z",
		billing: rptMatchedBilling("0.2", "0.2", "0.2", "0", "0", "0", "1", "10", "0", "0", "0"),
	})
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-14", status: domain.BillingStatusPending,
		queuedAt: "2026-12-15T00:00:00Z",
	})
	f.insertBilling(rptBillingRow{
		requestID: f.newRequest(seed.keyID), sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-15", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-15T00:20:00Z", matchedAt: "2026-12-15T00:30:00Z",
		billing: rptMatchedBilling("0.1", "0.1", "0.1", "0", "0", "0", "1", "10", "0", "0", "0"),
	})

	// 任务：一个活跃（head_id>0）且有 pending 的 scope，next_at=01:05Z；另一个非活跃 scope 的 next_at 更早但不应计入。
	f.insertTask(seed.accountID, "m1", "2026-12-15", 2, 20, 100, 1, 5, "2026-12-15T01:05:00Z", "2026-12-15T00:45:00Z", "", false)
	f.insertTask(seed.accountID, "m0", "2026-12-15", 1, 20, -1, 0, 0, "2026-12-15T00:10:00Z", "", "", false)

	// 暂停门：账号 1 账号级暂停（保留 cooldown）；第二站点同源暂停。
	f.insertGate("account:"+itoa(seed.accountID), "", "2026-12-15T01:30:00Z", true, "upstream_unauthorized", 1)
	f.insertGate("origin:https://up2.example.com", "", "", true, "upstream_unavailable", 2)

	report, err := f.store.ConsumptionReport(context.Background(), ReportFilter{Start: "2026-12-12", End: "2026-12-15"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport: %v", err)
	}
	wantStates := map[string]string{
		"2026-12-12": domain.ReportDaySettled,
		"2026-12-13": domain.ReportDayEmpty,
		"2026-12-14": domain.ReportDayPartial,
		"2026-12-15": domain.ReportDayToday,
	}
	if len(report.Days) != 4 {
		t.Fatalf("days = %d, want 4", len(report.Days))
	}
	for _, day := range report.Days {
		if want, ok := wantStates[day.Day]; !ok || day.State != want {
			t.Errorf("day %s state = %q, want %q", day.Day, day.State, want)
		}
	}
	if report.Window.Days != 4 {
		t.Errorf("window.days = %d, want 4", report.Window.Days)
	}

	fr := report.Freshness
	if fr.LastMatchedAt == nil || fr.LastMatchedAt.Format(time.RFC3339) != "2026-12-15T08:30:00+08:00" {
		t.Errorf("lastMatchedAt = %v, want 2026-12-15T08:30:00+08:00", fr.LastMatchedAt)
	}
	if fr.LastHeartbeatAt == nil || fr.LastHeartbeatAt.Format(time.RFC3339) != "2026-12-15T08:45:00+08:00" {
		t.Errorf("lastHeartbeatAt = %v, want 2026-12-15T08:45:00+08:00", fr.LastHeartbeatAt)
	}
	if fr.PendingRows != 1 {
		t.Errorf("pendingRows = %d, want 1", fr.PendingRows)
	}
	if fr.OldestPendingMinutes == nil || *fr.OldestPendingMinutes != 60 {
		t.Errorf("oldestPendingMinutes = %v, want 60", fr.OldestPendingMinutes)
	}
	if fr.NextQueryAt == nil || fr.NextQueryAt.Format(time.RFC3339) != "2026-12-15T09:05:00+08:00" {
		t.Errorf("nextQueryAt = %v, want 2026-12-15T09:05:00+08:00", fr.NextQueryAt)
	}
	if fr.TargetDelaySeconds != 300 {
		t.Errorf("targetDelaySeconds = %d, want 300", fr.TargetDelaySeconds)
	}
	if !fr.Paused {
		t.Errorf("paused = false, want true")
	}
	wantReasons := []string{"upstream_unauthorized", "upstream_unavailable"}
	if len(fr.PauseReasons) != len(wantReasons) {
		t.Fatalf("pauseReasons = %v, want %v", fr.PauseReasons, wantReasons)
	}
	for i := range wantReasons {
		if fr.PauseReasons[i] != wantReasons[i] {
			t.Errorf("pauseReasons[%d] = %q, want %q", i, fr.PauseReasons[i], wantReasons[i])
		}
	}
	_ = seed2
}

func TestConsumptionRecordsOrderingPaginationAndFields(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req1 := f.newRequest(seed.keyID)
	req2 := f.newRequest(seed.keyID)
	req3 := f.newRequest(seed.keyID)

	row := func(req int64, seq int, day, status, queued, started, matched string, billing domain.UpstreamBilling) {
		f.insertBilling(rptBillingRow{
			requestID: req, sequence: seq, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
			model: "deepseek-v4-pro", day: day, status: status, queuedAt: queued, startedAt: started, matchedAt: matched, billing: billing,
		})
	}
	// 同一天：matched 在前（matched_at 02:00），pending 的 matched_at 为空排后（DESC NULL last）。
	row(req1, 1, "2026-12-14", domain.BillingStatusMatched, "2026-12-14T01:00:00Z", "2026-12-14T01:00:00Z", "2026-12-14T02:00:00Z",
		rptMatchedBilling("0.0002", "0.0002", "0.0001", "0.0001", "0", "0", "1", "3", "5", "0", "0"))
	row(req1, 2, "2026-12-14", domain.BillingStatusMatched, "2026-12-14T01:00:00Z", "2026-12-14T01:00:00Z", "2026-12-14T02:00:00Z",
		rptMatchedBilling("0.0003", "0.0003", "0.0002", "0.0001", "0", "0", "1", "4", "6", "0", "0"))
	row(req2, 1, "2026-12-14", domain.BillingStatusPending, "2026-12-14T05:00:00Z", "", "", domain.UpstreamBilling{})
	row(req3, 1, "2026-12-15", domain.BillingStatusMatched, "2026-12-15T00:20:00Z", "2026-12-15T00:20:00Z", "2026-12-15T00:30:00Z",
		rptMatchedBilling("0.5", "0.5", "0.5", "0", "0", "0", "2", "100", "0", "0", "0"))

	ctx := context.Background()
	window := ReportFilter{Start: "2026-12-14", End: "2026-12-15"}

	page, err := f.store.ConsumptionRecords(ctx, window, f.now, f.loc, 1, 2)
	if err != nil {
		t.Fatalf("ConsumptionRecords: %v", err)
	}
	if page.Total != 4 || page.Page != 1 || page.PageSize != 2 || len(page.Items) != 2 {
		t.Fatalf("page1 = total %d page %d size %d items %d, want 4/1/2/2", page.Total, page.Page, page.PageSize, len(page.Items))
	}
	// 期望顺序：req3(day15) → req1 seq2 → req1 seq1 → req2(day14, pending; matched_at 空排后)。
	if page.Items[0].RequestID != req3 || page.Items[0].Day != "2026-12-15" {
		t.Errorf("item[0] = req %d day %s, want req3 day 2026-12-15", page.Items[0].RequestID, page.Items[0].Day)
	}
	if page.Items[1].RequestID != req1 || page.Items[1].Sequence != 2 {
		t.Errorf("item[1] = req %d seq %d, want req1 seq2", page.Items[1].RequestID, page.Items[1].Sequence)
	}
	page2, err := f.store.ConsumptionRecords(ctx, window, f.now, f.loc, 2, 2)
	if err != nil {
		t.Fatalf("ConsumptionRecords page2: %v", err)
	}
	if len(page2.Items) != 2 || page2.Items[0].Sequence != 1 || page2.Items[1].RequestID != req2 {
		t.Errorf("page2 = %+v, want req1 seq1 then req2", page2.Items)
	}
	if page2.Items[1].Status != domain.BillingStatusPending || page2.Items[1].MatchedAt != nil {
		t.Errorf("pending record = %+v, want status pending and matchedAt nil", page2.Items[1])
	}
	page3, err := f.store.ConsumptionRecords(ctx, window, f.now, f.loc, 3, 2)
	if err != nil {
		t.Fatalf("ConsumptionRecords page3: %v", err)
	}
	if len(page3.Items) != 0 || page3.Total != 4 {
		t.Errorf("page3 = %d items total %d, want 0/4", len(page3.Items), page3.Total)
	}

	// 字段：时间转业务时区；金额规范化；名称来自实体表。
	first := page.Items[0]
	if first.Model != "deepseek-v4-pro" || first.SiteName != "Demo Site" || first.AccountName != "Main Account" ||
		first.TokenName != "Primary Key" || first.KeyName != "demo-key" {
		t.Errorf("record names = %+v", first)
	}
	if first.SiteID != seed.siteID || first.AccountID != seed.accountID || first.TokenID != seed.tokenID || first.KeyID != seed.keyID {
		t.Errorf("record ids = %+v", first)
	}
	if first.QueuedAt == nil || *first.QueuedAt != "2026-12-15T08:20:00+08:00" {
		t.Errorf("queuedAt = %v, want 2026-12-15T08:20:00+08:00", first.QueuedAt)
	}
	if first.MatchedAt == nil || *first.MatchedAt != "2026-12-15T08:30:00+08:00" {
		t.Errorf("matchedAt = %v, want 2026-12-15T08:30:00+08:00", first.MatchedAt)
	}
	if derefStr(first.ActualCostUSD) != "0.5" || derefStr(first.ListedCostUSD) != "0.5" ||
		derefStr(first.InputCostUSD) != "0.5" || derefStr(first.OutputCostUSD) != "0" {
		t.Errorf("record costs = actual %v listed %v in %v out %v", first.ActualCostUSD, first.ListedCostUSD, first.InputCostUSD, first.OutputCostUSD)
	}
	if first.CacheReadCostUSD != nil || first.CacheCreationCostUSD != nil {
		// 两段都是真实 "0"，不是 null。
		if first.CacheReadCostUSD == nil || *first.CacheReadCostUSD != "0" || first.CacheCreationCostUSD == nil || *first.CacheCreationCostUSD != "0" {
			t.Errorf("cache costs = %v/%v, want real zero", first.CacheReadCostUSD, first.CacheCreationCostUSD)
		}
	}
	if first.InputTokens != 100 || first.OutputTokens != 0 {
		t.Errorf("record tokens = in %d out %d, want 100/0", first.InputTokens, first.OutputTokens)
	}
	if first.ImageInputTokens != nil || first.ImageOutputTokens != nil {
		t.Errorf("image tokens = %v/%v, want nil (unknown)", first.ImageInputTokens, first.ImageOutputTokens)
	}
	if first.RateMultiplier == nil || *first.RateMultiplier != "2" {
		t.Errorf("rateMultiplier = %v, want 2", first.RateMultiplier)
	}
	if first.CostSource != domain.CostSourceActual || first.CostCheck != domain.CostCheckOK || first.ReconcileError != "" {
		t.Errorf("record source/check/error = %q/%q/%q", first.CostSource, first.CostCheck, first.ReconcileError)
	}

	// 分页参数校验。
	for _, tc := range []struct{ page, size int }{{0, 20}, {1, 0}, {1, 101}, {ReportMaxPage + 1, 20}} {
		if _, err := f.store.ConsumptionRecords(ctx, window, f.now, f.loc, tc.page, tc.size); !errors.Is(err, ErrReportInvalidPagination) {
			t.Errorf("pagination %d/%d err = %v, want ErrReportInvalidPagination", tc.page, tc.size, err)
		}
	}
}

// TestConsumptionDeletedEntityFallbackNames：实体删除后历史行仍可显示，用 ID 兜底（不显示凭证）。
func TestConsumptionDeletedEntityFallbackNames(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	f.insertBilling(rptBillingRow{
		requestID: req, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m1", day: "2026-12-14", status: domain.BillingStatusMatched, matchedAt: "2026-12-14T02:00:00Z",
		billing: rptMatchedBilling("0.3", "0.3", "0.3", "0", "0", "0", "1", "10", "0", "0", "0"),
	})
	// 删除站点（级联账号与上游 Key）；下游 Key 与请求仍在。
	if _, err := f.store.db.ExecContext(context.Background(), `DELETE FROM sites WHERE id=?`, seed.siteID); err != nil {
		t.Fatalf("delete site: %v", err)
	}
	report, err := f.store.ConsumptionReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("ConsumptionReport: %v", err)
	}
	if len(report.Sites) != 1 || report.Sites[0].Name != "站点 #"+itoa(seed.siteID) {
		t.Errorf("site fallback name = %+v, want 站点 #%d", report.Sites, seed.siteID)
	}
	if len(report.Accounts) != 1 || report.Accounts[0].Name != "账号 #"+itoa(seed.accountID) {
		t.Errorf("account fallback name = %+v", report.Accounts)
	}
	if len(report.Tokens) != 1 || report.Tokens[0].Name != "上游 Key #"+itoa(seed.tokenID) {
		t.Errorf("token fallback name = %+v", report.Tokens)
	}
	// 下游 Key 未删，仍显示名称。
	if len(report.Keys) != 1 || report.Keys[0].Name != "demo-key" {
		t.Errorf("key name = %+v, want demo-key", report.Keys)
	}
	// 明细同样用兜底名。
	page, err := f.store.ConsumptionRecords(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc, 1, 20)
	if err != nil {
		t.Fatalf("ConsumptionRecords: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].SiteName != "站点 #"+itoa(seed.siteID) ||
		page.Items[0].AccountName != "账号 #"+itoa(seed.accountID) || page.Items[0].TokenName != "上游 Key #"+itoa(seed.tokenID) {
		t.Errorf("record fallback names = %+v", page.Items)
	}
}

func TestReportWindowValidation(t *testing.T) {
	f := newReportFixture(t)
	ctx := context.Background()
	cases := []struct {
		name    string
		filter  ReportFilter
		wantErr error
		want    [2]string // start, end when ok
	}{
		{name: "default today", filter: ReportFilter{}, want: [2]string{"2026-12-15", "2026-12-15"}},
		{name: "start only defaults end to start", filter: ReportFilter{Start: "2026-12-10"}, want: [2]string{"2026-12-10", "2026-12-10"}},
		{name: "oldest allowed today-30", filter: ReportFilter{Start: "2026-11-15", End: "2026-12-15"}, want: [2]string{"2026-11-15", "2026-12-15"}},
		{name: "too old today-31", filter: ReportFilter{Start: "2026-11-14", End: "2026-12-15"}, wantErr: ErrReportInvalidRange},
		{name: "future end", filter: ReportFilter{Start: "2026-12-15", End: "2026-12-16"}, wantErr: ErrReportInvalidRange},
		{name: "start after end", filter: ReportFilter{Start: "2026-12-14", End: "2026-12-13"}, wantErr: ErrReportInvalidRange},
		{name: "bad start format", filter: ReportFilter{Start: "2026-1-1"}, wantErr: ErrReportInvalidRange},
		{name: "bad end format", filter: ReportFilter{Start: "2026-12-14", End: "tomorrow"}, wantErr: ErrReportInvalidRange},
		{name: "negative id", filter: ReportFilter{Start: "2026-12-14", End: "2026-12-14", SiteID: -1}, wantErr: ErrReportInvalidFilter},
		{name: "model too long", filter: ReportFilter{Start: "2026-12-14", End: "2026-12-14", Model: string(make([]byte, 201))}, wantErr: ErrReportInvalidFilter},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.filter.Normalize(f.now, f.loc)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				// 报表入口也必须返回同一类错误。
				if _, err := f.store.ConsumptionReport(ctx, tc.filter, f.now, f.loc); !errors.Is(err, tc.wantErr) {
					t.Errorf("ConsumptionReport err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got.Start != tc.want[0] || got.End != tc.want[1] {
				t.Errorf("window = %s..%s, want %s..%s", got.Start, got.End, tc.want[0], tc.want[1])
			}
		})
	}

	// 31 天整允许；32 天（在允许范围内无法构造，因为最早只到今日-30）由越界错误覆盖。
	if _, err := f.store.ConsumptionReport(ctx, ReportFilter{Start: "2026-11-15", End: "2026-12-15"}, f.now, f.loc); err != nil {
		t.Errorf("31-day window rejected: %v", err)
	}
}

// itoa 是测试内的小工具（避免与生产代码的 strconv 依赖混淆）。
func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func derefStr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}
