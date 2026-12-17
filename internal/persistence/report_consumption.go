package persistence

import (
	"context"
	"database/sql"
	"math/big"
	"sort"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// 金额与消费报表（MH-SPEC-07 FR-BILL-013~020；docs/plan-m2.md §4.2）。
//
// 金额只来自 billing_pending 内上游 usage 对账后写入的金额（billing JSON），
// 不估算、不换算、不把未知当 0；探测消耗作为独立切片并入 combined* 与
// site/account/token/model 维度（keyId 过滤时探测整段不参与，FR-BILL-016）。

// ----------------------------- 探测消耗 -----------------------------

// reportProbeSpend 是探测消耗的精确累加器。
// 探测没有下游请求、不进入 pending/unknown 状态机；只有 cost_source='actual'
// 且带金额的事件进入 actual；其余只计 token 并计入 unpriced（不补 0）。
type reportProbeSpend struct {
	actual                                  *big.Rat
	calls, unpriced                         int
	input, output, cacheRead, cacheCreation int64
}

func (p *reportProbeSpend) add(cost *big.Rat, input, output, cacheRead, cacheCreation int64) {
	p.calls++
	p.input += input
	p.output += output
	p.cacheRead += cacheRead
	p.cacheCreation += cacheCreation
	if cost == nil {
		// 账本未命中/无金额：消耗了 token 但没有美元金额，保持未知。
		p.unpriced++
		return
	}
	p.actual = reportAddRat(p.actual, cost)
}

func (p *reportProbeSpend) actualOf() *big.Rat {
	if p == nil {
		return nil
	}
	return p.actual
}

// view 输出探测切片；listedUsd 本波无来源，恒为 null（不猜倍率前价格）。
func (p *reportProbeSpend) view() domain.ConsumptionProbeSpend {
	if p == nil {
		return domain.ConsumptionProbeSpend{}
	}
	return domain.ConsumptionProbeSpend{
		ActualUSD: reportRatText(p.actual), ListedUSD: nil,
		Calls: p.calls, Unpriced: p.unpriced,
		Input: p.input, Output: p.output, CacheRead: p.cacheRead, CacheCreation: p.cacheCreation,
	}
}

// reportCombined 把已知两侧金额相加：未知侧不参与合计；两侧都未知才为 null
// （docs/plan-m2.md §4.2：不把未知探测金额当 0 展示）。
func reportCombined(parts ...*big.Rat) *string {
	var sum *big.Rat
	for _, part := range parts {
		sum = reportAddRat(sum, part)
	}
	return reportRatText(sum)
}

// reportProbeGroup 是探测在某个维度上的桶（名称用于仅探测触达的维度）。
type reportProbeGroup struct {
	spend        *reportProbeSpend
	name, detail string
	siteID       int64
	accountID    int64
	tokenID      int64
}

// reportProbeTotals 是窗口内探测消耗按维度分桶的结果。
type reportProbeTotals struct {
	totals   *reportProbeSpend
	days     map[string]*reportProbeSpend
	sites    map[int64]*reportProbeGroup
	accounts map[int64]*reportProbeGroup
	tokens   map[int64]*reportProbeGroup
	models   map[string]*reportProbeGroup
}

// reportProbeSelect 读取窗口候选事件；站点归属走
// COALESCE(e.account_id, token→account) → accounts.site_id（探测事件无 site_id 列）。
// 时间范围先用日期前缀粗筛，再由 Go 侧精确比较（避免 RFC3339Nano 变长小数导致
// 字符串比较在午夜边界出错）。
const reportProbeSelect = `SELECT e.token_id, e.account_id, e.model, e.at,
	COALESCE(e.cost_usd,''), COALESCE(e.cost_source,''),
	e.input_tokens, e.output_tokens, e.cache_read_tokens, e.cache_write_tokens,
	COALESCE(ac.id,0), COALESCE(ac.site_id,0),
	COALESCE(s.name,''), COALESCE(ac.name,''), COALESCE(t.name,'')
FROM model_pool_probe_events e
LEFT JOIN account_tokens t ON t.id = e.token_id
LEFT JOIN accounts ac ON ac.id = COALESCE(NULLIF(e.account_id,0), t.account_id)
LEFT JOIN sites s ON s.id = ac.site_id
WHERE e.at >= ? AND e.at < ?`

func reportNullInt64(v sql.NullInt64) int64 {
	if !v.Valid || v.Int64 < 0 {
		return 0
	}
	return v.Int64
}

// reportProbeConsumption 只读聚合窗口内的探测消耗。
// keyId 非 0 时探测整段不参与（探测不属于任何下游 Key，FR-BILL-016）。
func (s *Store) reportProbeConsumption(ctx context.Context, f ReportFilter, loc *time.Location, startUTC, endExclusiveUTC time.Time) (*reportProbeTotals, error) {
	loc = reportLocation(loc)
	out := &reportProbeTotals{
		totals:   &reportProbeSpend{},
		days:     map[string]*reportProbeSpend{},
		sites:    map[int64]*reportProbeGroup{},
		accounts: map[int64]*reportProbeGroup{},
		tokens:   map[int64]*reportProbeGroup{},
		models:   map[string]*reportProbeGroup{},
	}
	if f.KeyID != 0 {
		return out, nil
	}
	resolver, err := s.ModelNameResolver(ctx)
	if err != nil {
		return out, err
	}
	lower := startUTC.UTC().Format("2006-01-02")
	upper := endExclusiveUTC.UTC().AddDate(0, 0, 1).Format("2006-01-02")
	rows, err := s.db.QueryContext(ctx, reportProbeSelect, lower, upper)
	if err != nil {
		return out, wrap("load probe consumption", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			tokenID, accountIDRaw, accountID, siteID int64
			model, atRaw, costRaw, costSource        string
			in, outTok, cacheRead, cacheWrite        sql.NullInt64
			siteName, accountName, tokenName         string
		)
		if err := rows.Scan(&tokenID, &accountIDRaw, &model, &atRaw,
			&costRaw, &costSource, &in, &outTok, &cacheRead, &cacheWrite,
			&accountID, &siteID, &siteName, &accountName, &tokenName); err != nil {
			return out, wrap("scan probe consumption", err)
		}
		at := reportParseTime(atRaw)
		if at.IsZero() || at.Before(startUTC) || !at.Before(endExclusiveUTC) {
			continue
		}
		// 账号归属：优先事件 account_id，其次 token 链；站点由账号带出。
		effAccount := accountIDRaw
		if effAccount <= 0 {
			effAccount = accountID
		}
		// FR-POOL-036：探测事件保留原始模型名，报表维度与筛选走规范名。
		modelKey := resolver.Canonical(model)
		if f.SiteID > 0 && siteID != f.SiteID {
			continue
		}
		if f.AccountID > 0 && effAccount != f.AccountID {
			continue
		}
		if f.TokenID > 0 && tokenID != f.TokenID {
			continue
		}
		if f.Model != "" && modelKey != f.Model {
			continue
		}
		var cost *big.Rat
		if costSource == domain.CostSourceActual {
			cost = reportAmount(&costRaw) // 非法/空金额视为未计价
		}
		inTok, outN, crN, cwN := reportNullInt64(in), reportNullInt64(outTok), reportNullInt64(cacheRead), reportNullInt64(cacheWrite)
		dayKey := at.In(loc).Format("2006-01-02")

		out.totals.add(cost, inTok, outN, crN, cwN)
		if out.days[dayKey] == nil {
			out.days[dayKey] = &reportProbeSpend{}
		}
		out.days[dayKey].add(cost, inTok, outN, crN, cwN)

		siteLabel := reportFallbackName(siteName, reportSitePrefix, siteID)
		accountLabel := reportFallbackName(accountName, reportAccountPrefix, effAccount)
		tokenLabel := reportFallbackName(tokenName, reportTokenPrefix, tokenID)
		if siteID > 0 {
			entry := out.sites[siteID]
			if entry == nil {
				entry = &reportProbeGroup{spend: &reportProbeSpend{}, name: siteLabel, siteID: siteID}
				out.sites[siteID] = entry
			}
			entry.spend.add(cost, inTok, outN, crN, cwN)
		}
		if effAccount > 0 {
			entry := out.accounts[effAccount]
			if entry == nil {
				entry = &reportProbeGroup{spend: &reportProbeSpend{}, name: accountLabel, detail: siteLabel, siteID: siteID, accountID: effAccount}
				out.accounts[effAccount] = entry
			}
			entry.spend.add(cost, inTok, outN, crN, cwN)
		}
		if tokenID > 0 {
			entry := out.tokens[tokenID]
			if entry == nil {
				entry = &reportProbeGroup{spend: &reportProbeSpend{}, name: tokenLabel,
					detail: reportJoinDetail(siteLabel, accountLabel), siteID: siteID, accountID: effAccount, tokenID: tokenID}
				out.tokens[tokenID] = entry
			}
			entry.spend.add(cost, inTok, outN, crN, cwN)
		}
		if modelKey != "" {
			entry := out.models[modelKey]
			if entry == nil {
				entry = &reportProbeGroup{spend: &reportProbeSpend{}, name: modelKey}
				out.models[modelKey] = entry
			}
			entry.spend.add(cost, inTok, outN, crN, cwN)
		}
	}
	return out, wrap("iterate probe consumption", rows.Err())
}

// ----------------------------- 消费累加器 -----------------------------

// consumptionAcc 精确累加一个范围的金额/计数/token。
// 只有「已 matched 且拿到实际金额」的业务行进入金额与 token 合计；
// matched 但缺金额的行计入 unknown（不补 0）。
type consumptionAcc struct {
	actual, listed *big.Rat
	segSum         [4]*big.Rat
	segMissing     [4]bool
	quotaSum       int64
	quotaSeen      bool
	matched        int
	quotaDerived   int
	pending        int
	unknown        int
	notApplicable  int
	input          int64
	output         int64
	cacheRead      int64
	cacheCreation  int64
	requests       map[int64]struct{}
}

func newConsumptionAcc() *consumptionAcc {
	return &consumptionAcc{requests: map[int64]struct{}{}}
}

func (a *consumptionAcc) apply(row *reportRow) {
	switch row.Status {
	case domain.BillingStatusNotApplicable:
		// FR-BILL-010：明确拒绝不计费；不进金额合计、不计入 matched、不进覆盖度分母。
		a.notApplicable++
		return
	case domain.BillingStatusPending:
		a.pending++
		return
	case domain.BillingStatusMatched:
		if row.Actual == nil {
			// 已 matched 但上游没给金额：金额保持未知，按未覆盖计（FR-BILL-015）。
			a.unknown++
			return
		}
		a.matched++
		a.actual = reportAddRat(a.actual, row.Actual)
		a.listed = reportAddRat(a.listed, row.Listed)
		for i := 0; i < 4; i++ {
			if c := row.Costs[i]; c != nil {
				a.segSum[i] = reportAddRat(a.segSum[i], c)
			} else {
				// 四段费用任一行缺该段 → 该段合计为 null，不补 0（FR-BILL-013）。
				a.segMissing[i] = true
			}
		}
		if q := row.Billing.QuotaUnits; q != nil && *q >= 0 {
			a.quotaSum += *q
			a.quotaSeen = true
		}
		if row.Billing.CostSource == domain.CostSourceQuotaDerived {
			a.quotaDerived++
		}
		a.input += reportInt64(row.Tokens[0])
		a.output += reportInt64(row.Tokens[1])
		a.cacheRead += reportInt64(row.Tokens[2])
		a.cacheCreation += reportInt64(row.Tokens[3])
		if row.RequestID > 0 {
			a.requests[row.RequestID] = struct{}{}
		}
		return
	default:
		// expired / unmatchable / detached 及其它终态：无法对账，按未知计。
		a.unknown++
	}
}

// segment 返回四段费用之一；任一行缺该段或没有拿到金额的行 → null。
func (a *consumptionAcc) segment(i int) *string {
	if a.segMissing[i] || a.segSum[i] == nil {
		return nil
	}
	return reportRatText(a.segSum[i])
}

// totalsView 生成与维度同构的金额视图；probe 为 nil 表示该范围无探测。
func (a *consumptionAcc) totalsView(probe *reportProbeSpend) domain.ConsumptionTotals {
	t := domain.ConsumptionTotals{
		ActualUSD:            reportRatText(a.actual),
		ListedUSD:            reportRatText(a.listed),
		CombinedActualUSD:    reportCombined(a.actual, probe.actualOf()),
		CombinedListedUSD:    reportCombined(a.listed, probe.listedOf()),
		InputCostUSD:         a.segment(0),
		OutputCostUSD:        a.segment(1),
		CacheReadCostUSD:     a.segment(2),
		CacheCreationCostUSD: a.segment(3),
		Requests:             len(a.requests),
		Matched:              a.matched,
		QuotaDerived:         a.quotaDerived,
		Pending:              a.pending,
		Unknown:              a.unknown,
		NotApplicable:        a.notApplicable,
		Input:                a.input,
		Output:               a.output,
		CacheRead:            a.cacheRead,
		CacheCreation:        a.cacheCreation,
		Probe:                probe.view(),
	}
	if a.quotaSeen {
		q := a.quotaSum
		t.QuotaUnits = &q
	}
	return t
}

// listedOf 探测 listed 金额本波无来源，恒为 nil。
func (p *reportProbeSpend) listedOf() *big.Rat { return nil }

// ----------------------------- 维度分组 -----------------------------

type reportDims struct {
	siteID, accountID, tokenID, keyID int64
}

type consumptionGroup struct {
	acc          *consumptionAcc
	probe        *reportProbeSpend
	name, detail string
	siteID       int64
	accountID    int64
	tokenID      int64
	keyID        int64
}

func ensureConsumptionGroup(target map[int64]*consumptionGroup, id int64, name, detail string, dims reportDims) *consumptionGroup {
	entry := target[id]
	if entry == nil {
		entry = &consumptionGroup{acc: newConsumptionAcc(), name: name, detail: detail,
			siteID: dims.siteID, accountID: dims.accountID, tokenID: dims.tokenID, keyID: dims.keyID}
		target[id] = entry
	}
	return entry
}

// attachProbeToConsumption 把探测桶并入业务维度；仅探测触达的维度也要建组，
// 否则合计里含探测金额而维度表说不清来源。
func attachProbeToConsumption(groups map[int64]*consumptionGroup, probe map[int64]*reportProbeGroup) {
	for id, pg := range probe {
		entry := groups[id]
		if entry == nil {
			entry = &consumptionGroup{acc: newConsumptionAcc(), name: pg.name, detail: pg.detail,
				siteID: pg.siteID, accountID: pg.accountID, tokenID: pg.tokenID}
			groups[id] = entry
		}
		entry.probe = pg.spend
	}
}

// attachProbeToConsumptionModels 把探测桶并入模型维度（按小写模型名）。
func attachProbeToConsumptionModels(groups map[string]*consumptionGroup, probe map[string]*reportProbeGroup) {
	for name, pg := range probe {
		entry := groups[name]
		if entry == nil {
			entry = &consumptionGroup{acc: newConsumptionAcc(), name: name}
			groups[name] = entry
		}
		entry.probe = pg.spend
	}
}

// reportCmpAmountDesc 比较两个金额字符串（nil 视为最小）；返回 >0 表示 a 更大。
func reportCmpAmountDesc(a, b *string) int {
	ra, rb := new(big.Rat), new(big.Rat)
	if a != nil {
		if v, ok := new(big.Rat).SetString(strings.TrimSpace(*a)); ok {
			ra = v
		}
	}
	if b != nil {
		if v, ok := new(big.Rat).SetString(strings.TrimSpace(*b)); ok {
			rb = v
		}
	}
	return ra.Cmp(rb)
}

// sortConsumptionGroups 按「实际消费（含探测）→ matched → 名称」排序，保证稳定可复现。
func sortConsumptionGroups(items []domain.ConsumptionGroup) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		ac, bc := a.CombinedActualUSD, b.CombinedActualUSD
		if ac == nil {
			ac = a.ActualUSD
		}
		if bc == nil {
			bc = b.ActualUSD
		}
		if c := reportCmpAmountDesc(ac, bc); c != 0 {
			return c > 0
		}
		if a.Matched != b.Matched {
			return a.Matched > b.Matched
		}
		return a.Name < b.Name
	})
}

