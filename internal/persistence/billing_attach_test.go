package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// attachSeedRequest stores a downstream request with the given attempts using
// the regular gateway methods, so AttachBilling runs on rows a real request
// would leave behind.
func attachSeedRequest(t *testing.T, s *Store, keyID int64, id string, attempts ...domain.ProxyAttempt) {
	t.Helper()
	ctx := context.Background()
	started := time.Now().Add(-time.Minute)
	for i := range attempts {
		attempts[i].RequestID = id
		if attempts[i].StartedAt == "" {
			attempts[i].StartedAt = started.Format(time.RFC3339Nano)
		}
		if attempts[i].FinishedAt == "" {
			attempts[i].FinishedAt = started.Add(time.Second).Format(time.RFC3339Nano)
		}
		if attempts[i].Status == "" {
			attempts[i].Status = "succeeded"
		}
	}
	req := domain.ProxyRequest{ID: id, KeyID: keyID, RouteID: 1, Status: "running", StartedAt: started.Format(time.RFC3339Nano)}
	err := s.BeginProxyRequest(ctx, req)
	require.NoError(t, err)
	for i := range attempts {
		err := s.SaveAttempt(ctx, attempts[i])
		require.NoError(t, err)
	}
	req.Status, req.AttemptCount = "succeeded", len(attempts)
	err = s.FinishProxyRequest(ctx, req, 0, 0)
	require.NoError(t, err)
}

