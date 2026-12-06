package persistence

import (
	"context"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// A provider defense or WAF failure pauses the whole origin (scope
// origin:<scheme://host>), not one account. When that happens every account on
// the site stops collecting, so the consumption health must not stay green.
func TestConsumptionFreshnessCountsOriginPauses(t *testing.T) {
	s, site, account, token, key := consumptionStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	_, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "acct-2", Enabled: true}, "management-2")
	require.NoError(t, err)
	seedConsumption(t, s, consumptionSeed{requestID: "r1", sequence: 1, model: "gpt", day: "2026-12-04",
		status: "matched", matchedAt: now.Add(-time.Minute).Unix(),
		billing: domain.UpstreamBilling{Status: "matched", ActualCostUSD: money("0.5")},
		keyID:   key, tokenID: token, accountID: account, siteID: site})
	freshness := func() domain.ConsumptionFreshness {
		t.Helper()
		report, err := s.ConsumptionReport(ctx, ConsumptionFilter{Start: "2026-12-04", End: "2026-12-04"}, now)
		require.NoError(t, err)
		return report.Freshness
	}
	task := BillingTask{AccountID: account, Origin: "https://example.test"}
	err = s.BillingReadFailed(ctx, task, now, "upstream_forbidden", time.Hour, true)
	require.NoError(t, err)
	got := freshness().PausedAccounts
	require.EqualValues(t, 2, got, "origin pause must cover both accounts: %d", got)
	// An account on a platform without ledger collection (same host, New API)
	// must not inflate the paused-account count: its billing never reads that gate.
	otherSite, err := s.CreateSite(ctx, domain.Site{Name: "newapi-same-origin", Platform: "new-api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	_, err = s.CreateAccount(ctx, domain.Account{SiteID: otherSite, Name: "newapi-account", Enabled: true}, "management-newapi")
	require.NoError(t, err)
	got = freshness().PausedAccounts
	require.EqualValues(t, 2, got, "non-ledger account counted as paused: %d", got)
	// An account-scoped authentication pause in the same origin is the same
	// account, so it must not be counted twice.
	err = s.BillingReadFailed(ctx, task, now, "upstream_unauthorized", time.Hour, true)
	require.NoError(t, err)
	got = freshness().PausedAccounts
	require.EqualValues(t, 2, got, "paused accounts double counted: %d", got)
	// Gates left behind by a deleted account or a deleted site stay stale.
	_, err = s.DB.Exec(`INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES('account:9999',0,1,'account_deleted')`)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES('origin:https://gone.test',0,1,'upstream_forbidden')`)
	require.NoError(t, err)
	got = freshness().PausedAccounts
	require.EqualValues(t, 2, got, "stale gate counted: %d", got)
	// Releasing the origin pause leaves the account-scoped pause in place.
	_, err = s.DB.Exec(`DELETE FROM billing_gates WHERE scope='origin:https://example.test'`)
	require.NoError(t, err)
	got = freshness().PausedAccounts
	require.EqualValues(t, 1, got, "account pause lost after origin resume: %d", got)
}

// Resuming an account must clear its pause reason together with the pause: the
// stale error was displayed as the account's current reason. Only the account's
// own scopes are cleared, so a site-level pause of another origin keeps its own.
func TestResumeBillingAccountClearsOwnPauseReason(t *testing.T) {
	s, _, account, _, _ := consumptionStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	task := BillingTask{AccountID: account, Origin: "https://example.test"}
	require.NoError(t, s.BillingReadFailed(ctx, task, now, "upstream_unauthorized", time.Hour, true))
	_, err := s.DB.Exec(`INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES('origin:https://other.test',0,1,'upstream_forbidden')`)
	require.NoError(t, err)

	require.NoError(t, s.ResumeBillingAccount(ctx, account))
	var paused int
	var code string
	require.NoError(t, s.DB.QueryRow(`SELECT paused,last_error FROM billing_gates WHERE scope=?`, "account:"+strconv.FormatInt(account, 10)).Scan(&paused, &code))
	require.EqualValues(t, 0, paused, "account pause not released")
	require.Equal(t, "", code, "stale pause reason kept: %q", code)
	require.NoError(t, s.DB.QueryRow(`SELECT paused,last_error FROM billing_gates WHERE scope='origin:https://other.test'`).Scan(&paused, &code))
	require.EqualValues(t, 1, paused, "another site's pause was released")
	require.Equal(t, "upstream_forbidden", code, "another site's reason was cleared: %q", code)
}