func buildConsumptionGroup(kind string, id int64, entry *consumptionGroup) domain.ConsumptionGroup {
	item := domain.ConsumptionGroup{
		ConsumptionTotals: entry.acc.totalsView(entry.probe),
		Kind:              kind,
		Name:              entry.name,
		Detail:            entry.detail,
		ID:                id,
		SiteID:            entry.siteID,
		AccountID:         entry.accountID,
		TokenID:           entry.tokenID,
		KeyID:             entry.keyID,
	}
	switch kind {
	case "site":
		item.SiteID = id
	case "account":
		item.AccountID = id
	case "token":
		item.TokenID = id
	case "key":
		item.KeyID = id
	}
	return item
}

func buildConsumptionGroups(kind string, source map[int64]*consumptionGroup) []domain.ConsumptionGroup {
	out := make([]domain.ConsumptionGroup, 0, len(source))
	for id, entry := range source {
		out = append(out, buildConsumptionGroup(kind, id, entry))
	}
	sortConsumptionGroups(out)
	return out
}

func buildConsumptionModelGroups(source map[string]*consumptionGroup) []domain.ConsumptionGroup {
	out := make([]domain.ConsumptionGroup, 0, len(source))
	for _, entry := range source {
		out = append(out, domain.ConsumptionGroup{
			ConsumptionTotals: entry.acc.totalsView(entry.probe),
			Kind:              "model",
			Name:              entry.name,
		})
	}
	sortConsumptionGroups(out)
	return out
}

