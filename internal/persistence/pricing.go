package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
)

// Pricing audit reads only reconciled provider rows (billing_pending, status
// "matched") and derives what each upstream charged per token class. It never
// calls a provider and never estimates a missing amount: a row without the
// provider's own per-class cost has no unit price, and is counted as unpriced
// instead of being priced from a local table.
//
// The arithmetic is the provider's own usage page arithmetic:
//
//	unit price (USD per million tokens) = class cost / tokens that cost pays for × 1e6
//
// Input and output divide by text tokens (the class total minus its image
// share), because the provider prices image tokens separately; cache classes
// divide by their own tokens. The price is the one before the row's rate
// multiplier; the multiplier is reported next to it, and the effective price is
// the product of the two.

// Two per-row prices are the same price when they are closer than this. A
// provider prints each cost component with a fixed number of decimals, so one
// row's price carries a rounding residue orders of magnitude below any real
// price move; anything further apart is a different price level.
var (
	pricingRelTolerance = big.NewRat(1, 1000)  // 0.1 %
	pricingAbsTolerance = big.NewRat(1, 10000) // $0.0001 per million tokens
	pricingMillion      = big.NewRat(1000000, 1)
	pricingOne          = big.NewRat(1, 1)
)

const (
	pricingRelToleranceFloat = 0.001
	pricingAbsToleranceFloat = 0.0001
)

// Token classes in the order they are reported.
const (
	pricingInput = iota
	pricingOutput
	pricingCacheRead
	pricingCacheCreation
	pricingClassCount
)

var pricingClassNames = [pricingClassCount]string{
	domain.PricingClassInput, domain.PricingClassOutput, domain.PricingClassCacheRead, domain.PricingClassCacheCreation,
}

// pricingSelect keeps the provider's own JSON as the only source of every
// amount and token count. Names fall back to the attempt snapshot so a row of a
// deleted account still says which upstream produced it.
const pricingSelect = `SELECT p.day,p.model,p.account_id,p.site_id,
 COALESCE(a.token_id,0),COALESCE(r.key_id,0),
 p.status,
 COALESCE(json_extract(p.billing,'$.costSource'),''),
 COALESCE(json_extract(p.billing,'$.actualCostUsd'),json_extract(p.billing,'$.ActualCostUSD')),
 COALESCE(json_extract(p.billing,'$.listedCostUsd'),json_extract(p.billing,'$.ListedCostUSD')),
 COALESCE(json_extract(p.billing,'$.inputCostUsd'),json_extract(p.billing,'$.InputCostUSD')),
 COALESCE(json_extract(p.billing,'$.outputCostUsd'),json_extract(p.billing,'$.OutputCostUSD')),
 COALESCE(json_extract(p.billing,'$.cacheReadCostUsd'),json_extract(p.billing,'$.CacheReadCostUSD')),
 COALESCE(json_extract(p.billing,'$.cacheCreationCostUsd'),json_extract(p.billing,'$.CacheCreationCostUSD')),
 COALESCE(json_extract(p.billing,'$.rateMultiplier'),json_extract(p.billing,'$.RateMultiplier')),
 COALESCE(json_extract(p.billing,'$.costCheck'),''),
 COALESCE(json_extract(p.billing,'$.input'),json_extract(p.billing,'$.Input')),
 COALESCE(json_extract(p.billing,'$.output'),json_extract(p.billing,'$.Output')),
 COALESCE(json_extract(p.billing,'$.cacheRead'),json_extract(p.billing,'$.CacheRead')),
 COALESCE(json_extract(p.billing,'$.cacheCreation'),json_extract(p.billing,'$.CacheCreation')),
 COALESCE(json_extract(p.billing,'$.imageInput'),json_extract(p.billing,'$.ImageInput')),
 COALESCE(json_extract(p.billing,'$.imageOutput'),json_extract(p.billing,'$.ImageOutput')),
 COALESCE(json_extract(p.billing,'$.serviceTier'),''),
 COALESCE(json_extract(p.billing,'$.billingMode'),''),
 COALESCE(json_extract(p.billing,'$.longContext'),0),
 COALESCE(json_extract(p.billing,'$.matchedAt'),''),
 COALESCE(r.started_at,''),
 p.request_id,p.sequence,
 COALESCE(NULLIF(s.name,''),json_extract(a.data,'$.siteName'),''),
 COALESCE(NULLIF(ac.name,''),json_extract(a.data,'$.accountName'),''),
 COALESCE(t.name,''),
 COALESCE(json_extract(k.policy,'$.name'),'')
 FROM billing_pending p
 LEFT JOIN proxy_requests r ON r.id=p.request_id
 LEFT JOIN proxy_attempts a ON a.request_id=p.request_id AND a.sequence=p.sequence
 LEFT JOIN sites s ON s.id=p.site_id
 LEFT JOIN accounts ac ON ac.id=p.account_id
 LEFT JOIN account_tokens t ON t.id=a.token_id
 LEFT JOIN downstream_keys k ON k.id=r.key_id
 WHERE `

const pricingMatched = "p.status='matched'"

type pricingRow struct {
	day, model, status, costSource, costCheck string
	occurredRaw, matchedAt, occurredAt        string
	// at orders rows in time: when the upstream call happened, else when it was
	// matched, else the start of its business day.
	at                                        int64
	siteID, accountID, tokenID, keyID         int64
	siteName, accountName, tokenName, keyName string
	requestID                                 string
	sequence                                  int
	actual, listed, rate                      *big.Rat
	// tokens is what the provider reported, text the share a class cost pays for
	// (image tokens are priced separately by the provider).
	tokens [pricingClassCount]*int64
	text   [pricingClassCount]int64
	cost   [pricingClassCount]*big.Rat
	// image is the image share of input / output.
	image       [2]*int64
	longContext bool
	serviceTier string
	billingMode string
}

