package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// 价格核查（MH-SPEC-07 FR-BILL-021~028；docs/plan-m2.md §4.3）。
//
// 只统计已 matched 的业务行（探测不在本页，FR-BILL-028）。单价是倍率前的
// 模型价：单价（USD/百万 token）= 该类费用 ÷ 该类 token × 1,000,000；
// 输入/输出先扣除图片 token（FR-BILL-022）。算不出单价 → null，不估算。
// 金额全部用 *big.Rat 精确计算；聚类与比较不经过 float。

// 聚类容差（FR-BILL-023）：相邻两档差距 > max(0.1%, $0.0001/百万 token) 才算不同档。
var (
	reportPriceRelTol = big.NewRat(1, 1000)  // 0.1 %
	reportPriceAbsTol = big.NewRat(1, 10000) // $0.0001 / 百万 token
	reportPriceOne    = big.NewRat(1, 1)
)

// 单边取样行数：baseline 取最早 5 行多数档、current 取最新 5 行多数档（FR-BILL-023）。
const reportPricingEdgeRows = 5

// 单价类别顺序（与 domain.PricingClass* 对应）。
const (
	pricingClassInput = iota
	pricingClassOutput
	pricingClassCacheRead
	pricingClassCacheCreation
	pricingClassCount
)

var pricingClassNames = [pricingClassCount]string{
	domain.PricingClassInput, domain.PricingClassOutput, domain.PricingClassCacheRead, domain.PricingClassCacheCreation,
}

// reportSamePrice 判断两个单价是否属于同一档：差值不超过 max(0.1%, $0.0001)。
func reportSamePrice(a, b *big.Rat) bool {
	if a == nil || b == nil {
		return false
	}
	diff := new(big.Rat).Abs(new(big.Rat).Sub(a, b))
	scale := new(big.Rat).Abs(a)
	if other := new(big.Rat).Abs(b); other.Cmp(scale) > 0 {
		scale = other
	}
	limit := new(big.Rat).Mul(scale, reportPriceRelTol)
	if limit.Cmp(reportPriceAbsTol) < 0 {
		limit = reportPriceAbsTol
	}
	return diff.Cmp(limit) <= 0
}

// reportAboveOne 判断比值是否为真实高于 1（排除舍入噪声）。
func reportAboveOne(v *big.Rat) bool {
	return v != nil && v.Cmp(reportPriceOne) > 0 && !reportSamePrice(v, reportPriceOne)
}

// reportAmountRatOrZero 供排序使用；nil/非法按 0 处理。
func reportAmountRatOrZero(s *string) *big.Rat {
	if s == nil {
		return new(big.Rat)
	}
	if v, ok := new(big.Rat).SetString(strings.TrimSpace(*s)); ok {
		return v
	}
	return new(big.Rat)
}

// row 辅助：账本行上按类别取 token / 判断长上下文标记。
func (r *reportRow) longContext() bool {
	return r.Billing.LongContextBillingApplied != nil && *r.Billing.LongContextBillingApplied
}

// pricingTokens 返回某一类参与单价计算的 token：输入/输出扣除图片 token。
func (r *reportRow) pricingTokens(class int) int64 {
	switch class {
	case pricingClassInput:
		return reportTextTokens(r.Tokens[0], r.Image[0])
	case pricingClassOutput:
		return reportTextTokens(r.Tokens[1], r.Image[1])
	case pricingClassCacheRead:
		return reportInt64(r.Tokens[2])
	case pricingClassCacheCreation:
		return reportInt64(r.Tokens[3])
	}
	return 0
}

// pricingRowMoment 解析一行在时间轴上的位置：上游调用开始时间优先，其次匹配时间，
// 最后回退到业务日 00:00（UTC 存储）。
func pricingRowMoment(row *reportRow, loc *time.Location) time.Time {
	if t := reportParseTime(row.StartedAtRaw); !t.IsZero() {
		return t
	}
	if t := reportParseTime(row.MatchedAtRaw); !t.IsZero() {
		return t
	}
	if d, err := reportParseDay(row.Day, reportLocation(loc)); err == nil {
		return d.UTC()
	}
	return time.Time{}
}

// ----------------------------- 档位聚类 -----------------------------

// priceSample 是一行在某一类上的单价样本。
type priceSample struct {
	price  *big.Rat
	at     time.Time
	seq    int // 同时间下的确定性次序（requestId, sequence 排序后的下标）
	tokens int64
	cost   *big.Rat
	rate   *big.Rat
	long   bool
	level  int // 聚类后所属档位下标
}

// priceLevel 是聚出来的一档。
type priceLevel struct {
	rows        int
	tokens      int64
	cost        *big.Rat // Σ 该类费用
	effective   *big.Rat // Σ 费用 × 倍率
	rateMissing bool
	minPrice    *big.Rat
	maxPrice    *big.Rat
	smallest    int64
	largest     int64
	firstAt     time.Time
	lastAt      time.Time
	longContext int
}

func (l *priceLevel) add(s *priceSample) {
	l.rows++
	l.tokens += s.tokens
	l.cost = reportAddRat(l.cost, s.cost)
	if s.rate == nil {
		l.rateMissing = true
	} else {
		l.effective = reportAddRat(l.effective, new(big.Rat).Mul(s.cost, s.rate))
	}
	if l.rows == 1 {
		l.minPrice, l.maxPrice = s.price, s.price
		l.smallest, l.largest = s.tokens, s.tokens
		l.firstAt, l.lastAt = s.at, s.at
	} else {
		if s.price.Cmp(l.minPrice) < 0 {
			l.minPrice = s.price
		}
		if s.price.Cmp(l.maxPrice) > 0 {
			l.maxPrice = s.price
		}
		if s.tokens < l.smallest {
			l.smallest = s.tokens
		}
		if s.tokens > l.largest {
			l.largest = s.tokens
		}
		if s.at.Before(l.firstAt) {
			l.firstAt = s.at
		}
		if s.at.After(l.lastAt) {
			l.lastAt = s.at
		}
	}
	if s.long {
		l.longContext++
	}
}

