package persistence

import (
	"context"
	"errors"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSessionPatchPreserveClearAndLifecycleCAS(t *testing.T) {
	v, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "s.db"), v)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()
	site, _ := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "http://example.test", Enabled: true})
	uid := int64(7)
	id, _ := s.CreateSessionAccount(ctx, site, "a", "access", "refresh", nil, &uid)
	err = s.PatchSessionCAS(ctx, id, "access", "refresh", uid, nil, nil, false)
	require.NoError(t, err)
	state, _ := s.AccountSession(ctx, id)
	if !state.HasRefreshToken || state.RefreshToken != "refresh" {
		t.Fatal("omission cleared refresh")
	}
	empty := ""
	err = s.PatchSessionCAS(ctx, id, "access", "refresh", uid, &empty, nil, false)
	require.NoError(t, err)
	state, _ = s.AccountSession(ctx, id)
	require.True(t, state.HasRefreshToken, "empty cleared refresh")
	err = s.PatchSessionCAS(ctx, id, "access", "refresh", uid, nil, nil, true)
	require.NoError(t, err)
	state, _ = s.AccountSession(ctx, id)
	if state.HasRefreshToken || state.Status != "unmanaged" {
		t.Fatal(state)
	}
	err = s.SaveSessionLifecycleCAS(ctx, id, "access", "refresh", SessionLifecycle{AccessState: "rejected"})
	require.True(t, errors.Is(err, ErrManagementChanged), "old refresh metadata overwrite", err)
}