func scanPricingRow(scan func(...any) error) (pricingRow, error) {
	var row pricingRow
	var actual, listed, rate any
	var costs [pricingClassCount]any
	var tokens [pricingClassCount]any
	var imageInput, imageOutput, longContext any
	err := scan(&row.day, &row.model, &row.accountID, &row.siteID, &row.tokenID, &row.keyID,
		&row.status, &row.costSource, &actual, &listed,
		&costs[pricingInput], &costs[pricingOutput], &costs[pricingCacheRead], &costs[pricingCacheCreation], &rate, &row.costCheck,
		&tokens[pricingInput], &tokens[pricingOutput], &tokens[pricingCacheRead], &tokens[pricingCacheCreation],
		&imageInput, &imageOutput, &row.serviceTier, &row.billingMode, &longContext,
		&row.matchedAt, &row.occurredRaw, &row.requestID, &row.sequence,
		&row.siteName, &row.accountName, &row.tokenName, &row.keyName)
	if err != nil {
		return row, err
	}
	row.actual, row.listed, row.rate = decimalFrom(actual), decimalFrom(listed), decimalFrom(rate)
	row.image = [2]*int64{countFrom(imageInput), countFrom(imageOutput)}
	for i := 0; i < pricingClassCount; i++ {
		row.tokens[i] = countFrom(tokens[i])
		row.cost[i] = decimalFrom(costs[i])
	}
	// The provider's usage page divides input and output costs by text tokens.
	row.text[pricingInput] = textTokens(row.tokens[pricingInput], row.image[0])
	row.text[pricingOutput] = textTokens(row.tokens[pricingOutput], row.image[1])
	row.text[pricingCacheRead] = intValue(row.tokens[pricingCacheRead])
	row.text[pricingCacheCreation] = intValue(row.tokens[pricingCacheCreation])
	switch v := longContext.(type) {
	case int64:
		row.longContext = v != 0
	case float64:
		row.longContext = v != 0
	case bool:
		row.longContext = v
	}
	row.at, row.occurredAt = row.moment()
	return row, nil
}

// moment resolves the row's place in time. An upstream call time is preferred;
// a row that only knows when it was matched falls back to that, and a row that
// knows neither to the start of its business day.
func (r pricingRow) moment() (int64, string) {
	for _, raw := range []string{r.occurredRaw, r.matchedAt} {
		if at, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return at.Unix(), bizclock.Stamp(at)
		}
	}
	if at, err := bizclock.ParseDayKey(r.day); err == nil {
		return at.Unix(), bizclock.Stamp(at)
	}
	return 0, ""
}

func textTokens(total, image *int64) int64 {
	if total == nil || *total <= 0 {
		return 0
	}
	if image == nil || *image <= 0 {
		return *total
	}
	if *image >= *total {
		return 0
	}
	return *total - *image
}

// classPrice is the row's unit price for one class, nil when the provider did
// not publish both the cost and the tokens that cost pays for.
func (r pricingRow) classPrice(class int) *big.Rat {
	return unitPrice(r.cost[class], r.text[class])
}

func unitPrice(cost *big.Rat, tokens int64) *big.Rat {
	if cost == nil || tokens <= 0 {
		return nil
	}
	return new(big.Rat).Quo(new(big.Rat).Mul(cost, pricingMillion), new(big.Rat).SetInt64(tokens))
}

func (r pricingRow) priced() bool {
	for class := 0; class < pricingClassCount; class++ {
		if r.classPrice(class) != nil {
			return true
		}
	}
	return false
}

// priceText renders a unit price: twelve decimals, trailing zeros removed. It
// never rounds a price into a zero.
func priceText(v *big.Rat) *string { return fixedText(v, 12) }

// ratioText renders a ratio (current over baseline, observed over configured)
// with six decimals.
func ratioText(v *big.Rat) *string { return fixedText(v, 6) }

func fixedText(v *big.Rat, digits int) *string {
	if v == nil {
		return nil
	}
	text := v.FloatString(digits)
	for len(text) > 0 && text[len(text)-1] == '0' {
		text = text[:len(text)-1]
	}
	if len(text) > 0 && text[len(text)-1] == '.' {
		text = text[:len(text)-1]
	}
	if text == "" || text == "-0" {
		text = "0"
	}
	return &text
}

// parseRat reads a rendered decimal back for comparisons. A nil or unreadable
// text is zero, which every caller treats as "no ratio".
func parseRat(text *string) *big.Rat {
	if text == nil {
		return new(big.Rat)
	}
	out, ok := new(big.Rat).SetString(*text)
	if !ok {
		return new(big.Rat)
	}
	return out
}

// samePrice reports whether two unit prices are one price level.
func samePrice(a, b *big.Rat) bool {
	if a == nil || b == nil {
		return false
	}
	diff := new(big.Rat).Abs(new(big.Rat).Sub(a, b))
	scale := new(big.Rat).Abs(a)
	if other := new(big.Rat).Abs(b); other.Cmp(scale) > 0 {
		scale = other
	}
	limit := new(big.Rat).Mul(scale, pricingRelTolerance)
	if limit.Cmp(pricingAbsTolerance) < 0 {
		limit = pricingAbsTolerance
	}
	return diff.Cmp(limit) <= 0
}

// samePriceFloat is samePrice on the float approximations used to order rows.
// Clustering only decides which rows belong together; every reported number is
// recomputed exactly from the rows of a level.
func samePriceFloat(a, b float64) bool {
	scale := math.Max(math.Abs(a), math.Abs(b))
	limit := math.Max(pricingRelToleranceFloat*scale, pricingAbsToleranceFloat)
	return math.Abs(a-b) <= limit
}

func ratio(a, b *big.Rat) *big.Rat {
	if a == nil || b == nil || b.Sign() == 0 {
		return nil
	}
	return new(big.Rat).Quo(a, b)
}

func mulRat(a, b *big.Rat) *big.Rat {
	if a == nil || b == nil {
		return nil
	}
	return new(big.Rat).Mul(a, b)
}

// aboveOne reports a ratio that is a real increase, not rounding.
func aboveOne(v *big.Rat) bool {
	return v != nil && v.Cmp(pricingOne) > 0 && !samePrice(v, pricingOne)
}

