package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

type probeSeed struct {
	siteID, accountID, tokenID int64
	model                      string
	at                         time.Time
	cost, rate                 string
	input, output              int64
	cacheRead, cacheWrite      int64
}

// seedProbeEvent writes one probe event. cost/rate stay empty for a probe whose
// provider amount was never matched — the case the page must not read as zero.
func seedProbeEvent(t *testing.T, s *Store, v probeSeed) {
	t.Helper()
	_, err := s.DB.Exec(`INSERT INTO model_pool_probe_events(site_id,account_id,token_id,model,started_at,finished_at,status,
		cost_usd,rate_multiplier,cost_source,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,external_id,detail)
		VALUES(?,?,?,?,?,?,'ok',?,?,?,?,?,?,?,?,'')`,
		v.siteID, v.accountID, v.tokenID, v.model, v.at.Unix(), v.at.Unix(),
		v.cost, v.rate, probeCostSource(v.cost), v.input, v.output, v.cacheRead, v.cacheWrite, "client-"+v.model)
	require.NoError(t, err)
}

func probeCostSource(cost string) string {
	if cost == "" {
		return ""
	}
	return "actual"
}

func dayStart(t *testing.T, key string) time.Time {
	t.Helper()
	day, err := bizclock.ParseDayKey(key)
	require.NoError(t, err)
	return day
}

// Probe calls are billed by the same provider and must reach the window total,
// while the business amount keeps meaning "what downstream traffic cost".
func TestConsumptionReportAddsProbeSpendOnTopOfBusinessTraffic(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seedConsumption(t, s, consumptionSeed{
		requestID: "r1", sequence: 1, model: "gpt-a", day: "2026-12-01", status: "matched",
		keyID: key, tokenID: token, accountID: account, siteID: site, queuedAt: now.Add(-72 * time.Hour).Unix(), matchedAt: now.Unix(),
		billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.1"), ListedCostUSD: money("0.12"),
			CostSource: "actual_cost", Input: count(100), Output: count(50)},
	})
	day := dayStart(t, "2026-12-01")
	// Priced probe: billed 0.05 at a 2x multiplier, i.e. 0.025 of list price.
	seedProbeEvent(t, s, probeSeed{siteID: site, accountID: account, tokenID: token, model: "GPT-A", at: day.Add(9 * time.Hour),
		cost: "0.05", rate: "2", input: 20, output: 10})
	// Unpriced probe: tokens spent, amount never matched.
	seedProbeEvent(t, s, probeSeed{siteID: site, accountID: account, tokenID: token, model: "GPT-A", at: day.Add(10 * time.Hour),
		input: 5, output: 5, cacheRead: 3, cacheWrite: 2})

	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-01"}, now)
	require.NoError(t, err)

	require.Equal(t, "0.1", *report.Totals.ActualUSD, "the business amount must not absorb probe spend")
	require.Equal(t, "0.15", *report.Totals.CombinedActualUSD, "the headline figure is what the provider billed")
	require.Equal(t, "0.145", *report.Totals.CombinedListedUSD)
	require.Equal(t, "0.05", *report.Totals.Probe.ActualUSD)
	require.Equal(t, 2, report.Totals.Probe.Calls)
	require.Equal(t, 1, report.Totals.Probe.Unpriced, "an unmatched probe is counted, never priced at zero")
	require.Equal(t, int64(25), report.Totals.Probe.Input)
	require.Equal(t, int64(3), report.Totals.Probe.CacheRead)
	require.Equal(t, int64(2), report.Totals.Probe.CacheCreation, "tokens are recorded even when the amount is missing")
	require.Equal(t, 1, report.Totals.Matched, "Matched still counts provider log rows of downstream traffic")
	require.Equal(t, 1, report.Totals.Requests)

	require.Len(t, report.Days, 1)
	require.Equal(t, "0.15", *report.Days[0].CombinedActualUSD)
	require.Equal(t, 2, report.Days[0].Probe.Calls)
	require.Equal(t, "settled", report.Days[0].State)

	// The model name arrives in the catalogue's spelling and the ledger's lower
	// case; both must land on one row, otherwise the table would split it in two.
	require.Len(t, report.Models, 1)
	require.Equal(t, "gpt-a", report.Models[0].Name)
	require.Equal(t, "0.15", *report.Models[0].CombinedActualUSD)
	require.Equal(t, "0.05", *report.Models[0].Probe.ActualUSD)

	// Every dimension has to add up to the same total, probe money included.
	require.Equal(t, "0.15", *report.Sites[0].CombinedActualUSD)
	require.Equal(t, "0.15", *report.Accounts[0].CombinedActualUSD)
	require.Equal(t, "0.15", *report.Tokens[0].CombinedActualUSD)
	require.Equal(t, "0.1", *report.Keys[0].CombinedActualUSD, "a probe has no downstream key")
	require.Equal(t, 0, report.Keys[0].Probe.Calls)
	require.Equal(t, 2, report.Totals.Probe.Calls)
}

