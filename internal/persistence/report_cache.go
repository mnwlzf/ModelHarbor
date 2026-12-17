package persistence

import (
	"context"
	"math/big"
	"sort"
	"time"

	"modelharbor/internal/domain"
)

// 缓存与复用报表（MH-SPEC-07 FR-BILL-029~034；docs/plan-m2.md §4.4）。
//
// 只含业务已对账行（探测不参与，FR-BILL-033）；与金额页读同一份账本、同窗口、
// 同筛选，可逐行对照（FR-BILL-034）。后端不返回百分比：命中率由前端用整数比
// 向下截断；分母为 0 是未知而不是 0%（FR-BILL-029/030）。

// cacheAcc 精确累加一个范围的缓存画像。
type cacheAcc struct {
	matched, unpriced, pending, unknown, notApplicable, unreported int
	input, cacheRead, cacheCreation, output                        int64

	inputCost, outputCost, cacheReadCost, cacheCreationCost, listed *big.Rat
	grossSaved, writePremium, netSaved                              *big.Rat
	savingsRows                                                     int
}

// apply 与金额页同一套状态机，但已对账行即使没有金额也保留 token：
// 调用确实发生、缓存用量是事实（unpriced 仍计入 token，FR-BILL-032）。
func (a *cacheAcc) apply(row *reportRow) {
	switch row.Status {
	case domain.BillingStatusNotApplicable:
		a.notApplicable++
		return
	case domain.BillingStatusPending:
		a.pending++
		return
	case domain.BillingStatusMatched:
		if row.Actual != nil {
			a.matched++
		} else {
			a.unpriced++
		}
		if row.Tokens[0] == nil || row.Tokens[2] == nil || row.Tokens[3] == nil {
			// 提示侧三段（input/cacheRead/cacheCreation）任一缺失 → 单独披露，
			// 已知 token 仍计入，不把缺失读成 0（FR-BILL-032）。
			a.unreported++
		}
		a.input += reportInt64(row.Tokens[0])
		a.cacheRead += reportInt64(row.Tokens[2])
		a.cacheCreation += reportInt64(row.Tokens[3])
		a.output += reportInt64(row.Tokens[1])
		a.inputCost = reportAddRat(a.inputCost, row.Costs[0])
		a.outputCost = reportAddRat(a.outputCost, row.Costs[1])
		a.cacheReadCost = reportAddRat(a.cacheReadCost, row.Costs[2])
		a.cacheCreationCost = reportAddRat(a.cacheCreationCost, row.Costs[3])
		a.listed = reportAddRat(a.listed, row.Listed)
		a.saved(row)
		return
	default:
		// expired / unmatchable / detached：未对账，不贡献 token 与金额。
		a.unknown++
	}
}

// saved 逐行计算缓存净收益（FR-BILL-031）：
//
//	输入单价 = input_cost ÷ input_tokens
//	命中省下 = cacheRead × 输入单价 − cache_read_cost
//	写入溢价 = cache_creation_cost − cacheCreation × 输入单价
//	净收益   = 命中省下 − 写入溢价
//
// 参与条件：input_tokens>0 且 input_cost、cache_read_cost、cache_creation_cost、
// cache_read_tokens、cache_creation_tokens 均非空；否则该行不计入。
// 只用本行价格；负收益保留负号。
func (a *cacheAcc) saved(row *reportRow) {
	if row.Tokens[0] == nil || *row.Tokens[0] <= 0 {
		return
	}
	if row.Costs[0] == nil || row.Costs[2] == nil || row.Costs[3] == nil {
		return
	}
	if row.Tokens[2] == nil || row.Tokens[3] == nil {
		return
	}
	unit := new(big.Rat).Quo(row.Costs[0], new(big.Rat).SetInt64(*row.Tokens[0]))
	readAtInput := new(big.Rat).Mul(unit, new(big.Rat).SetInt64(*row.Tokens[2]))
	writeAtInput := new(big.Rat).Mul(unit, new(big.Rat).SetInt64(*row.Tokens[3]))
	gross := new(big.Rat).Sub(readAtInput, row.Costs[2])
	premium := new(big.Rat).Sub(row.Costs[3], writeAtInput)
	net := new(big.Rat).Sub(gross, premium)
	// 负值是真实结果（写入多于命中），不加绝对值、不截成 0。
	a.grossSaved = reportAddRat(a.grossSaved, gross)
	a.writePremium = reportAddRat(a.writePremium, premium)
	a.netSaved = reportAddRat(a.netSaved, net)
	a.savingsRows++
}

