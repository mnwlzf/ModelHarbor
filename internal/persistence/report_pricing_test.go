package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 价格核查测试（FR-BILL-021~028）。

// insertPriced 插入一条已 matched 的逐行单价样本；listed/actual 由四段费用与倍率推得。
func (f *reportFixture) insertPriced(seed reportSeed, req int64, seq int, model, day, startedAt string,
	inTok, outTok, crTok, ccTok *int64, inCost, outCost, crCost, ccCost, rate string, longContext bool) {
	f.t.Helper()
	b := domain.UpstreamBilling{
		InputCostUSD:         rptStrOrNil(inCost),
		OutputCostUSD:        rptStrOrNil(outCost),
		CacheReadCostUSD:     rptStrOrNil(crCost),
		CacheCreationCostUSD: rptStrOrNil(ccCost),
		InputTokens:          inTok,
		OutputTokens:         outTok,
		CacheReadTokens:      crTok,
		CacheCreationTokens:  ccTok,
		RateMultiplier:       rptStrOrNil(rate),
		CostSource:           domain.CostSourceActual,
		CostCheck:            domain.CostCheckOK,
	}
	if listed, ok := domain.SumCosts(b.InputCostUSD, b.OutputCostUSD, b.CacheReadCostUSD, b.CacheCreationCostUSD); ok {
		b.ListedCostUSD = listed
		if b.RateMultiplier != nil {
			if actual, ok := domain.MulCosts(listed, b.RateMultiplier); ok {
				b.ActualCostUSD = actual
			}
		} else {
			b.ActualCostUSD = listed
		}
	}
	if longContext {
		b.LongContextBillingApplied = rptBool(true)
	}
	f.insertBilling(rptBillingRow{
		requestID: req, sequence: seq, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: model, day: day, status: domain.BillingStatusMatched,
		queuedAt: startedAt, startedAt: startedAt, matchedAt: startedAt, billing: b,
	})
}

// priceRow 是测试里构造单行单价的便捷入口：只填输入价（其余段为真实 0）。
// cost 为输入费用，tokens 为输入 token；price = cost / tokens × 1e6。
func (f *reportFixture) priceRow(seed reportSeed, req int64, seq int, model, day, startedAt string, inputTokens int64, inputCost, rate string, longContext bool) {
	f.t.Helper()
	f.insertPriced(seed, req, seq, model, day, startedAt,
		rptI64(inputTokens), rptI64(0), rptI64(0), rptI64(0),
		inputCost, "0", "0", "0", rate, longContext)
}

func utcMinute(base time.Time, minutes int) string {
	return FormatTime(base.Add(time.Duration(minutes) * time.Minute))
}

func TestPricingRaiseWithStraggler(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	seq := 0
	nextSeq := func() int { seq++; return seq }
	// 20 行旧价 0.15（tokens=100, cost=0.000015）。
	for i := 0; i < 20; i++ {
		f.priceRow(seed, req, nextSeq(), "m-raise", "2026-12-14", utcMinute(base, i), 100, "0.000015", "1", false)
	}
	// 5 行新价 0.30（tokens=100, cost=0.00003），从 +60 分钟开始。
	newBase := base.Add(60 * time.Minute)
	for i := 0; i < 5; i++ {
		f.priceRow(seed, req, nextSeq(), "m-raise", "2026-12-14", utcMinute(newBase, i), 100, "0.00003", "1", false)
	}
	// 1 行调价瞬间残留的旧价（在新价首次出现之后）——旧档 21 行中的 1 行 ≤5%，不掩盖涨价。
	f.priceRow(seed, req, nextSeq(), "m-raise", "2026-12-14", utcMinute(newBase, 10), 100, "0.000015", "1", false)

	report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("PricingReport: %v", err)
	}
	totals := report.Totals
	if totals.Rows != 26 || totals.Matched != 26 || totals.Priced != 26 || totals.Unpriced != 0 {
		t.Errorf("totals rows/matched/priced/unpriced = %d/%d/%d/%d, want 26/26/26/0", totals.Rows, totals.Matched, totals.Priced, totals.Unpriced)
	}
	if totals.Raises != 1 || totals.Lowers != 0 || totals.MultiLevel != 0 {
		t.Errorf("totals raises/lowers/multiLevel = %d/%d/%d, want 1/0/0", totals.Raises, totals.Lowers, totals.MultiLevel)
	}
	if totals.Models != 1 || totals.Upstreams != 1 {
		t.Errorf("totals models/upstreams = %d/%d, want 1/1", totals.Models, totals.Upstreams)
	}
	if len(report.Upstreams) != 1 {
		t.Fatalf("upstreams = %d, want 1", len(report.Upstreams))
	}
	up := report.Upstreams[0]
	if up.Rows != 26 || up.Priced != 26 || up.Unpriced != 0 {
		t.Errorf("upstream rows/priced/unpriced = %d/%d/%d, want 26/26/0", up.Rows, up.Priced, up.Unpriced)
	}
	in := up.Input
	if in.Levels != 2 {
		t.Fatalf("input levels = %d, want 2", in.Levels)
	}
	if derefStr(in.Baseline) != "0.15" || derefStr(in.Current) != "0.3" {
		t.Errorf("baseline/current = %v/%v, want 0.15/0.3", in.Baseline, in.Current)
	}
	if derefStr(in.Change) != "2" {
		t.Errorf("change = %v, want 2", in.Change)
	}
	if in.Direction != domain.PricingDirectionUp {
		t.Errorf("direction = %q, want up", in.Direction)
	}
	if derefStr(in.Min) != "0.15" || derefStr(in.Max) != "0.3" {
		t.Errorf("min/max = %v/%v, want 0.15/0.3", in.Min, in.Max)
	}
	if in.Rows != 26 || in.Tokens != 2600 {
		t.Errorf("class rows/tokens = %d/%d, want 26/2600", in.Rows, in.Tokens)
	}
	// baselineAt = 旧档首次出现；currentAt = 新档最后出现。
	if in.BaselineAt == nil || *in.BaselineAt != "2026-12-14T09:00:00+08:00" {
		t.Errorf("baselineAt = %v, want 2026-12-14T09:00:00+08:00", in.BaselineAt)
	}
	if in.CurrentAt == nil || *in.CurrentAt != "2026-12-14T10:04:00+08:00" {
		t.Errorf("currentAt = %v, want 2026-12-14T10:04:00+08:00", in.CurrentAt)
	}
	// 输出/缓存两类没有样本：levels=0、方向 flat、全 null。
	for name, c := range map[string]domain.PricingClass{"output": up.Output, "cacheRead": up.CacheRead, "cacheCreation": up.CacheCreation} {
		if c.Levels != 0 || c.Direction != domain.PricingDirectionFlat || c.Rows != 0 || c.Tokens != 0 ||
			c.Weighted != nil || c.Baseline != nil || c.Current != nil || c.Min != nil || c.Max != nil || c.Change != nil {
			t.Errorf("%s class = %+v, want empty flat class with nil amounts", name, c)
		}
	}
	if len(up.Flags) != 1 || up.Flags[0] != "raised" {
		t.Errorf("flags = %v, want [raised]", up.Flags)
	}
	if len(report.Changes) != 1 {
		t.Fatalf("changes = %d, want 1", len(report.Changes))
	}
	ch := report.Changes[0]
	if ch.Model != "m-raise" || ch.Class != domain.PricingClassInput || ch.Direction != domain.PricingDirectionUp {
		t.Errorf("change = %+v", ch)
	}
	if derefStr(ch.From) != "0.15" || derefStr(ch.To) != "0.3" || derefStr(ch.Ratio) != "2" {
		t.Errorf("change from/to/ratio = %v/%v/%v, want 0.15/0.3/2", ch.From, ch.To, ch.Ratio)
	}
	if ch.OldRows != 21 || ch.NewRows != 5 || ch.NewTokens != 500 || ch.LongContextRows != 0 {
		t.Errorf("change rows = old %d new %d tokens %d long %d, want 21/5/500/0", ch.OldRows, ch.NewRows, ch.NewTokens, ch.LongContextRows)
	}
	if ch.OldLastAt != "2026-12-14T10:10:00+08:00" || ch.NewFirstAt != "2026-12-14T10:00:00+08:00" {
		t.Errorf("change times = oldLastAt %q newFirstAt %q", ch.OldLastAt, ch.NewFirstAt)
	}
	if ch.SiteName != "Demo Site" || ch.AccountName != "Main Account" || ch.TokenName != "Primary Key" {
		t.Errorf("change names = %q/%q/%q", ch.SiteName, ch.AccountName, ch.TokenName)
	}
}

