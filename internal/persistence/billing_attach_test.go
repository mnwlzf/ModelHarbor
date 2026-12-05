package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"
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
	if err := s.BeginProxyRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	for i := range attempts {
		if err := s.SaveAttempt(ctx, attempts[i]); err != nil {
			t.Fatal(err)
		}
	}
	req.Status, req.AttemptCount = "succeeded", len(attempts)
	if err := s.FinishProxyRequest(ctx, req, 0, 0); err != nil {
		t.Fatal(err)
	}
}

// attachInsertBilling writes a billing_pending row in the shape the ledger
// matcher (or the seeder) persists.
func attachInsertBilling(t *testing.T, s *Store, requestID string, sequence int, account int64, status, day string, billing domain.UpstreamBilling) {
	t.Helper()
	var site int64
	if err := s.DB.QueryRow(`SELECT site_id FROM accounts WHERE id=?`, account).Scan(&site); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(billing)
	if err != nil {
		t.Fatal(err)
	}
	var matchedAt int64
	if at, err := time.Parse(time.RFC3339Nano, billing.MatchedAt); err == nil {
		matchedAt = at.Unix()
	}
	if _, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing,matched_at)
 VALUES(?,?,?,?,'https://example.test',?,?,?,?,?,?,?)`,
		requestID, sequence, account, site, "client:"+requestID, "m", day, time.Now().Add(-time.Hour).Unix(), status, string(raw), matchedAt); err != nil {
		t.Fatal(err)
	}
}

func attachDownstreamKey(t *testing.T, s *Store) int64 {
	t.Helper()
	key, _, err := s.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "attach", MaxRpm: 100, MaxInflight: 10})
	if err != nil {
		t.Fatal(err)
	}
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
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	// No ActualCostUSD and no QuotaUnits: the provider recorded the request but
	// no amount, which matchBillingCache persists as matched/nil.
	record := domain.Sub2APIUsageRecord{ID: 7, RequestID: "client:request-no-amount", Model: "m", CreatedAt: tasks[0].Day + "T00:00:02Z"}
	if err = s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{record}, 1, now); err != nil {
		t.Fatal(err)
	}
	if b, err := s.AttemptBilling(ctx, "no-amount", 1); err != nil || b.Status != "matched" || b.ActualCostUSD != nil {
		t.Fatalf("attempt=%+v err=%v", b, err)
	}
	detail, err := s.ProxyRequestDetail(ctx, "no-amount")
	if err != nil {
		t.Fatal(err)
	}
	got := detail.Request.Billing
	if got.Status == "pending" {
		t.Fatalf("matched request with a missing amount fell back to pending: %+v", got)
	}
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
	otherSite, err := s.CreateSite(ctx, domain.Site{Name: "newapi", Platform: "new-api", BaseURL: "https://newapi.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	otherAccount, err := s.CreateAccount(ctx, domain.Account{SiteID: otherSite, Name: "newapi-account", Enabled: true}, "management-newapi")
	if err != nil {
		t.Fatal(err)
	}
	otherToken, err := s.CreateAccountToken(ctx, otherAccount, "newapi-key", "sk-newapi", true)
	if err != nil {
		t.Fatal(err)
	}
	attachSeedRequest(t, s, key, "platform-unsupported", domain.ProxyAttempt{Sequence: 1, TokenID: otherToken, UpstreamModel: "m"})
	detail, err := s.ProxyRequestDetail(ctx, "platform-unsupported")
	if err != nil {
		t.Fatal(err)
	}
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
	if err = s.SeedBillingPending(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	detail, err = s.ProxyRequestDetail(ctx, "explicit-rejection")
	if err != nil {
		t.Fatal(err)
	}
	if got = detail.Request.Billing; got.Status != "not_applicable" || got.Source != "sub2api_usage_log" || got.CostSource != "explicit_rejection" {
		t.Fatalf("rejection=%+v", got)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	got := detail.Request.Billing
	if got.Status != "matched" || got.CostSource != "quota_derived" {
		t.Fatalf("billing=%+v", got)
	}
	if got.ActualCostUSD == nil || *got.ActualCostUSD != "0.750000000000000000" {
		t.Fatalf("actual=%v", got.ActualCostUSD)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	if got := detail.Attempts[0].Billing.Status; got != "not_queued" {
		t.Fatalf("attempt status=%q", got)
	}
	if got := detail.Request.Billing.Status; got != "pending" {
		t.Fatalf("pending attempt hidden by not_queued: %q", got)
	}

	attachSeedRequest(t, s, key, "only-not-queued", domain.ProxyAttempt{Sequence: 1, TokenID: token, UpstreamModel: "m"})
	detail, err = s.ProxyRequestDetail(ctx, "only-not-queued")
	if err != nil {
		t.Fatal(err)
	}
	if got := detail.Request.Billing.Status; got != "not_queued" {
		t.Fatalf("lone not_queued reported as %q", got)
	}
}