// stats 输出缓存画像；金额未知保持 null，不补 0。
func (a *cacheAcc) stats() domain.CacheStats {
	stats := domain.CacheStats{
		Matched: a.matched, Unpriced: a.unpriced, Pending: a.pending,
		Unknown: a.unknown, NotApplicable: a.notApplicable, Unreported: a.unreported,
		Input: a.input, CacheRead: a.cacheRead, CacheCreation: a.cacheCreation, Output: a.output,
		Prompt:       a.input + a.cacheRead + a.cacheCreation,
		InputCostUSD: reportRatText(a.inputCost), OutputCostUSD: reportRatText(a.outputCost),
		CacheReadCostUSD: reportRatText(a.cacheReadCost), CacheCreationCostUSD: reportRatText(a.cacheCreationCost),
		ListedCostUSD:   reportRatText(a.listed),
		GrossSavedUSD:   reportRatText(a.grossSaved),
		WritePremiumUSD: reportRatText(a.writePremium),
		NetSavedUSD:     reportRatText(a.netSaved),
		SavingsRows:     a.savingsRows,
	}
	// cacheCostUsd = 已有缓存段费用之和；两段都缺 → null（FR-BILL-030）。
	if cacheCost := reportAddRat(reportAddRat(nil, a.cacheReadCost), a.cacheCreationCost); cacheCost != nil {
		stats.CacheCostUSD = reportRatText(cacheCost)
	}
	return stats
}

type cacheGroup struct {
	acc          *cacheAcc
	name, detail string
	siteID       int64
	accountID    int64
	tokenID      int64
	keyID        int64
}

func ensureCacheGroup(target map[int64]*cacheGroup, id int64, name, detail string, dims reportDims) *cacheGroup {
	entry := target[id]
	if entry == nil {
		entry = &cacheGroup{acc: &cacheAcc{}, name: name, detail: detail,
			siteID: dims.siteID, accountID: dims.accountID, tokenID: dims.tokenID, keyID: dims.keyID}
		target[id] = entry
	}
	return entry
}

// sortCacheGroups 按提示侧流量降序（分母最大的对象最需要被解释），
// 再按 cacheRead 降序与名称升序稳定排序。
func sortCacheGroups(items []domain.CacheGroup) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Prompt != items[j].Prompt {
			return items[i].Prompt > items[j].Prompt
		}
		if items[i].CacheRead != items[j].CacheRead {
			return items[i].CacheRead > items[j].CacheRead
		}
		return items[i].Name < items[j].Name
	})
}

