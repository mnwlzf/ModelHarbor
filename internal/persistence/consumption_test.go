package persistence

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

type consumptionSeed struct {
	requestID string
	sequence  int
	model     string
	day       string
	status    string
	billing   domain.UpstreamBilling
	queuedAt  int64
	matchedAt int64
	keyID     int64
	tokenID   int64
	accountID int64
	siteID    int64
}

func consumptionStore(t *testing.T) (*Store, int64, int64, int64, int64) {
	t.Helper()
	vault, _ := secure.New(make([]byte, 32))
	store, err := Open(filepath.Join(t.TempDir(), "consumption.db"), vault)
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

func seedConsumption(t *testing.T, s *Store, v consumptionSeed) {
	t.Helper()
	_, err := s.DB.Exec(`INSERT OR IGNORE INTO proxy_requests(id,key_id,route_id,started_at,status,data) VALUES(?,?,0,?,'succeeded','{}')`,
		v.requestID, v.keyID, v.day+"T00:00:00Z")
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES(?,?,?,0,'succeeded','{}')`,
		v.requestID, v.sequence, v.tokenID)
	require.NoError(t, err)
	raw, err := json.Marshal(v.billing)
	require.NoError(t, err)
	upstream := "client:" + v.requestID
	_, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing,matched_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		v.requestID, v.sequence, v.accountID, v.siteID, "https://example.test", upstream, v.model, v.day, v.queuedAt, v.status, string(raw), v.matchedAt)
	require.NoError(t, err)
}

func money(v string) *string { return &v }

func TestConsumptionReportSumsProviderAmountsExactly(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	queued := now.Add(-48 * time.Hour).Unix()
	base := consumptionSeed{keyID: key, tokenID: token, accountID: account, siteID: site, queuedAt: queued}
	first := base
	first.requestID, first.sequence, first.model, first.day, first.status, first.matchedAt = "r1", 1, "gpt-a", "2026-12-01", "matched", now.Unix()
	first.billing = domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.0002663967"), ListedCostUSD: money("0.0003"), CostSource: "actual_cost", Input: count(10), Output: count(20), CacheRead: count(5), CacheCreation: count(1)}
	seedConsumption(t, s, first)
	second := base
	second.requestID, second.sequence, second.model, second.day, second.status, second.matchedAt = "r2", 1, "gpt-a", "2026-12-01", "matched", now.Unix()
	second.billing = domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.0000000001"), CostSource: "actual_cost"}
	seedConsumption(t, s, second)
	// A quota-derived amount is still a provider amount, but it is counted so the
	// page can label it instead of implying an exact USD charge.
	third := base
	third.requestID, third.sequence, third.model, third.day, third.status, third.matchedAt = "r3", 1, "gpt-b", "2026-12-02", "matched", now.Unix()
	third.billing = domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.000004"), ListedCostUSD: money("0.000004"), QuotaUnits: count(2), CostSource: "quota_derived"}
	seedConsumption(t, s, third)
	pending := base
	pending.requestID, pending.sequence, pending.model, pending.day, pending.status = "r4", 1, "gpt-b", "2026-12-02", "pending"
	pending.billing = domain.UpstreamBilling{Status: "pending"}
	seedConsumption(t, s, pending)
	unmatchable := base
	unmatchable.requestID, unmatchable.sequence, unmatchable.model, unmatchable.day, unmatchable.status = "r5", 1, "gpt-b", "2026-12-02", "unmatchable"
	unmatchable.billing = domain.UpstreamBilling{Status: "unmatchable", ReconcileError: "upstream_client_request_id_missing"}
	seedConsumption(t, s, unmatchable)
	rejected := base
	rejected.requestID, rejected.sequence, rejected.model, rejected.day, rejected.status = "r6", 1, "gpt-a", "2026-12-01", "not_applicable"
	rejected.billing = domain.UpstreamBilling{Status: "not_applicable", ActualCostUSD: money("0"), CostSource: "explicit_rejection"}
	seedConsumption(t, s, rejected)

	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-02"}, now)
	require.NoError(t, err)
	if report.Totals.ActualUSD == nil || *report.Totals.ActualUSD != "0.0002703968" {
		t.Fatalf("actual=%v", report.Totals.ActualUSD)
	}
	if report.Totals.ListedUSD == nil || *report.Totals.ListedUSD != "0.000304" {
		t.Fatalf("listed=%v", report.Totals.ListedUSD)
	}
	if report.Totals.Requests != 3 || report.Totals.Matched != 3 || report.Totals.QuotaDerived != 1 ||
		report.Totals.Pending != 1 || report.Totals.Unknown != 1 || report.Totals.NotApplicable != 1 {
		t.Fatalf("totals=%+v", report.Totals)
	}
	if report.Totals.Input != 10 || report.Totals.Output != 20 || report.Totals.CacheRead != 5 || report.Totals.CacheCreation != 1 {
		t.Fatalf("usage=%+v", report.Totals)
	}
	if report.Window.Days != 2 || len(report.Days) != 2 || report.Window.TimeZone != bizclock.Name() {
		t.Fatalf("window=%+v days=%d", report.Window, len(report.Days))
	}
	if report.Days[0].State != "settled" || report.Days[0].ActualUSD == nil || *report.Days[0].ActualUSD != "0.0002663968" {
		t.Fatalf("day1=%+v", report.Days[0])
	}
	if report.Days[1].State != "partial" || report.Days[1].Pending != 1 || report.Days[1].Unknown != 1 {
		t.Fatalf("day2=%+v", report.Days[1])
	}
	if len(report.Models) != 2 || report.Models[0].Name != "gpt-a" || report.Models[0].Matched != 2 {
		t.Fatalf("models=%+v", report.Models)
	}
	if len(report.Sites) != 1 || report.Sites[0].Name != "sub" || len(report.Accounts) != 1 || report.Accounts[0].Name != "acct" {
		t.Fatalf("sites=%+v accounts=%+v", report.Sites, report.Accounts)
	}
	if len(report.Tokens) != 1 || report.Tokens[0].Name != "upstream key" || len(report.Keys) != 1 || report.Keys[0].Name != "client key" {
		t.Fatalf("tokens=%+v keys=%+v", report.Tokens, report.Keys)
	}
}

func count(v int64) *int64 { return &v }

func TestConsumptionReportKeepsUnknownAmountsEmpty(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seed := consumptionSeed{requestID: "r1", sequence: 1, model: "gpt", day: "2026-12-03", status: "pending",
		billing: domain.UpstreamBilling{Status: "pending"}, queuedAt: now.Add(-time.Hour).Unix(),
		keyID: key, tokenID: token, accountID: account, siteID: site}
	seedConsumption(t, s, seed)
	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-03", End: "2026-12-04"}, now)
	require.NoError(t, err)
	if report.Totals.ActualUSD != nil || report.Totals.ListedUSD != nil || report.Totals.Matched != 0 {
		t.Fatalf("totals must stay unknown: %+v", report.Totals)
	}
	if report.Days[0].ActualUSD != nil || report.Days[0].State != "partial" {
		t.Fatalf("day must not be zero: %+v", report.Days[0])
	}
	if report.Days[1].ActualUSD != nil || report.Days[1].State != "today" {
		t.Fatalf("today=%+v", report.Days[1])
	}
	if len(report.Models) != 1 || report.Models[0].ActualUSD != nil || report.Models[0].Pending != 1 {
		t.Fatalf("models=%+v", report.Models)
	}
}

func TestConsumptionReportFiltersByOwnership(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	ctx := context.Background()
	otherAccount, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "other", Enabled: true}, "management-2")
	require.NoError(t, err)
	otherToken, err := s.CreateAccountToken(ctx, otherAccount, "other key", "sk-other", true)
	require.NoError(t, err)
	otherKey, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "other client"})
	require.NoError(t, err)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, seed := range []consumptionSeed{
		{requestID: "r1", sequence: 1, model: "gpt-a", day: "2026-12-02", status: "matched", matchedAt: now.Unix(),
			billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("1")}, keyID: key, tokenID: token, accountID: account, siteID: site},
		{requestID: "r2", sequence: 1, model: "gpt-b", day: "2026-12-02", status: "matched", matchedAt: now.Unix(),
			billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("2")}, keyID: otherKey.ID, tokenID: otherToken, accountID: otherAccount, siteID: site},
	} {
		seedConsumption(t, s, seed)
	}
	for _, filter := range []ConsumptionFilter{
		{Start: "2026-12-01", End: "2026-12-03", AccountID: otherAccount},
		{Start: "2026-12-01", End: "2026-12-03", TokenID: otherToken},
		{Start: "2026-12-01", End: "2026-12-03", KeyID: otherKey.ID},
	} {
		report, err := s.ConsumptionReport(ctx, filter, now)
		require.NoError(t, err)
		if report.Totals.ActualUSD == nil || *report.Totals.ActualUSD != "2" || report.Totals.Matched != 1 {
			t.Fatalf("filter=%+v totals=%+v", filter, report.Totals)
		}
	}
	report, err := s.ConsumptionReport(ctx, ConsumptionFilter{Start: "2026-12-01", End: "2026-12-03", Model: "gpt-a"}, now)
	if err != nil || report.Totals.ActualUSD == nil || *report.Totals.ActualUSD != "1" {
		t.Fatalf("model filter: %+v %v", report.Totals, err)
	}
	if len(report.Sites) != 1 || report.Sites[0].Matched != 1 {
		t.Fatalf("sites=%+v", report.Sites)
	}
}

func TestConsumptionRecordsPaginateAndOrder(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for i, day := range []string{"2026-12-01", "2026-12-02", "2026-12-03"} {
		seedConsumption(t, s, consumptionSeed{requestID: "r" + strconv.Itoa(i+1), sequence: 1, model: "gpt", day: day,
			status: "matched", matchedAt: now.Add(time.Duration(i) * time.Hour).Unix(),
			billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.5"), Input: count(1)},
			keyID:   key, tokenID: token, accountID: account, siteID: site})
	}
	page, err := s.ConsumptionRecords(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-03"}, now, 1, 2)
	require.NoError(t, err)
	if page.Total != 3 || len(page.Items) != 2 || page.Items[0].Day != "2026-12-03" {
		t.Fatalf("page=%+v", page)
	}
	if page.Items[0].ActualUSD == nil || *page.Items[0].ActualUSD != "0.5" || page.Items[0].SiteName != "sub" || page.Items[0].KeyName != "client key" {
		t.Fatalf("item=%+v", page.Items[0])
	}
	second, err := s.ConsumptionRecords(context.Background(), ConsumptionFilter{Start: "2026-12-01", End: "2026-12-03"}, now, 2, 2)
	if err != nil || len(second.Items) != 1 || second.Items[0].Day != "2026-12-01" {
		t.Fatalf("page2=%+v %v", second, err)
	}
}

func TestConsumptionFreshnessReportsCollectionState(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seedConsumption(t, s, consumptionSeed{requestID: "r1", sequence: 1, model: "gpt", day: "2026-12-04",
		status: "matched", matchedAt: now.Add(-90 * time.Second).Unix(),
		billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.25")},
		keyID:   key, tokenID: token, accountID: account, siteID: site})
	seedConsumption(t, s, consumptionSeed{requestID: "r2", sequence: 1, model: "gpt", day: "2026-12-04",
		status: "pending", queuedAt: now.Add(-30 * time.Minute).Unix(),
		billing: domain.UpstreamBilling{Status: "pending"},
		keyID:   key, tokenID: token, accountID: account, siteID: site})
	_, err := s.DB.Exec(`INSERT INTO billing_tasks(account_id,model,day,next_at,last_at,active_until) VALUES(?,'gpt','2026-12-04',?,?,?)`,
		account, now.Add(3*time.Minute).Unix(), now.Add(-time.Minute).Unix(), now.Add(time.Hour).Unix())
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES(?,0,1,'upstream_unauthorized')`, "account:"+strconv.FormatInt(account, 10))
	require.NoError(t, err)
	// A gate left behind by a deleted account must not look like an active pause.
	_, err = s.DB.Exec(`INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES('account:9999',0,1,'account_deleted')`)
	require.NoError(t, err)
	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-04", End: "2026-12-04"}, now)
	require.NoError(t, err)
	f := report.Freshness
	if f.Pending != 1 || f.PausedAccounts != 1 || f.TargetSeconds != ConsumptionTargetSeconds {
		t.Fatalf("freshness=%+v", f)
	}
	// The stamps are rendered in the business zone, so compare instants rather
	// than literal offsets: the configured zone is what changes here.
	stampInstant := func(raw string) time.Time {
		at, err := time.Parse(time.RFC3339, raw)
		require.NoError(t, err, "stamp must stay RFC3339: %q", raw)
		return at.UTC()
	}
	require.Equal(t, now.Add(-90*time.Second).UTC(), stampInstant(f.LastMatchedAt), "lastMatched=%q", f.LastMatchedAt)
	require.Equal(t, now.Add(-30*time.Minute).UTC(), stampInstant(f.OldestPendingAt), "oldest=%q", f.OldestPendingAt)
	require.Equal(t, now.Add(3*time.Minute).UTC(), stampInstant(f.NextAttemptAt), "next=%q", f.NextAttemptAt)
	require.NotEqualValues(t, "", f.LastCollectionAt, "collection heartbeat missing")
}