func TestPricingDown(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	seq := 0
	nextSeq := func() int { seq++; return seq }
	for i := 0; i < 5; i++ {
		f.priceRow(seed, req, nextSeq(), "m-down", "2026-12-14", utcMinute(base, i), 100, "0.00003", "1", false)
	}
	for i := 0; i < 5; i++ {
		f.priceRow(seed, req, nextSeq(), "m-down", "2026-12-14", utcMinute(base, 60+i), 100, "0.000015", "1", false)
	}
	report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("PricingReport: %v", err)
	}
	if report.Totals.Raises != 0 || report.Totals.Lowers != 1 || report.Totals.MultiLevel != 0 {
		t.Errorf("raises/lowers/multi = %d/%d/%d, want 0/1/0", report.Totals.Raises, report.Totals.Lowers, report.Totals.MultiLevel)
	}
	up := report.Upstreams[0]
	if up.Input.Direction != domain.PricingDirectionDown {
		t.Errorf("direction = %q, want down", up.Input.Direction)
	}
	if len(up.Flags) != 1 || up.Flags[0] != "lowered" {
		t.Errorf("flags = %v, want [lowered]", up.Flags)
	}
	if len(report.Changes) != 1 || report.Changes[0].Direction != domain.PricingDirectionDown {
		t.Fatalf("changes = %+v, want one down change", report.Changes)
	}
	ch := report.Changes[0]
	if derefStr(ch.From) != "0.3" || derefStr(ch.To) != "0.15" || derefStr(ch.Ratio) != "0.5" {
		t.Errorf("change from/to/ratio = %v/%v/%v, want 0.3/0.15/0.5", ch.From, ch.To, ch.Ratio)
	}
}

// TestPricingTieredAndMixed：并行档位与多价并存都不计入涨价（FR-BILL-024/025）。
func TestPricingTieredAndMixed(t *testing.T) {
	t.Run("tiered by long context flag", func(t *testing.T) {
		f := newReportFixture(t)
		seed := f.seedDefault()
		req := f.newRequest(seed.keyID)
		base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
		seq := 0
		nextSeq := func() int { seq++; return seq }
		// 5 行旧价 0.15（tokens=100，非长上下文）。
		for i := 0; i < 5; i++ {
			f.priceRow(seed, req, nextSeq(), "m-tier", "2026-12-14", utcMinute(base, i), 100, "0.000015", "1", false)
		}
		// 4 行长上下文新价 0.30（tokens=10000）。
		for i := 0; i < 4; i++ {
			f.priceRow(seed, req, nextSeq(), "m-tier", "2026-12-14", utcMinute(base, 60+i), 10000, "0.003", "1", true)
		}
		// 旧价仍在用（新价出现之后 1 行）→ 不是停用；新档带长上下文标记 → tiered。
		f.priceRow(seed, req, nextSeq(), "m-tier", "2026-12-14", utcMinute(base, 70), 100, "0.000015", "1", false)

		report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
		if err != nil {
			t.Fatalf("PricingReport: %v", err)
		}
		up := report.Upstreams[0]
		if up.Input.Direction != domain.PricingDirectionTiered {
			t.Errorf("direction = %q, want tiered", up.Input.Direction)
		}
		if report.Totals.Raises != 0 || report.Totals.Lowers != 0 || report.Totals.MultiLevel != 1 {
			t.Errorf("raises/lowers/multi = %d/%d/%d, want 0/0/1", report.Totals.Raises, report.Totals.Lowers, report.Totals.MultiLevel)
		}
		if len(report.Changes) != 0 {
			t.Errorf("changes = %+v, want none (tiered is not a raise)", report.Changes)
		}
		if len(up.Flags) != 1 || up.Flags[0] != "tiered" {
			t.Errorf("flags = %v, want [tiered]", up.Flags)
		}
	})

	t.Run("tiered by disjoint token ranges", func(t *testing.T) {
		f := newReportFixture(t)
		seed := f.seedDefault()
		req := f.newRequest(seed.keyID)
		base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
		seq := 0
		nextSeq := func() int { seq++; return seq }
		for i := 0; i < 5; i++ {
			f.priceRow(seed, req, nextSeq(), "m-tier2", "2026-12-14", utcMinute(base, i), 100, "0.000015", "1", false)
		}
		for i := 0; i < 4; i++ {
			// 0.30 单价：tokens=5000 → cost=0.0015。
			f.priceRow(seed, req, nextSeq(), "m-tier2", "2026-12-14", utcMinute(base, 60+i), 5000, "0.0015", "1", false)
		}
		f.priceRow(seed, req, nextSeq(), "m-tier2", "2026-12-14", utcMinute(base, 70), 100, "0.000015", "1", false)

		report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
		if err != nil {
			t.Fatalf("PricingReport: %v", err)
		}
		up := report.Upstreams[0]
		if up.Input.Direction != domain.PricingDirectionTiered {
			t.Errorf("direction = %q, want tiered (token ranges disjoint)", up.Input.Direction)
		}
		if report.Totals.Raises != 0 || report.Totals.MultiLevel != 1 {
			t.Errorf("raises/multi = %d/%d, want 0/1", report.Totals.Raises, report.Totals.MultiLevel)
		}
		if len(report.Changes) != 0 {
			t.Errorf("changes = %+v, want none", report.Changes)
		}
	})

	t.Run("mixed overlapping token ranges", func(t *testing.T) {
		f := newReportFixture(t)
		seed := f.seedDefault()
		req := f.newRequest(seed.keyID)
		base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
		seq := 0
		nextSeq := func() int { seq++; return seq }
		for i := 0; i < 5; i++ {
			f.priceRow(seed, req, nextSeq(), "m-mixed", "2026-12-14", utcMinute(base, i), 1000, "0.00015", "1", false)
		}
		for i := 0; i < 4; i++ {
			f.priceRow(seed, req, nextSeq(), "m-mixed", "2026-12-14", utcMinute(base, 60+i), 1000, "0.0003", "1", false)
		}
		f.priceRow(seed, req, nextSeq(), "m-mixed", "2026-12-14", utcMinute(base, 70), 1000, "0.00015", "1", false)

		report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
		if err != nil {
			t.Fatalf("PricingReport: %v", err)
		}
		up := report.Upstreams[0]
		if up.Input.Direction != domain.PricingDirectionMixed {
			t.Errorf("direction = %q, want mixed (ranges overlap)", up.Input.Direction)
		}
		if report.Totals.Raises != 0 || report.Totals.MultiLevel != 1 {
			t.Errorf("raises/multi = %d/%d, want 0/1", report.Totals.Raises, report.Totals.MultiLevel)
		}
		if len(up.Flags) != 1 || up.Flags[0] != "mixed" {
			t.Errorf("flags = %v, want [mixed]", up.Flags)
		}
	})
}