// price 是档位的加权单价：档内总费用 ÷ 档内总 token × 1,000,000。
func (l *priceLevel) price() *big.Rat { return reportUnitPrice(l.cost, l.tokens) }

// effectivePrice 是档位的实付单价（Σ费用×倍率 ÷ Σtoken × 1,000,000）；
// 任一行缺倍率 → 未知（nil），不猜。
func (l *priceLevel) effectivePrice() *big.Rat {
	if l.rateMissing || l.effective == nil {
		return nil
	}
	return reportUnitPrice(l.effective, l.tokens)
}

// rate 是档位的加权倍率（Σ费用×倍率 ÷ Σ费用）；缺倍率/费用为 0 → nil。
func (l *priceLevel) rate() *big.Rat {
	if l.rateMissing || l.effective == nil || l.cost == nil || l.cost.Sign() == 0 {
		return nil
	}
	return new(big.Rat).Quo(l.effective, l.cost)
}

// buildPriceLevels 按单行单价排序后做单链聚类：相邻样本差距超过容差才开新档。
func buildPriceLevels(samples []*priceSample) []priceLevel {
	if len(samples) == 0 {
		return nil
	}
	ordered := make([]*priceSample, len(samples))
	copy(ordered, samples)
	sort.SliceStable(ordered, func(i, j int) bool {
		if c := ordered[i].price.Cmp(ordered[j].price); c != 0 {
			return c < 0
		}
		return ordered[i].seq < ordered[j].seq
	})
	levels := make([]priceLevel, 0, 4)
	for i, s := range ordered {
		if i == 0 || !reportSamePrice(ordered[i-1].price, s.price) {
			levels = append(levels, priceLevel{})
		}
		idx := len(levels) - 1
		levels[idx].add(s)
		s.level = idx
	}
	return levels
}

// pickPriceLevels 按时间边缘多数档确定 baseline/current（FR-BILL-023）：
// baseline = 最早 5 行中占多数的档（平票取更早出现）；current = 最新 5 行中占多数的档
// （平票取更晚出现）。多于 5 行时只看边缘 5 行，避免调价瞬间的残留行误导方向。
func pickPriceLevels(levels []priceLevel, samples []*priceSample) (baseline, current int) {
	if len(levels) < 2 || len(samples) == 0 {
		return 0, 0
	}
	ordered := make([]*priceSample, len(samples))
	copy(ordered, samples)
	sort.SliceStable(ordered, func(i, j int) bool {
		if !ordered[i].at.Equal(ordered[j].at) {
			return ordered[i].at.Before(ordered[j].at)
		}
		return ordered[i].seq < ordered[j].seq
	})
	edge := reportPricingEdgeRows
	if edge > len(ordered) {
		edge = len(ordered)
	}
	head := make([]int, len(levels))
	tail := make([]int, len(levels))
	for i, s := range ordered {
		if i < edge {
			head[s.level]++
		}
		if i >= len(ordered)-edge {
			tail[s.level]++
		}
	}
	for i := range levels {
		if head[i] > head[baseline] || (head[i] == head[baseline] && levels[i].firstAt.Before(levels[baseline].firstAt)) {
			baseline = i
		}
		if tail[i] > tail[current] || (tail[i] == tail[current] && levels[i].firstAt.After(levels[current].firstAt)) {
			current = i
		}
	}
	return baseline, current
}

// priceReplaced 判断旧档在新档首次出现之后是否基本不再使用（残留 ≤ 旧档行数 5%，FR-BILL-024）。
func priceReplaced(from, to *priceLevel, samples []*priceSample) bool {
	if from.rows <= 0 {
		return false
	}
	if from.lastAt.Before(to.firstAt) {
		return true
	}
	oldPrice := from.price()
	stragglers := 0
	for _, s := range samples {
		if !s.at.Before(to.firstAt) && reportSamePrice(s.price, oldPrice) {
			stragglers++
		}
	}
	return stragglers*20 <= from.rows
}

// priceLongContextTier 判断新档是否被上游标记为长上下文计费而旧档没有（FR-BILL-024）。
// 采用参考实现的稳健口径：新档 ≥80% 的行命中长上下文标记，旧档 <80%。
func priceLongContextTier(from, to *priceLevel) bool {
	if from.rows <= 0 || to.rows <= 0 {
		return false
	}
	return to.longContext*5 >= to.rows*4 && from.longContext*5 < from.rows*4
}

// priceClassDirection 判定方向（docs/plan-m2.md §4.3）：
//   - current 与 baseline 同档 → flat；
//   - 旧档基本停用 → 长上下文档 tiered，否则 up/down；
//   - 否则 token 区间不重叠 → tiered，重叠 → mixed（FR-BILL-025 多价并存与并行档位）。
func priceClassDirection(from, to *priceLevel, samples []*priceSample) string {
	if from == to {
		return domain.PricingDirectionFlat
	}
	if priceReplaced(from, to, samples) {
		if priceLongContextTier(from, to) {
			return domain.PricingDirectionTiered
		}
		if to.price().Cmp(from.price()) > 0 {
			return domain.PricingDirectionUp
		}
		return domain.PricingDirectionDown
	}
	if from.largest < to.smallest || to.largest < from.smallest {
		return domain.PricingDirectionTiered
	}
	return domain.PricingDirectionMixed
}

