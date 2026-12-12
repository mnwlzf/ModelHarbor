package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// cacheRow is one realistic settled ledger row: 3 USD/MTok input, 0.3 USD/MTok
// cache read, 3.75 USD/MTok cache write (1.25x input), 15 USD/MTok output.
func cacheBilling() domain.UpstreamBilling {
	return domain.UpstreamBilling{
		Status: "matched", CostSource: "actual_cost",
		ActualCostUSD: money("0.0192"), ListedCostUSD: money("0.0192"),
		Input: count(1000), Output: count(500), CacheRead: count(4000), CacheCreation: count(2000),
		InputCostUSD: money("0.003"), OutputCostUSD: money("0.0075"),
		CacheReadCostUSD: money("0.0012"), CacheCreationCostUSD: money("0.0075"),
	}
}

func TestCacheReportPricesEachRowAtItsOwnInputPrice(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := consumptionSeed{keyID: key, tokenID: token, accountID: account, siteID: site, queuedAt: now.Add(-time.Hour).Unix()}

	first := base
	first.requestID, first.sequence, first.model, first.day, first.status, first.matchedAt = "r1", 1, "gpt-a", "2026-12-04", "matched", now.Unix()
	first.billing = cacheBilling()
	seedConsumption(t, s, first)

	// A second model has a different input price (10 USD/MTok): its cache write
	// is a loss, and the window net must use each row's own unit price rather
	// than a blended one.
	second := base
	second.requestID, second.sequence, second.model, second.day, second.status, second.matchedAt = "r2", 1, "gpt-b", "2026-12-04", "matched", now.Unix()
	second.billing = domain.UpstreamBilling{
		Status: "matched", CostSource: "actual_cost",
		ActualCostUSD: money("0.0225"), ListedCostUSD: money("0.0225"),
		Input: count(1000), Output: count(0), CacheRead: count(0), CacheCreation: count(1000),
		InputCostUSD: money("0.01"), OutputCostUSD: money("0"),
		CacheReadCostUSD: money("0"), CacheCreationCostUSD: money("0.0125"),
	}
	seedConsumption(t, s, second)

	report, err := s.CacheReport(context.Background(), ConsumptionFilter{Start: "2026-12-04", End: "2026-12-04"}, now)
	require.NoError(t, err)
	totals := report.Totals
	require.EqualValues(t, 2, totals.Matched, "totals=%+v", totals)
	require.EqualValues(t, 0, totals.Unpriced)
	require.EqualValues(t, 0, totals.Unreported)
	require.EqualValues(t, 2, totals.SavingsRows)

	// Prompt is the cache denominator: input + read + write, output excluded.
	require.EqualValues(t, 2000, totals.Input, "totals=%+v", totals)
	require.EqualValues(t, 4000, totals.CacheRead, "totals=%+v", totals)
	require.EqualValues(t, 3000, totals.CacheCreation, "totals=%+v", totals)
	require.EqualValues(t, 500, totals.Output, "totals=%+v", totals)
	require.EqualValues(t, 9000, totals.Prompt, "totals=%+v", totals)

	// Row 1: 4000 reads at 3/M − 1.2m = 10.8m saved; 2000 writes at 3/M − 7.5m
	// = 1.5m premium. Row 2: no reads, 1000 writes at 10/M − 12.5m = 2.5m premium.
	require.EqualValues(t, "0.0108", *totals.GrossSavedUSD, "totals=%+v", totals)
	require.EqualValues(t, "0.004", *totals.WritePremiumUSD, "totals=%+v", totals)
	require.EqualValues(t, "0.0068", *totals.NetSavedUSD, "a blended input price would not give 0.0068")
	require.EqualValues(t, "0.0212", *totals.CacheCostUSD, "read + creation cost over both rows")
	require.EqualValues(t, "0.0417", *totals.ListedCostUSD)

	require.EqualValues(t, 1, len(report.Days), "days=%+v", report.Days)
	require.EqualValues(t, "today", report.Days[0].State, "day=%+v", report.Days[0])
	require.EqualValues(t, 9000, report.Days[0].Prompt, "day=%+v", report.Days[0])

	require.EqualValues(t, 1, len(report.Sites), "sites=%+v", report.Sites)
	require.EqualValues(t, "sub", report.Sites[0].Name)
	require.EqualValues(t, 1, len(report.Accounts), "accounts=%+v", report.Accounts)
	require.EqualValues(t, "acct", report.Accounts[0].Name)
	require.EqualValues(t, 1, len(report.Tokens), "tokens=%+v", report.Tokens)
	require.EqualValues(t, "upstream key", report.Tokens[0].Name)
	require.EqualValues(t, 1, len(report.Keys), "keys=%+v", report.Keys)
	require.EqualValues(t, "client key", report.Keys[0].Name)
	require.EqualValues(t, 2, len(report.Models), "models=%+v", report.Models)
	// The busiest prompt side sorts first, so an operator sees the scope that
	// matters most without sorting a table.
	require.EqualValues(t, "gpt-a", report.Models[0].Name, "models=%+v", report.Models)
	require.EqualValues(t, "0.0093", *report.Models[0].NetSavedUSD, "models=%+v", report.Models)
	require.EqualValues(t, "-0.0025", *report.Models[1].NetSavedUSD, "a losing cache keeps its negative sign")
}