// TestPricingPeerAndModelSummary：同模型最低价（≥2 个上游才非空）与模型区间。
func TestPricingPeerAndModelSummary(t *testing.T) {
	f := newReportFixture(t)
	// 两个上游（不同账号/Key）卖同一模型。
	seed1 := f.seedDefault()
	seed2 := f.seedWithBase("https://up2.example.com", "Second Site", "Second Account", "Second Key", "second-key")
	req1 := f.newRequest(seed1.keyID)
	req2 := f.newRequest(seed2.keyID)
	base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)

	// 上游 1：输入 0.15（cost 0.000015 / 100 token），输出 0.60（cost 0.00003 / 50 token）。
	for i := 0; i < 2; i++ {
		f.insertPriced(seed1, req1, i+1, "m-peer", "2026-12-14", utcMinute(base, i),
			rptI64(100), rptI64(50), rptI64(0), rptI64(0),
			"0.000015", "0.00003", "0", "0", "1", false)
	}
	// 上游 2：输入 0.30（cost 0.00003 / 100 token），输出 0.90（cost 0.000045 / 50 token）。
	for i := 0; i < 2; i++ {
		f.insertPriced(seed2, req2, i+1, "m-peer", "2026-12-14", utcMinute(base, 2+i),
			rptI64(100), rptI64(50), rptI64(0), rptI64(0),
			"0.00003", "0.000045", "0", "0", "1", false)
	}

	report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("PricingReport: %v", err)
	}
	if report.Totals.Upstreams != 2 || report.Totals.Models != 1 {
		t.Fatalf("upstreams/models = %d/%d, want 2/1", report.Totals.Upstreams, report.Totals.Models)
	}
	if report.Totals.AbovePeers != 1 {
		t.Errorf("abovePeers = %d, want 1", report.Totals.AbovePeers)
	}
	// 排序：above_peers 的 severity 更低排前 → 上游 2 在前。
	if len(report.Upstreams) != 2 {
		t.Fatalf("upstreams = %d", len(report.Upstreams))
	}
	high, low := report.Upstreams[0], report.Upstreams[1]
	if high.TokenID != seed2.tokenID || low.TokenID != seed1.tokenID {
		t.Fatalf("upstream order = token %d then %d, want seed2 then seed1", high.TokenID, low.TokenID)
	}
	if derefStr(high.PeerInput) != "0.15" || derefStr(high.PeerOutput) != "0.6" {
		t.Errorf("high peer = %v/%v, want 0.15/0.6", high.PeerInput, high.PeerOutput)
	}
	if len(high.Flags) != 1 || high.Flags[0] != "above_peers" {
		t.Errorf("high flags = %v, want [above_peers]", high.Flags)
	}
	if derefStr(low.PeerInput) != "0.15" || derefStr(low.PeerOutput) != "0.6" {
		t.Errorf("low peer = %v/%v, want 0.15/0.6", low.PeerInput, low.PeerOutput)
	}
	if len(low.Flags) != 0 {
		t.Errorf("low flags = %v, want none", low.Flags)
	}
	if len(report.Models) != 1 {
		t.Fatalf("models = %d, want 1", len(report.Models))
	}
	mo := report.Models[0]
	if mo.Model != "m-peer" || mo.Upstreams != 2 || mo.Rows != 4 || mo.Raises != 0 {
		t.Errorf("model summary = %+v", mo)
	}
	if derefStr(mo.InputMin) != "0.15" || derefStr(mo.InputMax) != "0.3" || derefStr(mo.OutputMin) != "0.6" || derefStr(mo.OutputMax) != "0.9" {
		t.Errorf("model min/max = in %v..%v out %v..%v, want 0.15..0.3 / 0.6..0.9", mo.InputMin, mo.InputMax, mo.OutputMin, mo.OutputMax)
	}
}

// TestPricingSinglePeerNotCompared：只有一个上游有现价时 peer 为 null。
func TestPricingSinglePeerNotCompared(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	f.priceRow(seed, req, 1, "m-solo", "2026-12-14", utcMinute(base, 0), 100, "0.000015", "1", false)
	report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("PricingReport: %v", err)
	}
	up := report.Upstreams[0]
	if up.PeerInput != nil || up.PeerOutput != nil {
		t.Errorf("peer = %v/%v, want nil (only one upstream has current price)", up.PeerInput, up.PeerOutput)
	}
	if report.Totals.AbovePeers != 0 {
		t.Errorf("abovePeers = %d, want 0", report.Totals.AbovePeers)
	}
}