// priceClassResult 是一类单价的完整视图与现价/现倍率（供本地配置价对比）。
type priceClassResult struct {
	view         domain.PricingClass
	levels       []priceLevel
	baseline     int
	current      int
	currentPrice *big.Rat
	currentRate  *big.Rat
}

// priceClassView 构造一类单价的视图（rows/tokens/费用/加权/极值/基线/现价/方向/变动）。
func priceClassView(levels []priceLevel, samples []*priceSample, loc *time.Location) priceClassResult {
	res := priceClassResult{
		levels: levels,
		view:   domain.PricingClass{Levels: len(levels), Direction: domain.PricingDirectionFlat},
	}
	if len(levels) == 0 {
		return res
	}
	var cost, lowest, highest *big.Rat
	for i := range levels {
		l := &levels[i]
		res.view.Rows += l.rows
		res.view.Tokens += l.tokens
		cost = reportAddRat(cost, l.cost)
		if lowest == nil || l.minPrice.Cmp(lowest) < 0 {
			lowest = l.minPrice
		}
		if highest == nil || l.maxPrice.Cmp(highest) > 0 {
			highest = l.maxPrice
		}
	}
	res.view.CostUSD = reportRatText(cost)
	res.view.Weighted = reportRatText(reportUnitPrice(cost, res.view.Tokens))
	res.view.Min, res.view.Max = reportRatText(lowest), reportRatText(highest)

	baseline, current := pickPriceLevels(levels, samples)
	res.baseline, res.current = baseline, current
	from, to := &levels[baseline], &levels[current]
	res.currentPrice = to.price()
	res.currentRate = to.rate()
	res.view.Baseline = reportRatText(from.price())
	res.view.Current = reportRatText(to.price())
	res.view.BaselineAt = reportTimeTextPtr(from.firstAt, loc)
	res.view.CurrentAt = reportTimeTextPtr(to.lastAt, loc)
	res.view.CurrentEffective = reportRatText(to.effectivePrice())
	res.view.Change = reportRatText(reportRatio(to.price(), from.price()))
	if len(levels) > 1 {
		res.view.Direction = priceClassDirection(from, to, samples)
	}
	return res
}

// ----------------------------- 上游分组 -----------------------------

type pricingGroupKey struct {
	model                      string
	siteID, accountID, tokenID int64
}

// pricingGroup 是一个 (模型 × 站点 × 账号 × 上游 Key) 的累计状态。
type pricingGroup struct {
	key                              pricingGroupKey
	siteName, accountName, tokenName string
	rows, priced, unpriced           int
	samples                          [pricingClassCount][]*priceSample
	rateMin, rateMax, rateLast       *big.Rat
	rateAt                           time.Time
	rateSeq                          int
	rateSeen                         bool
}

// add 加入一条已对账行；返回该行是否至少有一类能算出单价。
func (g *pricingGroup) add(row *reportRow, at time.Time, seq int) bool {
	g.rows++
	if g.siteName == "" {
		g.siteName = row.siteLabel
	}
	if g.accountName == "" {
		g.accountName = row.accountLabel
	}
	if g.tokenName == "" {
		g.tokenName = row.tokenLabel
	}
	long := row.longContext()
	priced := false
	for class := 0; class < pricingClassCount; class++ {
		tokens := row.pricingTokens(class)
		cost := row.Costs[class]
		price := reportUnitPrice(cost, tokens)
		if price == nil {
			continue // 费用或 token 缺失/为 0 → 该类单价 null，不参与聚合
		}
		priced = true
		g.samples[class] = append(g.samples[class], &priceSample{
			price: price, at: at, seq: seq, tokens: tokens, cost: cost, rate: row.Rate, long: long,
		})
	}
	if priced {
		g.priced++
	} else {
		g.unpriced++
	}
	if row.Rate != nil {
		if !g.rateSeen || row.Rate.Cmp(g.rateMin) < 0 {
			g.rateMin = row.Rate
		}
		if !g.rateSeen || row.Rate.Cmp(g.rateMax) > 0 {
			g.rateMax = row.Rate
		}
		if !g.rateSeen || at.After(g.rateAt) || (at.Equal(g.rateAt) && seq >= g.rateSeq) {
			g.rateLast, g.rateAt, g.rateSeq = row.Rate, at, seq
		}
		g.rateSeen = true
	}
	return priced
}

func (g *pricingGroup) rateView() domain.PricingRate {
	if !g.rateSeen {
		return domain.PricingRate{}
	}
	return domain.PricingRate{
		Min: reportRatText(g.rateMin), Max: reportRatText(g.rateMax), Current: reportRatText(g.rateLast),
		Changed: g.rateMin.Cmp(g.rateMax) != 0,
	}
}

func (g *pricingGroup) siteLabel() string {
	return reportFallbackName(g.siteName, reportSitePrefix, g.key.siteID)
}

func (g *pricingGroup) accountLabel() string {
	return reportFallbackName(g.accountName, reportAccountPrefix, g.key.accountID)
}

func (g *pricingGroup) tokenLabel() string {
	return reportFallbackName(g.tokenName, reportTokenPrefix, g.key.tokenID)
}

// pricingConfiguredKey 标识本地配置价的 (上游 Key, 上游模型)。
type pricingConfiguredKey struct {
	tokenID int64
	model   string
}

