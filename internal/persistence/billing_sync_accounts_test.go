package persistence

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A stale account-level last_error must not hide the reason a site-level pause
// stopped billing synchronization. Only a paused gate describes a current cause; a
// resumed gate keeps its old error as residue and must not win the display.
func TestBillingSyncAccountsKeepsSitePauseReason(t *testing.T) {
	s, account, _, _ := managementStore(t)
	ctx := context.Background()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO billing_gates(scope,paused,last_error) VALUES(?,1,?)`, "origin:https://example.test", "upstream_rate_limited")
	require.NoError(t, err)
	accountScope := fmt.Sprintf("account:%d", account)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO billing_gates(scope,paused,last_error) VALUES(?,0,?)`, accountScope, "old_account_failure")
	require.NoError(t, err)

	items, err := s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, len(items), "%+v", items)
	require.EqualValues(t, 1, items[0].Paused)
	require.Equal(t, "upstream_rate_limited", items[0].LastError, "an unpaused account gate's stale error hid the site-level pause reason")

	// A paused account gate is the newer, more specific cause and must win.
	_, err = s.DB.ExecContext(ctx, `UPDATE billing_gates SET paused=1,last_error=? WHERE scope=?`, "upstream_unauthorized", accountScope)
	require.NoError(t, err)
	items, err = s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, "upstream_unauthorized", items[0].LastError, "the paused account reason was not reported")
}

// Errors that only cool a gate down never pause it, so reporting nothing for them
// hid every non-pausing failure (upstream_rate_limited, upstream_response_too_large)
// from the billing page. A cooldown that is still running explains the stop; one that
// already expired is residue and must stay invisible.
func TestBillingSyncAccountsReportsRunningCooldownErrors(t *testing.T) {
	s, account, _, _ := managementStore(t)
	ctx := context.Background()
	accountScope := fmt.Sprintf("account:%d", account)
	now := time.Now().Unix()

	// Expired cooldown: residue only.
	_, err := s.DB.ExecContext(ctx, `INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES(?,?,0,?)`, accountScope, now-60, "upstream_rate_limited")
	require.NoError(t, err)
	items, err := s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 0, items[0].Paused)
	require.Equal(t, "", items[0].LastError, "an expired cooldown's residue was reported as the current cause")

	// Still cooling down: the reason is the current cause even without a pause.
	_, err = s.DB.ExecContext(ctx, `UPDATE billing_gates SET cooldown=?,last_error=? WHERE scope=?`, now+600, "upstream_response_too_large", accountScope)
	require.NoError(t, err)
	items, err = s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 0, items[0].Paused)
	require.Equal(t, "upstream_response_too_large", items[0].LastError, "a running cooldown error was hidden")
	require.NotEmpty(t, items[0].CooldownUntil)

	// A next_at-only gate is the spacing of the last successful read, not a failure:
	// its stale last_error must not resurface as the reason the account is stopped
	// right now, which happened whenever a normal read interval outlived a cooldown.
	_, err = s.DB.ExecContext(ctx, `UPDATE billing_gates SET cooldown=0,next_at=?,last_error=? WHERE scope=?`, now+600, "upstream_unavailable", accountScope)
	require.NoError(t, err)
	items, err = s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, "", items[0].LastError, "a spacing gate's stale error was reported as the current cause")
	require.NotEmpty(t, items[0].NextAllowedAt, "the spacing itself stopped being reported")

	// A paused origin still wins over an account-level cooldown.
	_, err = s.DB.ExecContext(ctx, `INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES(?,0,1,?)`, "origin:https://example.test", "upstream_forbidden")
	require.NoError(t, err)
	items, err = s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, items[0].Paused)
	require.Equal(t, "upstream_forbidden", items[0].LastError, "a paused gate lost to a cooldown reason")
}

// A paused gate pauses the account even when its reason was cleared. Skipping the
// row on an empty last_error reported the account as running while every read was
// still refused, so the operator had no way to see that billing was stopped.
func TestBillingSyncAccountsReportsPauseWithoutReason(t *testing.T) {
	s, account, _, _ := managementStore(t)
	ctx := context.Background()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO billing_gates(scope,paused,last_error) VALUES(?,1,'')`, fmt.Sprintf("account:%d", account))
	require.NoError(t, err)

	items, err := s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, len(items), "%+v", items)
	require.EqualValues(t, 1, items[0].Paused, "a paused gate without a reason was reported as running")
	require.Equal(t, "", items[0].LastError)
}

// The attempt detail follows the same rule as the account list: a gate that is not
// paused explains a stop only while its cooldown is still running, never because a
// normal read interval happens to be in the future.
func TestAttemptBillingIgnoresFinishedCooldownReason(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now()
	seedIsolationRequest(t, s, account, token, "spaced", 0)
	require.NoError(t, s.SeedBillingPending(ctx, now))
	originScope := "origin:https://example.test"
	_, err := s.DB.ExecContext(ctx, `INSERT INTO billing_gates(scope,next_at,cooldown,paused,last_error) VALUES(?,?,0,0,?)`, originScope, now.Add(time.Minute).Unix(), "upstream_rate_limited")
	require.NoError(t, err)

	b, err := s.AttemptBilling(ctx, "spaced", 1)
	require.NoError(t, err)
	require.Equal(t, "pending", b.Status)
	require.Equal(t, "", b.ReconcileError, "a finished cooldown's old error was reported as the current cause")
	require.NotEmpty(t, b.NextAttemptAt, "the spacing itself stopped being reported")

	// A cooldown that is still running is the current cause and must be visible.
	_, err = s.DB.ExecContext(ctx, `UPDATE billing_gates SET cooldown=? WHERE scope=?`, now.Add(10*time.Minute).Unix(), originScope)
	require.NoError(t, err)
	b, err = s.AttemptBilling(ctx, "spaced", 1)
	require.NoError(t, err)
	require.Equal(t, "upstream_rate_limited", b.ReconcileError, "a running cooldown was hidden")
}