func TestCacheReportNeverReadsMissingFieldsAsZero(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := consumptionSeed{keyID: key, tokenID: token, accountID: account, siteID: site, queuedAt: now.Add(-time.Hour).Unix()}

	// Settled but the provider reported none of the prompt-side classes: the row
	// is counted as partially reported, and no rate can be derived from it.
	blank := base
	blank.requestID, blank.sequence, blank.model, blank.day, blank.status, blank.matchedAt = "r1", 1, "gpt-a", "2026-12-04", "matched", now.Unix()
	blank.billing = domain.UpstreamBilling{Status: "matched", CostSource: "actual_cost", ActualCostUSD: money("0.5")}
	seedConsumption(t, s, blank)

	pending := base
	pending.requestID, pending.sequence, pending.model, pending.day, pending.status = "r2", 1, "gpt-a", "2026-12-04", "pending"
	pending.billing = domain.UpstreamBilling{Status: "pending"}
	seedConsumption(t, s, pending)

	unknown := base
	unknown.requestID, unknown.sequence, unknown.model, unknown.day, unknown.status = "r3", 1, "gpt-a", "2026-12-04", "unmatchable"
	unknown.billing = domain.UpstreamBilling{Status: "unmatchable", ReconcileError: "upstream_client_request_id_missing"}
	seedConsumption(t, s, unknown)

	rejected := base
	rejected.requestID, rejected.sequence, rejected.model, rejected.day, rejected.status = "r4", 1, "gpt-a", "2026-12-04", "not_applicable"
	rejected.billing = domain.UpstreamBilling{Status: "not_applicable", ActualCostUSD: money("0")}
	seedConsumption(t, s, rejected)

	report, err := s.CacheReport(context.Background(), ConsumptionFilter{Start: "2026-12-04", End: "2026-12-04"}, now)
	require.NoError(t, err)
	totals := report.Totals
	require.EqualValues(t, 1, totals.Matched)
	require.EqualValues(t, 1, totals.Unreported, "a settled row with no prompt-side fields must be disclosed")
	require.EqualValues(t, 1, totals.Pending)
	require.EqualValues(t, 1, totals.Unknown)
	require.EqualValues(t, 1, totals.NotApplicable)
	require.EqualValues(t, 0, totals.Prompt)
	// Unknown is not zero: no savings figure exists at all, so it stays nil
	// instead of claiming that caching saved nothing.
	require.Nil(t, totals.NetSavedUSD, "totals=%+v", totals)
	require.Nil(t, totals.GrossSavedUSD, "totals=%+v", totals)
	require.Nil(t, totals.CacheCostUSD, "totals=%+v", totals)
	require.EqualValues(t, 0, totals.SavingsRows)
}