func buildCacheGroups(kind string, source map[int64]*cacheGroup) []domain.CacheGroup {
	out := make([]domain.CacheGroup, 0, len(source))
	for id, entry := range source {
		item := domain.CacheGroup{
			CacheStats: entry.acc.stats(),
			Kind:       kind, Name: entry.name, Detail: entry.detail,
			ID: id, SiteID: entry.siteID, AccountID: entry.accountID, TokenID: entry.tokenID, KeyID: entry.keyID,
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
		out = append(out, item)
	}
	sortCacheGroups(out)
	return out
}

func buildCacheModelGroups(source map[string]*cacheGroup) []domain.CacheGroup {
	out := make([]domain.CacheGroup, 0, len(source))
	for _, entry := range source {
		out = append(out, domain.CacheGroup{CacheStats: entry.acc.stats(), Kind: "model", Name: entry.name})
	}
	sortCacheGroups(out)
	return out
}

// CacheReport 聚合窗口内的缓存与复用画像（FR-BILL-029~034）。
func (s *Store) CacheReport(ctx context.Context, f ReportFilter, now time.Time, loc *time.Location) (domain.CacheReport, error) {
	loc = reportLocation(loc)
	f, err := f.Normalize(now, loc)
	if err != nil {
		return domain.CacheReport{}, err
	}
	if err := s.canonicalReportFilter(ctx, &f); err != nil {
		return domain.CacheReport{}, err
	}
	rows, err := s.reportLoadRows(ctx, f)
	if err != nil {
		return domain.CacheReport{}, err
	}

	report := domain.CacheReport{
		Window:      reportWindow(f, loc),
		Days:        []domain.CacheDay{},
		Models:      []domain.CacheGroup{},
		Sites:       []domain.CacheGroup{},
		Accounts:    []domain.CacheGroup{},
		Tokens:      []domain.CacheGroup{},
		Keys:        []domain.CacheGroup{},
		GeneratedAt: reportGeneratedAt(now, loc),
	}

	totals := &cacheAcc{}
	days := map[string]*cacheAcc{}
	sites := map[int64]*cacheGroup{}
	accounts := map[int64]*cacheGroup{}
	tokens := map[int64]*cacheGroup{}
	keys := map[int64]*cacheGroup{}
	models := map[string]*cacheGroup{}
	for _, row := range rows {
		totals.apply(row)
		if days[row.Day] == nil {
			days[row.Day] = &cacheAcc{}
		}
		days[row.Day].apply(row)

		ensureCacheGroup(sites, row.SiteID, row.siteLabel, "", reportDims{siteID: row.SiteID}).acc.apply(row)
		ensureCacheGroup(accounts, row.AccountID, row.accountLabel, row.siteLabel,
			reportDims{siteID: row.SiteID, accountID: row.AccountID}).acc.apply(row)
		ensureCacheGroup(tokens, row.TokenID, row.tokenLabel, reportJoinDetail(row.siteLabel, row.accountLabel),
			reportDims{siteID: row.SiteID, accountID: row.AccountID, tokenID: row.TokenID}).acc.apply(row)
		ensureCacheGroup(keys, row.KeyID, row.keyLabel, row.keyDetail,
			reportDims{siteID: row.SiteID, keyID: row.KeyID}).acc.apply(row)
		entry := models[row.Model]
		if entry == nil {
			entry = &cacheGroup{acc: &cacheAcc{}, name: row.Model}
			models[row.Model] = entry
		}
		entry.acc.apply(row)
	}

	report.Totals = totals.stats()
	report.Sites = buildCacheGroups("site", sites)
	report.Accounts = buildCacheGroups("account", accounts)
	report.Tokens = buildCacheGroups("token", tokens)
	report.Keys = buildCacheGroups("key", keys)
	report.Models = buildCacheModelGroups(models)

	dayList, err := reportDayList(f, loc)
	if err != nil {
		return report, err
	}
	todayKey := now.In(loc).Format("2006-01-02")
	for _, key := range dayList {
		item := domain.CacheDay{Day: key}
		if acc := days[key]; acc != nil {
			item.CacheStats = acc.stats()
		}
		switch {
		case key == todayKey:
			item.State = domain.ReportDayToday
		case item.Pending > 0 || item.Unknown > 0:
			item.State = domain.ReportDayPartial
		case item.Matched == 0 && item.Unpriced == 0 && item.NotApplicable == 0:
			// 缓存页只含业务行；只有探测调用的一天在这里没有业务记录。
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

// CacheTrend 返回窗口内最近 limit 天的缓存画像（按日期升序，FR-BILL-030）。
// limit 1–100，默认 31；非法 → ErrReportInvalidLimit（400 invalid_limit）。
func (s *Store) CacheTrend(ctx context.Context, f ReportFilter, now time.Time, loc *time.Location, limit int) (domain.CacheTrend, error) {
	if limit < 1 || limit > ReportMaxTrendLimit {
		return domain.CacheTrend{}, fmtReportInvalidLimit()
	}
	report, err := s.CacheReport(ctx, f, now, loc)
	if err != nil {
		return domain.CacheTrend{}, err
	}
	days := report.Days
	if len(days) > limit {
		days = days[len(days)-limit:]
	}
	return domain.CacheTrend{
		Window:      report.Window,
		Days:        days,
		GeneratedAt: report.GeneratedAt,
	}, nil
}
