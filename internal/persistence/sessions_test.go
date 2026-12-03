package persistence

import (
	"context"
	"errors"
	"testing"
)

func TestSessionRefreshCASAndDuplicate(t *testing.T) {
	s, _, _, _ := managementStore(t)
	ctx := context.Background()
	uid := int64(7)
	expiry := int64(100)
	id, err := s.CreateSessionAccount(ctx, 1, "session", "old-access", "old-refresh", &expiry, &uid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateSessionAccount(ctx, 1, "duplicate", "other-access", "other-refresh", nil, &uid); !errors.Is(err, ErrSessionAccountDuplicate) {
		t.Fatal(err)
	}
	if err = s.RefreshSessionCAS(ctx, id, "old-access", "old-refresh", "next-access", "next-refresh", 200, 8); !errors.Is(err, ErrManagementIdentity) {
		t.Fatal(err)
	}
	if err = s.RefreshSessionCAS(ctx, id, "old-access", "old-refresh", "next-access", "next-refresh", 200, 7); err != nil {
		t.Fatal(err)
	}
	if err = s.RefreshSessionCAS(ctx, id, "old-access", "old-refresh", "bad", "bad", 200, 7); !errors.Is(err, ErrManagementChanged) {
		t.Fatal(err)
	}
	state, err := s.AccountSession(ctx, id)
	if err != nil || state.RefreshToken != "next-refresh" || state.TokenExpiresAt == nil || *state.TokenExpiresAt != 200 {
		t.Fatal(state, err)
	}
	var cipher string
	if err = s.DB.QueryRow("SELECT refresh FROM account_sessions WHERE account_id=?", id).Scan(&cipher); err != nil || cipher == "next-refresh" {
		t.Fatal("refresh plaintext", err)
	}
	next := "manual-replacement"
	if err = s.UpdateAccountDetails(ctx, id, "session", &next); err != nil {
		t.Fatal(err)
	}
	state, err = s.AccountSession(ctx, id)
	if err != nil || state.HasRefreshToken {
		t.Fatal("manual credential kept stale refresh", state, err)
	}
}