// attachInsertBilling writes a billing_pending row in the shape the ledger
// matcher (or the seeder) persists.
func attachInsertBilling(t *testing.T, s *Store, requestID string, sequence int, account int64, status, day string, billing domain.UpstreamBilling) {
	t.Helper()
	var site int64
	err := s.DB.QueryRow(`SELECT site_id FROM accounts WHERE id=?`, account).Scan(&site)
	require.NoError(t, err)
	raw, err := json.Marshal(billing)
	require.NoError(t, err)
	var matchedAt int64
	if at, err := time.Parse(time.RFC3339Nano, billing.MatchedAt); err == nil {
		matchedAt = at.Unix()
	}
	_, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing,matched_at)
 VALUES(?,?,?,?,'https://example.test',?,?,?,?,?,?,?)`,
		requestID, sequence, account, site, "client:"+requestID, "m", day, time.Now().Add(-time.Hour).Unix(), status, string(raw), matchedAt)
	require.NoError(t, err)
}

func attachDownstreamKey(t *testing.T, s *Store) int64 {
	t.Helper()
	key, _, err := s.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "attach", MaxRpm: 100, MaxInflight: 10})
	require.NoError(t, err)
	return key.ID
}

// A ledger row can match a request without carrying an amount. That is a
// terminal result: the request must not stay "pending" forever, and the
// consumption page must count it as unknown rather than as a zero charge.
func TestAttachBillingKeepsMatchedWithoutAmountOutOfPending(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedIsolationRequest(t, s, account, token, "no-amount", 0)
	err := s.SeedBillingPending(ctx, now)
	require.NoError(t, err)
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	// No ActualCostUSD and no QuotaUnits: the provider recorded the request but
	// no amount, which matchBillingCache persists as matched/nil.
	record := domain.Sub2APIUsageRecord{ID: 7, RequestID: "client:request-no-amount", Model: "m", CreatedAt: tasks[0].Day + "T00:00:02Z"}
	err = s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{record}, 1, now)
	require.NoError(t, err)
	if b, err := s.AttemptBilling(ctx, "no-amount", 1); err != nil || b.Status != "matched" || b.ActualCostUSD != nil {
		t.Fatalf("attempt=%+v err=%v", b, err)
	}
	detail, err := s.ProxyRequestDetail(ctx, "no-amount")
	require.NoError(t, err)
	got := detail.Request.Billing
	require.NotEqualValues(t, "pending", got.Status, "matched request with a missing amount fell back to pending: %+v", got)
	if got.Status != "matched" || got.ReconcileError != "amount_missing" || got.ActualCostUSD != nil {
		t.Fatalf("billing=%+v", got)
	}
}

// A platform without a usage ledger yields not_applicable without any ledger
// row. It must never be reported as an explicit rejection, while a real
// rejection row keeps that shape.
func TestAttachBillingDoesNotClaimExplicitRejectionForUnsupportedPlatform(t *testing.T) {
	s, _, _, token := managementStore(t)
	ctx := context.Background()
	key := attachDownstreamKey(t, s)
	otherToken := attachUnsupportedPlatform(t, s)
	attachSeedRequest(t, s, key, "platform-unsupported", domain.ProxyAttempt{Sequence: 1, TokenID: otherToken, UpstreamModel: "m"})
	detail, err := s.ProxyRequestDetail(ctx, "platform-unsupported")
	require.NoError(t, err)
	if got := detail.Attempts[0].Billing; got.Status != "not_applicable" || got.ReconcileError != "platform_ledger_not_supported" {
		t.Fatalf("attempt=%+v", got)
	}
	got := detail.Request.Billing
	if got.Status != "not_applicable" || got.Source != "" || got.CostSource != "" || got.ReconcileError != "platform_ledger_not_supported" {
		t.Fatalf("unsupported platform claimed a ledger: %+v", got)
	}

	// The stored rejection shape (billing.go seeder) still reads as explicit.
	attachSeedRequest(t, s, key, "explicit-rejection", domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m",
		UpstreamClientRequestID: "request-explicit-rejection", CostSource: "explicit_rejection"})
	err = s.SeedBillingPending(ctx, time.Now().UTC())
	require.NoError(t, err)
	detail, err = s.ProxyRequestDetail(ctx, "explicit-rejection")
	require.NoError(t, err)
	if got = detail.Request.Billing; got.Status != "not_applicable" || got.Source != "sub2api_usage_log" || got.CostSource != "explicit_rejection" {
		t.Fatalf("rejection=%+v", got)
	}
}

// attachUnsupportedPlatform adds a live New API site/account/token. Its attempts
// have no provider usage ledger, so AttemptBilling reports them as
// not_applicable/platform_ledger_not_supported without any billing row.
func attachUnsupportedPlatform(t *testing.T, s *Store) int64 {
	t.Helper()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "newapi", Platform: "new-api", BaseURL: "https://newapi.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "newapi-account", Enabled: true}, "management-newapi")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "newapi-key", "sk-newapi", true)
	require.NoError(t, err)
	return token
}

// A request may succeed through a Sub2API attempt and fall back to a platform
// without a usage ledger. The known amount must never be certified as the whole
// request total: the unknown attempt keeps it out of a complete "matched" total.
func TestAttachBillingDoesNotCertifyTotalAcrossUnsupportedPlatform(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	key := attachDownstreamKey(t, s)
	otherToken := attachUnsupportedPlatform(t, s)
	attachSeedRequest(t, s, key, "mixed-platform",
		domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m"},
		domain.ProxyAttempt{Sequence: 2, TokenID: otherToken, UpstreamModel: "m"})
	day := time.Now().UTC().Format("2006-01-02")
	attachInsertBilling(t, s, "mixed-platform", 1, account, "matched", day,
		domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ActualCostUSD: money("0.5"), CostSource: "actual_cost"})
	detail, err := s.ProxyRequestDetail(ctx, "mixed-platform")
	require.NoError(t, err)
	if got := detail.Attempts[1].Billing; got.Status != "not_applicable" || got.ReconcileError != "platform_ledger_not_supported" {
		t.Fatalf("unsupported attempt=%+v", got)
	}
	got := detail.Request.Billing
	require.Nil(t, got.ActualCostUSD, "partial amount certified as a complete total: %+v", got)
	if got.Status != "matched" || got.ReconcileError != "amount_missing" {
		t.Fatalf("matched attempt with an unknown-cost sibling must stay matched/amount_missing: %+v", got)
	}
}

// The residual combination from the verification report: exact amounts, derived
// amounts and an unsupported platform in one request. No total is claimed, but
// the derived source is still reported so the page does not hide quota_derived.
func TestAttachBillingKeepsDerivedSourceWhenAmountIncomplete(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	key := attachDownstreamKey(t, s)
	otherToken := attachUnsupportedPlatform(t, s)
	attachSeedRequest(t, s, key, "mixed-incomplete",
		domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m"},
		domain.ProxyAttempt{Sequence: 2, TokenID: token, UpstreamModel: "m"},
		domain.ProxyAttempt{Sequence: 3, TokenID: otherToken, UpstreamModel: "m"})
	day := time.Now().UTC().Format("2006-01-02")
	attachInsertBilling(t, s, "mixed-incomplete", 1, account, "matched", day,
		domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ActualCostUSD: money("0.5"), CostSource: "actual_cost"})
	attachInsertBilling(t, s, "mixed-incomplete", 2, account, "matched", day,
		domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ActualCostUSD: money("0.25"), CostSource: "quota_derived"})
	detail, err := s.ProxyRequestDetail(ctx, "mixed-incomplete")
	require.NoError(t, err)
	got := detail.Request.Billing
	require.Nil(t, got.ActualCostUSD, "incomplete request claimed a total: %+v", got)
	if got.Status != "matched" || got.ReconcileError != "amount_missing" {
		t.Fatalf("billing=%+v", got)
	}
	require.EqualValues(t, "quota_derived", got.CostSource, "derived source hidden in incomplete total: %+v", got)
}

// Any derived amount makes the request total derived, even when other attempts
// carry exact provider amounts.
func TestAttachBillingPreservesDerivedCostSourceInMixedTotals(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	key := attachDownstreamKey(t, s)
	attachSeedRequest(t, s, key, "mixed-source",
		domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m"},
		domain.ProxyAttempt{Sequence: 2, TokenID: token, UpstreamModel: "m"})
	day := time.Now().UTC().Format("2006-01-02")
	attachInsertBilling(t, s, "mixed-source", 1, account, "matched", day,
		domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ActualCostUSD: money("0.5"), CostSource: "actual_cost"})
	attachInsertBilling(t, s, "mixed-source", 2, account, "matched", day,
		domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ActualCostUSD: money("0.25"), CostSource: "quota_derived"})
	detail, err := s.ProxyRequestDetail(ctx, "mixed-source")
	require.NoError(t, err)
	got := detail.Request.Billing
	if got.Status != "matched" || got.CostSource != "quota_derived" {
		t.Fatalf("billing=%+v", got)
	}
	if got.ActualCostUSD == nil || *got.ActualCostUSD != "0.750000000000000000" {
		t.Fatalf("actual=%v", got.ActualCostUSD)
	}
}

// When every attempt carries a provider amount the request total is the exact
// sum, and the source stays the upstream actual charge.
func TestAttachBillingSumsFullyMatchedRequest(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	key := attachDownstreamKey(t, s)
	attachSeedRequest(t, s, key, "all-matched",
		domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m"},
		domain.ProxyAttempt{Sequence: 2, TokenID: token, UpstreamModel: "m"})
	day := time.Now().UTC().Format("2006-01-02")
	attachInsertBilling(t, s, "all-matched", 1, account, "matched", day,
		domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ActualCostUSD: money("0.5"), CostSource: "actual_cost"})
	attachInsertBilling(t, s, "all-matched", 2, account, "matched", day,
		domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ActualCostUSD: money("0.25"), CostSource: "actual_cost"})
	detail, err := s.ProxyRequestDetail(ctx, "all-matched")
	require.NoError(t, err)
	got := detail.Request.Billing
	if got.Status != "matched" || got.CostSource != "actual_cost" {
		t.Fatalf("billing=%+v", got)
	}
	if got.ActualCostUSD == nil || *got.ActualCostUSD != "0.750000000000000000" {
		t.Fatalf("actual=%v", got.ActualCostUSD)
	}
}

// A request whose attempts were all explicitly rejected by a real ledger row is
// a zero-cost not_applicable request, not a failure to reconcile.
func TestAttachBillingKeepsAllRejectionsNotApplicable(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	key := attachDownstreamKey(t, s)
	attachSeedRequest(t, s, key, "all-rejected",
		domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m"},
		domain.ProxyAttempt{Sequence: 2, TokenID: token, UpstreamModel: "m"})
	day := time.Now().UTC().Format("2006-01-02")
	for _, sequence := range []int{1, 2} {
		attachInsertBilling(t, s, "all-rejected", sequence, account, "not_applicable", day,
			domain.UpstreamBilling{Status: "not_applicable", ActualCostUSD: money("0"), CostSource: "explicit_rejection"})
	}
	detail, err := s.ProxyRequestDetail(ctx, "all-rejected")
	require.NoError(t, err)
	got := detail.Request.Billing
	if got.Status != "not_applicable" || got.Source != "sub2api_usage_log" || got.CostSource != "explicit_rejection" || got.ReconcileError != "" {
		t.Fatalf("billing=%+v", got)
	}
	require.Nil(t, got.ActualCostUSD, "rejected request must not claim a total: %v", got.ActualCostUSD)
}

// An attempt that never reached the ledger must not outrank a genuinely
// pending bill; not_queued is only reported on its own.
func TestAttachBillingReportsUnfinishedAttemptOverNotQueued(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	key := attachDownstreamKey(t, s)
	attachSeedRequest(t, s, key, "not-queued-with-pending",
		domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m"},
		domain.ProxyAttempt{Sequence: 2, TokenID: token, UpstreamModel: "m"})
	attachInsertBilling(t, s, "not-queued-with-pending", 2, account, "pending", time.Now().UTC().Format("2006-01-02"),
		domain.UpstreamBilling{Status: "pending", Source: "sub2api_usage_log"})
	detail, err := s.ProxyRequestDetail(ctx, "not-queued-with-pending")
	require.NoError(t, err)
	got := detail.Attempts[0].Billing.Status
	require.EqualValues(t, "not_queued", got, "attempt status=%q", got)
	got = detail.Request.Billing.Status
	require.EqualValues(t, "pending", got, "pending attempt hidden by not_queued: %q", got)

	attachSeedRequest(t, s, key, "only-not-queued", domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m"})
	detail, err = s.ProxyRequestDetail(ctx, "only-not-queued")
	require.NoError(t, err)
	got = detail.Request.Billing.Status
	require.EqualValues(t, "not_queued", got, "lone not_queued reported as %q", got)
}

// A provider row can publish the per class split and the rate without printing an
// actual charge. That is still the provider's own arithmetic, so the bill settles
// on it and the identity is reported as verified instead of leaving the attempt
// permanently "amount missing".
func TestBillingPageDerivesChargeFromSplitAndRate(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedIsolationRequest(t, s, account, token, "split-cost", 0)
	require.NoError(t, s.SeedBillingPending(ctx, now))
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	record := domain.Sub2APIUsageRecord{ID: 11, RequestID: "client:request-split-cost", Model: "m",
		CreatedAt:            tasks[0].Day + "T00:00:03Z",
		InputCostUSD:         money("0.0000318"),
		OutputCostUSD:        money("0.0022812"),
		CacheReadCostUSD:     money("0.000000768"),
		CacheCreationCostUSD: money("0"),
		ListedCostUSD:        money("0.002313768"),
		RateMultiplier:       money("0.05"),
	}
	require.NoError(t, s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{record}, 1, now))

	b, err := s.AttemptBilling(ctx, "split-cost", 1)
	require.NoError(t, err)
	require.EqualValues(t, "rate_derived", b.CostSource)
	require.NotNil(t, b.ActualCostUSD)
	require.EqualValues(t, "0.0001156884", *b.ActualCostUSD)
	require.EqualValues(t, domain.CostCheckOK, b.CostCheck)
	require.NotNil(t, b.RateMultiplier)
	require.EqualValues(t, "0.05", *b.RateMultiplier)

	detail, err := s.ProxyRequestDetail(ctx, "split-cost")
	require.NoError(t, err)
	got := detail.Request.Billing
	require.EqualValues(t, "rate_derived", got.CostSource, "request total=%+v", got)
	require.NotNil(t, got.ActualCostUSD)
	// Request totals keep the 18 decimal padding the aggregate always used.
	require.EqualValues(t, "0.000115688400000000", *got.ActualCostUSD)
	require.NotNil(t, got.ListedCostUSD)
	require.EqualValues(t, "0.002313768", *got.ListedCostUSD)
	require.EqualValues(t, domain.CostCheckOK, got.CostCheck)
}

// A partial split is not a total: the missing class may carry the bulk of the
// charge, so the attempt must stay amount-missing rather than invent one.
func TestBillingPageRefusesPartialSplit(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedIsolationRequest(t, s, account, token, "partial-cost", 0)
	require.NoError(t, s.SeedBillingPending(ctx, now))
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	record := domain.Sub2APIUsageRecord{ID: 12, RequestID: "client:request-partial-cost", Model: "m",
		CreatedAt:    tasks[0].Day + "T00:00:03Z",
		InputCostUSD: money("0.5"), RateMultiplier: money("0.05")}
	require.NoError(t, s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{record}, 1, now))
	b, err := s.AttemptBilling(ctx, "partial-cost", 1)
	require.NoError(t, err)
	require.EqualValues(t, "matched", b.Status)
	require.Nil(t, b.ActualCostUSD, "partial split invented a charge: %+v", b)
	require.Nil(t, b.ListedCostUSD)
	require.EqualValues(t, domain.CostCheckIncomplete, b.CostCheck)
}