// A probe is not downstream traffic: filtering by a key must drop it rather than
// attribute someone else's spend to that key.
func TestConsumptionReportDropsProbeSpendWhenFilteringByDownstreamKey(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seedConsumption(t, s, consumptionSeed{
		requestID: "r1", sequence: 1, model: "gpt-a", day: "2026-12-01", status: "matched",
		keyID: key, tokenID: token, accountID: account, siteID: site, queuedAt: now.Add(-72 * time.Hour).Unix(), matchedAt: now.Unix(),
		billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.1"), CostSource: "actual_cost"},
	})
	day := dayStart(t, "2026-12-01")
	seedProbeEvent(t, s, probeSeed{siteID: site, accountID: account, tokenID: token, model: "gpt-a", at: day.Add(time.Hour),
		cost: "0.05", input: 10, output: 10})

	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-01", KeyID: key}, now)
	require.NoError(t, err)
	require.Equal(t, 0, report.Totals.Probe.Calls)
	require.Equal(t, "0.1", *report.Totals.CombinedActualUSD)

	// The other filters keep the probe slice, and it narrows the same way.
	bySite, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-01", SiteID: site}, now)
	require.NoError(t, err)
	require.Equal(t, 1, bySite.Totals.Probe.Calls)
	byModel, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-01", Model: "gpt-a"}, now)
	require.NoError(t, err)
	require.Equal(t, 1, byModel.Totals.Probe.Calls, "the model filter matches the case the ledger stores")
	other, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-01", Model: "gpt-z"}, now)
	require.NoError(t, err)
	require.Equal(t, 0, other.Totals.Probe.Calls)
}

// A day whose only bill is a probe is billed, so it must not render as "no
// records" while the trend shows money for it.
func TestConsumptionReportKeepsProbeOnlyDayOutOfTheEmptyState(t *testing.T) {
	s, site, account, token, _ := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seedProbeEvent(t, s, probeSeed{siteID: site, accountID: account, tokenID: token, model: "gpt-p",
		at: dayStart(t, "2026-12-02").Add(8 * time.Hour), cost: "0.2", rate: "1", input: 7, output: 3})

	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-02"}, now)
	require.NoError(t, err)
	require.Equal(t, "empty", report.Days[0].State, "a day with no traffic and no probe stays empty")
	require.Equal(t, "settled", report.Days[1].State)
	require.Nil(t, report.Days[1].ActualUSD)
	require.Equal(t, "0.2", *report.Days[1].CombinedActualUSD)
	require.Equal(t, "0.2", *report.Totals.CombinedActualUSD)
	require.Nil(t, report.Totals.ActualUSD, "business spend stays unknown rather than zero")
	require.Len(t, report.Sites, 1, "a probe-only site still appears, or the tables would not add up")
}

// The day key of a probe comes from its start instant in the business zone: an
// event one minute before local midnight belongs to the previous day.
func TestConsumptionReportBucketsProbesByBusinessDay(t *testing.T) {
	s, site, account, token, _ := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	boundary := dayStart(t, "2026-12-01")
	seedProbeEvent(t, s, probeSeed{siteID: site, accountID: account, tokenID: token, model: "gpt-a",
		at: boundary.Add(-time.Minute), cost: "0.3", input: 1, output: 1})
	seedProbeEvent(t, s, probeSeed{siteID: site, accountID: account, tokenID: token, model: "gpt-a",
		at: boundary.Add(time.Minute), cost: "0.3", input: 1, output: 1})

	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-01"}, now)
	require.NoError(t, err)
	require.Equal(t, 1, report.Totals.Probe.Calls)
	require.Equal(t, "0.3", *report.Totals.CombinedActualUSD)
}