// priceSample is one row's contribution to one class.
type priceSample struct {
	f      float64
	at     int64
	tokens int64
	cost   *big.Rat
	rate   *big.Rat
	long   bool
}

// pricingLevel is one distinct unit price of one class.
type pricingLevel struct {
	rows   int
	tokens int64
	cost   *big.Rat
	// effective is Σ cost × rate; it is only a price when every row of the level
	// published a multiplier.
	effective   *big.Rat
	rateMissing bool
	minCost     *big.Rat
	minTokens   int64
	maxCost     *big.Rat
	maxTokens   int64
	firstAt     int64
	lastAt      int64
	smallest    int64
	largest     int64
	longContext int
}

func (l *pricingLevel) add(s priceSample) {
	l.rows++
	l.tokens += s.tokens
	l.cost = addRat(l.cost, s.cost)
	if s.rate == nil {
		l.rateMissing = true
	} else {
		l.effective = addRat(l.effective, new(big.Rat).Mul(s.cost, s.rate))
	}
	if l.rows == 1 {
		l.minCost, l.minTokens, l.maxCost, l.maxTokens = s.cost, s.tokens, s.cost, s.tokens
		l.firstAt, l.lastAt, l.smallest, l.largest = s.at, s.at, s.tokens, s.tokens
	} else {
		if s.f < levelFloat(l.minCost, l.minTokens) {
			l.minCost, l.minTokens = s.cost, s.tokens
		}
		if s.f > levelFloat(l.maxCost, l.maxTokens) {
			l.maxCost, l.maxTokens = s.cost, s.tokens
		}
		if s.at < l.firstAt {
			l.firstAt = s.at
		}
		if s.at > l.lastAt {
			l.lastAt = s.at
		}
		if s.tokens < l.smallest {
			l.smallest = s.tokens
		}
		if s.tokens > l.largest {
			l.largest = s.tokens
		}
	}
	if s.long {
		l.longContext++
	}
}

func levelFloat(cost *big.Rat, tokens int64) float64 {
	price := unitPrice(cost, tokens)
	if price == nil {
		return 0
	}
	out, _ := price.Float64()
	return out
}

func (l pricingLevel) weighted() *big.Rat { return unitPrice(l.cost, l.tokens) }

func (l pricingLevel) min() *big.Rat { return unitPrice(l.minCost, l.minTokens) }

func (l pricingLevel) max() *big.Rat { return unitPrice(l.maxCost, l.maxTokens) }

func (l pricingLevel) effectivePrice() *big.Rat {
	if l.rateMissing {
		return nil
	}
	return unitPrice(l.effective, l.tokens)
}

// buildLevels groups rows into price levels by single linkage on the ordered
// per-row prices: a gap wider than the tolerance starts a new level.
func buildLevels(samples []priceSample) []pricingLevel {
	if len(samples) == 0 {
		return nil
	}
	sort.SliceStable(samples, func(i, j int) bool { return samples[i].f < samples[j].f })
	levels := make([]pricingLevel, 0, 4)
	previous := samples[0].f
	for i, s := range samples {
		if i == 0 || !samePriceFloat(previous, s.f) {
			levels = append(levels, pricingLevel{})
		}
		levels[len(levels)-1].add(s)
		previous = s.f
	}
	return levels
}

// pricingEdgeRows is how many of the first and of the last rows decide which
// level a class started and ended on.
const pricingEdgeRows = 5

// pickLevels returns the level a class started on and the level it ended on.
//
// Both are read from the rows at the edges of the window rather than from the
// single first and last row: a price switch is rarely clean to the second (a
// request that started under the old price can be logged after the first
// new-price row), and "the level of the very last row" would then report the old
// price as the one still in use. The majority of the first / last few rows is
// stable against such a straggler, while two prices that keep alternating still
// produce two different edges, which is what makes them concurrent.
func pickLevels(levels []pricingLevel, samples []priceSample) (baseline, current int) {
	if len(levels) < 2 || len(samples) == 0 {
		return 0, 0
	}
	ordered := make([]priceSample, len(samples))
	copy(ordered, samples)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].at < ordered[j].at })
	edge := pricingEdgeRows
	if edge > len(ordered) {
		edge = len(ordered)
	}
	weighted := make([]float64, len(levels))
	for i := range levels {
		weighted[i], _ = levels[i].weighted().Float64()
	}
	nearest := func(f float64) int {
		best := 0
		for i := range levels {
			if math.Abs(f-weighted[i]) < math.Abs(f-weighted[best]) {
				best = i
			}
		}
		return best
	}
	head, tail := make([]int, len(levels)), make([]int, len(levels))
	for i, s := range ordered {
		if i < edge {
			head[nearest(s.f)]++
		}
		if i >= len(ordered)-edge {
			tail[nearest(s.f)]++
		}
	}
	for i := range levels {
		if head[i] > head[baseline] || head[i] == head[baseline] && levels[i].firstAt < levels[baseline].firstAt {
			baseline = i
		}
		if tail[i] > tail[current] || tail[i] == tail[current] && levels[i].firstAt > levels[current].firstAt {
			current = i
		}
	}
	return baseline, current
}

// levelCurrent is the price of the level still in use at the end of the window.
func levelCurrent(levels []pricingLevel, samples []priceSample) *big.Rat {
	if len(levels) == 0 {
		return nil
	}
	_, current := pickLevels(levels, samples)
	return levels[current].weighted()
}