// A deleted account must not turn the ledger into "账号 #id": the attempt snapshot
// still carries the site and account names that produced the row, and every group
// keeps the site it belongs to.
func TestConsumptionNamesFallBackToAttemptSnapshot(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := consumptionSeed{sequence: 1, model: "gpt", day: "2026-12-03", status: "matched",
		matchedAt: now.Unix(), billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.5")},
		keyID: key, tokenID: token, accountID: account, siteID: site}
	first := base
	first.requestID = "r1"
	seedConsumption(t, s, first)
	second := base
	second.requestID = "r2"
	seedConsumption(t, s, second)
	// Both accounts and their keys were deleted inside the reconciliation window.
	_, err := s.DB.Exec(`UPDATE billing_pending SET account_id=9999 WHERE request_id IN ('r1','r2')`)
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE proxy_attempts SET token_id=9999,data=? WHERE request_id='r1'`, `{"siteName":"站点快照","accountName":"账号快照"}`)
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE proxy_attempts SET token_id=9998,data=? WHERE request_id='r2'`, `{"siteName":"站点快照"}`)
	require.NoError(t, err)

	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-03", End: "2026-12-04"}, now)
	require.NoError(t, err)
	require.EqualValues(t, 1, len(report.Accounts), "accounts=%+v", report.Accounts)
	require.Equal(t, "账号快照", report.Accounts[0].Name, "deleted account name not recovered: %+v", report.Accounts[0])
	require.EqualValues(t, site, report.Accounts[0].SiteID, "account group lost its site: %+v", report.Accounts[0])
	require.EqualValues(t, site, report.Tokens[0].SiteID, "token group lost its site: %+v", report.Tokens[0])
	require.EqualValues(t, site, report.Keys[0].SiteID, "key group lost its site: %+v", report.Keys[0])
	byToken := map[int64]domain.ConsumptionGroup{}
	for _, item := range report.Tokens {
		byToken[item.TokenID] = item
	}
	require.Equal(t, "sub / 账号快照", byToken[9999].Detail, "%+v", byToken[9999])
	// Only the site is known for the second row: a dangling "站点 / " is a non-empty
	// string the page cannot filter out, so the missing half is dropped instead.
	require.Equal(t, "sub", byToken[9998].Detail, "dangling separator kept: %q", byToken[9998].Detail)
}

