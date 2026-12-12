package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

type pricingSeed struct {
	requestID string
	sequence  int
	model     string
	day       string
	startedAt string
	status    string
	billing   domain.UpstreamBilling
	matchedAt int64
	keyID     int64
	tokenID   int64
	accountID int64
	siteID    int64
}

func pricingStore(t *testing.T) (*Store, int64, int64, int64, int64) {
	t.Helper()
	vault, _ := secure.New(make([]byte, 32))
	store, err := Open(filepath.Join(t.TempDir(), "pricing.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "sub", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "acct", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "upstream key", "sk-upstream", true)
	require.NoError(t, err)
	key, _, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "client key"})
	require.NoError(t, err)
	return store, site, account, token, key.ID
}

func seedPricing(t *testing.T, s *Store, v pricingSeed) {
	t.Helper()
	_, err := s.DB.Exec(`INSERT OR IGNORE INTO proxy_requests(id,key_id,route_id,started_at,status,data) VALUES(?,?,0,?,'succeeded','{}')`,
		v.requestID, v.keyID, v.startedAt)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT OR IGNORE INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES(?,?,?,0,'succeeded','{}')`,
		v.requestID, v.sequence, v.tokenID)
	require.NoError(t, err)
	raw, err := json.Marshal(v.billing)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing,matched_at)
	 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		v.requestID, v.sequence, v.accountID, v.siteID, "https://example.test", "client:"+v.requestID, v.model, v.day, v.matchedAt, v.status, string(raw), v.matchedAt)
	require.NoError(t, err)
}

// millionTokens builds a row whose unit price is exactly `price` per million
// tokens: one million tokens costing that many dollars.
func millionTokens(price string) (*int64, *string) {
	tokens := int64(1000000)
	cost := price
	return &tokens, &cost
}

func pricedBilling(input, output, rate string) domain.UpstreamBilling {
	inTokens, inCost := millionTokens(input)
	outTokens, outCost := millionTokens(output)
	multiplier := rate
	return domain.UpstreamBilling{
		Status: "matched", Source: "sub2api_usage_log", CostSource: "actual_cost",
		Input: inTokens, InputCostUSD: inCost, Output: outTokens, OutputCostUSD: outCost,
		RateMultiplier: &multiplier,
	}
}

func pricingFilter() ConsumptionFilter {
	return ConsumptionFilter{Start: "2026-12-01", End: "2026-12-04"}
}

func TestPricingReportDerivesUnitPricesFromProviderRows(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	// The same row the provider's usage page shows: 212 input tokens for
	// 0.0000318 is $0.15 per million, 3802 output tokens for 0.0022812 is $0.60,
	// and the row was billed at a 0.05 multiplier.
	seedPricing(t, s, pricingSeed{
		requestID: "r1", sequence: 1, model: "deepseek-v4.1-flash", day: "2026-12-03", startedAt: "2026-12-03T15:01:37Z",
		status: "matched", keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(),
		billing: domain.UpstreamBilling{
			Status: "matched", CostSource: "actual_cost",
			Input: count(212), Output: count(3802), CacheRead: count(256), CacheCreation: count(0),
			InputCostUSD: money("0.0000318"), OutputCostUSD: money("0.0022812"), CacheReadCostUSD: money("0.000000768"), CacheCreationCostUSD: money("0"),
			RateMultiplier: money("0.05"),
		},
	})

	report, err := s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	require.Equal(t, 1, report.Totals.Rows)
	require.Equal(t, 1, report.Totals.Matched)
	require.Equal(t, 1, report.Totals.Priced)
	require.Equal(t, 0, report.Totals.Unpriced)
	require.Equal(t, 1, report.Totals.Upstreams)
	require.Len(t, report.Upstreams, 1)
	upstream := report.Upstreams[0]
	require.Equal(t, "deepseek-v4.1-flash", upstream.Model)
	require.Equal(t, "sub", upstream.SiteName)
	require.Equal(t, "acct", upstream.AccountName)
	require.Equal(t, "upstream key", upstream.TokenName)
	require.Equal(t, "0.15", *upstream.Input.Current)
	require.Equal(t, "0.15", *upstream.Input.Weighted)
	require.Equal(t, "0.6", *upstream.Output.Current)
	require.Equal(t, "0.003", *upstream.CacheRead.Current)
	require.Equal(t, domain.PricingDirectionFlat, upstream.Input.Direction)
	require.Equal(t, 1, upstream.Input.Levels)
	require.Equal(t, "1", *upstream.Input.Change)
	// The multiplier is not the model's price: it is reported next to it, and the
	// effective price is the product of the two.
	require.Equal(t, "0.05", *upstream.Rate.Current)
	require.False(t, upstream.Rate.Changed)
	require.Equal(t, "0.0075", *upstream.Input.CurrentEffective)
	require.Equal(t, "0.03", *upstream.Output.CurrentEffective)
	// Cache creation had no tokens, so it has no price at all — not a zero.
	require.Nil(t, upstream.CacheCreation.Current)
	require.Empty(t, upstream.Flags)
	require.Empty(t, report.Changes)
	require.Len(t, report.Models, 1)
	require.Equal(t, "0.15", *report.Models[0].InputLowest)
	require.Equal(t, "1", *report.Models[0].InputSpread)
}

func TestPricingReportDetectsAReplacedPriceAsAMove(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := pricingSeed{keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(), model: "gpt-a", status: "matched", sequence: 1}
	old := base
	old.requestID, old.day, old.startedAt, old.billing = "r1", "2026-12-01", "2026-12-01T10:00:00Z", pricedBilling("3", "15", "1")
	seedPricing(t, s, old)
	// The new price appears after the old one stopped being used: input went up,
	// output went down.
	raised := base
	raised.requestID, raised.day, raised.startedAt, raised.billing = "r2", "2026-12-03", "2026-12-03T10:00:00Z", pricedBilling("3.6", "12", "1")
	seedPricing(t, s, raised)

	report, err := s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	require.Len(t, report.Upstreams, 1)
	upstream := report.Upstreams[0]
	require.Equal(t, domain.PricingDirectionUp, upstream.Input.Direction)
	require.Equal(t, "3", *upstream.Input.Baseline)
	require.Equal(t, "3.6", *upstream.Input.Current)
	require.Equal(t, "1.2", *upstream.Input.Change)
	require.Equal(t, domain.PricingDirectionDown, upstream.Output.Direction)
	require.Equal(t, "0.8", *upstream.Output.Change)
	require.Equal(t, []string{"raised", "lowered"}, upstream.Flags)
	require.Equal(t, 1, report.Totals.Raises)
	require.Equal(t, 1, report.Totals.Lowers)
	require.Equal(t, 0, report.Totals.MultiLevel)
	require.Len(t, report.Changes, 2)
	// Increases are listed first, largest first.
	require.Equal(t, domain.PricingClassInput, report.Changes[0].Class)
	require.Equal(t, domain.PricingDirectionUp, report.Changes[0].Direction)
	require.Equal(t, "3", *report.Changes[0].From)
	require.Equal(t, "3.6", *report.Changes[0].To)
	require.Equal(t, "2026-12-01T10:00:00Z", stampUTC(t, report.Changes[0].FromAt))
	require.Equal(t, "2026-12-03T10:00:00Z", stampUTC(t, report.Changes[0].ToAt))
	require.Equal(t, 1, report.Changes[0].RowsBefore)
	require.Equal(t, 1, report.Changes[0].RowsAfter)
	require.Equal(t, domain.PricingClassOutput, report.Changes[1].Class)
	require.Equal(t, domain.PricingDirectionDown, report.Changes[1].Direction)
}

func TestPricingReportKeepsConcurrentLevelsOutOfPriceMoves(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := pricingSeed{keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(), status: "matched"}
	// A long-context tier: short and long requests are both in use on both days,
	// at two prices that never overlap in token size.
	short := pricedBilling("3", "15", "1")
	short.Input, short.InputCostUSD = count(1000), money("0.003")
	long := pricedBilling("6", "15", "1")
	long.Input, long.InputCostUSD = count(300000), money("1.8")
	long.LongContext = true
	for i, row := range []pricingSeed{
		{requestID: "t1", model: "tiered", day: "2026-12-01", startedAt: "2026-12-01T10:00:00Z", billing: short},
		{requestID: "t2", model: "tiered", day: "2026-12-01", startedAt: "2026-12-01T11:00:00Z", billing: long},
		{requestID: "t3", model: "tiered", day: "2026-12-03", startedAt: "2026-12-03T10:00:00Z", billing: short},
		{requestID: "t4", model: "tiered", day: "2026-12-03", startedAt: "2026-12-03T11:00:00Z", billing: long},
		// Same token size, two prices in use at once (peak and off-peak hours).
		{requestID: "m1", model: "mixed", day: "2026-12-01", startedAt: "2026-12-01T10:00:00Z", billing: pricedBilling("1", "2", "1")},
		{requestID: "m2", model: "mixed", day: "2026-12-01", startedAt: "2026-12-01T22:00:00Z", billing: pricedBilling("2", "2", "1")},
		{requestID: "m3", model: "mixed", day: "2026-12-03", startedAt: "2026-12-03T10:00:00Z", billing: pricedBilling("1", "2", "1")},
		{requestID: "m4", model: "mixed", day: "2026-12-03", startedAt: "2026-12-03T22:00:00Z", billing: pricedBilling("2", "2", "1")},
	} {
		row.sequence = i + 1
		row.keyID, row.tokenID, row.accountID, row.siteID = base.keyID, base.tokenID, base.accountID, base.siteID
		row.status, row.matchedAt = base.status, base.matchedAt
		seedPricing(t, s, row)
	}

	report, err := s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	require.Equal(t, 0, report.Totals.Raises)
	require.Equal(t, 0, report.Totals.Lowers)
	require.Equal(t, 2, report.Totals.MultiLevel)
	require.Empty(t, report.Changes)
	byModel := map[string]domain.PricingUpstream{}
	for _, upstream := range report.Upstreams {
		byModel[upstream.Model] = upstream
	}
	require.Equal(t, domain.PricingDirectionTiered, byModel["tiered"].Input.Direction)
	require.Equal(t, 2, byModel["tiered"].Input.Levels)
	require.Equal(t, domain.PricingDirectionMixed, byModel["mixed"].Input.Direction)
	require.Equal(t, 2, byModel["mixed"].Input.Levels)
}

func TestPricingReportComparesUpstreamsOfOneModel(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	ctx := context.Background()
	other, err := s.CreateSite(ctx, domain.Site{Name: "other", Platform: "sub2api", BaseURL: "https://other.test", Enabled: true})
	require.NoError(t, err)
	otherAccount, err := s.CreateAccount(ctx, domain.Account{SiteID: other, Name: "other acct", Enabled: true}, "management")
	require.NoError(t, err)
	otherToken, err := s.CreateAccountToken(ctx, otherAccount, "other key", "sk-other", true)
	require.NoError(t, err)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seedPricing(t, s, pricingSeed{requestID: "a1", sequence: 1, model: "gpt-a", day: "2026-12-03", startedAt: "2026-12-03T10:00:00Z",
		status: "matched", keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(), billing: pricedBilling("3", "15", "1")})
	seedPricing(t, s, pricingSeed{requestID: "b1", sequence: 1, model: "gpt-a", day: "2026-12-03", startedAt: "2026-12-03T10:00:00Z",
		status: "matched", keyID: key, tokenID: otherToken, accountID: otherAccount, siteID: other, matchedAt: now.Unix(), billing: pricedBilling("3.6", "15", "1")})

	report, err := s.PricingReport(ctx, pricingFilter(), now)
	require.NoError(t, err)
	require.Equal(t, 2, report.Totals.Upstreams)
	require.Equal(t, 1, report.Totals.AbovePeers)
	byAccount := map[string]domain.PricingUpstream{}
	for _, upstream := range report.Upstreams {
		byAccount[upstream.AccountName] = upstream
	}
	cheap, dear := byAccount["acct"], byAccount["other acct"]
	require.NotNil(t, cheap.PeerInput)
	require.False(t, cheap.PeerInput.Above)
	require.Equal(t, "1", *cheap.PeerInput.Ratio)
	require.NotNil(t, dear.PeerInput)
	require.True(t, dear.PeerInput.Above)
	require.Equal(t, "1.2", *dear.PeerInput.Ratio)
	require.Equal(t, "3", *dear.PeerInput.Lowest)
	require.Equal(t, "sub / acct / upstream key", dear.PeerInput.LowestUpstream)
	require.Contains(t, dear.Flags, "above_peers")
	// Output is the same price everywhere, so nobody is above the cheapest.
	require.False(t, dear.PeerOutput.Above)
	require.Equal(t, "1.2", *report.Models[0].InputSpread)
}

func TestPricingReportLeavesRowsWithoutAClassCostUnpriced(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := pricingSeed{keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(), model: "gpt-a", day: "2026-12-03", startedAt: "2026-12-03T10:00:00Z"}
	// Matched, with an amount, but without the per-class split: no price exists.
	quota := base
	quota.requestID, quota.sequence, quota.status = "r1", 1, "matched"
	quota.billing = domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.5"), CostSource: "quota_derived", Input: count(1000)}
	seedPricing(t, s, quota)
	// Tokens without a cost prove nothing either.
	tokensOnly := base
	tokensOnly.requestID, tokensOnly.sequence, tokensOnly.status = "r2", 1, "matched"
	tokensOnly.billing = domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.5"), CostSource: "actual_cost", Input: count(1000), Output: count(10)}
	seedPricing(t, s, tokensOnly)
	pending := base
	pending.requestID, pending.sequence, pending.status = "r3", 1, "pending"
	pending.billing = domain.UpstreamBilling{Status: "pending"}
	seedPricing(t, s, pending)

	report, err := s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	require.Equal(t, 3, report.Totals.Rows)
	require.Equal(t, 2, report.Totals.Matched)
	require.Equal(t, 0, report.Totals.Priced)
	require.Equal(t, 2, report.Totals.Unpriced)
	require.Equal(t, 1, report.Totals.Pending)
	require.Empty(t, report.Upstreams)
	require.Empty(t, report.Models)

	// The rows are still listed, with empty prices rather than zeros.
	page, err := s.PricingRecords(context.Background(), pricingFilter(), now, 1, 20)
	require.NoError(t, err)
	require.Equal(t, 2, page.Total)
	require.Len(t, page.Items, 2)
	for _, item := range page.Items {
		require.Nil(t, item.InputPrice)
		require.Nil(t, item.OutputPrice)
	}
}

func TestPricingReportDividesInputByTextTokens(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	// 1000 input tokens of which 400 are image tokens priced separately: the
	// input cost covers the 600 text tokens only.
	seedPricing(t, s, pricingSeed{requestID: "r1", sequence: 1, model: "gpt-image", day: "2026-12-03", startedAt: "2026-12-03T10:00:00Z",
		status: "matched", keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(),
		billing: domain.UpstreamBilling{Status: "matched", CostSource: "actual_cost",
			Input: count(1000), ImageInput: count(400), InputCostUSD: money("0.0018"), Output: count(100), OutputCostUSD: money("0.0015")}})
	report, err := s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	require.Len(t, report.Upstreams, 1)
	require.Equal(t, "3", *report.Upstreams[0].Input.Current)
	require.Equal(t, int64(600), report.Upstreams[0].Input.Tokens)
	require.Equal(t, "15", *report.Upstreams[0].Output.Current)
}

func TestPricingRecordsAndSeriesReadTheSameRows(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := pricingSeed{keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(), model: "gpt-a", status: "matched"}
	first := base
	first.requestID, first.sequence, first.day, first.startedAt, first.billing = "r1", 1, "2026-12-01", "2026-12-01T10:00:00Z", pricedBilling("3", "15", "0.5")
	seedPricing(t, s, first)
	second := base
	second.requestID, second.sequence, second.day, second.startedAt, second.billing = "r2", 1, "2026-12-03", "2026-12-03T10:00:00Z", pricedBilling("3.6", "15", "0.5")
	seedPricing(t, s, second)

	page, err := s.PricingRecords(context.Background(), pricingFilter(), now, 1, 20)
	require.NoError(t, err)
	require.Equal(t, 2, page.Total)
	require.Len(t, page.Items, 2)
	// Newest call first.
	require.Equal(t, "r2", page.Items[0].RequestID)
	require.Equal(t, "3.6", *page.Items[0].InputPrice)
	require.Equal(t, "1.8", *page.Items[0].InputEffective)
	require.Equal(t, "7.5", *page.Items[0].OutputEffective)
	require.Equal(t, "0.5", *page.Items[0].Rate)
	require.Equal(t, "r1", page.Items[1].RequestID)
	require.Equal(t, "3", *page.Items[1].InputPrice)
	_, err = s.PricingRecords(context.Background(), pricingFilter(), now, 1, 500)
	require.Error(t, err, "an oversized page is rejected")

	// A series needs a model: across all models it would compare unrelated prices.
	_, err = s.PricingSeries(context.Background(), pricingFilter(), now)
	require.Error(t, err)
	series, err := s.PricingSeries(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-04", Model: "gpt-a"}, now)
	require.NoError(t, err)
	require.Equal(t, 2, series.Rows)
	require.Equal(t, "acct", series.AccountName)
	require.Len(t, series.Days, 2)
	require.Equal(t, "2026-12-01", series.Days[0].Day)
	require.Equal(t, "3", *series.Days[0].Input.Price)
	require.Equal(t, "3.6", *series.Days[1].Input.Price)
	require.Equal(t, "0.5", *series.Days[0].RateMin)
	require.Len(t, series.Levels, 3)
	require.Equal(t, domain.PricingClassInput, series.Levels[0].Class)
	require.Equal(t, "3", *series.Levels[0].Price)
	require.Equal(t, "1.5", *series.Levels[0].Effective)
	require.Equal(t, "3.6", *series.Levels[1].Price)
	require.Equal(t, int64(1000000), series.Levels[1].MinTokens)
	require.Equal(t, domain.PricingClassOutput, series.Levels[2].Class)
	require.Equal(t, "15", *series.Levels[2].Price)
}

func TestPricingReportComparesWithTheConfiguredRoutingPrice(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seedPricing(t, s, pricingSeed{requestID: "r1", sequence: 1, model: "gpt-a", day: "2026-12-03", startedAt: "2026-12-03T10:00:00Z",
		status: "matched", keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(), billing: pricedBilling("3", "15", "0.5")})
	// The configured price is a final price per million tokens including the
	// multiplier: 1.5 for input (3 × 0.5), 7.5 for output (15 × 0.5).
	_, err := s.DB.Exec(`INSERT INTO routes(id,name,strategy,enabled) VALUES(1,'gpt-a','priority',1)`)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO route_channels(id,route_id,token_id,upstream_model,priority) VALUES(1,1,?,'gpt-a',1)`, token)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO route_gateway_settings(route_id,settings) VALUES(1,?)`,
		`{"channels":[{"channelId":1,"inputPriceMicro":1500000,"outputPriceMicro":7500000,"priceValidUntil":"2027-01-01T00:00:00Z"}]}`)
	require.NoError(t, err)

	report, err := s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	require.Len(t, report.Upstreams, 1)
	configured := report.Upstreams[0].Configured
	require.NotNil(t, configured)
	require.False(t, configured.Conflict)
	require.False(t, configured.Expired)
	require.Equal(t, "1.5", *configured.Input)
	require.Equal(t, "7.5", *configured.Output)
	require.Equal(t, "1", *configured.InputRatio)
	require.Equal(t, "1", *configured.OutputRatio)
	require.NotContains(t, report.Upstreams[0].Flags, "above_configured")
	require.Equal(t, 0, report.Totals.AboveConfigured)

	// An operator who entered a lower final price than the upstream now charges
	// has a real disagreement to look at.
	_, err = s.DB.Exec(`UPDATE route_gateway_settings SET settings=? WHERE route_id=1`,
		`{"channels":[{"channelId":1,"inputPriceMicro":1200000,"outputPriceMicro":7500000}]}`)
	require.NoError(t, err)
	report, err = s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	configured = report.Upstreams[0].Configured
	require.Equal(t, "1.2", *configured.Input)
	require.Equal(t, "1.25", *configured.InputRatio)
	require.Contains(t, report.Upstreams[0].Flags, "above_configured")
	require.Equal(t, 1, report.Totals.AboveConfigured)

	// Two channels pricing the same key and model differently claim nothing. A
	// channel is unique per route, so the second price lives on a second route.
	_, err = s.DB.Exec(`INSERT INTO routes(id,name,strategy,enabled) VALUES(2,'gpt-a-alias','priority',1)`)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO route_channels(id,route_id,token_id,upstream_model,priority) VALUES(2,2,?,'gpt-a',1)`, token)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO route_gateway_settings(route_id,settings) VALUES(2,?)`,
		`{"channels":[{"channelId":2,"inputPriceMicro":1800000}]}`)
	require.NoError(t, err)
	report, err = s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	configured = report.Upstreams[0].Configured
	require.True(t, configured.Conflict)
	require.Nil(t, configured.Input)
	require.Nil(t, configured.InputRatio)
	require.NotContains(t, report.Upstreams[0].Flags, "above_configured")
}

func TestPricingReportToleratesStragglersAndTrustsTheLongContextFlag(t *testing.T) {
	s, site, account, token, key := pricingStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := pricingSeed{keyID: key, tokenID: token, accountID: account, siteID: site, matchedAt: now.Unix(), status: "matched", sequence: 1}
	seed := func(id, model, day, at string, billing domain.UpstreamBilling) {
		row := base
		row.requestID, row.model, row.day, row.startedAt, row.billing = id, model, day, at, billing
		seedPricing(t, s, row)
	}
	// A price switch that is not clean to the second: one request that started
	// under the old price is logged after the first new-price row, and it is the
	// very last row of the window. It must not hide the move.
	for i := 0; i < 20; i++ {
		seed(fmt.Sprintf("old-%d", i), "raised", "2026-12-01", fmt.Sprintf("2026-12-01T10:%02d:00Z", i), pricedBilling("3", "15", "1"))
	}
	for i := 0; i < 5; i++ {
		seed(fmt.Sprintf("new-%d", i), "raised", "2026-12-03", fmt.Sprintf("2026-12-03T10:00:%02dZ", i), pricedBilling("3.6", "15", "1"))
	}
	seed("straggler", "raised", "2026-12-03", "2026-12-03T10:00:30Z", pricedBilling("3", "15", "1"))

	// The workload moved to long requests and the provider billed them at its
	// long-context tier. The old price stopped being used, yet nothing moved.
	short := pricedBilling("3", "15", "1")
	short.Input, short.InputCostUSD = count(1000), money("0.003")
	long := pricedBilling("6", "15", "1")
	long.Input, long.InputCostUSD = count(300000), money("1.8")
	long.LongContext = true
	seed("short", "tiered", "2026-12-01", "2026-12-01T10:00:00Z", short)
	seed("long", "tiered", "2026-12-03", "2026-12-03T10:00:00Z", long)

	report, err := s.PricingReport(context.Background(), pricingFilter(), now)
	require.NoError(t, err)
	byModel := map[string]domain.PricingUpstream{}
	for _, upstream := range report.Upstreams {
		byModel[upstream.Model] = upstream
	}
	require.Equal(t, domain.PricingDirectionUp, byModel["raised"].Input.Direction)
	require.Equal(t, "3", *byModel["raised"].Input.Baseline)
	require.Equal(t, "3.6", *byModel["raised"].Input.Current)
	require.Equal(t, domain.PricingDirectionTiered, byModel["tiered"].Input.Direction)
	require.Equal(t, 1, report.Totals.Raises)
	require.Equal(t, 1, report.Totals.MultiLevel)
	require.Len(t, report.Changes, 1)
	require.Equal(t, "raised", report.Changes[0].Model)
	require.Equal(t, 21, report.Changes[0].RowsBefore)
	require.Equal(t, 5, report.Changes[0].RowsAfter)
}

// stampUTC normalises a business-zone stamp back to UTC so a test can compare
// it with the instant it seeded.
func stampUTC(t *testing.T, stamp string) string {
	t.Helper()
	at, err := time.Parse(time.RFC3339, stamp)
	require.NoError(t, err)
	return at.UTC().Format(time.RFC3339)
}

// The pricing context must survive the whole reconciliation path: provider row
// → ledger cache → matched bill. Without it a row with image tokens would be
// priced over the wrong denominator.
func TestMatchedLedgerRowKeepsPricingContext(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now()
	seedIsolationRequest(t, s, account, token, "priced", 0)
	require.NoError(t, s.SeedBillingPending(ctx, now))
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	record := domain.Sub2APIUsageRecord{
		ID: 77, RequestID: "client:request-priced", Model: "m", CreatedAt: tasks[0].Day + "T00:00:02Z",
		Input: count(1000), ImageInput: count(400), InputCostUSD: money("0.0018"),
		Output: count(100), OutputCostUSD: money("0.0015"),
		ActualCostUSD: money("0.0033"), ListedCostUSD: money("0.0033"), RateMultiplier: money("1"),
		LongContext: true, ServiceTier: "priority", BillingMode: "token",
	}
	require.NoError(t, s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{record}, 1, now))

	bill, err := s.AttemptBilling(ctx, "priced", 1)
	require.NoError(t, err)
	require.Equal(t, "matched", bill.Status)
	require.NotNil(t, bill.ImageInput)
	require.EqualValues(t, 400, *bill.ImageInput)
	require.True(t, bill.LongContext)
	require.Equal(t, "priority", bill.ServiceTier)
	require.Equal(t, "token", bill.BillingMode)

	report, err := s.PricingReport(ctx, ConsumptionFilter{Start: tasks[0].Day, End: tasks[0].Day, Model: "m"}, now)
	require.NoError(t, err)
	require.Len(t, report.Upstreams, 1)
	require.Equal(t, "3", *report.Upstreams[0].Input.Current)
}
