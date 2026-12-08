package persistence

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

// A client key must be handable to a downstream tool again: what the operator
// copies is exactly what the gateway authenticates, and a lost key can be
// replaced without rebuilding the policy.
func TestDownstreamKeySecretCanBeShownAgainAndRotated(t *testing.T) {
	ctx := context.Background()
	vault, _ := secure.New(bytes.Repeat([]byte{7}, 32))
	s, err := Open(filepath.Join(t.TempDir(), "downstream-secret.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()

	created, plain, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "工具", MaxRpm: 60, MaxInflight: 4})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(plain, "sk-"), plain)
	require.Len(t, plain, len("sk-")+64)

	shown, err := s.RevealDownstreamKey(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, plain, shown, "the stored secret is the issued secret")
	auth, err := s.AuthenticateDownstream(ctx, shown)
	require.NoError(t, err)
	require.Equal(t, created.ID, auth.ID)

	rows, err := s.DownstreamKeys(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].HasSecret)
	require.Equal(t, created.ID, rows[0].Policy.ID)

	rotated, next, err := s.RotateDownstreamKey(ctx, created.ID)
	require.NoError(t, err)
	require.NotEqual(t, plain, next)
	require.Equal(t, created.Name, rotated.Name)
	require.Equal(t, created.MaxRpm, rotated.MaxRpm)
	require.Equal(t, next[:14], rotated.Prefix)
	_, err = s.AuthenticateDownstream(ctx, plain)
	require.Error(t, err, "the replaced secret must stop working")
	auth, err = s.AuthenticateDownstream(ctx, next)
	require.NoError(t, err)
	require.Equal(t, created.ID, auth.ID)
	shown, err = s.RevealDownstreamKey(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, next, shown)

	// Usage is what the key currently holds: reserved plus settled.
	now := time.Now().UTC()
	req := domain.ProxyRequest{ID: "usage-1", KeyID: created.ID, RouteID: 1, StartedAt: now.Format(time.RFC3339Nano), Status: "running"}
	require.NoError(t, s.BeginProxyRequest(ctx, req))
	req.Status = "succeeded"
	require.NoError(t, s.FinishProxyRequest(ctx, req, 300, 700))
	usage, err := s.DownstreamKeyUsage(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, usage[created.ID].RequestCount)
	require.EqualValues(t, 1000, usage[created.ID].UsedMicro)

	require.NoError(t, s.DeleteDownstreamKey(ctx, created.ID))
	_, err = s.RevealDownstreamKey(ctx, created.ID)
	require.True(t, errors.Is(err, sql.ErrNoRows), "a deleted key must not reveal its secret")
	_, _, err = s.RotateDownstreamKey(ctx, created.ID)
	require.True(t, errors.Is(err, sql.ErrNoRows))
	_, err = s.AuthenticateDownstream(ctx, next)
	require.Error(t, err)
}

// Keys issued before secrets were stored cannot be recovered, but rotating one
// gives the operator a usable key again instead of a dead end.
func TestLegacyDownstreamKeySecretIsUnavailableButRotatable(t *testing.T) {
	ctx := context.Background()
	vault, _ := secure.New(bytes.Repeat([]byte{8}, 32))
	s, err := Open(filepath.Join(t.TempDir(), "downstream-legacy.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()

	created, plain, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "旧 Key", MaxRpm: 0, MaxInflight: 0})
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE downstream_keys SET secret='' WHERE id=?`, created.ID)
	require.NoError(t, err)

	_, err = s.RevealDownstreamKey(ctx, created.ID)
	require.True(t, errors.Is(err, ErrKeySecretUnavailable))
	rows, err := s.DownstreamKeys(ctx)
	require.NoError(t, err)
	require.False(t, rows[0].HasSecret)
	_, err = s.AuthenticateDownstream(ctx, plain)
	require.NoError(t, err, "the legacy secret still authenticates")

	_, next, err := s.RotateDownstreamKey(ctx, created.ID)
	require.NoError(t, err)
	shown, err := s.RevealDownstreamKey(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, next, shown)
	_, err = s.AuthenticateDownstream(ctx, plain)
	require.Error(t, err)
}