// A negative provider amount is not a real bill. Treating it as a value silently
// reduced the window total, so every numeric source reports it as missing.
func TestConsumptionNegativeAmountIsUnknown(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := consumptionSeed{sequence: 1, model: "gpt", day: "2026-12-03", status: "matched",
		matchedAt: now.Unix(), keyID: key, tokenID: token, accountID: account, siteID: site}
	for _, tc := range []struct{ request, billing string }{
		{"r1", `{"status":"matched","actualCostUsd":"-0.5"}`},
		{"r2", `{"status":"matched","actualCostUsd":-2}`},
		{"r3", `{"status":"matched","actualCostUsd":1.25}`},
	} {
		seed := base
		seed.requestID = tc.request
		seed.billing = domain.UpstreamBilling{Status: "matched"}
		seedConsumption(t, s, seed)
		_, err := s.DB.Exec(`UPDATE billing_pending SET billing=? WHERE request_id=?`, tc.billing, tc.request)
		require.NoError(t, err)
	}
	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-03", End: "2026-12-04"}, now)
	require.NoError(t, err)
	require.NotNil(t, report.Totals.ActualUSD)
	require.Equal(t, "1.25", *report.Totals.ActualUSD, "negative amount summed: %+v", report.Totals)
	require.EqualValues(t, 1, report.Totals.Matched, "%+v", report.Totals)
	require.EqualValues(t, 2, report.Totals.Unknown, "negative amounts not reported as unknown: %+v", report.Totals)
}

