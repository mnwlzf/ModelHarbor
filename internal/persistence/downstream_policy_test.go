package persistence

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

// A policy update changes the scope only: the credential, the prefix, the
// lifecycle state and the request history belong to the row and stay as they
// were, so narrowing a key never silently revives or reissues it.
func TestUpdateDownstreamKeyPolicyKeepsIdentityAndSecret(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "policy.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()

	created, plain, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "工具", MaxRpm: 60, MaxInflight: 4})
	require.NoError(t, err)
	require.Equal(t, []string{}, created.Models, "an empty allow-list is stored as an array")

	// History recorded before the role change must stay readable after it.
	req := domain.ProxyRequest{ID: "scope-1", KeyID: created.ID, RouteID: 1, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), Status: "running"}
	require.NoError(t, s.BeginProxyRequest(ctx, req))
	req.Status = "succeeded"
	require.NoError(t, s.FinishProxyRequest(ctx, req, 100, 200))
	disabled := false
	require.NoError(t, s.SetDownstreamState(ctx, created.ID, &disabled, false))

	updated, err := s.UpdateDownstreamKeyPolicy(ctx, domain.KeyPolicy{ID: created.ID, Name: "改名", Models: []string{"deepseek-chat"}, SiteIDs: []int64{}, AccountIDs: []int64{}, TokenIDs: []int64{}, MaxRpm: 5, MaxInflight: 1})
	require.NoError(t, err)
	require.Equal(t, created.ID, updated.ID)
	require.Equal(t, created.Prefix, updated.Prefix, "the prefix is derived from the secret and must not move")
	require.Equal(t, created.CreatedAt, updated.CreatedAt)
	require.False(t, updated.Enabled, "an update must not re-enable the key")
	require.False(t, updated.Revoked)
	require.Equal(t, "改名", updated.Name)
	require.Equal(t, []string{"deepseek-chat"}, updated.Models)
	require.Equal(t, []int64{}, updated.RouteIDs)
	require.False(t, updated.FollowModelPool)
	require.EqualValues(t, 5, updated.MaxRpm)
	require.EqualValues(t, 1, updated.MaxInflight)

	shown, err := s.RevealDownstreamKey(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, plain, shown, "the secret is not rotated by a policy update")
	_, err = s.AuthenticateDownstream(ctx, plain)
	require.ErrorIs(t, err, ErrKeyDisabled)

	usage, err := s.DownstreamKeyUsage(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, usage[created.ID].RequestCount)
	require.EqualValues(t, 300, usage[created.ID].UsedMicro, "history survives the update")

	require.NoError(t, s.DeleteDownstreamKey(ctx, created.ID))
	_, err = s.UpdateDownstreamKeyPolicy(ctx, domain.KeyPolicy{ID: created.ID, Name: "已删除"})
	require.ErrorIs(t, err, sql.ErrNoRows)
}

// A conversation may only be resumed while the key still grants the model it is
// resuming; the route name is read for that check instead of an empty identity.
func TestResponseBindingHonoursKeyModelScope(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "scope-continuation.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx, now := context.Background(), time.Now()
	token, routeID, channelID, keyID, snapshot := continuationStore(t, s)
	scope := func(models ...string) {
		t.Helper()
		_, err := s.UpdateDownstreamKeyPolicy(ctx, domain.KeyPolicy{ID: keyID, Name: "client", MaxRpm: 10, MaxInflight: 2, Models: models})
		require.NoError(t, err)
	}
	scope("public")
	v := ResponseBinding{KeyID: keyID, RouteID: routeID, ChannelID: channelID, TokenID: token, Model: "actual", UpstreamID: "up-scope", InputBound: 100, Snapshot: snapshot}
	id, err := s.SaveResponseBinding(ctx, v, now)
	require.NoError(t, err, "a granted model keeps continuation usable")
	_, err = s.ResponseBinding(ctx, id, keyID, now)
	require.NoError(t, err)

	scope("another-model")
	_, err = s.ResponseBinding(ctx, id, keyID, now)
	require.ErrorIs(t, err, ErrContinuation, "a model outside the grant must not be resumed")
	_, err = s.SaveResponseBinding(ctx, v, now)
	require.ErrorIs(t, err, ErrContinuation)
}