// classView turns the levels of one class into what the page shows. The samples
// are the rows the levels were built from; they are needed to tell a replaced
// price from two prices that are merely in use at the same time.
func classView(levels []pricingLevel, samples []priceSample) domain.PricingClass {
	view := domain.PricingClass{Levels: len(levels), Direction: domain.PricingDirectionFlat}
	if len(levels) == 0 {
		return view
	}
	var cost, lowest, highest *big.Rat
	for i := range levels {
		l := &levels[i]
		view.Rows += l.rows
		view.Tokens += l.tokens
		cost = addRat(cost, l.cost)
		if lowest == nil || l.min().Cmp(lowest) < 0 {
			lowest = l.min()
		}
		if highest == nil || l.max().Cmp(highest) > 0 {
			highest = l.max()
		}
	}
	view.CostUSD, view.Weighted = priceText(cost), priceText(unitPrice(cost, view.Tokens))
	view.Min, view.Max = priceText(lowest), priceText(highest)

	baseline, current := pickLevels(levels, samples)
	from, to := &levels[baseline], &levels[current]
	view.Baseline, view.Current = priceText(from.weighted()), priceText(to.weighted())
	view.BaselineAt, view.CurrentAt = bizclock.Stamp(time.Unix(from.firstAt, 0)), bizclock.Stamp(time.Unix(to.lastAt, 0))
	view.CurrentEffective = priceText(to.effectivePrice())
	view.Change = ratioText(ratio(to.weighted(), from.weighted()))
	if len(levels) > 1 {
		switch {
		case baseline == current:
			// The level that appeared first is still the one in use: the other
			// levels coexist with it instead of replacing it.
			view.Direction = domain.PricingDirectionMixed
		case samePrice(from.weighted(), to.weighted()):
			view.Direction = domain.PricingDirectionFlat
		case longContextTier(from, to):
			// The provider itself billed the new level at its long-context tier:
			// the old price did not stop because the price moved.
			view.Direction = domain.PricingDirectionTiered
		case replacedPrice(from, to, samples):
			if to.weighted().Cmp(from.weighted()) > 0 {
				view.Direction = domain.PricingDirectionUp
			} else {
				view.Direction = domain.PricingDirectionDown
			}
		case from.largest < to.smallest || to.largest < from.smallest:
			// Both prices are in use, on requests of clearly different sizes.
			view.Direction = domain.PricingDirectionTiered
		default:
			view.Direction = domain.PricingDirectionMixed
		}
	}
	return view
}

// longContextTier reports a new level the provider itself marked as long-context
// billing while the old one was not. That is the provider's own explanation for
// the higher price, so it outranks the fact that the old price stopped being used.
func longContextTier(from, to *pricingLevel) bool {
	return to.longContext*5 >= to.rows*4 && from.longContext*5 < from.rows*4
}

// replacedPrice reports that the old price stopped being used once the new one
// appeared. A price switch is rarely clean to the second: a request that started
// under the old price can be logged after the first new-price row. Those
// stragglers must not turn a real price move into "two prices in use", so they
// are tolerated while they stay within 5% of the old price's rows. Two prices
// that keep alternating (peak and off-peak hours, a tier that stays in use) fail
// this test and are reported as concurrent levels instead.
func replacedPrice(from, to *pricingLevel, samples []priceSample) bool {
	if from.lastAt < to.firstAt {
		return true
	}
	oldPrice, _ := from.weighted().Float64()
	stragglers := 0
	for _, s := range samples {
		if s.at >= to.firstAt && samePriceFloat(s.f, oldPrice) {
			stragglers++
		}
	}
	return stragglers*20 <= from.rows
}

func levelView(class string, l pricingLevel) domain.PricingLevel {
	return domain.PricingLevel{
		Class: class, Price: priceText(l.weighted()), Min: priceText(l.min()), Max: priceText(l.max()),
		Effective: priceText(l.effectivePrice()), CostUSD: priceText(l.cost),
		Rows: l.rows, Tokens: l.tokens,
		FirstAt: bizclock.Stamp(time.Unix(l.firstAt, 0)), LastAt: bizclock.Stamp(time.Unix(l.lastAt, 0)),
		MinTokens: l.smallest, MaxTokens: l.largest, LongContext: l.longContext,
	}
}

type pricingGroupKey struct {
	model                      string
	siteID, accountID, tokenID int64
}

type pricingGroup struct {
	key                              pricingGroupKey
	siteName, accountName, tokenName string
	rows                             int
	firstAt, lastAt                  int64
	samples                          [pricingClassCount][]priceSample
	rateMin, rateMax, rateLast       *big.Rat
	rateAt                           int64
	rateSeen                         bool
}

func (g *pricingGroup) add(row pricingRow) {
	g.rows++
	if g.rows == 1 {
		g.firstAt, g.lastAt = row.at, row.at
	}
	if g.siteName == "" {
		g.siteName = row.siteName
	}
	if g.accountName == "" {
		g.accountName = row.accountName
	}
	if g.tokenName == "" {
		g.tokenName = row.tokenName
	}
	if row.at < g.firstAt {
		g.firstAt = row.at
	}
	if row.at > g.lastAt {
		g.lastAt = row.at
	}
	for class := 0; class < pricingClassCount; class++ {
		price := row.classPrice(class)
		if price == nil {
			continue
		}
		f, _ := price.Float64()
		g.samples[class] = append(g.samples[class], priceSample{f: f, at: row.at, tokens: row.text[class], cost: row.cost[class], rate: row.rate, long: row.longContext})
	}
	if row.rate == nil {
		return
	}
	if !g.rateSeen || row.rate.Cmp(g.rateMin) < 0 {
		g.rateMin = row.rate
	}
	if !g.rateSeen || row.rate.Cmp(g.rateMax) > 0 {
		g.rateMax = row.rate
	}
	if !g.rateSeen || row.at >= g.rateAt {
		g.rateLast, g.rateAt = row.rate, row.at
	}
	g.rateSeen = true
}

func (g *pricingGroup) rateView() domain.PricingRate {
	if !g.rateSeen {
		return domain.PricingRate{}
	}
	return domain.PricingRate{
		Min: ratioText(g.rateMin), Max: ratioText(g.rateMax), Current: ratioText(g.rateLast),
		Changed: g.rateMin.Cmp(g.rateMax) != 0,
	}
}

func (g *pricingGroup) label() string {
	return upstreamLabel(g.key.siteID, g.key.accountID, g.key.tokenID, g.siteName, g.accountName, g.tokenName)
}