// "Has an amount" is not "is settled": a pending or expired row that still carries
// a provisional amount must not be counted as a confirmed charge, while a
// quota-derived estimate stays counted and flagged so the page can label it.
func TestConsumptionBillableRequiresMatchedStatus(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	base := consumptionSeed{sequence: 1, model: "gpt", day: "2026-12-03", matchedAt: now.Unix(),
		keyID: key, tokenID: token, accountID: account, siteID: site}
	pending := base
	pending.requestID, pending.status = "r1", "pending"
	pending.billing = domain.UpstreamBilling{Status: "pending", ActualCostUSD: money("1.5")}
	seedConsumption(t, s, pending)
	expired := base
	expired.requestID, expired.status = "r2", "expired"
	expired.billing = domain.UpstreamBilling{Status: "expired", ActualCostUSD: money("2")}
	seedConsumption(t, s, expired)
	rejected := base
	rejected.requestID, rejected.status = "r3", "not_applicable"
	rejected.billing = domain.UpstreamBilling{Status: "not_applicable", ActualCostUSD: money("0"), CostSource: "explicit_rejection"}
	seedConsumption(t, s, rejected)
	derived := base
	derived.requestID, derived.status = "r4", "matched"
	derived.billing = domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.25"), QuotaUnits: count(3), CostSource: "quota_derived"}
	seedConsumption(t, s, derived)

	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-03", End: "2026-12-04"}, now)
	require.NoError(t, err)
	require.NotNil(t, report.Totals.ActualUSD)
	require.Equal(t, "0.25", *report.Totals.ActualUSD, "unsettled amounts counted: %+v", report.Totals)
	require.EqualValues(t, 1, report.Totals.Matched, "%+v", report.Totals)
	require.EqualValues(t, 1, report.Totals.QuotaDerived, "quota-derived estimate lost: %+v", report.Totals)
	require.EqualValues(t, 1, report.Totals.Pending, "%+v", report.Totals)
	require.EqualValues(t, 1, report.Totals.Unknown, "expired row counted as settled: %+v", report.Totals)
	require.EqualValues(t, 1, report.Totals.NotApplicable, "%+v", report.Totals)
}