// reportConfiguredPrices 读取路由渠道里人工填写的价格（FR-BILL-026）。
// 渠道级价格保存在 route_channels.settings（ChannelGatewaySettings JSON），
// 价单位为微单位/百万 token（最终价，含倍率）。
func (s *Store) reportConfiguredPrices(ctx context.Context) (map[pricingConfiguredKey][]domain.ChannelGatewaySettings, error) {
	out := map[pricingConfiguredKey][]domain.ChannelGatewaySettings{}
	resolver, err := s.ModelNameResolver(ctx)
	if err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT rc.token_id, rc.upstream_model, rc.settings
		FROM route_channels rc JOIN routes r ON r.id = rc.route_id`)
	if err != nil {
		return out, wrap("load configured prices", err)
	}
	defer rows.Close()
	for rows.Next() {
		var tokenID int64
		var model, raw string
		if err := rows.Scan(&tokenID, &model, &raw); err != nil {
			return out, wrap("scan configured price", err)
		}
		var settings domain.ChannelGatewaySettings
		if err := json.Unmarshal([]byte(raw), &settings); err != nil {
			continue
		}
		// 只有填了输入/输出最终价才参与比对；仅缓存价不算本地配置价。
		if settings.InputPriceMicro == nil && settings.OutputPriceMicro == nil {
			continue
		}
		// 渠道保存的是原始 upstream_model；与报表行一致归一到规范名后比较配置价。
		key := pricingConfiguredKey{tokenID: tokenID, model: resolver.Canonical(model)}
		out[key] = append(out[key], settings)
	}
	return out, wrap("iterate configured prices", rows.Err())
}

// priceConfiguredView 生成一个上游的本地配置价比对（FR-BILL-026 / GAP-M2-07）。
//
// 边界：
//   - 多个渠道给同一 (Key, 模型) 填了不同价格 → status=conflict，不给任何数值；
//   - priceValidUntil 已过期 → status=expired，只展示最终价，不给折回价与比率；
//   - 当前档倍率缺失或为 0 → 不给 inputBeforeRate/outputBeforeRate/ratio；
//   - 否则 beforeRate = 最终价 ÷ 倍率，ratio = 上游倍率前现价 ÷ beforeRate。
func priceConfiguredView(list []domain.ChannelGatewaySettings, results [pricingClassCount]priceClassResult, now time.Time) (configured *domain.PricingConfigured, inputAbove, outputAbove bool) {
	if len(list) == 0 {
		return nil, false, false
	}
	var inputMicro, outputMicro *int64
	conflict := false
	var validUntil time.Time
	for _, ch := range list {
		if ch.InputPriceMicro != nil {
			if inputMicro == nil {
				v := *ch.InputPriceMicro
				inputMicro = &v
			} else if *inputMicro != *ch.InputPriceMicro {
				conflict = true
			}
		}
		if ch.OutputPriceMicro != nil {
			if outputMicro == nil {
				v := *ch.OutputPriceMicro
				outputMicro = &v
			} else if *outputMicro != *ch.OutputPriceMicro {
				conflict = true
			}
		}
		if ch.PriceValidUntil != nil && !ch.PriceValidUntil.IsZero() {
			if validUntil.IsZero() || ch.PriceValidUntil.Before(validUntil) {
				validUntil = *ch.PriceValidUntil
			}
		}
	}
	out := &domain.PricingConfigured{Status: domain.PricingConfigOK}
	if conflict {
		// 多个渠道给同一对填了不同价格：不给任何价格，只标冲突。
		out.Status = domain.PricingConfigConflict
		return out, false, false
	}
	microToUSD := func(v *int64) *string {
		if v == nil {
			return nil
		}
		return reportRatText(new(big.Rat).SetFrac64(*v, 1000000))
	}
	out.Input, out.Output = microToUSD(inputMicro), microToUSD(outputMicro)
	if !validUntil.IsZero() && validUntil.Before(now) {
		out.Status = domain.PricingConfigExpired
		return out, false, false
	}
	beforeRate := func(finalMicro *int64, current, rate *big.Rat) *big.Rat {
		if finalMicro == nil || current == nil || rate == nil || rate.Sign() <= 0 {
			return nil
		}
		final := new(big.Rat).SetFrac64(*finalMicro, 1000000)
		return new(big.Rat).Quo(final, rate)
	}
	inputBefore := beforeRate(inputMicro, results[pricingClassInput].currentPrice, results[pricingClassInput].currentRate)
	outputBefore := beforeRate(outputMicro, results[pricingClassOutput].currentPrice, results[pricingClassOutput].currentRate)
	out.InputBeforeRate = reportRatText(inputBefore)
	out.OutputBeforeRate = reportRatText(outputBefore)
	inputRatio := reportRatio(results[pricingClassInput].currentPrice, inputBefore)
	outputRatio := reportRatio(results[pricingClassOutput].currentPrice, outputBefore)
	out.InputRatio, out.OutputRatio = reportRatText(inputRatio), reportRatText(outputRatio)
	return out, reportAboveOne(inputRatio), reportAboveOne(outputRatio)
}

// pricingUpstreamRow 是组装中的上游行（含排序/比较所需的额外状态）。
type pricingUpstreamRow struct {
	item     domain.PricingUpstream
	key      pricingGroupKey
	results  [pricingClassCount]priceClassResult
	current  [pricingClassCount]*big.Rat
	severity int
	raise    *big.Rat
	flagged  map[string]bool
	peerIn   bool
	peerOut  bool
}

func (u *pricingUpstreamRow) flag(name string) {
	if u.flagged[name] {
		return
	}
	u.flagged[name] = true
	u.item.Flags = append(u.item.Flags, name)
}

// pricingFlagOrder 是 flags 的输出顺序（docs/plan-m2.md §4.3）。
var pricingFlagOrder = []string{"raised", "lowered", "tiered", "mixed", "above_peers", "above_configured", "rate_changed"}

func (u *pricingUpstreamRow) sortFlags() {
	order := make(map[string]int, len(pricingFlagOrder))
	for i, name := range pricingFlagOrder {
		order[name] = i
	}
	sort.SliceStable(u.item.Flags, func(i, j int) bool { return order[u.item.Flags[i]] < order[u.item.Flags[j]] })
}

// buildPricingUpstream 把一个上游组的样本变成 API 行、flags 与价格变动。
func buildPricingUpstream(g *pricingGroup, configured map[pricingConfiguredKey][]domain.ChannelGatewaySettings, now time.Time, loc *time.Location) (*pricingUpstreamRow, []domain.PricingChange) {
	key := g.key
	entry := &pricingUpstreamRow{
		key: key, flagged: map[string]bool{}, severity: 4,
		item: domain.PricingUpstream{
			Model: key.model, SiteID: key.siteID, AccountID: key.accountID, TokenID: key.tokenID,
			SiteName: g.siteLabel(), AccountName: g.accountLabel(), TokenName: g.tokenLabel(),
			Rows: g.rows, Priced: g.priced, Unpriced: g.unpriced,
			Rate: g.rateView(), Flags: []string{},
		},
	}
	changes := []domain.PricingChange{}
	for class := 0; class < pricingClassCount; class++ {
		res := priceClassView(buildPriceLevels(g.samples[class]), g.samples[class], loc)
		entry.results[class] = res
		entry.current[class] = res.currentPrice
	}
	entry.item.Input, entry.item.Output = entry.results[pricingClassInput].view, entry.results[pricingClassOutput].view
	entry.item.CacheRead, entry.item.CacheCreation = entry.results[pricingClassCacheRead].view, entry.results[pricingClassCacheCreation].view

	for class := 0; class < pricingClassCount; class++ {
		switch entry.results[class].view.Direction {
		case domain.PricingDirectionUp:
			entry.flag("raised")
			entry.severity = 0
			if ratio := reportAmountRatOrZero(entry.results[class].view.Change); entry.raise == nil || ratio.Cmp(entry.raise) > 0 {
				entry.raise = ratio
			}
			changes = append(changes, pricingChangeView(g, class, entry.results[class], loc))
		case domain.PricingDirectionDown:
			entry.flag("lowered")
			if entry.severity > 2 {
				entry.severity = 2
			}
			changes = append(changes, pricingChangeView(g, class, entry.results[class], loc))
		case domain.PricingDirectionTiered:
			entry.flag("tiered")
			if entry.severity > 3 {
				entry.severity = 3
			}
		case domain.PricingDirectionMixed:
			entry.flag("mixed")
			if entry.severity > 3 {
				entry.severity = 3
			}
		}
	}

	if key.tokenID != 0 {
		list := configured[pricingConfiguredKey{tokenID: key.tokenID, model: key.model}]
		if len(list) > 0 {
			conf, inputAbove, outputAbove := priceConfiguredView(list, entry.results, now)
			entry.item.Configured = conf
			if inputAbove || outputAbove {
				entry.flag("above_configured")
			}
		}
	}
	if entry.item.Rate.Changed {
		entry.flag("rate_changed")
	}
	return entry, changes
}

// pricingChangeView 输出一次涨价/降价（旧档 lastAt → 新档 firstAt）。
func pricingChangeView(g *pricingGroup, class int, res priceClassResult, loc *time.Location) domain.PricingChange {
	from := &res.levels[res.baseline]
	to := &res.levels[res.current]
	return domain.PricingChange{
		Model:  g.key.model,
		SiteID: g.key.siteID, SiteName: g.siteLabel(),
		AccountID: g.key.accountID, AccountName: g.accountLabel(),
		TokenID: g.key.tokenID, TokenName: g.tokenLabel(),
		Class: pricingClassNames[class], Direction: res.view.Direction,
		From: reportRatText(from.price()), To: reportRatText(to.price()),
		Ratio:           reportRatText(reportRatio(to.price(), from.price())),
		OldLastAt:       reportTimeText(from.lastAt, loc),
		NewFirstAt:      reportTimeText(to.firstAt, loc),
		OldRows:         from.rows,
		NewRows:         to.rows,
		NewTokens:       to.tokens,
		LongContextRows: to.longContext,
	}
}

// PricingReport 聚合窗口内已对账行的单价、档位与变动（FR-BILL-021~028）。
func (s *Store) PricingReport(ctx context.Context, f ReportFilter, now time.Time, loc *time.Location) (domain.PricingReport, error) {
	loc = reportLocation(loc)
	f, err := f.Normalize(now, loc)
	if err != nil {
		return domain.PricingReport{}, err
	}
	if err := s.canonicalReportFilter(ctx, &f); err != nil {
		return domain.PricingReport{}, err
	}
	configured, err := s.reportConfiguredPrices(ctx)
	if err != nil {
		return domain.PricingReport{}, err
	}
	rows, err := s.reportLoadRows(ctx, f)
	if err != nil {
		return domain.PricingReport{}, err
	}

	report := domain.PricingReport{
		Window:      reportWindow(f, loc),
		Changes:     []domain.PricingChange{},
		Upstreams:   []domain.PricingUpstream{},
		Models:      []domain.PricingModel{},
		GeneratedAt: reportGeneratedAt(now, loc),
	}
	totals := domain.PricingTotals{}
	groups := map[pricingGroupKey]*pricingGroup{}
	seq := 0
	for _, row := range rows {
		totals.Rows++
		switch row.Status {
		case domain.BillingStatusMatched:
			totals.Matched++
		case domain.BillingStatusPending:
			totals.Pending++
			continue
		case domain.BillingStatusNotApplicable:
			totals.NotApplicable++
			continue
		default:
			totals.Unknown++
			continue
		}
		key := pricingGroupKey{model: row.Model, siteID: row.SiteID, accountID: row.AccountID, tokenID: row.TokenID}
		g := groups[key]
		if g == nil {
			g = &pricingGroup{key: key}
			groups[key] = g
		}
		if g.add(row, pricingRowMoment(row, loc), seq) {
			totals.Priced++
		} else {
			totals.Unpriced++
		}
		seq++
	}

	items := make([]*pricingUpstreamRow, 0, len(groups))
	byModel := map[string][]*pricingUpstreamRow{}
	for _, g := range groups {
		entry, changes := buildPricingUpstream(g, configured, now, loc)
		for class := 0; class < pricingClassCount; class++ {
			switch entry.results[class].view.Direction {
			case domain.PricingDirectionUp:
				totals.Raises++
			case domain.PricingDirectionDown:
				totals.Lowers++
			case domain.PricingDirectionTiered, domain.PricingDirectionMixed:
				totals.MultiLevel++
			}
		}
		if entry.flagged["above_configured"] {
			totals.AboveConfigured++
		}
		if entry.item.Rate.Changed {
			totals.RateChanges++
		}
		report.Changes = append(report.Changes, changes...)
		items = append(items, entry)
		byModel[entry.key.model] = append(byModel[entry.key.model], entry)
	}

	// 同模型最低价：只有 ≥2 个上游有现价时才有值（FR-BILL-026）。
	for _, list := range byModel {
		for _, spec := range []struct {
			class int
			apply func(*pricingUpstreamRow, *string)
		}{
			{pricingClassInput, func(u *pricingUpstreamRow, p *string) { u.item.PeerInput = p }},
			{pricingClassOutput, func(u *pricingUpstreamRow, p *string) { u.item.PeerOutput = p }},
		} {
			var lowest *big.Rat
			known := 0
			for _, entry := range list {
				cur := entry.current[spec.class]
				if cur == nil {
					continue
				}
				known++
				if lowest == nil || cur.Cmp(lowest) < 0 {
					lowest = cur
				}
			}
			if known < 2 || lowest == nil {
				continue
			}
			for _, entry := range list {
				cur := entry.current[spec.class]
				if cur == nil {
					continue
				}
				spec.apply(entry, reportRatText(lowest))
				if cur.Cmp(lowest) > 0 && !reportSamePrice(cur, lowest) {
					if spec.class == pricingClassInput {
						entry.peerIn = true
					} else {
						entry.peerOut = true
					}
				}
			}
		}
	}
	for _, entry := range items {
		if entry.peerIn || entry.peerOut {
			entry.flag("above_peers")
			if entry.severity > 1 {
				entry.severity = 1
			}
			totals.AbovePeers++
		}
		entry.sortFlags()
	}

	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.severity != b.severity {
			return a.severity < b.severity
		}
		if a.raise != nil || b.raise != nil {
			left, right := a.raise, b.raise
			if left == nil {
				left = reportPriceOne
			}
			if right == nil {
				right = reportPriceOne
			}
			if c := left.Cmp(right); c != 0 {
				return c > 0
			}
		}
		if a.item.Rows != b.item.Rows {
			return a.item.Rows > b.item.Rows
		}
		if a.key.model != b.key.model {
			return a.key.model < b.key.model
		}
		if a.key.siteID != b.key.siteID {
			return a.key.siteID < b.key.siteID
		}
		if a.key.accountID != b.key.accountID {
			return a.key.accountID < b.key.accountID
		}
		return a.key.tokenID < b.key.tokenID
	})
	for _, entry := range items {
		report.Upstreams = append(report.Upstreams, entry.item)
	}

	// 价格变动：up 优先、幅度降序（down 按跌幅降序），保证页面结论稳定。
	sort.SliceStable(report.Changes, func(i, j int) bool {
		a, b := report.Changes[i], report.Changes[j]
		if a.Direction != b.Direction {
			return a.Direction == domain.PricingDirectionUp
		}
		if c := reportAmountRatOrZero(a.Ratio).Cmp(reportAmountRatOrZero(b.Ratio)); c != 0 {
			if a.Direction == domain.PricingDirectionUp {
				return c > 0
			}
			return c < 0
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		if a.SiteID != b.SiteID {
			return a.SiteID < b.SiteID
		}
		if a.AccountID != b.AccountID {
			return a.AccountID < b.AccountID
		}
		if a.TokenID != b.TokenID {
			return a.TokenID < b.TokenID
		}
		return a.Class < b.Class
	})

	// 模型对比：同一模型各上游现价的区间与涨价计数。
	models := make([]domain.PricingModel, 0, len(byModel))
	for model, list := range byModel {
		item := domain.PricingModel{Model: model, Upstreams: len(list)}
		var inputMin, inputMax, outputMin, outputMax *big.Rat
		for _, entry := range list {
			item.Rows += entry.item.Rows
			for class, pair := range []struct{ lo, hi **big.Rat }{
				{&inputMin, &inputMax}, {&outputMin, &outputMax},
			} {
				cur := entry.current[class]
				if cur == nil {
					continue
				}
				if *pair.lo == nil || cur.Cmp(*pair.lo) < 0 {
					*pair.lo = cur
				}
				if *pair.hi == nil || cur.Cmp(*pair.hi) > 0 {
					*pair.hi = cur
				}
			}
			for class := 0; class < pricingClassCount; class++ {
				if entry.results[class].view.Direction == domain.PricingDirectionUp {
					item.Raises++
				}
			}
		}
		item.InputMin, item.InputMax = reportRatText(inputMin), reportRatText(inputMax)
		item.OutputMin, item.OutputMax = reportRatText(outputMin), reportRatText(outputMax)
		models = append(models, item)
	}
	sort.SliceStable(models, func(i, j int) bool {
		if models[i].Raises != models[j].Raises {
			return models[i].Raises > models[j].Raises
		}
		if models[i].Rows != models[j].Rows {
			return models[i].Rows > models[j].Rows
		}
		return models[i].Model < models[j].Model
	})
	report.Models = models

	totals.Models, totals.Upstreams = len(byModel), len(items)
	report.Totals = totals
	return report, nil
}

// pricingRecordView 把一条已对账行映射为逐行单价明细（docs/plan-m2.md §4.3）。
func pricingRecordView(row *reportRow, loc *time.Location) domain.PricingRecord {
	rec := domain.PricingRecord{
		RequestID: row.RequestID, Sequence: row.Sequence, Day: row.Day,
		StartedAt: reportTimeTextPtr(reportParseTime(row.StartedAtRaw), loc),
		Model:     row.Model,
		SiteID:    row.SiteID, SiteName: row.siteLabel,
		AccountID: row.AccountID, AccountName: row.accountLabel,
		TokenID: row.TokenID, TokenName: row.tokenLabel,
		KeyID:       row.KeyID,
		InputTokens: reportInt64(row.Tokens[0]), OutputTokens: reportInt64(row.Tokens[1]),
		CacheReadTokens: reportInt64(row.Tokens[2]), CacheCreationTokens: reportInt64(row.Tokens[3]),
		ImageInputTokens: row.Image[0], ImageOutputTokens: row.Image[1],
		InputCostUSD:         reportRawAmount(row.Billing.InputCostUSD),
		OutputCostUSD:        reportRawAmount(row.Billing.OutputCostUSD),
		CacheReadCostUSD:     reportRawAmount(row.Billing.CacheReadCostUSD),
		CacheCreationCostUSD: reportRawAmount(row.Billing.CacheCreationCostUSD),
		RateMultiplier:       reportRawAmount(row.Billing.RateMultiplier),
		ActualCostUSD:        reportRawAmount(row.Billing.ActualCostUSD),
		ListedCostUSD:        reportRawAmount(row.Billing.ListedCostUSD),
		CostCheck:            row.Billing.CostCheck,
		CostSource:           row.Billing.CostSource,
		LongContext:          row.longContext(),
		ServiceTier:          row.Billing.ServiceTier,
		BillingMode:          row.Billing.BillingMode,
	}
	prices := [pricingClassCount]*big.Rat{}
	for class := 0; class < pricingClassCount; class++ {
		prices[class] = reportUnitPrice(row.Costs[class], row.pricingTokens(class))
	}
	rec.InputPrice = reportRatText(prices[pricingClassInput])
	rec.OutputPrice = reportRatText(prices[pricingClassOutput])
	rec.CacheReadPrice = reportRatText(prices[pricingClassCacheRead])
	rec.CacheCreationPrice = reportRatText(prices[pricingClassCacheCreation])
	if row.Rate != nil {
		if prices[pricingClassInput] != nil {
			rec.EffectiveInputPrice = reportRatText(new(big.Rat).Mul(prices[pricingClassInput], row.Rate))
		}
		if prices[pricingClassOutput] != nil {
			rec.EffectiveOutputPrice = reportRatText(new(big.Rat).Mul(prices[pricingClassOutput], row.Rate))
		}
	}
	return rec
}

// PricingRecords 返回窗口内已对账行的逐行单价（分页，FR-BILL-028）。
// 排序：started_at DESC, request_id DESC, sequence DESC。
func (s *Store) PricingRecords(ctx context.Context, f ReportFilter, now time.Time, loc *time.Location, page, pageSize int) (domain.PricingRecordPage, error) {
	out := domain.PricingRecordPage{Items: []domain.PricingRecord{}, Page: page, PageSize: pageSize}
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
	matched := make([]*reportRow, 0, len(rows))
	for _, row := range rows {
		if row.Status == domain.BillingStatusMatched {
			matched = append(matched, row)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if at, bt := reportParseTime(a.StartedAtRaw), reportParseTime(b.StartedAtRaw); !at.Equal(bt) {
			return at.After(bt)
		}
		if a.RequestID != b.RequestID {
			return a.RequestID > b.RequestID
		}
		return a.Sequence > b.Sequence
	})
	out.Total = len(matched)
	start := (page - 1) * pageSize
	if start >= len(matched) {
		return out, nil
	}
	end := start + pageSize
	if end > len(matched) {
		end = len(matched)
	}
	for _, row := range matched[start:end] {
		out.Items = append(out.Items, pricingRecordView(row, loc))
	}
	return out, nil
}

// pricingDayClassAcc 是一天某一类的累计。
type pricingDayClassAcc struct {
	tokens             int64
	cost               *big.Rat
	minPrice, maxPrice *big.Rat
}

// pricingDayAcc 是一天的价格趋势累计。
type pricingDayAcc struct {
	rows             int
	classes          [pricingClassCount]pricingDayClassAcc
	rateMin, rateMax *big.Rat
	longContextRows  int
}

// PricingSeries 返回某模型按日与按档位的单价（FR-BILL-027）。model 必填：
// 跨模型的价格折线没有可比性。
func (s *Store) PricingSeries(ctx context.Context, f ReportFilter, now time.Time, loc *time.Location) (domain.PricingSeries, error) {
	loc = reportLocation(loc)
	if strings.TrimSpace(f.Model) == "" {
		return domain.PricingSeries{}, fmt.Errorf("%w: 价格趋势必须指定 model", ErrReportInvalidFilter)
	}
	f, err := f.Normalize(now, loc)
	if err != nil {
		return domain.PricingSeries{}, err
	}
	if err := s.canonicalReportFilter(ctx, &f); err != nil {
		return domain.PricingSeries{}, err
	}
	rows, err := s.reportLoadRows(ctx, f)
	if err != nil {
		return domain.PricingSeries{}, err
	}
	series := domain.PricingSeries{
		Model: f.Model, Window: reportWindow(f, loc),
		Days: []domain.PricingDay{}, Levels: []domain.PricingLevel{},
		GeneratedAt: reportGeneratedAt(now, loc),
	}

	dayList, err := reportDayList(f, loc)
	if err != nil {
		return series, err
	}
	days := make(map[string]*pricingDayAcc, len(dayList))
	for _, key := range dayList {
		days[key] = &pricingDayAcc{}
	}
	samples := [pricingClassCount][]*priceSample{}
	seq := 0
	for _, row := range rows {
		if row.Status != domain.BillingStatusMatched {
			continue
		}
		at := pricingRowMoment(row, loc)
		day := days[row.Day]
		if day == nil {
			day = &pricingDayAcc{}
			days[row.Day] = day
		}
		day.rows++
		if row.longContext() {
			day.longContextRows++
		}
		if row.Rate != nil {
			if day.rateMin == nil || row.Rate.Cmp(day.rateMin) < 0 {
				day.rateMin = row.Rate
			}
			if day.rateMax == nil || row.Rate.Cmp(day.rateMax) > 0 {
				day.rateMax = row.Rate
			}
		}
		for class := 0; class < pricingClassCount; class++ {
			tokens := row.pricingTokens(class)
			cost := row.Costs[class]
			price := reportUnitPrice(cost, tokens)
			if price == nil {
				continue
			}
			samples[class] = append(samples[class], &priceSample{
				price: price, at: at, seq: seq, tokens: tokens, cost: cost, rate: row.Rate, long: row.longContext(),
			})
			acc := &day.classes[class]
			acc.tokens += tokens
			acc.cost = reportAddRat(acc.cost, cost)
			if acc.minPrice == nil || price.Cmp(acc.minPrice) < 0 {
				acc.minPrice = price
			}
			if acc.maxPrice == nil || price.Cmp(acc.maxPrice) > 0 {
				acc.maxPrice = price
			}
		}
		seq++
	}

	for _, key := range dayList {
		acc := days[key]
		item := domain.PricingDay{
			Day: key, Rows: acc.rows,
			RateMin: reportRatText(acc.rateMin), RateMax: reportRatText(acc.rateMax),
			LongContextRows: acc.longContextRows,
		}
		classes := [pricingClassCount]domain.PricingDayClass{}
		for class := 0; class < pricingClassCount; class++ {
			ca := &acc.classes[class]
			if ca.cost == nil || ca.tokens <= 0 {
				// 无已对账（或无可算单价）行：tokens=0、金额/单价 null，不伪造 0 单价。
				classes[class] = domain.PricingDayClass{Tokens: 0}
				continue
			}
			classes[class] = domain.PricingDayClass{
				Tokens:   ca.tokens,
				CostUSD:  reportRatText(ca.cost),
				Weighted: reportRatText(reportUnitPrice(ca.cost, ca.tokens)),
				Min:      reportRatText(ca.minPrice), Max: reportRatText(ca.maxPrice),
			}
		}
		item.Input, item.Output = classes[pricingClassInput], classes[pricingClassOutput]
		item.CacheRead, item.CacheCreation = classes[pricingClassCacheRead], classes[pricingClassCacheCreation]
		series.Days = append(series.Days, item)
	}

	for class := 0; class < pricingClassCount; class++ {
		levels := buildPriceLevels(samples[class])
		sort.SliceStable(levels, func(i, j int) bool {
			if !levels[i].firstAt.Equal(levels[j].firstAt) {
				return levels[i].firstAt.Before(levels[j].firstAt)
			}
			if levels[i].minPrice != nil && levels[j].minPrice != nil {
				return levels[i].minPrice.Cmp(levels[j].minPrice) < 0
			}
			return false
		})
		for i := range levels {
			l := &levels[i]
			series.Levels = append(series.Levels, domain.PricingLevel{
				Class: pricingClassNames[class],
				Price: reportRatText(l.price()), Effective: reportRatText(l.effectivePrice()),
				Min: reportRatText(l.minPrice), Max: reportRatText(l.maxPrice),
				Rows: l.rows, Tokens: l.tokens,
				FirstAt: reportTimeText(l.firstAt, loc), LastAt: reportTimeText(l.lastAt, loc),
				MinTokens: l.smallest, MaxTokens: l.largest, LongContextRows: l.longContext,
			})
		}
	}
	return series, nil
}