// TestPricingConfigured 覆盖本地配置价的 ok / above / conflict / expired / 缺倍率 边界（FR-BILL-026 / GAP-M2-07）。
func TestPricingConfigured(t *testing.T) {
	base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)

	// setup 建 2 行已对账：输入价 0.15、输出价 1.2，倍率 2（现价 0.15/1.2，现倍率 2）。
	setup := func(t *testing.T, rate string) (*reportFixture, reportSeed) {
		t.Helper()
		f := newReportFixture(t)
		seed := f.seedDefault()
		req := f.newRequest(seed.keyID)
		for i := 0; i < 2; i++ {
			f.insertPriced(seed, req, i+1, "m-cfg", "2026-12-14", utcMinute(base, i),
				rptI64(100), rptI64(50), rptI64(0), rptI64(0),
				"0.000015", "0.00006", "0", "0", rate, false)
		}
		return f, seed
	}

	t.Run("ok and not above", func(t *testing.T) {
		f, seed := setup(t, "2")
		// 最终价输入 $0.40 → 折回 0.40/2 = 0.20；现价 0.15 → ratio 0.75。
		// 最终价输出 $3.00 → 折回 1.50；现价 1.2 → ratio 0.8。
		f.insertChannel(seed.tokenID, "m-cfg", domain.ChannelGatewaySettings{
			InputPriceMicro: rptI64(400000), OutputPriceMicro: rptI64(3000000),
		})
		report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
		if err != nil {
			t.Fatalf("PricingReport: %v", err)
		}
		up := report.Upstreams[0]
		if up.Input.CurrentEffective == nil || *up.Input.CurrentEffective != "0.3" {
			t.Errorf("currentEffective = %v, want 0.3", up.Input.CurrentEffective)
		}
		cfg := up.Configured
		if cfg == nil {
			t.Fatalf("configured = nil, want ok config")
		}
		if cfg.Status != domain.PricingConfigOK {
			t.Errorf("configured status = %q, want ok", cfg.Status)
		}
		if derefStr(cfg.Input) != "0.4" || derefStr(cfg.Output) != "3" {
			t.Errorf("configured input/output = %v/%v, want 0.4/3", cfg.Input, cfg.Output)
		}
		if derefStr(cfg.InputBeforeRate) != "0.2" || derefStr(cfg.OutputBeforeRate) != "1.5" {
			t.Errorf("beforeRate = %v/%v, want 0.2/1.5", cfg.InputBeforeRate, cfg.OutputBeforeRate)
		}
		if derefStr(cfg.InputRatio) != "0.75" || derefStr(cfg.OutputRatio) != "0.8" {
			t.Errorf("ratio = %v/%v, want 0.75/0.8", cfg.InputRatio, cfg.OutputRatio)
		}
		if report.Totals.AboveConfigured != 0 {
			t.Errorf("aboveConfigured = %d, want 0", report.Totals.AboveConfigured)
		}
		for _, fl := range up.Flags {
			if fl == "above_configured" {
				t.Errorf("flags = %v, want no above_configured", up.Flags)
			}
		}
	})

	t.Run("above configured", func(t *testing.T) {
		f, seed := setup(t, "2")
		// 最终价输入 $0.20 → 折回 0.10；现价 0.15 → ratio 1.5 > 1 → above_configured。
		f.insertChannel(seed.tokenID, "m-cfg", domain.ChannelGatewaySettings{
			InputPriceMicro: rptI64(200000), OutputPriceMicro: rptI64(3000000),
		})
		report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
		if err != nil {
			t.Fatalf("PricingReport: %v", err)
		}
		up := report.Upstreams[0]
		if up.Configured == nil || up.Configured.Status != domain.PricingConfigOK {
			t.Fatalf("configured = %+v, want ok", up.Configured)
		}
		if derefStr(up.Configured.InputBeforeRate) != "0.1" || derefStr(up.Configured.InputRatio) != "1.5" {
			t.Errorf("input beforeRate/ratio = %v/%v, want 0.1/1.5", up.Configured.InputBeforeRate, up.Configured.InputRatio)
		}
		if report.Totals.AboveConfigured != 1 {
			t.Errorf("aboveConfigured = %d, want 1", report.Totals.AboveConfigured)
		}
		if len(up.Flags) != 1 || up.Flags[0] != "above_configured" {
			t.Errorf("flags = %v, want [above_configured]", up.Flags)
		}
	})

	t.Run("conflict gives no numbers", func(t *testing.T) {
		f, seed := setup(t, "2")
		// 两个渠道给同一 (Key, 模型) 填了不同输入价 → 冲突，不给任何价格。
		f.insertChannel(seed.tokenID, "m-cfg", domain.ChannelGatewaySettings{InputPriceMicro: rptI64(300000)})
		f.insertChannel(seed.tokenID, "m-cfg", domain.ChannelGatewaySettings{InputPriceMicro: rptI64(200000)})
		report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
		if err != nil {
			t.Fatalf("PricingReport: %v", err)
		}
		up := report.Upstreams[0]
		cfg := up.Configured
		if cfg == nil || cfg.Status != domain.PricingConfigConflict {
			t.Fatalf("configured = %+v, want conflict", cfg)
		}
		if cfg.Input != nil || cfg.Output != nil || cfg.InputBeforeRate != nil || cfg.OutputBeforeRate != nil ||
			cfg.InputRatio != nil || cfg.OutputRatio != nil {
			t.Errorf("conflict config leaked numbers: %+v", cfg)
		}
		if report.Totals.AboveConfigured != 0 {
			t.Errorf("aboveConfigured = %d, want 0 (conflict gives no verdict)", report.Totals.AboveConfigured)
		}
		if len(up.Flags) != 0 {
			t.Errorf("flags = %v, want none", up.Flags)
		}
	})

	t.Run("expired gives no verdict", func(t *testing.T) {
		f, seed := setup(t, "2")
		expired := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
		f.insertChannel(seed.tokenID, "m-cfg", domain.ChannelGatewaySettings{
			InputPriceMicro: rptI64(200000), OutputPriceMicro: rptI64(3000000), PriceValidUntil: &expired,
		})
		report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
		if err != nil {
			t.Fatalf("PricingReport: %v", err)
		}
		up := report.Upstreams[0]
		cfg := up.Configured
		if cfg == nil || cfg.Status != domain.PricingConfigExpired {
			t.Fatalf("configured = %+v, want expired", cfg)
		}
		if derefStr(cfg.Input) != "0.2" || derefStr(cfg.Output) != "3" {
			t.Errorf("expired config input/output = %v/%v, want 0.2/3", cfg.Input, cfg.Output)
		}
		if cfg.InputBeforeRate != nil || cfg.OutputBeforeRate != nil || cfg.InputRatio != nil || cfg.OutputRatio != nil {
			t.Errorf("expired config gave verdict: %+v", cfg)
		}
		if report.Totals.AboveConfigured != 0 {
			t.Errorf("aboveConfigured = %d, want 0", report.Totals.AboveConfigured)
		}
	})

	t.Run("missing rate gives no before-rate or ratio", func(t *testing.T) {
		f, seed := setup(t, "") // 无倍率
		f.insertChannel(seed.tokenID, "m-cfg", domain.ChannelGatewaySettings{InputPriceMicro: rptI64(200000)})
		report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
		if err != nil {
			t.Fatalf("PricingReport: %v", err)
		}
		up := report.Upstreams[0]
		if up.Input.CurrentEffective != nil {
			t.Errorf("currentEffective = %q, want nil (rate missing)", *up.Input.CurrentEffective)
		}
		if up.Rate.Changed || up.Rate.Current != nil || up.Rate.Min != nil || up.Rate.Max != nil {
			t.Errorf("rate = %+v, want all nil/false", up.Rate)
		}
		cfg := up.Configured
		if cfg == nil || cfg.Status != domain.PricingConfigOK {
			t.Fatalf("configured = %+v, want ok with nulls", cfg)
		}
		if derefStr(cfg.Input) != "0.2" {
			t.Errorf("configured input = %v, want 0.2", cfg.Input)
		}
		if cfg.InputBeforeRate != nil || cfg.OutputBeforeRate != nil || cfg.InputRatio != nil || cfg.OutputRatio != nil {
			t.Errorf("missing rate config computed beforeRate/ratio: %+v", cfg)
		}
		if report.Totals.AboveConfigured != 0 {
			t.Errorf("aboveConfigured = %d, want 0", report.Totals.AboveConfigured)
		}
	})
}