// The window is inclusive and bounded by the same number that validates it: the
// oldest answerable day must not be clamped into the window by one check and then
// rejected by the next.
func TestConsumptionWindowAcceptsOldestDay(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	// 31 days including both ends is exactly the documented window.
	f, _, err := ConsumptionFilter{Start: "2026-11-04", End: "2026-12-04"}.Normalize(now)
	require.NoError(t, err)
	require.Equal(t, "2026-11-04", f.Start)
	// One day of client skew below the oldest answerable day is clamped, not rejected.
	f, _, err = ConsumptionFilter{Start: "2026-11-03", End: "2026-12-04"}.Normalize(now)
	require.NoError(t, err, "oldest day rejected after being clamped: %v", err)
	require.Equal(t, "2026-11-04", f.Start)
	require.Equal(t, "2026-12-04", f.End)
	// Two days below it is genuinely outside the ledger window.
	_, _, err = ConsumptionFilter{Start: "2026-11-02", End: "2026-12-04"}.Normalize(now)
	require.Error(t, err)
}

func TestConsumptionWindowValidation(t *testing.T) {
	s, _, _, _, _ := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, filter := range []ConsumptionFilter{
		{Start: "2026-12-06", End: "2026-12-06"},
		{Start: "2026-12-03", End: "2026-12-01"},
		{Start: "2026-10-01", End: "2026-12-04"},
		{Start: "not-a-day", End: "2026-12-04"},
		{Start: "2026-11-01", End: "2026-12-04"},
	} {
		_, err := s.ConsumptionReport(context.Background(), filter, now)
		require.Error(t, err, "expected rejection for %+v", filter)
	}
	// One day of clock/timezone skew is tolerated and clamped to the server day,
	// so a client that already rolled over does not lose the whole page.
	report, err := s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-12-05", End: "2026-12-05"}, now)
	require.NoError(t, err, "one-day client skew rejected: %v", err)
	if report.Window.Start != "2026-12-04" || report.Window.End != "2026-12-04" {
		t.Fatalf("skewed window not clamped to the server day: %+v", report.Window)
	}
	_, err = s.ConsumptionReport(context.Background(), ConsumptionFilter{Start: "2026-11-04", End: "2026-12-04"}, now)
	require.NoError(t, err, "31 day window rejected: %v", err)
}

