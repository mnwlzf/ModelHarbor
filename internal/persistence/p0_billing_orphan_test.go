package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// An attempt whose account was deleted while its site survived used to be
// selected and then skipped on every tick: it never got a billing_pending row,
// so it stayed at the front of the ORDER BY a.rowid LIMIT 500 window forever and
// enough of them starved every live account of reconciliation. The deleted row
// must reach a terminal state in the same pass instead.
func TestDeletedAccountAttemptReachesTerminalState(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now()
	seedIsolationRequest(t, s, account, token, "orphan", 0)
	_, err := s.DeleteAccountCascade(ctx, account)
	require.NoError(t, err)
	require.NoError(t, s.SeedBillingPending(ctx, now))

	var status, reason string
	require.NoError(t, s.DB.QueryRow(`SELECT status,COALESCE(json_extract(billing,'$.reconcileError'),'') FROM billing_pending WHERE request_id='orphan' AND sequence=1`).Scan(&status, &reason))
	require.Equal(t, "detached", status)
	require.Equal(t, "account_deleted", reason)

	// The row is terminal, so the next tick must not select it again.
	var before int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM billing_pending`).Scan(&before))
	require.NoError(t, s.SeedBillingPending(ctx, now.Add(time.Minute)))
	var after int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM billing_pending`).Scan(&after))
	require.Equal(t, before, after, "terminal row was re-queued")

	// The read side reports the same terminal state instead of "not_queued",
	// which used to make a deleted account look merely unfinished.
	b, err := s.AttemptBilling(ctx, "orphan", 1)
	require.NoError(t, err)
	require.Equal(t, "detached", b.Status)
	require.Equal(t, "account_deleted", b.ReconcileError)
}

// Orphaned attempts must not consume the reconciliation window: a live account's
// attempt is still queued behind them in the same pass.
func TestDeletedAccountAttemptsDoNotStarveLiveAccounts(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now()
	for i := 0; i < 3; i++ {
		seedIsolationRequest(t, s, account, token, "orphan-"+string(rune('a'+i)), 0)
	}
	live, liveToken, err := liveAccount(t, s)
	require.NoError(t, err)
	seedIsolationRequest(t, s, live, liveToken, "live", 0)
	_, err = s.DeleteAccountCascade(ctx, account)
	require.NoError(t, err)

	require.NoError(t, s.SeedBillingPending(ctx, now))
	var pending int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM billing_pending WHERE request_id='live' AND status='pending'`).Scan(&pending))
	require.EqualValues(t, 1, pending, "live attempt was starved by orphaned rows")
	var orphans int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM billing_pending WHERE status='detached' AND json_extract(billing,'$.reconcileError')='account_deleted'`).Scan(&orphans))
	require.EqualValues(t, 3, orphans, "orphaned attempts left the window unseeded")
}

// liveAccount adds a second Sub2API site with one account and key, so an attempt
// can be seeded for an account that still exists while another one is deleted.
func liveAccount(t *testing.T, s *Store) (int64, int64, error) {
	t.Helper()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "live-site", Platform: "sub2api", BaseURL: "https://live.test", Enabled: true})
	if err != nil {
		return 0, 0, err
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "live-account", Enabled: true}, "live-access-token")
	if err != nil {
		return 0, 0, err
	}
	token, err := s.CreateAccountToken(ctx, account, "live-key", "sk-live", true)
	return account, token, err
}
