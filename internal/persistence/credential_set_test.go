package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// Upstream hands out an access token and its refresh token together, so a
// renewal that only stored the access token left the account without managed
// renewal (the old refresh token is dropped on purpose). The set write stores
// both secrets in one transaction and binds the refresh token to the identity
// the new access token proved.
func TestRenewAccountCredentialSetStoresBothSecrets(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77, Status: "active"}}
	require.NoError(t, s.SaveManagementSnapshot(ctx, id, snap, management))

	expiry := time.Now().Add(time.Hour).UnixMilli()
	err := s.RenewAccountCredentialSet(ctx, id, "renewed", "management-secret-2", management, RenewedSession{UpstreamUserID: 77, RefreshToken: "refresh-secret-2", ExpiresAt: &expiry})
	require.NoError(t, err, "credential set rejected: %v", err)

	_, account, current, err := s.AccountConnection(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "management-secret-2", current)
	require.Equal(t, "renewed", account.Name)
	session, err := s.AccountSession(ctx, id)
	require.NoError(t, err)
	require.True(t, session.HasRefreshToken, "refresh half of the set was not stored: %+v", session)
	require.Equal(t, "refresh-secret-2", session.RefreshToken)
	require.NotNil(t, session.UpstreamUserID)
	require.EqualValues(t, 77, *session.UpstreamUserID)
	require.NotNil(t, session.TokenExpiresAt)
	require.Equal(t, expiry, *session.TokenExpiresAt)
	require.Equal(t, "ready", session.Status, "a complete credential set must read as ready: %+v", session)
	var cipher string
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT refresh FROM account_sessions WHERE account_id=?`, id).Scan(&cipher))
	require.NotEqual(t, "refresh-secret-2", cipher, "refresh token stored in plaintext")

	// The identity survives: a renewal is not a new upstream user.
	state, err := s.ManagementState(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, state.Snapshot)
	require.EqualValues(t, 77, state.Snapshot.Profile.ID)

	// A write decided on the replaced credential must fail and change nothing.
	err = s.RenewAccountCredentialSet(ctx, id, "stale", "management-secret-3", management, RenewedSession{UpstreamUserID: 77, RefreshToken: "refresh-secret-3"})
	require.True(t, errors.Is(err, ErrManagementChanged), "stale credential set accepted: %v", err)
	_, account, current, err = s.AccountConnection(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "management-secret-2", current)
	require.Equal(t, "renewed", account.Name)
	session, err = s.AccountSession(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "refresh-secret-2", session.RefreshToken, "stale credential set replaced the refresh token")
}

// A refresh token is only usable on a session bound to the upstream user the
// new access token verified as. Without that identity nothing may be written,
// and an identity another account of the site already owns must be refused.
func TestRenewAccountCredentialSetRefusesUnboundOrForeignIdentity(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	uid := int64(78)
	_, err := s.CreateSessionAccount(ctx, 1, "sibling", "sibling-access", "sibling-refresh", nil, &uid)
	require.NoError(t, err)

	for name, session := range map[string]RenewedSession{
		"unbound":  {RefreshToken: "refresh-secret-2"},
		"foreign":  {UpstreamUserID: 78, RefreshToken: "refresh-secret-2"},
		"padded":   {UpstreamUserID: 77, RefreshToken: " refresh-secret-2 "},
		"newline":  {UpstreamUserID: 77, RefreshToken: "refresh\nsecret"},
		"overlong": {UpstreamUserID: 77, RefreshToken: string(make([]byte, 8193))},
	} {
		t.Run(name, func(t *testing.T) {
			err := s.RenewAccountCredentialSet(ctx, id, "renewed", "management-secret-2", management, session)
			require.Error(t, err, "invalid credential set accepted")
			_, account, current, connErr := s.AccountConnection(ctx, id)
			require.NoError(t, connErr)
			require.Equal(t, management, current, "refused credential set replaced the access token")
			require.Equal(t, "account", account.Name, "refused credential set renamed the account")
			state, stateErr := s.AccountSession(ctx, id)
			require.NoError(t, stateErr)
			require.False(t, state.HasRefreshToken, "refused credential set stored a refresh token")
		})
	}
}

// Rotating the access token alone still drops the refresh token that belonged to
// the previous credential: keeping it would let the next background refresh
// overwrite the fresh access token.
func TestRenewAccountCredentialWithoutRefreshDropsTheOldOne(t *testing.T) {
	s, _, _, _ := managementStore(t)
	ctx := context.Background()
	uid := int64(77)
	id, err := s.CreateSessionAccount(ctx, 1, "session", "old-access", "old-refresh", nil, &uid)
	require.NoError(t, err)

	require.NoError(t, s.RenewAccountCredential(ctx, id, "", "new-access", "old-access", nil))
	_, _, current, err := s.AccountConnection(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "new-access", current)
	state, err := s.AccountSession(ctx, id)
	require.NoError(t, err)
	require.False(t, state.HasRefreshToken, "rotated access token kept the previous refresh token")
	require.NotNil(t, state.UpstreamUserID)
	require.EqualValues(t, 77, *state.UpstreamUserID)
}