func TestConsumptionMigrationBackfillsMatchedTime(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	seedConsumption(t, s, consumptionSeed{requestID: "r1", sequence: 1, model: "gpt", day: "2026-12-03",
		status: "matched", matchedAt: 0,
		billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.5"), MatchedAt: now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)},
		keyID:   key, tokenID: token, accountID: account, siteID: site})
	_, err := s.DB.Exec(`DELETE FROM schema_migrations WHERE name='consumption_matched_at_v1'`)
	require.NoError(t, err)
	err = s.migrateConsumption()
	require.NoError(t, err)
	var matched int64
	err = s.DB.QueryRow(`SELECT matched_at FROM billing_pending WHERE request_id='r1'`).Scan(&matched)
	require.NoError(t, err)
	require.Equal(t, now.Add(-time.Hour).Unix(), matched, "matched_at=%d", matched)
	// A second run must not rewrite the value or re-run the backfill.
	err = s.migrateConsumption()
	require.NoError(t, err)
	var again int64
	if err := s.DB.QueryRow(`SELECT matched_at FROM billing_pending WHERE request_id='r1'`).Scan(&again); err != nil || again != matched {
		t.Fatalf("matched_at changed: %d %v", again, err)
	}
	// The freshness probe and the backfill filter by status alone; the day- and
	// scope-leading indexes cannot serve them.
	var indexes int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN ('billing_pending_status_idx','billing_pending_matched_idx')`).Scan(&indexes))
	require.EqualValues(t, 2, indexes, "status-leading indexes missing: %d", indexes)
}

// The consumption page is the provider's ledger, so the per class split has to be
// summed with the same exactness as the totals it decomposes.
func TestConsumptionReportSumsPerClassCosts(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	row := consumptionSeed{keyID: key, tokenID: token, accountID: account, siteID: site, queuedAt: now.Add(-48 * time.Hour).Unix()}
	row.requestID, row.sequence, row.model, row.day, row.status, row.matchedAt = "c1", 1, "gpt-a", "2026-12-01", "matched", now.Unix()
	row.billing = domain.UpstreamBilling{Status: "matched", CostSource: "actual_cost", CostCheck: domain.CostCheckOK,
		InputCostUSD: money("0.0000318"), OutputCostUSD: money("0.0022812"),
		CacheReadCostUSD: money("0.000000768"), CacheCreationCostUSD: money("0"),
		ListedCostUSD: money("0.002313768"), ActualCostUSD: money("0.0001156884"), RateMultiplier: money("0.05")}
	seedConsumption(t, s, row)

	filter := ConsumptionFilter{Start: "2026-12-01", End: "2026-12-01"}
	report, err := s.ConsumptionReport(context.Background(), filter, now)
	require.NoError(t, err)
	for _, c := range []struct {
		name string
		got  *string
		want string
	}{
		{"actual", report.Totals.ActualUSD, "0.0001156884"},
		{"listed", report.Totals.ListedUSD, "0.002313768"},
		{"input", report.Totals.InputCostUSD, "0.0000318"},
		{"output", report.Totals.OutputCostUSD, "0.0022812"},
		{"cacheRead", report.Totals.CacheReadCostUSD, "0.000000768"},
		{"cacheCreation", report.Totals.CacheCreationCostUSD, "0"},
	} {
		if c.got == nil || *c.got != c.want {
			t.Fatalf("%s=%v want %s", c.name, c.got, c.want)
		}
	}
	if report.Days[0].InputCostUSD == nil || *report.Days[0].InputCostUSD != "0.0000318" {
		t.Fatalf("day=%+v", report.Days[0])
	}
	if len(report.Models) != 1 || report.Models[0].OutputCostUSD == nil || *report.Models[0].OutputCostUSD != "0.0022812" {
		t.Fatalf("models=%+v", report.Models)
	}

	page, err := s.ConsumptionRecords(context.Background(), filter, now, 1, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	item := page.Items[0]
	for _, c := range []struct {
		name string
		got  *string
		want string
	}{
		{"input", item.InputCostUSD, "0.0000318"},
		{"output", item.OutputCostUSD, "0.0022812"},
		{"cacheRead", item.CacheReadCostUSD, "0.000000768"},
		{"cacheCreation", item.CacheCreationCostUSD, "0"},
		{"rate", item.RateMultiplier, "0.05"},
	} {
		if c.got == nil || *c.got != c.want {
			t.Fatalf("record %s=%v want %s", c.name, c.got, c.want)
		}
	}
	require.EqualValues(t, domain.CostCheckOK, item.CostCheck)
}
