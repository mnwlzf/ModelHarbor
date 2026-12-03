package persistence

import (
	"context"
	"errors"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	"path/filepath"
	"testing"
)

func TestSessionPatchPreserveClearAndLifecycleCAS(t *testing.T) {
	v, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "s.db"), v)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	ctx := context.Background()
	site, _ := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "http://example.test", Enabled: true})
	uid := int64(7)
	id, _ := s.CreateSessionAccount(ctx, site, "a", "access", "refresh", nil, &uid)
	if err = s.PatchSessionCAS(ctx, id, "access", "refresh", uid, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	state, _ := s.AccountSession(ctx, id)
	if !state.HasRefreshToken || state.RefreshToken != "refresh" {
		t.Fatal("omission cleared refresh")
	}
	empty := ""
	if err = s.PatchSessionCAS(ctx, id, "access", "refresh", uid, &empty, nil, false); err != nil {
		t.Fatal(err)
	}
	state, _ = s.AccountSession(ctx, id)
	if !state.HasRefreshToken {
		t.Fatal("empty cleared refresh")
	}
	if err = s.PatchSessionCAS(ctx, id, "access", "refresh", uid, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	state, _ = s.AccountSession(ctx, id)
	if state.HasRefreshToken || state.Status != "unmanaged" {
		t.Fatal(state)
	}
	if err = s.SaveSessionLifecycleCAS(ctx, id, "access", "refresh", SessionLifecycle{AccessState: "rejected"}); !errors.Is(err, ErrManagementChanged) {
		t.Fatal("old refresh metadata overwrite", err)
	}
}
