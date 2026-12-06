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

	// A next_at-only gate (spacing, not a cooldown) also explains the stop.
	_, err = s.DB.ExecContext(ctx, `UPDATE billing_gates SET cooldown=0,next_at=?,last_error=? WHERE scope=?`, now+600, "upstream_unavailable", accountScope)
	require.NoError(t, err)
	items, err = s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, "upstream_unavailable", items[0].LastError, "a running next_at gate's reason was hidden")

	// A paused origin still wins over an account-level cooldown.
	_, err = s.DB.ExecContext(ctx, `INSERT INTO billing_gates(scope,cooldown,paused,last_error) VALUES(?,0,1,?)`, "origin:https://example.test", "upstream_forbidden")
	require.NoError(t, err)
	items, err = s.BillingSyncAccounts(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, items[0].Paused)
	require.Equal(t, "upstream_forbidden", items[0].LastError, "a paused gate lost to a cooldown reason")
}