func TestPricingImageTokensAndRecords(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req1 := f.newRequest(seed.keyID)
	req2 := f.newRequest(seed.keyID)
	req3 := f.newRequest(seed.keyID)
	req4 := f.newRequest(seed.keyID)
	req5 := f.newRequest(seed.keyID)

	// 行 1：输入 1000 token 含图片 200（文本 800）、费用 0.0008 → 单价 1；输出 500 含图片 100（文本 400）、费用 0.002 → 单价 5；倍率 2。
	b1 := rptMatchedBilling("0.0056", "0.0028", "0.0008", "0.002", "0", "0", "2", "1000", "500", "0", "0")
	b1.ImageInputTokens = rptI64(200)
	b1.ImageOutputTokens = rptI64(100)
	b1.LongContextBillingApplied = rptBool(true)
	b1.ServiceTier = "priority"
	b1.BillingMode = "balance"
	f.insertBilling(rptBillingRow{
		requestID: req1, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-img", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T01:59:00Z", startedAt: "2026-12-14T02:00:00Z", matchedAt: "2026-12-14T02:01:00Z", billing: b1,
	})
	// 行 2：输入 100 token、费用 0.00001 → 单价 0.1；输出缺失（nil）。
	b2 := rptMatchedBilling("0.00001", "0.00001", "0.00001", "", "0", "0", "1", "100", "", "0", "0")
	f.insertBilling(rptBillingRow{
		requestID: req2, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-img", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T02:59:00Z", startedAt: "2026-12-14T03:00:00Z", matchedAt: "2026-12-14T03:01:00Z", billing: b2,
	})
	// 行 3：pending。
	f.insertBilling(rptBillingRow{
		requestID: req3, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-img", day: "2026-12-14", status: domain.BillingStatusPending,
		queuedAt: "2026-12-14T03:10:00Z",
	})
	// 行 4：not_applicable。
	f.insertBilling(rptBillingRow{
		requestID: req4, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-img", day: "2026-12-14", status: domain.BillingStatusNotApplicable,
		queuedAt: "2026-12-14T03:20:00Z",
		billing:  domain.UpstreamBilling{ActualCostUSD: rptStr("0"), CostSource: domain.CostSourceExplicitReject},
	})
	// 行 5：已 matched 但没有任何费用/token 可算单价 → unpriced（仍列在上游行内与明细里）。
	f.insertBilling(rptBillingRow{
		requestID: req5, sequence: 1, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-img", day: "2026-12-14", status: domain.BillingStatusMatched,
		queuedAt: "2026-12-14T00:59:00Z", startedAt: "2026-12-14T01:00:00Z", matchedAt: "2026-12-14T01:01:00Z",
		billing: domain.UpstreamBilling{InputTokens: rptI64(10), CostSource: domain.CostSourceActual},
	})

	ctx := context.Background()
	window := ReportFilter{Start: "2026-12-14", End: "2026-12-14"}
	report, err := f.store.PricingReport(ctx, window, f.now, f.loc)
	if err != nil {
		t.Fatalf("PricingReport: %v", err)
	}
	totals := report.Totals
	if totals.Rows != 5 || totals.Matched != 3 || totals.Priced != 2 || totals.Unpriced != 1 || totals.Pending != 1 || totals.NotApplicable != 1 || totals.Unknown != 0 {
		t.Errorf("totals = %+v", totals)
	}
	if len(report.Upstreams) != 1 {
		t.Fatalf("upstreams = %d, want 1", len(report.Upstreams))
	}
	up := report.Upstreams[0]
	if up.Rows != 3 || up.Priced != 2 || up.Unpriced != 1 {
		t.Errorf("upstream rows/priced/unpriced = %d/%d/%d, want 3/2/1", up.Rows, up.Priced, up.Unpriced)
	}
	// 输入类：两行样本 1.0 与 0.1。
	in := up.Input
	if in.Rows != 2 || in.Tokens != 900 {
		t.Errorf("input rows/tokens = %d/%d, want 2/900", in.Rows, in.Tokens)
	}
	if derefStr(in.Min) != "0.1" || derefStr(in.Max) != "1" {
		t.Errorf("input min/max = %v/%v, want 0.1/1", in.Min, in.Max)
	}
	if derefStr(in.Weighted) != "0.9" {
		t.Errorf("input weighted = %v, want 0.9 (0.00081/900*1e6)", in.Weighted)
	}
	if in.Levels != 2 || in.Baseline == nil || in.Current == nil {
		t.Fatalf("input levels/baseline/current = %d/%v/%v", in.Levels, in.Baseline, in.Current)
	}
	// 先 1.0（02:00）后 0.1（03:00）：旧价停用 → 降价（不是涨价）。
	if in.Direction != domain.PricingDirectionDown {
		t.Errorf("input direction = %q, want down (1.0 → 0.1)", in.Direction)
	}
	if report.Totals.Lowers != 1 || report.Totals.Raises != 0 {
		t.Errorf("raises/lowers = %d/%d, want 0/1", report.Totals.Raises, report.Totals.Lowers)
	}
	// 输出类：只有行 1 能算单价：5.0，实付 10。
	out := up.Output
	if out.Rows != 1 || out.Tokens != 400 {
		t.Errorf("output rows/tokens = %d/%d, want 1/400 (image tokens deducted)", out.Rows, out.Tokens)
	}
	if derefStr(out.Weighted) != "5" || derefStr(out.Baseline) != "5" || derefStr(out.Current) != "5" {
		t.Errorf("output weighted/baseline/current = %v/%v/%v, want 5/5/5", out.Weighted, out.Baseline, out.Current)
	}
	if derefStr(out.CurrentEffective) != "10" {
		t.Errorf("output currentEffective = %v, want 10 (5 × rate 2)", out.CurrentEffective)
	}
	if out.Levels != 1 || out.Direction != domain.PricingDirectionFlat || derefStr(out.Change) != "1" {
		t.Errorf("output levels/direction/change = %d/%q/%v, want 1/flat/1", out.Levels, out.Direction, out.Change)
	}
	// 缓存类无样本。
	if up.CacheRead.Levels != 0 || up.CacheCreation.Levels != 0 {
		t.Errorf("cache classes levels = %d/%d, want 0/0", up.CacheRead.Levels, up.CacheCreation.Levels)
	}
	// 同一上游出现两个倍率（2 与 1）：rate.changed=true 且现倍率取时间最新的行（行 2 的 1）；
	// 倍率变动单列，不算涨价。
	if !up.Rate.Changed || derefStr(up.Rate.Min) != "1" || derefStr(up.Rate.Max) != "2" || derefStr(up.Rate.Current) != "1" {
		t.Errorf("rate = %+v, want changed with min 1 max 2 current 1", up.Rate)
	}
	if report.Totals.RateChanges != 1 {
		t.Errorf("rateChanges = %d, want 1", report.Totals.RateChanges)
	}
	for _, fl := range up.Flags {
		if fl == "raised" {
			t.Errorf("flags = %v, rate change must not be reported as raise", up.Flags)
		}
	}
	if report.Totals.MultiLevel != 0 || report.Totals.AbovePeers != 0 || report.Totals.AboveConfigured != 0 {
		t.Errorf("totals flags = %+v", totals)
	}

	// 明细：只含已 matched 行，按 started_at DESC、request_id DESC、sequence DESC。
	page, err := f.store.PricingRecords(ctx, window, f.now, f.loc, 1, 20)
	if err != nil {
		t.Fatalf("PricingRecords: %v", err)
	}
	if page.Total != 3 || len(page.Items) != 3 {
		t.Fatalf("records total/items = %d/%d, want 3/3", page.Total, len(page.Items))
	}
	if page.Items[0].RequestID != req2 || page.Items[1].RequestID != req1 || page.Items[2].RequestID != req5 {
		t.Errorf("record order = %d,%d,%d, want %d,%d,%d", page.Items[0].RequestID, page.Items[1].RequestID, page.Items[2].RequestID, req2, req1, req5)
	}
	// 行 1 明细。
	r1 := page.Items[1]
	if r1.Sequence != 1 || r1.Day != "2026-12-14" || r1.Model != "m-img" {
		t.Errorf("record1 identity = %+v", r1)
	}
	if r1.StartedAt == nil || *r1.StartedAt != "2026-12-14T10:00:00+08:00" {
		t.Errorf("record1 startedAt = %v, want 2026-12-14T10:00:00+08:00", r1.StartedAt)
	}
	if r1.SiteID != seed.siteID || r1.SiteName != "Demo Site" || r1.AccountID != seed.accountID || r1.AccountName != "Main Account" ||
		r1.TokenID != seed.tokenID || r1.TokenName != "Primary Key" || r1.KeyID != seed.keyID {
		t.Errorf("record1 ids/names = %+v", r1)
	}
	if r1.InputTokens != 1000 || r1.ImageInputTokens == nil || *r1.ImageInputTokens != 200 ||
		r1.OutputTokens != 500 || r1.ImageOutputTokens == nil || *r1.ImageOutputTokens != 100 {
		t.Errorf("record1 tokens/images = %d/%v/%d/%v, want 1000/200/500/100", r1.InputTokens, r1.ImageInputTokens, r1.OutputTokens, r1.ImageOutputTokens)
	}
	if derefStr(r1.InputCostUSD) != "0.0008" || derefStr(r1.OutputCostUSD) != "0.002" {
		t.Errorf("record1 costs = %v/%v", r1.InputCostUSD, r1.OutputCostUSD)
	}
	if r1.CacheReadCostUSD == nil || *r1.CacheReadCostUSD != "0" || r1.CacheCreationCostUSD == nil || *r1.CacheCreationCostUSD != "0" {
		t.Errorf("record1 cache costs = %v/%v, want real zero", r1.CacheReadCostUSD, r1.CacheCreationCostUSD)
	}
	if derefStr(r1.InputPrice) != "1" || derefStr(r1.OutputPrice) != "5" {
		t.Errorf("record1 prices = %v/%v, want 1/5 (image tokens deducted)", r1.InputPrice, r1.OutputPrice)
	}
	if r1.CacheReadPrice != nil || r1.CacheCreationPrice != nil {
		t.Errorf("record1 cache prices = %v/%v, want nil (0 tokens)", r1.CacheReadPrice, r1.CacheCreationPrice)
	}
	if derefStr(r1.EffectiveInputPrice) != "2" || derefStr(r1.EffectiveOutputPrice) != "10" {
		t.Errorf("record1 effective prices = %v/%v, want 2/10", r1.EffectiveInputPrice, r1.EffectiveOutputPrice)
	}
	if derefStr(r1.RateMultiplier) != "2" || derefStr(r1.ActualCostUSD) != "0.0056" || derefStr(r1.ListedCostUSD) != "0.0028" {
		t.Errorf("record1 actual/listed/rate = %v/%v/%v", r1.ActualCostUSD, r1.ListedCostUSD, r1.RateMultiplier)
	}
	if r1.CostCheck != domain.CostCheckOK || r1.CostSource != domain.CostSourceActual {
		t.Errorf("record1 costCheck/source = %q/%q", r1.CostCheck, r1.CostSource)
	}
	if !r1.LongContext || r1.ServiceTier != "priority" || r1.BillingMode != "balance" {
		t.Errorf("record1 flags = long %v tier %q mode %q", r1.LongContext, r1.ServiceTier, r1.BillingMode)
	}
	// 行 2 明细：输出缺失 → outputPrice/effectiveOutputPrice 为 null。
	r2 := page.Items[0]
	if r2.OutputPrice != nil || r2.EffectiveOutputPrice != nil {
		t.Errorf("record2 output price = %v/%v, want nil", r2.OutputPrice, r2.EffectiveOutputPrice)
	}
	if r2.OutputTokens != 0 || r2.OutputCostUSD != nil {
		t.Errorf("record2 output tokens/cost = %d/%v, want 0/nil (missing token counted as 0, cost unknown)", r2.OutputTokens, r2.OutputCostUSD)
	}
	if derefStr(r2.InputPrice) != "0.1" || derefStr(r2.EffectiveInputPrice) != "0.1" {
		t.Errorf("record2 input price/effective = %v/%v, want 0.1/0.1", r2.InputPrice, r2.EffectiveInputPrice)
	}
	// 行 5（unpriced）明细：价格全 null，token 保留。
	r5 := page.Items[2]
	if r5.InputTokens != 10 {
		t.Errorf("record5 inputTokens = %d, want 10", r5.InputTokens)
	}
	if r5.InputPrice != nil || r5.OutputPrice != nil || r5.CacheReadPrice != nil || r5.CacheCreationPrice != nil ||
		r5.ActualCostUSD != nil || r5.ListedCostUSD != nil {
		t.Errorf("record5 = %+v, want nil prices/amounts", r5)
	}

	// 分页校验。
	for _, tc := range []struct{ page, size int }{{0, 20}, {1, 0}, {1, 101}} {
		if _, err := f.store.PricingRecords(ctx, window, f.now, f.loc, tc.page, tc.size); !errors.Is(err, ErrReportInvalidPagination) {
			t.Errorf("pagination %d/%d err = %v, want ErrReportInvalidPagination", tc.page, tc.size, err)
		}
	}
}

