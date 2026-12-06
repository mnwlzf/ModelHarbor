package persistence

import (
	"context"
	"fmt"
	"testing"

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