// ----------------------------- 新鲜度（FR-BILL-018） -----------------------------

// reportFreshness 只读计算补账新鲜度与暂停原因（不触发任何查询/对账）。
func (s *Store) reportFreshness(ctx context.Context, now time.Time, loc *time.Location) (domain.ConsumptionFreshness, error) {
	loc = reportLocation(loc)
	v := domain.ConsumptionFreshness{TargetDelaySeconds: ReportTargetDelaySeconds, PauseReasons: []string{}}

	var lastMatched sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(matched_at) FROM billing_pending WHERE status='matched' AND matched_at IS NOT NULL AND matched_at <> ''`).Scan(&lastMatched); err != nil {
		return v, wrap("read last matched at", err)
	}
	v.LastMatchedAt = reportTimePtr(lastMatched.String, loc)

	var lastHeartbeat sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(last_at) FROM billing_tasks WHERE last_at <> ''`).Scan(&lastHeartbeat); err != nil {
		return v, wrap("read last heartbeat", err)
	}
	v.LastHeartbeatAt = reportTimePtr(lastHeartbeat.String, loc)

	var pending int
	var oldest sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(queued_at) FROM billing_pending WHERE status='pending'`).Scan(&pending, &oldest); err != nil {
		return v, wrap("read pending rows", err)
	}
	v.PendingRows = pending
	if pending > 0 {
		if t := reportParseTime(oldest.String); !t.IsZero() {
			minutes := int(now.Sub(t) / time.Minute)
			if minutes < 0 {
				minutes = 0
			}
			v.OldestPendingMinutes = &minutes
		}
	}

	nextAt, err := s.reportNextQueryAt(ctx, now, loc)
	if err != nil {
		return v, err
	}
	v.NextQueryAt = nextAt

	accounts, err := s.reportBillingAccounts(ctx)
	if err != nil {
		return v, err
	}
	gates, err := s.reportAccountGates(ctx, accounts, loc)
	if err != nil {
		return v, err
	}
	reasons := make([]string, 0, 2)
	seen := map[string]bool{}
	for _, a := range accounts {
		g := gates[a.ID]
		if g == nil || !g.Paused {
			continue
		}
		v.Paused = true
		if g.PausedReason != "" && !seen[g.PausedReason] {
			seen[g.PausedReason] = true
			reasons = append(reasons, g.PausedReason)
		}
	}
	v.PauseReasons = reasons
	return v, nil
}

// reportNextQueryAt 返回最近一次计划中的上游查询时间：
// 任务有未到期的 next_at，且处于活动窗口 / 有扫描头 / 仍有待补账行（FR-BILL-018）。
func (s *Store) reportNextQueryAt(ctx context.Context, now time.Time, loc *time.Location) (*time.Time, error) {
	type taskKey struct {
		accountID  int64
		model, day string
	}
	pending := map[taskKey]bool{}
	prows, err := s.db.QueryContext(ctx, `SELECT DISTINCT account_id, model, day FROM billing_pending WHERE status='pending'`)
	if err != nil {
		return nil, wrap("read pending scopes", err)
	}
	for prows.Next() {
		var k taskKey
		if err := prows.Scan(&k.accountID, &k.model, &k.day); err != nil {
			prows.Close()
			return nil, wrap("scan pending scope", err)
		}
		pending[k] = true
	}
	if err := prows.Err(); err != nil {
		prows.Close()
		return nil, wrap("iterate pending scopes", err)
	}
	prows.Close()

	rows, err := s.db.QueryContext(ctx, `SELECT account_id, model, day, next_at, active_until, head_id FROM billing_tasks WHERE next_at <> ''`)
	if err != nil {
		return nil, wrap("read task schedule", err)
	}
	defer rows.Close()
	var best *time.Time
	for rows.Next() {
		var (
			k                    taskKey
			nextAtRaw, activeRaw string
			headID               int64
		)
		if err := rows.Scan(&k.accountID, &k.model, &k.day, &nextAtRaw, &activeRaw, &headID); err != nil {
			return nil, wrap("scan task schedule", err)
		}
		nextAt := reportParseTime(nextAtRaw)
		if nextAt.IsZero() || !nextAt.After(now) {
			continue
		}
		active := reportParseTime(activeRaw)
		if !(active.After(now) || headID > 0 || pending[k]) {
			continue
		}
		if best == nil || nextAt.Before(*best) {
			t := nextAt
			best = &t
		}
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("iterate task schedule", err)
	}
	if best == nil {
		return nil, nil
	}
	local := best.In(loc)
	return &local, nil
}

// ----------------------------- 报表入口 -----------------------------

// ConsumptionReport 聚合窗口内的已对账金额与探测消耗（FR-BILL-013~019）。
func (s *Store) ConsumptionReport(ctx context.Context, f ReportFilter, now time.Time, loc *time.Location) (domain.ConsumptionReport, error) {
	loc = reportLocation(loc)
	f, err := f.Normalize(now, loc)
	if err != nil {
		return domain.ConsumptionReport{}, err
	}
	if err := s.canonicalReportFilter(ctx, &f); err != nil {
		return domain.ConsumptionReport{}, err
	}
	rows, err := s.reportLoadRows(ctx, f)
	if err != nil {
		return domain.ConsumptionReport{}, err
	}
	startUTC, endExclusiveUTC, err := reportWindowRange(f, loc)
	if err != nil {
		return domain.ConsumptionReport{}, err
	}
	probe, err := s.reportProbeConsumption(ctx, f, loc, startUTC, endExclusiveUTC)
	if err != nil {
		return domain.ConsumptionReport{}, err
	}

	report := domain.ConsumptionReport{
		Window:      reportWindow(f, loc),
		Days:        []domain.ConsumptionDay{},
		Models:      []domain.ConsumptionGroup{},
		Sites:       []domain.ConsumptionGroup{},
		Accounts:    []domain.ConsumptionGroup{},
		Tokens:      []domain.ConsumptionGroup{},
		Keys:        []domain.ConsumptionGroup{},
		GeneratedAt: reportGeneratedAt(now, loc),
	}

	totals := newConsumptionAcc()
	days := map[string]*consumptionAcc{}
	sites := map[int64]*consumptionGroup{}
	accounts := map[int64]*consumptionGroup{}
	tokens := map[int64]*consumptionGroup{}
	keys := map[int64]*consumptionGroup{}
	models := map[string]*consumptionGroup{}
	for _, row := range rows {
		totals.apply(row)
		if days[row.Day] == nil {
			days[row.Day] = newConsumptionAcc()
		}
		days[row.Day].apply(row)

		ensureConsumptionGroup(sites, row.SiteID, row.siteLabel, "", reportDims{siteID: row.SiteID}).acc.apply(row)
		ensureConsumptionGroup(accounts, row.AccountID, row.accountLabel, row.siteLabel,
			reportDims{siteID: row.SiteID, accountID: row.AccountID}).acc.apply(row)
		ensureConsumptionGroup(tokens, row.TokenID, row.tokenLabel, reportJoinDetail(row.siteLabel, row.accountLabel),
			reportDims{siteID: row.SiteID, accountID: row.AccountID, tokenID: row.TokenID}).acc.apply(row)
		ensureConsumptionGroup(keys, row.KeyID, row.keyLabel, row.keyDetail,
			reportDims{siteID: row.SiteID, keyID: row.KeyID}).acc.apply(row)
		entry := models[row.Model]
		if entry == nil {
			entry = &consumptionGroup{acc: newConsumptionAcc(), name: row.Model}
			models[row.Model] = entry
		}
		entry.acc.apply(row)
	}

	attachProbeToConsumption(sites, probe.sites)
	attachProbeToConsumption(accounts, probe.accounts)
	attachProbeToConsumption(tokens, probe.tokens)
	// 分发 Key 不拥有探测调用：keys 维度恒为业务口径（FR-BILL-016）。
	attachProbeToConsumptionModels(models, probe.models)

	report.Totals = totals.totalsView(probe.totals)
	report.Sites = buildConsumptionGroups("site", sites)
	report.Accounts = buildConsumptionGroups("account", accounts)
	report.Tokens = buildConsumptionGroups("token", tokens)
	report.Keys = buildConsumptionGroups("key", keys)
	report.Models = buildConsumptionModelGroups(models)

	dayList, err := reportDayList(f, loc)
	if err != nil {
		return report, err
	}
	todayKey := now.In(loc).Format("2006-01-02")
	for _, key := range dayList {
		acc := days[key]
		if acc == nil {
			acc = newConsumptionAcc()
		}
		item := domain.ConsumptionDay{Day: key, ConsumptionTotals: acc.totalsView(probe.days[key])}
		switch {
		case key == todayKey:
			item.State = domain.ReportDayToday
		case item.Pending > 0 || item.Unknown > 0:
			item.State = domain.ReportDayPartial
		case item.Matched == 0 && item.NotApplicable == 0 && item.Probe.Calls == 0:
			// 只有探测花费、没有业务请求的一天不是 empty（FR-BILL-018）。
			item.State = domain.ReportDayEmpty
		default:
			item.State = domain.ReportDaySettled
		}
		report.Days = append(report.Days, item)
	}

	freshness, err := s.reportFreshness(ctx, now, loc)
	if err != nil {
		return report, err
	}
	report.Freshness = freshness
	return report, nil
}

// consumptionRecordView 把账本行映射为明细项；金额/倍率规范化，未知保持 null。
func consumptionRecordView(row *reportRow, loc *time.Location) domain.ConsumptionRecord {
	return domain.ConsumptionRecord{
		RequestID: row.RequestID, Sequence: row.Sequence, Day: row.Day, Model: row.Model,
		SiteID: row.SiteID, SiteName: row.siteLabel,
		AccountID: row.AccountID, AccountName: row.accountLabel,
		TokenID: row.TokenID, TokenName: row.tokenLabel,
		KeyID: row.KeyID, KeyName: row.keyLabel,
		Status:               row.Status,
		QueuedAt:             reportTimeTextPtr(reportParseTime(row.QueuedAtRaw), loc),
		MatchedAt:            reportTimeTextPtr(reportParseTime(row.MatchedAtRaw), loc),
		ActualCostUSD:        reportRawAmount(row.Billing.ActualCostUSD),
		ListedCostUSD:        reportRawAmount(row.Billing.ListedCostUSD),
		InputCostUSD:         reportRawAmount(row.Billing.InputCostUSD),
		OutputCostUSD:        reportRawAmount(row.Billing.OutputCostUSD),
		CacheReadCostUSD:     reportRawAmount(row.Billing.CacheReadCostUSD),
		CacheCreationCostUSD: reportRawAmount(row.Billing.CacheCreationCostUSD),
		RateMultiplier:       reportRawAmount(row.Billing.RateMultiplier),
		InputTokens:          reportInt64(row.Tokens[0]),
		OutputTokens:         reportInt64(row.Tokens[1]),
		CacheReadTokens:      reportInt64(row.Tokens[2]),
		CacheCreationTokens:  reportInt64(row.Tokens[3]),
		ImageInputTokens:     row.Image[0],
		ImageOutputTokens:    row.Image[1],
		CostSource:           row.Billing.CostSource,
		CostCheck:            row.Billing.CostCheck,
		ReconcileError:       row.Billing.ReconcileError,
	}
}

// ConsumptionRecords 返回窗口内的账单明细（分页，FR-BILL-014）。
// 排序：day DESC, matched_at DESC, queued_at DESC, request_id DESC, sequence DESC；
// 缺失的 matched_at 排在已有值之后（与 SQL NULL DESC 的语义一致）。
func (s *Store) ConsumptionRecords(ctx context.Context, f ReportFilter, now time.Time, loc *time.Location, page, pageSize int) (domain.ConsumptionRecordPage, error) {
	out := domain.ConsumptionRecordPage{Items: []domain.ConsumptionRecord{}, Page: page, PageSize: pageSize}
	if page < 1 || page > ReportMaxPage || pageSize < 1 || pageSize > ReportMaxPageSize {
		return out, fmtReportInvalidPagination()
	}
	loc = reportLocation(loc)
	f, err := f.Normalize(now, loc)
	if err != nil {
		return out, err
	}
	if err := s.canonicalReportFilter(ctx, &f); err != nil {
		return out, err
	}
	rows, err := s.reportLoadRows(ctx, f)
	if err != nil {
		return out, err
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Day != b.Day {
			return a.Day > b.Day
		}
		if am, bm := reportParseTime(a.MatchedAtRaw), reportParseTime(b.MatchedAtRaw); !am.Equal(bm) {
			return am.After(bm)
		}
		if aq, bq := reportParseTime(a.QueuedAtRaw), reportParseTime(b.QueuedAtRaw); !aq.Equal(bq) {
			return aq.After(bq)
		}
		if a.RequestID != b.RequestID {
			return a.RequestID > b.RequestID
		}
		return a.Sequence > b.Sequence
	})
	out.Total = len(rows)
	start := (page - 1) * pageSize
	if start >= len(rows) {
		return out, nil
	}
	end := start + pageSize
	if end > len(rows) {
		end = len(rows)
	}
	for _, row := range rows[start:end] {
		out.Items = append(out.Items, consumptionRecordView(row, loc))
	}
	return out, nil
}