func upstreamLabel(siteID, accountID, tokenID int64, siteName, accountName, tokenName string) string {
	if siteName == "" {
		siteName = fmt.Sprintf("站点 #%d", siteID)
	}
	if accountName == "" {
		accountName = fmt.Sprintf("账号 #%d", accountID)
	}
	if tokenName == "" {
		tokenName = fmt.Sprintf("上游 Key #%d", tokenID)
	}
	return siteName + " / " + accountName + " / " + tokenName
}

func pricingWindow(f ConsumptionFilter) domain.PricingWindow {
	start, _ := bizclock.ParseDayKey(f.Start)
	end, _ := bizclock.ParseDayKey(f.End)
	return domain.PricingWindow{Start: f.Start, End: f.End, Days: daysInclusive(start, end), TimeZone: bizclock.Name()}
}

// pricingUpstreamRow is one (model × site × account × upstream key) while the
// report is assembled: the API row plus what sorting and cross-upstream
// comparison need.
type pricingUpstreamRow struct {
	item     domain.PricingUpstream
	key      pricingGroupKey
	label    string
	views    [pricingClassCount]domain.PricingClass
	levels   [pricingClassCount][]pricingLevel
	current  [pricingClassCount]*big.Rat
	severity int
	raise    *big.Rat
	flagged  map[string]bool
}

func (u *pricingUpstreamRow) flag(name string) {
	if u.flagged[name] {
		return
	}
	u.flagged[name] = true
	u.item.Flags = append(u.item.Flags, name)
}

// pricingFlagOrder is the order flags appear in; the page renders them as tags.
var pricingFlagOrder = []string{"raised", "lowered", "tiered", "mixed", "above_peers", "above_configured", "rate_changed"}

func (u *pricingUpstreamRow) sortFlags() {
	order := map[string]int{}
	for i, name := range pricingFlagOrder {
		order[name] = i
	}
	sort.SliceStable(u.item.Flags, func(i, j int) bool { return order[u.item.Flags[i]] < order[u.item.Flags[j]] })
}

