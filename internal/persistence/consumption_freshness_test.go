package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// A provider defense or WAF failure pauses the whole origin (scope
// origin:<scheme://host>), not one account. When that happens every account on
// the site stops collecting, so the consumption health must not stay green.
func TestConsumptionFreshnessCountsOriginPauses(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	if _, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "acct-2", Enabled: true}, "management-2"); err != nil {
		t.Fatal(err)
	}
	seedConsumption(t, s, consumptionSeed{requestID: "r1", sequence: 1, model: "gpt", day: "2026-12-04",
		status: "matched", matchedAt: now.Add(-time.Minute).Unix(),
		billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.5")},
		keyID:   key, tokenID: token, accountID: account, siteID: site})
	freshness := func() domain.ConsumptionFreshness {
		t.Helper()
		report, err := s.ConsumptionReport(ctx, ConsumptionFilter{Start: "2026-12-04", End: "2026-12-04"}, now)
		if err != nil {
			t.Fatal(err)
		}
		return report.Freshness
	}
	task := BillingTask{AccountID: account, Origin: "https://example.test"}
	if err := s.BillingReadFailed(ctx, task, now, "upstream_forbidden", time.Hour, true); err != nil {
		t.Fatal(err)
	}
	if got := freshness().PausedAccounts; got != 2 {
		t.Fatalf("origin pause must cover both accounts: %d", got)
	}
	// An account on a platform without ledger collection (same host, New API)
	// must not inflate the paused-account count: its billing never reads that gate.
	otherSite, err := s.CreateSite(ctx, domain.Site{Name: "newapi-same-origin", Platform: "new-api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateAccount(ctx, domain.Account{SiteID: otherSite, Name: "newapi-account", Enabled: true}, "management-newapi"); err != nil {
		t.Fatal(err)
	}
	if got := freshness().PausedAccounts; got != 2 {
		t.Fatalf("non-ledger account counted as paused: %d", got)
	}
	// An account-scoped authentication pause in the same origin is the same
	// account, so it must not be counted twice.
	if err := s.BillingReadFailed(ctx, task, now, "upstream_unauthorized", time.Hour, true); err != nil {
		t.Fatal(err)
	}
	if got := freshness().PausedAccounts; got != 2 {
		t.Fatalf("paused accounts double counted: %d", got)
	}
	// Gates left behind by a deleted account or a deleted site stay stale.
	if _, err := s.DB.Exec(`INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES('account:9999',0,1,'account_deleted')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES('origin:https://gone.test',0,1,'upstream_forbidden')`); err != nil {
		t.Fatal(err)
	}
	if got := freshness().PausedAccounts; got != 2 {
		t.Fatalf("stale gate counted: %d", got)
	}
	// Releasing the origin pause leaves the account-scoped pause in place.
	if _, err := s.DB.Exec(`DELETE FROM billing_gates WHERE scope='origin:https://example.test'`); err != nil {
		t.Fatal(err)
	}
	if got := freshness().PausedAccounts; got != 1 {
		t.Fatalf("account pause lost after origin resume: %d", got)
	}
}
