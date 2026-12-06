package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Rotating a management credential must clear the stale refresh token: it belongs
// to the previous credential and would otherwise overwrite the fresh access token
// on the next refresh.
func TestRenewCredentialClearsStaleSessionRefresh(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, id)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO account_sessions(account_id,site_id,refresh,upstream_user_id) VALUES(?,?,?,?)`, id, site.ID, "refresh-old", 91)
	require.NoError(t, err)
	err = s.RenewAccountCredential(ctx, id, "", "replacement-management-credential", management, nil)
	require.NoError(t, err)
	var refresh string
	err = s.DB.QueryRowContext(ctx, `SELECT refresh FROM account_sessions WHERE account_id=?`, id).Scan(&refresh)
	require.NoError(t, err)
	require.EqualValues(t, "", refresh, "stale refresh token kept: %q", refresh)
}

// A renewal proves the upstream session works again, so the rejection markers the
// previous credential left in account_sessions.metadata must go away with it.
// Describe() reads them first, which used to keep a successfully renewed account
// at reauth_required until an operator re-verified by hand.
func TestRenewCredentialRestoresSessionStateAndExpiry(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, id)
	require.NoError(t, err)
	rejected, err := json.Marshal(SessionLifecycle{AccessState: "rejected", RefreshRecoveryRequired: true, LastRefreshError: "reauth_required", RefreshFailCount: 3})
	require.NoError(t, err)
	expired := time.Now().Add(-time.Hour).Unix()
	_, err = s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO account_sessions(account_id,site_id,refresh,expires_at,upstream_user_id,metadata) VALUES(?,?,'',?,?,?)`,
		id, site.ID, expired, 77, string(rejected))
	require.NoError(t, err)
	before, err := s.AccountSession(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "reauth_required", before.Status, "precondition: %+v", before)

	fresh := time.Now().Add(2 * time.Hour).Unix()
	err = s.RenewAccountCredential(ctx, id, "", "management-secret-2", management, &fresh)
	require.NoError(t, err)
	after, err := s.AccountSession(ctx, id)
	require.NoError(t, err)
	require.NotEqual(t, "reauth_required", after.Status, "renewal still reports reauth_required: %+v", after)
	require.Equal(t, "usable", after.AccessState, "rejected access state kept: %+v", after)
	require.False(t, after.RefreshRecoveryRequired, "recovery flag kept: %+v", after)
	require.NotNil(t, after.TokenExpiresAt, "renewal did not record its expiry: %+v", after)
	require.EqualValues(t, fresh, *after.TokenExpiresAt)

	// A renewal without a proven expiry must clear the old one instead of keeping a
	// timestamp that already passed.
	err = s.RenewAccountCredential(ctx, id, "", "management-secret-3", "management-secret-2", nil)
	require.NoError(t, err)
	cleared, err := s.AccountSession(ctx, id)
	require.NoError(t, err)
	require.Nil(t, cleared.TokenExpiresAt, "stale expiry kept: %+v", cleared.TokenExpiresAt)
	require.NotEqual(t, "reauth_required", cleared.Status, "%+v", cleared)
}
