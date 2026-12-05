package persistence

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// Rotating a management credential must clear the stale refresh token: it belongs
// to the previous credential and would otherwise overwrite the fresh access token
// on the next refresh.
func TestRenewCredentialClearsStaleSessionRefresh(t *testing.T) {
	s, id, _, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, id)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO account_sessions(account_id,site_id,refresh,upstream_user_id) VALUES(?,?,?,?)`, id, site.ID, "refresh-old", 91)
	require.NoError(t, err)
	err = s.RenewAccountCredential(ctx, id, "", "replacement-management-credential")
	require.NoError(t, err)
	var refresh string
	err = s.DB.QueryRowContext(ctx, `SELECT refresh FROM account_sessions WHERE account_id=?`, id).Scan(&refresh)
	require.NoError(t, err)
	require.EqualValues(t, "", refresh, "stale refresh token kept: %q", refresh)
}