func TestPricingSeries(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	seq := 0
	nextSeq := func() int { seq++; return seq }
	// 2026-12-14：3 行输入价 0.15（tokens=100, cost=0.000015），输出价 0.6（tokens=50, cost=0.00003）；
	// 倍率分别为 1、1、2 → 日 rateMin=1, rateMax=2；档位加权实付 = (0.000015+0.000015+0.00003)/300*1e6 = 0.2。
	base := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)
	for i, rate := range []string{"1", "1", "2"} {
		f.insertPriced(seed, req, nextSeq(), "m-series", "2026-12-14", utcMinute(base, i),
			rptI64(100), rptI64(50), rptI64(0), rptI64(0),
			"0.000015", "0.00003", "0", "0", rate, false)
	}
	// 2026-12-15：1 行输入价 0.30（tokens=200, cost=0.00006），倍率 2，长上下文；输出缺失。
	f.insertPriced(seed, req, nextSeq(), "m-series", "2026-12-15", "2026-12-15T00:30:00Z",
		rptI64(200), nil, nil, nil,
		"0.00006", "", "", "", "2", true)
	// 其他模型 / 更早日期：不应进入该模型的趋势。
	f.priceRow(seed, req, nextSeq(), "other-model", "2026-12-14", utcMinute(base, 10), 100, "0.000015", "1", false)
	f.priceRow(seed, req, nextSeq(), "m-series", "2026-12-10", "2026-12-10T02:00:00Z", 100, "0.000015", "1", false)
	// 非 matched：只计数不进趋势。
	f.insertBilling(rptBillingRow{
		requestID: req, sequence: nextSeq(), accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-series", day: "2026-12-15", status: domain.BillingStatusPending, queuedAt: "2026-12-15T00:40:00Z",
	})

	ctx := context.Background()
	window := ReportFilter{Start: "2026-12-12", End: "2026-12-15", Model: "m-series"}
	series, err := f.store.PricingSeries(ctx, window, f.now, f.loc)
	if err != nil {
		t.Fatalf("PricingSeries: %v", err)
	}
	if series.Model != "m-series" {
		t.Errorf("model = %q, want m-series", series.Model)
	}
	if series.Window.Start != "2026-12-12" || series.Window.End != "2026-12-15" || series.Window.Days != 4 {
		t.Errorf("window = %+v", series.Window)
	}
	if len(series.Days) != 4 {
		t.Fatalf("days = %d, want 4 (every window day incl. empty)", len(series.Days))
	}
	// 空日：tokens=0、金额/单价 null，不伪造 0 单价。
	for _, idx := range []int{0, 1} {
		d := series.Days[idx]
		if d.Rows != 0 || d.Input.Tokens != 0 || d.Input.CostUSD != nil || d.Input.Weighted != nil ||
			d.Input.Min != nil || d.Input.Max != nil || d.RateMin != nil || d.RateMax != nil || d.LongContextRows != 0 {
			t.Errorf("empty day %s = %+v, want zero rows/tokens with nil amounts", d.Day, d)
		}
	}
	// 2026-12-14。
	d1 := series.Days[2]
	if d1.Day != "2026-12-14" || d1.Rows != 3 || d1.LongContextRows != 0 {
		t.Errorf("day 12-14 = %+v", d1)
	}
	if d1.Input.Tokens != 300 || derefStr(d1.Input.CostUSD) != "0.000045" || derefStr(d1.Input.Weighted) != "0.15" ||
		derefStr(d1.Input.Min) != "0.15" || derefStr(d1.Input.Max) != "0.15" {
		t.Errorf("day 12-14 input = %+v", d1.Input)
	}
	if d1.Output.Tokens != 150 || derefStr(d1.Output.CostUSD) != "0.00009" || derefStr(d1.Output.Weighted) != "0.6" {
		t.Errorf("day 12-14 output = %+v", d1.Output)
	}
	if d1.CacheRead.Tokens != 0 || d1.CacheRead.CostUSD != nil || d1.CacheCreation.CostUSD != nil {
		t.Errorf("day 12-14 cache = %+v / %+v, want zero tokens and nil amounts", d1.CacheRead, d1.CacheCreation)
	}
	if derefStr(d1.RateMin) != "1" || derefStr(d1.RateMax) != "2" {
		t.Errorf("day 12-14 rate range = %v..%v, want 1..2", d1.RateMin, d1.RateMax)
	}
	// 2026-12-15。
	d2 := series.Days[3]
	if d2.Day != "2026-12-15" || d2.Rows != 1 || d2.LongContextRows != 1 {
		t.Errorf("day 12-15 = %+v", d2)
	}
	if d2.Input.Tokens != 200 || derefStr(d2.Input.CostUSD) != "0.00006" || derefStr(d2.Input.Weighted) != "0.3" {
		t.Errorf("day 12-15 input = %+v", d2.Input)
	}
	// 输出缺失：tokens 0、金额/单价 null。
	if d2.Output.Tokens != 0 || d2.Output.CostUSD != nil || d2.Output.Weighted != nil || d2.Output.Min != nil || d2.Output.Max != nil {
		t.Errorf("day 12-15 output = %+v, want nil amounts", d2.Output)
	}
	if derefStr(d2.RateMin) != "2" || derefStr(d2.RateMax) != "2" {
		t.Errorf("day 12-15 rate = %v..%v, want 2..2", d2.RateMin, d2.RateMax)
	}

	// 档位：输入 0.15（3 行，实付 0.2）与 0.30（1 行，实付 0.6）；输出 0.60（3 行，实付 0.8）。
	if len(series.Levels) != 3 {
		t.Fatalf("levels = %d, want 3: %+v", len(series.Levels), series.Levels)
	}
	l0, l1, l2 := series.Levels[0], series.Levels[1], series.Levels[2]
	if l0.Class != domain.PricingClassInput || derefStr(l0.Price) != "0.15" || derefStr(l0.Effective) != "0.2" {
		t.Errorf("level0 = %+v, want input 0.15 effective 0.2", l0)
	}
	if l0.Rows != 3 || l0.Tokens != 300 || l0.MinTokens != 100 || l0.MaxTokens != 100 || l0.LongContextRows != 0 {
		t.Errorf("level0 stats = %+v", l0)
	}
	if l0.FirstAt != "2026-12-14T10:00:00+08:00" || l0.LastAt != "2026-12-14T10:02:00+08:00" {
		t.Errorf("level0 times = %q..%q", l0.FirstAt, l0.LastAt)
	}
	if l1.Class != domain.PricingClassInput || derefStr(l1.Price) != "0.3" || derefStr(l1.Effective) != "0.6" {
		t.Errorf("level1 = %+v, want input 0.3 effective 0.6", l1)
	}
	if l1.Rows != 1 || l1.Tokens != 200 || l1.MinTokens != 200 || l1.MaxTokens != 200 || l1.LongContextRows != 1 {
		t.Errorf("level1 stats = %+v", l1)
	}
	if l1.FirstAt != "2026-12-15T08:30:00+08:00" || l1.LastAt != "2026-12-15T08:30:00+08:00" {
		t.Errorf("level1 times = %q..%q", l1.FirstAt, l1.LastAt)
	}
	if l2.Class != domain.PricingClassOutput || derefStr(l2.Price) != "0.6" || derefStr(l2.Effective) != "0.8" {
		t.Errorf("level2 = %+v, want output 0.6 effective 0.8", l2)
	}
	if l2.Rows != 3 || l2.Tokens != 150 || l2.MinTokens != 50 || l2.MaxTokens != 50 {
		t.Errorf("level2 stats = %+v", l2)
	}

	// model 必填（持久层兜底）。
	if _, err := f.store.PricingSeries(ctx, ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc); !errors.Is(err, ErrReportInvalidFilter) {
		t.Errorf("missing model err = %v, want ErrReportInvalidFilter", err)
	}
}