func TestCacheReportUnpricedSettledRowKeepsItsTokens(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := consumptionSeed{keyID: key, tokenID: token, accountID: account, siteID: site, queuedAt: now.Add(-time.Hour).Unix()}

	// Matched without an amount: the call happened and its tokens are facts, so
	// they stay in the picture while the money is reported as missing.
	row := base
	row.requestID, row.sequence, row.model, row.day, row.status, row.matchedAt = "r1", 1, "gpt-a", "2026-12-03", "matched", now.Unix()
	row.billing = domain.UpstreamBilling{
		Status: "matched", CostSource: "rate_derived",
		Input: count(10), Output: count(2), CacheRead: count(5), CacheCreation: count(1),
		InputCostUSD: money("0.00003"), CacheReadCostUSD: money("0.0000015"),
		CacheCreationCostUSD: money("0.00000375"), OutputCostUSD: money("0.00003"),
	}
	seedConsumption(t, s, row)

	report, err := s.CacheReport(context.Background(), ConsumptionFilter{Start: "2026-12-03", End: "2026-12-03"}, now)
	require.NoError(t, err)
	require.EqualValues(t, 0, report.Totals.Matched)
	require.EqualValues(t, 1, report.Totals.Unpriced)
	require.EqualValues(t, 16, report.Totals.Prompt)
	// The row carries an input price, so savings are still computable; the money
	// total itself is not.
	require.EqualValues(t, 1, report.Totals.SavingsRows)
	require.EqualValues(t, "0.0000135", *report.Totals.GrossSavedUSD)
	require.Nil(t, report.Totals.ListedCostUSD, "the provider gave no listed total, so it stays unknown")
}

func TestCacheReportFiltersAndWindowValidation(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := consumptionSeed{keyID: key, tokenID: token, accountID: account, siteID: site, queuedAt: now.Add(-time.Hour).Unix()}

	first := base
	first.requestID, first.sequence, first.model, first.day, first.status, first.matchedAt = "r1", 1, "gpt-a", "2026-12-04", "matched", now.Unix()
	first.billing = cacheBilling()
	seedConsumption(t, s, first)

	second := base
	second.requestID, second.sequence, second.model, second.day, second.status, second.matchedAt = "r2", 1, "gpt-b", "2026-12-03", "matched", now.Unix()
	second.billing = cacheBilling()
	seedConsumption(t, s, second)

	report, err := s.CacheReport(context.Background(), ConsumptionFilter{Start: "2026-12-03", End: "2026-12-04", SiteID: site, AccountID: account, TokenID: token, KeyID: key}, now)
	require.NoError(t, err)
	require.EqualValues(t, 2, report.Totals.Matched, "all four filters describe the same row scope")
	require.EqualValues(t, 2, len(report.Models))

	// A filter for a different site yields an empty, well-formed report.
	report, err = s.CacheReport(context.Background(), ConsumptionFilter{Start: "2026-12-03", End: "2026-12-04", SiteID: site + 99}, now)
	require.NoError(t, err)
	require.EqualValues(t, 0, report.Totals.Matched)
	require.Empty(t, report.Models)
	require.EqualValues(t, 2, len(report.Days), "the window still has one row per day")

	if _, err = s.CacheReport(context.Background(), ConsumptionFilter{Start: "2026-12-05", End: "2026-12-01"}, now); err == nil {
		t.Fatal("reversed window must be rejected")
	}
	if _, err = s.CacheReport(context.Background(), ConsumptionFilter{Start: "2020-01-01", End: "2026-12-01"}, now); err == nil {
		t.Fatal("window outside the 31-day range must be rejected")
	}
}
