package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// TestBillingReconciliationAndReports 跑通 M2 Wave A 的账单闭环：
// 探测/转发（带 X-Client-Request-ID）→ 播种/分页扫描/精确 ID 匹配（含探测费用写回）
// → /consumption、/pricing、/cache、/billing-sync、scopes/options/resume 与只读性
// （MH-SPEC-07 FR-BILL-001~034；docs/plan-m2.md §4）。
func TestBillingReconciliationAndReports(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// 1) 接入：站点/账号/上游 Key（与 TestMainChain 同一路径）。
	var siteResp struct {
		Site domain.Site `json:"site"`
	}
	mustOK(t, e.admin(t, http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "billing-e2e", "platform": "sub2api", "baseUrl": e.mock.URL(), "enabled": true,
	}, &siteResp), nil)

	var accountResp struct {
		Account domain.Account `json:"account"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/sites/%d/accounts", siteResp.Site.ID),
		map[string]any{"name": "main", "credential": "sk-upstream", "enabled": true}, &accountResp), nil)

	var tokenResp struct {
		Token domain.UpstreamToken `json:"token"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/tokens", accountResp.Account.ID),
		map[string]any{"name": "key-1", "credential": "sk-upstream", "enabled": true}, &tokenResp), nil)
	tokenID := tokenResp.Token.ID

	validUntil := time.Now().Add(24 * time.Hour).UTC()
	mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d/gateway", tokenID), map[string]any{
		"billingMode": "balance", "billingValidUntil": validUntil, "concurrency": 0, "rpmLimit": 0, "manualRate": 1.0,
	}, nil), nil)
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/tokens/%d/models", tokenID), nil, nil), nil)
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/tokens/%d/probe-reset", tokenID), nil, nil), nil)

	// 2) 探测到 chat 证据、自动生成路由与渠道：主动探测只建 pending 并入首探队列，
	//    首探队列每 Key 每轮探 1 件（FR-POOL-038）。
	deadline := time.Now().Add(30 * time.Second)
	var routes []domain.Route
	for {
		if err := e.app.Worker.RunOnce(ctx); err != nil {
			t.Fatalf("probe worker: %v", err)
		}
		if err := e.app.First.RunOnce(ctx); err != nil {
			t.Fatalf("first queue: %v", err)
		}
		var routesResp struct {
			Routes []domain.Route `json:"routes"`
		}
		mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/routes", nil, &routesResp), nil)
		routes = routesResp.Routes
		probes, _ := e.app.Store.ListProbesByToken(ctx, tokenID)
		chatPassed := map[string]bool{}
		for _, p := range probes {
			if p.Protocol == domain.ProtocolChat && p.Status == domain.ProbePassed {
				chatPassed[p.Model] = true
			}
		}
		ready := len(routes) == 2
		for _, r := range routes {
			if len(r.Channels) == 0 || !chatPassed[r.Name] {
				ready = false
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("routes/probes not ready: routes=%+v chatPassed=%v", routes, chatPassed)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 3) 配置渠道最终单价（本地记账微单位/百万 token；也是价格页本地配置价的来源）。
	for _, route := range routes {
		var settings domain.RouteGatewaySettings
		mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), nil, &settings), nil)
		channels := make([]map[string]any, 0, len(route.Channels))
		for _, ch := range route.Channels {
			channels = append(channels, map[string]any{
				"channelId": ch.ID, "inputPriceMicro": 1_000_000, "outputPriceMicro": 2_000_000,
			})
		}
		mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), map[string]any{
			"strategy": "priority", "maxAttempts": 3, "timeoutSeconds": 60,
			"allowConversion": false, "channels": channels, "version": settings.Version,
		}, nil), nil)
	}

	// 4) 签发分发 Key，发一次非流式 chat（mock 默认 usage：输入 3、输出 5）。
	var keyResp struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	mustOK(t, e.admin(t, http.MethodPost, "/api/v1/admin/downstream-keys", map[string]any{
		"name": "billing-key", "enabled": true, "budgetMicro": int64(100_000_000),
		"scope": map[string]any{"mode": "all"},
	}, &keyResp), nil)
	secret := keyResp.Secret
	resp, raw := e.gateway(t, http.MethodPost, "/v1/chat/completions", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_tokens": 16,
		"messages": []map[string]any{{"role": "user", "content": "Reply with 42"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat = %d %s", resp.StatusCode, raw)
	}

	// 5) 运行账单对账直到业务尝试 matched 且探测费用全部写回（无 unpriced）。
	var report domain.ConsumptionReport
	reconcileDeadline := time.Now().Add(15 * time.Second)
	for {
		if err := e.app.Billing.RunOnce(ctx); err != nil {
			t.Fatalf("billing RunOnce: %v", err)
		}
		var tmp domain.ConsumptionReport
		mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/consumption?start=&end=", nil, &tmp), nil)
		report = tmp
		if report.Totals.Matched == 1 && report.Totals.Pending == 0 && report.Totals.Probe.Unpriced == 0 {
			break
		}
		if time.Now().After(reconcileDeadline) {
			t.Fatalf("billing not reconciled: totals=%+v probe=%+v", report.Totals, report.Totals.Probe)
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Logf("consumption totals: %+v probe: %+v", report.Totals, report.Totals.Probe)

	loc, _ := time.LoadLocation("Asia/Shanghai")
	today := time.Now().In(loc).Format("2006-01-02")
	q := "?start=" + today + "&end=" + today

	// 6) 金额报表：精确金额、四段、探测并入与覆盖度口径。
	// mock 单价：输入 $1/M、输出 $2/M、倍率 1；一次 chat=3 输入+5 输出 → 0.000003+0.00001=0.000013。
	if report.Totals.ActualUSD == nil || *report.Totals.ActualUSD != "0.000013" {
		t.Fatalf("actualUsd = %v, want 0.000013", report.Totals.ActualUSD)
	}
	if report.Totals.ListedUSD == nil || *report.Totals.ListedUSD != "0.000013" {
		t.Fatalf("listedUsd = %v, want 0.000013", report.Totals.ListedUSD)
	}
	if report.Totals.InputCostUSD == nil || *report.Totals.InputCostUSD != "0.000003" ||
		report.Totals.OutputCostUSD == nil || *report.Totals.OutputCostUSD != "0.00001" {
		t.Fatalf("component costs = %v/%v", report.Totals.InputCostUSD, report.Totals.OutputCostUSD)
	}
	if report.Totals.Requests != 1 || report.Totals.Matched != 1 || report.Totals.Pending != 0 || report.Totals.Unknown != 0 {
		t.Fatalf("counts = %+v", report.Totals)
	}
	if report.Totals.Probe.Calls < 6 {
		t.Fatalf("probe.calls = %d, want >= 6 (2 models x 3 protocols)", report.Totals.Probe.Calls)
	}
	if report.Totals.Probe.ActualUSD == nil {
		t.Fatal("probe.actualUsd = nil, want reconciled probe spend")
	}
	wantCombined, ok := domain.SumCosts(report.Totals.ActualUSD, report.Totals.Probe.ActualUSD)
	if !ok || report.Totals.CombinedActualUSD == nil || *report.Totals.CombinedActualUSD != *wantCombined {
		t.Fatalf("combinedActualUsd = %v, want actual+probe = %v", report.Totals.CombinedActualUSD, wantCombined)
	}
	// 探测归到模型/站点/账号/上游 Key 维度，但分发 Key 维度恒 0。
	if len(report.Keys) == 0 {
		t.Fatal("keys dimension missing")
	}
	for _, g := range report.Keys {
		if g.Probe.Calls != 0 || g.Probe.ActualUSD != nil {
			t.Fatalf("keys dimension must not carry probe spend: %+v", g)
		}
	}
	if len(report.Days) != 1 || report.Days[0].Day != today || report.Days[0].State != "today" {
		t.Fatalf("days = %+v", report.Days)
	}
	if report.Freshness.PendingRows != 0 || report.Freshness.Paused || report.Freshness.LastMatchedAt == nil {
		t.Fatalf("freshness = %+v", report.Freshness)
	}

	// 按分发 Key 过滤 → 探测整段不参与（FR-BILL-016）。
	var keyReport domain.ConsumptionReport
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/consumption%s&keyId=%d", q, keyResp.Key.ID), nil, &keyReport), nil)
	if keyReport.Totals.Probe.Calls != 0 || keyReport.Totals.Probe.ActualUSD != nil {
		t.Fatalf("keyId filter must exclude probes: %+v", keyReport.Totals.Probe)
	}
	if keyReport.Totals.ActualUSD == nil || *keyReport.Totals.ActualUSD != "0.000013" {
		t.Fatalf("keyId filter actualUsd = %v", keyReport.Totals.ActualUSD)
	}

	// 7) 账单明细。
	var records domain.ConsumptionRecordPage
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/consumption/records"+q, nil, &records), nil)
	if records.Total != 1 || len(records.Items) != 1 {
		t.Fatalf("consumption records = %+v", records)
	}
	rec := records.Items[0]
	if rec.Status != domain.BillingStatusMatched || rec.KeyName != "billing-key" || rec.Model != "deepseek-v4-pro" {
		t.Fatalf("record = %+v", rec)
	}
	if rec.ActualCostUSD == nil || *rec.ActualCostUSD != "0.000013" || rec.CostCheck != domain.CostCheckOK {
		t.Fatalf("record amounts/costCheck = %+v", rec)
	}

	// 8) 价格核查：上游单价 = 费用 ÷ token × 1e6，倍率前。
	var pricing domain.PricingReport
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/pricing"+q, nil, &pricing), nil)
	if pricing.Totals.Matched != 1 || len(pricing.Upstreams) != 1 {
		t.Fatalf("pricing totals/upstreams = %+v / %d", pricing.Totals, len(pricing.Upstreams))
	}
	up := pricing.Upstreams[0]
	if up.Input.Current == nil || *up.Input.Current != "1" || up.Output.Current == nil || *up.Output.Current != "2" {
		t.Fatalf("unit prices = %v / %v, want 1 / 2", up.Input.Current, up.Output.Current)
	}
	if up.Rate.Current == nil || *up.Rate.Current != "1" || up.Input.Direction != domain.PricingDirectionFlat {
		t.Fatalf("rate/direction = %v / %s", up.Rate.Current, up.Input.Direction)
	}
	if up.Configured == nil || up.Configured.Status != "ok" ||
		up.Configured.Input == nil || *up.Configured.Input != "1" ||
		up.Configured.InputBeforeRate == nil || *up.Configured.InputBeforeRate != "1" {
		t.Fatalf("configured price = %+v", up.Configured)
	}
	if pricing.Totals.Raises != 0 || pricing.Totals.Lowers != 0 || len(pricing.Changes) != 0 {
		t.Fatalf("single flat price must not be reported as change: %+v", pricing.Totals)
	}
	var pricingRecords domain.PricingRecordPage
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/pricing/records"+q, nil, &pricingRecords), nil)
	if pricingRecords.Total != 1 || pricingRecords.Items[0].InputPrice == nil || *pricingRecords.Items[0].InputPrice != "1" {
		t.Fatalf("pricing records = %+v", pricingRecords)
	}
	var series domain.PricingSeries
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/pricing/series"+q+"&model=deepseek-v4-pro", nil, &series), nil)
	if len(series.Days) != 1 || series.Days[0].Input.Tokens != 3 || series.Days[0].Output.Tokens != 5 {
		t.Fatalf("pricing series days = %+v", series.Days)
	}
	// model 必填（缺 model → 400 invalid_filter）。
	var badFilter struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	status := e.admin(t, http.MethodGet, "/api/v1/admin/pricing/series"+q, nil, &badFilter)
	if status != http.StatusBadRequest || badFilter.Error.Code != domain.CodeInvalidFilter {
		t.Fatalf("pricing series without model = %d %q", status, badFilter.Error.Code)
	}

	// 9) 缓存报表：命中率由前端求值；后端给 prompt 与逐行净收益（本行无缓存→0，仍计 savingsRows）。
	var cache domain.CacheReport
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/cache"+q, nil, &cache), nil)
	if cache.Totals.Matched != 1 || cache.Totals.Prompt != 3 || cache.Totals.Output != 5 {
		t.Fatalf("cache totals = %+v", cache.Totals)
	}
	if cache.Totals.SavingsRows != 1 || cache.Totals.NetSavedUSD == nil || *cache.Totals.NetSavedUSD != "0" {
		t.Fatalf("cache savings = rows %d net %v", cache.Totals.SavingsRows, cache.Totals.NetSavedUSD)
	}
	if cache.Totals.CacheCostUSD == nil || *cache.Totals.CacheCostUSD != "0" {
		t.Fatalf("cacheCostUsd = %v, want 0", cache.Totals.CacheCostUSD)
	}
	var trend domain.CacheTrend
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/cache/trend"+q+"&limit=7", nil, &trend), nil)
	if len(trend.Days) != 1 || trend.Days[0].Matched != 1 {
		t.Fatalf("cache trend days = %+v", trend.Days)
	}

	// 10) 采集状态、作用域、恢复与页大小。
	var sync domain.BillingSync
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/billing-sync", nil, &sync), nil)
	if !sync.Enabled || len(sync.Scopes) == 0 {
		t.Fatalf("billing-sync = %+v", sync)
	}
	var scopes domain.BillingAccountScopes
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes", accountResp.Account.ID), nil, &scopes), nil)
	if scopes.Options.PageSize != 20 || len(scopes.Scopes) == 0 || scopes.Paused {
		t.Fatalf("billing-scopes = %+v", scopes)
	}
	var optRes domain.BillingOptionsResult
	mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/accounts/%d/billing-options", accountResp.Account.ID),
		map[string]any{"pageSize": 50}, &optRes), nil)
	if optRes.PageSize != 50 {
		t.Fatalf("billing-options = %+v", optRes)
	}
	var badOpt struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	status = e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/accounts/%d/billing-options", accountResp.Account.ID),
		map[string]any{"pageSize": 33}, &badOpt)
	if status != http.StatusBadRequest || badOpt.Error.Code != domain.CodeInvalidPageSize {
		t.Fatalf("invalid page size = %d %q", status, badOpt.Error.Code)
	}
	var resume domain.BillingResumeResult
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/billing-resume", accountResp.Account.ID), nil, &resume), nil)
	if !resume.Resumed || resume.Paused {
		t.Fatalf("billing-resume = %+v", resume)
	}

	// 11) 只读性：全部报表/状态读取不增加 billing_reads（FR-BILL-020）。
	countReads := func() int {
		n, err := e.app.Store.BillingReadCount(ctx, 0, "", time.Now().Add(-2*time.Hour))
		if err != nil {
			t.Fatalf("billing read count: %v", err)
		}
		return n
	}
	before := countReads()
	for _, path := range []string{
		"/api/v1/admin/consumption" + q,
		"/api/v1/admin/consumption/records" + q,
		"/api/v1/admin/pricing" + q,
		"/api/v1/admin/pricing/records" + q,
		"/api/v1/admin/pricing/series" + q + "&model=deepseek-v4-pro",
		"/api/v1/admin/cache" + q,
		"/api/v1/admin/cache/trend" + q,
		"/api/v1/admin/billing-sync",
		fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes", accountResp.Account.ID),
	} {
		mustOK(t, e.admin(t, http.MethodGet, path, nil, nil), nil)
	}
	if after := countReads(); after != before {
		t.Fatalf("report reads changed billing_reads: %d -> %d", before, after)
	}

	// 12) 错误面：未认证 401；非法日期范围 400 invalid_range。
	noAuth, err := http.Get(e.base + "/api/v1/admin/consumption" + q)
	if err != nil {
		t.Fatalf("no-auth request: %v", err)
	}
	body, _ := io.ReadAll(noAuth.Body)
	noAuth.Body.Close()
	if noAuth.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"unauthorized"`) {
		t.Fatalf("no-auth = %d %s", noAuth.StatusCode, body)
	}
	var badRange struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	status = e.admin(t, http.MethodGet, "/api/v1/admin/consumption?start=2026-12-31&end=2026-01-01", nil, &badRange)
	if status != http.StatusBadRequest || badRange.Error.Code != domain.CodeInvalidRange {
		t.Fatalf("invalid range = %d %q", status, badRange.Error.Code)
	}
	// 非法分页与 limit。
	status = e.admin(t, http.MethodGet, "/api/v1/admin/consumption/records"+q+"&pageSize=200", nil, &badRange)
	if status != http.StatusBadRequest || badRange.Error.Code != domain.CodeInvalidPagination {
		t.Fatalf("invalid pagination = %d %q", status, badRange.Error.Code)
	}
	status = e.admin(t, http.MethodGet, "/api/v1/admin/cache/trend"+q+"&limit=0", nil, &badRange)
	if status != http.StatusBadRequest || badRange.Error.Code != domain.CodeInvalidLimit {
		t.Fatalf("invalid limit = %d %q", status, badRange.Error.Code)
	}
}