// TestPricingChangesOrdering：changes 按 up 优先、涨幅降序，down 在后（FR-BILL-024）。
func TestPricingChangesOrdering(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	seq := 0
	nextSeq := func() int { seq++; return seq }
	raise := func(model string, oldCost, newCost string) {
		for i := 0; i < 5; i++ {
			f.priceRow(seed, req, nextSeq(), model, "2026-12-14", utcMinute(base, i), 100, oldCost, "1", false)
		}
		for i := 0; i < 5; i++ {
			f.priceRow(seed, req, nextSeq(), model, "2026-12-14", utcMinute(base, 60+i), 100, newCost, "1", false)
		}
	}
	// 涨幅 2.0：0.15 → 0.30。
	raise("m-up-big", "0.000015", "0.00003")
	// 涨幅 5/3 ≈ 1.666...：0.15 → 0.25。
	raise("m-up-small", "0.000015", "0.000025")
	// 降价 0.5：0.30 → 0.15。
	raise("m-down", "0.00003", "0.000015")

	report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("PricingReport: %v", err)
	}
	if report.Totals.Raises != 2 || report.Totals.Lowers != 1 {
		t.Fatalf("raises/lowers = %d/%d, want 2/1", report.Totals.Raises, report.Totals.Lowers)
	}
	if len(report.Changes) != 3 {
		t.Fatalf("changes = %d, want 3: %+v", len(report.Changes), report.Changes)
	}
	order := []string{report.Changes[0].Model, report.Changes[1].Model, report.Changes[2].Model}
	want := []string{"m-up-big", "m-up-small", "m-down"}
	for i := range want {
		if order[i] != want[i] {
			t.Errorf("change order = %v, want %v", order, want)
			break
		}
	}
	if report.Changes[0].Direction != domain.PricingDirectionUp || report.Changes[1].Direction != domain.PricingDirectionUp ||
		report.Changes[2].Direction != domain.PricingDirectionDown {
		t.Errorf("change directions = %q/%q/%q", report.Changes[0].Direction, report.Changes[1].Direction, report.Changes[2].Direction)
	}
	if derefStr(report.Changes[0].Ratio) != "2" || derefStr(report.Changes[1].Ratio) != "1.666666666666666667" {
		t.Errorf("up ratios = %v/%v", report.Changes[0].Ratio, report.Changes[1].Ratio)
	}
}