// buildUpstreamRow turns one group's rows into its API row, flags and price
// moves. It is called as soon as the group is complete, so the per-row samples
// of a group are released before the next one is read.
func buildUpstreamRow(group *pricingGroup, configured map[configuredKey][]domain.ChannelGatewaySettings, now time.Time) (*pricingUpstreamRow, []domain.PricingChange) {
	key := group.key
	entry := &pricingUpstreamRow{
		key: key, label: group.label(), flagged: map[string]bool{}, severity: 4,
		item: domain.PricingUpstream{
			Model: key.model, SiteID: key.siteID, AccountID: key.accountID, TokenID: key.tokenID,
			SiteName: group.siteName, AccountName: group.accountName, TokenName: group.tokenName,
			Rows: group.rows, FirstAt: bizclock.Stamp(time.Unix(group.firstAt, 0)), LastAt: bizclock.Stamp(time.Unix(group.lastAt, 0)),
			Rate: group.rateView(), Flags: []string{},
		},
	}
	changes := []domain.PricingChange{}
	for class := 0; class < pricingClassCount; class++ {
		entry.levels[class] = buildLevels(group.samples[class])
		entry.views[class] = classView(entry.levels[class], group.samples[class])
		entry.current[class] = levelCurrent(entry.levels[class], group.samples[class])
	}
	entry.item.Input, entry.item.Output = entry.views[pricingInput], entry.views[pricingOutput]
	entry.item.CacheRead, entry.item.CacheCreation = entry.views[pricingCacheRead], entry.views[pricingCacheCreation]
	for class := 0; class < pricingClassCount; class++ {
		switch entry.views[class].Direction {
		case domain.PricingDirectionUp:
			entry.flag("raised")
			entry.severity = 0
			if change := parseRat(entry.views[class].Change); entry.raise == nil || change.Cmp(entry.raise) > 0 {
				entry.raise = change
			}
			changes = append(changes, changeView(group, class, entry.levels[class], group.samples[class]))
		case domain.PricingDirectionDown:
			entry.flag("lowered")
			if entry.severity > 2 {
				entry.severity = 2
			}
			changes = append(changes, changeView(group, class, entry.levels[class], group.samples[class]))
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
		entry.item.Configured = configuredView(configured[configuredKey{tokenID: key.tokenID, model: key.model}], entry.views, now)
		if entry.item.Configured != nil && (aboveOne(parseRat(entry.item.Configured.InputRatio)) || aboveOne(parseRat(entry.item.Configured.OutputRatio))) {
			entry.flag("above_configured")
		}
	}
	if entry.item.Rate.Changed {
		entry.flag("rate_changed")
	}
	return entry, changes
}

// PricingReport aggregates the reconciled provider rows of a window into one
// row per (model × site × account × upstream key), the price levels behind it and
// the price moves between them.
//
// Rows arrive grouped by upstream (the query orders them that way), so only one
// group's per-row samples are in memory at a time: a 31-day window can hold
// millions of rows, and keeping every row of every group would make the page's
// memory grow with the whole ledger.
func (s *Store) PricingReport(ctx context.Context, f ConsumptionFilter, now time.Time) (domain.PricingReport, error) {
	report := domain.PricingReport{
		Changes: []domain.PricingChange{}, Upstreams: []domain.PricingUpstream{}, Models: []domain.PricingModel{},
		GeneratedAt: bizclock.Stamp(now),
	}
	f, _, err := f.Normalize(now)
	if err != nil {
		return report, err
	}
	report.Window = pricingWindow(f)
	// The store has a single connection: everything else must be read before the
	// row cursor is opened.
	configured, err := s.configuredPrices(ctx)
	if err != nil {
		return report, err
	}
	where, args := f.where()
	rows, err := s.DB.QueryContext(ctx, pricingSelect+where+` ORDER BY p.model,p.site_id,p.account_id,COALESCE(a.token_id,0)`, args...)
	if err != nil {
		return report, err
	}
	defer rows.Close()
	totals := domain.PricingTotals{}
	items := []*pricingUpstreamRow{}
	byModel := map[string][]*pricingUpstreamRow{}
	var current *pricingGroup
	flush := func() {
		if current == nil {
			return
		}
		entry, changes := buildUpstreamRow(current, configured, now)
		for class := 0; class < pricingClassCount; class++ {
			switch entry.views[class].Direction {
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
		current = nil
	}
	for rows.Next() {
		row, err := scanPricingRow(rows.Scan)
		if err != nil {
			return report, err
		}
		totals.Rows++
		switch row.status {
		case "matched":
			totals.Matched++
		case "pending":
			totals.Pending++
			continue
		case "not_applicable":
			totals.NotApplicable++
			continue
		default:
			totals.Unknown++
			continue
		}
		if !row.priced() {
			// A matched row without any per-class cost and token pair cannot
			// prove a price. It is counted, never priced from a local table.
			totals.Unpriced++
			continue
		}
		totals.Priced++
		key := pricingGroupKey{model: row.model, siteID: row.siteID, accountID: row.accountID, tokenID: row.tokenID}
		if current == nil || current.key != key {
			flush()
			current = &pricingGroup{key: key}
		}
		current.add(row)
	}
	flush()
	if err = rows.Err(); err != nil {
		return report, err
	}

	// Same model, different upstream: the cheapest current price is the reference.
	// It is a comparison, not a verdict: upstreams may legitimately sell the same
	// model at different prices, which is exactly what an operator has to see.
	for _, list := range byModel {
		for class, apply := range []func(*domain.PricingUpstream, *domain.PricingPeer){
			func(u *domain.PricingUpstream, p *domain.PricingPeer) { u.PeerInput = p },
			func(u *domain.PricingUpstream, p *domain.PricingPeer) { u.PeerOutput = p },
		} {
			class := class
			var lowest *big.Rat
			lowestLabel := ""
			known := 0
			for _, entry := range list {
				if entry.current[class] == nil {
					continue
				}
				known++
				if lowest == nil || entry.current[class].Cmp(lowest) < 0 {
					lowest, lowestLabel = entry.current[class], entry.label
				}
			}
			if known < 2 || lowest == nil {
				continue
			}
			for _, entry := range list {
				price := entry.current[class]
				if price == nil {
					continue
				}
				peer := &domain.PricingPeer{Lowest: priceText(lowest), LowestUpstream: lowestLabel, Ratio: ratioText(ratio(price, lowest))}
				peer.Above = aboveOne(parseRat(peer.Ratio))
				apply(&entry.item, peer)
			}
		}
	}
	for _, entry := range items {
		if (entry.item.PeerInput != nil && entry.item.PeerInput.Above) || (entry.item.PeerOutput != nil && entry.item.PeerOutput.Above) {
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
				left = pricingOne
			}
			if right == nil {
				right = pricingOne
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
	sort.SliceStable(report.Changes, func(i, j int) bool {
		a, b := report.Changes[i], report.Changes[j]
		if a.Direction != b.Direction {
			return a.Direction == domain.PricingDirectionUp
		}
		if c := parseRat(a.Ratio).Cmp(parseRat(b.Ratio)); c != 0 {
			if a.Direction == domain.PricingDirectionUp {
				return c > 0
			}
			return c < 0
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		return a.SiteID < b.SiteID
	})

	models := make([]string, 0, len(byModel))
	for model := range byModel {
		models = append(models, model)
	}
	sort.Strings(models)
	for _, model := range models {
		list := byModel[model]
		item := domain.PricingModel{Model: model, Upstreams: len(list)}
		var inputLowest, inputHighest, outputLowest, outputHighest *big.Rat
		for _, entry := range list {
			item.Rows += entry.item.Rows
			for class, pair := range []struct{ low, high **big.Rat }{{&inputLowest, &inputHighest}, {&outputLowest, &outputHighest}} {
				price := entry.current[class]
				if price == nil {
					continue
				}
				if *pair.low == nil || price.Cmp(*pair.low) < 0 {
					*pair.low = price
				}
				if *pair.high == nil || price.Cmp(*pair.high) > 0 {
					*pair.high = price
				}
			}
			for class := 0; class < pricingClassCount; class++ {
				if entry.views[class].Direction == domain.PricingDirectionUp {
					item.Raises++
				}
			}
		}
		item.InputLowest, item.InputHighest = priceText(inputLowest), priceText(inputHighest)
		item.OutputLowest, item.OutputHighest = priceText(outputLowest), priceText(outputHighest)
		item.InputSpread, item.OutputSpread = ratioText(ratio(inputHighest, inputLowest)), ratioText(ratio(outputHighest, outputLowest))
		report.Models = append(report.Models, item)
	}
	sort.SliceStable(report.Models, func(i, j int) bool {
		if report.Models[i].Raises != report.Models[j].Raises {
			return report.Models[i].Raises > report.Models[j].Raises
		}
		if report.Models[i].Rows != report.Models[j].Rows {
			return report.Models[i].Rows > report.Models[j].Rows
		}
		return report.Models[i].Model < report.Models[j].Model
	})

	totals.Models, totals.Upstreams = len(byModel), len(items)
	report.Totals = totals
	return report, nil
}

func changeView(group *pricingGroup, class int, levels []pricingLevel, samples []priceSample) domain.PricingChange {
	baseline, current := pickLevels(levels, samples)
	from, to := levels[baseline], levels[current]
	direction := domain.PricingDirectionDown
	if to.weighted().Cmp(from.weighted()) > 0 {
		direction = domain.PricingDirectionUp
	}
	return domain.PricingChange{
		Model: group.key.model, SiteID: group.key.siteID, AccountID: group.key.accountID, TokenID: group.key.tokenID,
		SiteName: group.siteName, AccountName: group.accountName, TokenName: group.tokenName,
		Class: pricingClassNames[class], Direction: direction,
		From: priceText(from.weighted()), To: priceText(to.weighted()), Ratio: ratioText(ratio(to.weighted(), from.weighted())),
		// The old price was last seen at FromAt; the new one first appeared at ToAt.
		FromAt: bizclock.Stamp(time.Unix(from.lastAt, 0)), ToAt: bizclock.Stamp(time.Unix(to.firstAt, 0)),
		RowsBefore: from.rows, RowsAfter: to.rows, TokensAfter: to.tokens, LongContextAfter: to.longContext,
	}
}

// configuredKey identifies one upstream key and the model it serves upstream.
type configuredKey struct {
	tokenID int64
	model   string
}

// configuredPrices reads the prices an operator entered for routing. They are
// the final price per million tokens including the upstream multiplier, so they
// are only ever compared with an effective price, never with a list price.
func (s *Store) configuredPrices(ctx context.Context) (map[configuredKey][]domain.ChannelGatewaySettings, error) {
	out := map[configuredKey][]domain.ChannelGatewaySettings{}
	rows, err := s.DB.QueryContext(ctx, `SELECT rc.id,rc.token_id,rc.upstream_model,g.settings
	 FROM route_channels rc JOIN routes r ON r.id=rc.route_id AND r.deleted_at=''
	 JOIN route_gateway_settings g ON g.route_id=rc.route_id WHERE rc.retired=0`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var channelID, tokenID int64
		var model, raw string
		if err = rows.Scan(&channelID, &tokenID, &model, &raw); err != nil {
			return out, err
		}
		var settings domain.RouteGatewaySettings
		if json.Unmarshal([]byte(raw), &settings) != nil {
			continue
		}
		for _, channel := range settings.Channels {
			if channel.ChannelID != channelID {
				continue
			}
			if channel.InputPriceMicro == nil && channel.OutputPriceMicro == nil && channel.CacheReadPriceMicro == nil && channel.CacheWritePriceMicro == nil {
				continue
			}
			key := configuredKey{tokenID: tokenID, model: model}
			out[key] = append(out[key], channel)
		}
	}
	return out, rows.Err()
}

func configuredView(list []domain.ChannelGatewaySettings, views [pricingClassCount]domain.PricingClass, now time.Time) *domain.PricingConfigured {
	if len(list) == 0 {
		return nil
	}
	out := &domain.PricingConfigured{Channels: len(list)}
	var input, output, read, write *int64
	conflict := false
	var validUntil time.Time
	for _, channel := range list {
		for _, item := range []struct {
			target **int64
			value  *int64
		}{{&input, channel.InputPriceMicro}, {&output, channel.OutputPriceMicro}, {&read, channel.CacheReadPriceMicro}, {&write, channel.CacheWritePriceMicro}} {
			if item.value == nil {
				continue
			}
			if *item.target == nil {
				value := *item.value
				*item.target = &value
				continue
			}
			if **item.target != *item.value {
				conflict = true
			}
		}
		if channel.PriceValidUntil == "" {
			continue
		}
		if until, err := time.Parse(time.RFC3339Nano, channel.PriceValidUntil); err == nil && (validUntil.IsZero() || until.Before(validUntil)) {
			validUntil = until
		}
	}
	if !validUntil.IsZero() {
		out.ValidUntil = bizclock.Stamp(validUntil)
		out.Expired = validUntil.Before(now)
	}
	if conflict {
		// Several channels price the same key and model differently. No price is
		// claimed: an operator has to look at the routing settings themselves.
		out.Conflict = true
		return out
	}
	micro := func(v *int64) *string {
		if v == nil {
			return nil
		}
		return priceText(new(big.Rat).SetFrac64(*v, 1000000))
	}
	out.Input, out.Output, out.CacheRead, out.CacheWrite = micro(input), micro(output), micro(read), micro(write)
	// Only an effective price (list price × multiplier) is comparable with a
	// configured final price; a class without one yields no ratio.
	out.InputRatio = ratioText(ratio(parseRat(views[pricingInput].CurrentEffective), parseRat(out.Input)))
	out.OutputRatio = ratioText(ratio(parseRat(views[pricingOutput].CurrentEffective), parseRat(out.Output)))
	return out
}

// PricingRecords lists the reconciled rows of a window with their unit prices.
// A row whose price cannot be derived is still listed, with empty prices.
func (s *Store) PricingRecords(ctx context.Context, f ConsumptionFilter, now time.Time, page, size int) (domain.PricingRecordPage, error) {
	out := domain.PricingRecordPage{Items: []domain.PricingRecord{}, Page: page, PageSize: size}
	if page < 1 || page > 1000000 || size < 1 || size > 100 {
		return out, fmt.Errorf("invalid pagination")
	}
	f, _, err := f.Normalize(now)
	if err != nil {
		return out, err
	}
	where, args := f.where()
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_pending p
	 LEFT JOIN proxy_requests r ON r.id=p.request_id
	 LEFT JOIN proxy_attempts a ON a.request_id=p.request_id AND a.sequence=p.sequence
	 WHERE `+pricingMatched+" AND "+where, args...).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := s.DB.QueryContext(ctx, pricingSelect+pricingMatched+" AND "+where+` ORDER BY r.started_at DESC,p.request_id DESC,p.sequence DESC LIMIT ? OFFSET ?`,
		append(args, size, (page-1)*size)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		row, err := scanPricingRow(rows.Scan)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, pricingRecordView(row))
	}
	return out, rows.Err()
}

func pricingRecordView(row pricingRow) domain.PricingRecord {
	record := domain.PricingRecord{
		RequestID: row.requestID, Sequence: row.sequence, Day: row.day, OccurredAt: row.occurredAt, MatchedAt: row.matchedAt,
		Model: row.model, SiteID: row.siteID, AccountID: row.accountID, TokenID: row.tokenID, KeyID: row.keyID,
		SiteName: row.siteName, AccountName: row.accountName, TokenName: row.tokenName, KeyName: row.keyName,
		Status: row.status, CostSource: row.costSource, CostCheck: row.costCheck,
		ActualUSD: ratText(row.actual), ListedUSD: ratText(row.listed), Rate: ratText(row.rate),
		Input: row.tokens[pricingInput], Output: row.tokens[pricingOutput], CacheRead: row.tokens[pricingCacheRead], CacheCreation: row.tokens[pricingCacheCreation],
		ImageInput: row.image[0], ImageOutput: row.image[1],
		InputCostUSD: ratText(row.cost[pricingInput]), OutputCostUSD: ratText(row.cost[pricingOutput]),
		CacheReadCostUSD: ratText(row.cost[pricingCacheRead]), CacheCreationCostUSD: ratText(row.cost[pricingCacheCreation]),
		LongContext: row.longContext, ServiceTier: row.serviceTier, BillingMode: row.billingMode,
	}
	for class, target := range []**string{&record.InputPrice, &record.OutputPrice, &record.CacheReadPrice, &record.CacheCreationPrice} {
		*target = priceText(row.classPrice(class))
	}
	if row.rate != nil {
		record.InputEffective = priceText(mulRat(row.classPrice(pricingInput), row.rate))
		record.OutputEffective = priceText(mulRat(row.classPrice(pricingOutput), row.rate))
	}
	return record
}

// pricingDayClass accumulates one class of one day.
type pricingDayClass struct {
	rows      int
	tokens    int64
	cost      *big.Rat
	minCost   *big.Rat
	minTokens int64
	maxCost   *big.Rat
	maxTokens int64
	minF      float64
	maxF      float64
}

func (c *pricingDayClass) add(row pricingRow, class int, f float64) {
	c.rows++
	c.tokens += row.text[class]
	c.cost = addRat(c.cost, row.cost[class])
	if c.rows == 1 || f < c.minF {
		c.minF, c.minCost, c.minTokens = f, row.cost[class], row.text[class]
	}
	if c.rows == 1 || f > c.maxF {
		c.maxF, c.maxCost, c.maxTokens = f, row.cost[class], row.text[class]
	}
}

func (c pricingDayClass) view() domain.PricingDayClass {
	return domain.PricingDayClass{
		Rows: c.rows, Tokens: c.tokens, CostUSD: priceText(c.cost), Price: priceText(unitPrice(c.cost, c.tokens)),
		Min: priceText(unitPrice(c.minCost, c.minTokens)), Max: priceText(unitPrice(c.maxCost, c.maxTokens)),
	}
}

type pricingDayAcc struct {
	rows        int
	classes     [pricingClassCount]pricingDayClass
	rateMin     *big.Rat
	rateMax     *big.Rat
	longContext int
}

// PricingSeries is the day-by-day price of one scope together with every price
// level inside it. The model is required: a series across all models would
// compare prices that have nothing to do with each other.
func (s *Store) PricingSeries(ctx context.Context, f ConsumptionFilter, now time.Time) (domain.PricingSeries, error) {
	series := domain.PricingSeries{Days: []domain.PricingDay{}, Levels: []domain.PricingLevel{}}
	if f.Model == "" {
		return series, fmt.Errorf("model is required")
	}
	f, _, err := f.Normalize(now)
	if err != nil {
		return series, err
	}
	series.Window, series.Model = pricingWindow(f), f.Model
	where, args := f.where()
	rows, err := s.DB.QueryContext(ctx, pricingSelect+pricingMatched+" AND "+where, args...)
	if err != nil {
		return series, err
	}
	defer rows.Close()
	days := map[string]*pricingDayAcc{}
	var samples [pricingClassCount][]priceSample
	upstreams := map[pricingGroupKey]struct{}{}
	for rows.Next() {
		row, err := scanPricingRow(rows.Scan)
		if err != nil {
			return series, err
		}
		series.Rows++
		upstreams[pricingGroupKey{model: row.model, siteID: row.siteID, accountID: row.accountID, tokenID: row.tokenID}] = struct{}{}
		if len(upstreams) == 1 {
			series.SiteID, series.AccountID, series.TokenID = row.siteID, row.accountID, row.tokenID
			series.SiteName, series.AccountName, series.TokenName = row.siteName, row.accountName, row.tokenName
		} else {
			// The scope spans several upstreams: naming one of them would read as
			// the scope's own name.
			series.SiteID, series.AccountID, series.TokenID = 0, 0, 0
			series.SiteName, series.AccountName, series.TokenName = "", "", ""
		}
		day := days[row.day]
		if day == nil {
			day = &pricingDayAcc{}
			days[row.day] = day
		}
		day.rows++
		if row.longContext {
			day.longContext++
		}
		if row.rate != nil {
			if day.rateMin == nil || row.rate.Cmp(day.rateMin) < 0 {
				day.rateMin = row.rate
			}
			if day.rateMax == nil || row.rate.Cmp(day.rateMax) > 0 {
				day.rateMax = row.rate
			}
		}
		for class := 0; class < pricingClassCount; class++ {
			price := row.classPrice(class)
			if price == nil {
				continue
			}
			f, _ := price.Float64()
			samples[class] = append(samples[class], priceSample{f: f, at: row.at, tokens: row.text[class], cost: row.cost[class], rate: row.rate, long: row.longContext})
			day.classes[class].add(row, class, f)
		}
	}
	if err = rows.Err(); err != nil {
		return series, err
	}
	keys := make([]string, 0, len(days))
	for day := range days {
		keys = append(keys, day)
	}
	sort.Strings(keys)
	for _, key := range keys {
		acc := days[key]
		item := domain.PricingDay{Day: key, Rows: acc.rows, RateMin: ratioText(acc.rateMin), RateMax: ratioText(acc.rateMax), LongContext: acc.longContext}
		item.Input, item.Output = acc.classes[pricingInput].view(), acc.classes[pricingOutput].view()
		item.CacheRead, item.CacheCreation = acc.classes[pricingCacheRead].view(), acc.classes[pricingCacheCreation].view()
		series.Days = append(series.Days, item)
	}
	for class := 0; class < pricingClassCount; class++ {
		levels := buildLevels(samples[class])
		sort.SliceStable(levels, func(i, j int) bool { return levels[i].firstAt < levels[j].firstAt })
		for _, level := range levels {
			series.Levels = append(series.Levels, levelView(pricingClassNames[class], level))
		}
	}
	return series, nil
}