// TestPricingFlagOrder：flags 顺序固定为 raised/lowered/tiered/mixed/above_peers/above_configured/rate_changed。
func TestPricingFlagOrder(t *testing.T) {
	row := &pricingUpstreamRow{
		flagged: map[string]bool{},
		item: domain.PricingUpstream{Flags: []string{
			"rate_changed", "above_peers", "mixed", "raised", "above_configured", "tiered", "lowered",
		}},
	}
	row.sortFlags()
	want := []string{"raised", "lowered", "tiered", "mixed", "above_peers", "above_configured", "rate_changed"}
	if len(row.item.Flags) != len(want) {
		t.Fatalf("flags = %v, want %v", row.item.Flags, want)
	}
	for i := range want {
		if row.item.Flags[i] != want[i] {
			t.Errorf("flags[%d] = %q, want %q (full: %v)", i, row.item.Flags[i], want[i], row.item.Flags)
		}
	}
}

// TestPricingNotApplicableExcluded：not_applicable 只计数，不进价格聚合（FR-BILL-028）。
func TestPricingNotApplicableExcluded(t *testing.T) {
	f := newReportFixture(t)
	seed := f.seedDefault()
	req := f.newRequest(seed.keyID)
	f.priceRow(seed, req, 1, "m-na", "2026-12-14", "2026-12-14T02:00:00Z", 100, "0.000015", "1", false)
	f.insertBilling(rptBillingRow{
		requestID: req, sequence: 2, accountID: seed.accountID, siteID: seed.siteID, tokenID: seed.tokenID,
		model: "m-na", day: "2026-12-14", status: domain.BillingStatusNotApplicable, queuedAt: "2026-12-14T03:00:00Z",
		billing: domain.UpstreamBilling{ActualCostUSD: rptStr("0"), InputCostUSD: rptStr("0"), CostSource: domain.CostSourceExplicitReject},
	})
	report, err := f.store.PricingReport(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc)
	if err != nil {
		t.Fatalf("PricingReport: %v", err)
	}
	if report.Totals.Rows != 2 || report.Totals.Matched != 1 || report.Totals.NotApplicable != 1 || report.Totals.Priced != 1 {
		t.Errorf("totals = %+v, want rows 2 matched 1 notApplicable 1 priced 1", report.Totals)
	}
	if len(report.Upstreams) != 1 || report.Upstreams[0].Rows != 1 || report.Upstreams[0].Input.Rows != 1 {
		t.Errorf("upstream = %+v, want only the matched row", report.Upstreams)
	}
	page, err := f.store.PricingRecords(context.Background(), ReportFilter{Start: "2026-12-14", End: "2026-12-14"}, f.now, f.loc, 1, 20)
	if err != nil {
		t.Fatalf("PricingRecords: %v", err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Sequence != 1 {
		t.Errorf("records = %+v, want only the matched row", page)
	}
}
