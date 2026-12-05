package persistence

import (
	"context"
	"errors"
	"strings"
	"testing"

	"modelharbor/internal/domain"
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

// An existing database from before the site column must gain it, backfill it
// from the owning account and start enforcing one upstream user per site.
func TestSessionSiteColumnUpgradesExistingDatabase(t *testing.T) {
	s, _, _, _ := managementStore(t)
	ctx := context.Background()
	uid := int64(4242)
	id, err := s.CreateSessionAccount(ctx, 1, "legacy", "access", "refresh", nil, &uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP INDEX IF EXISTS account_sessions_site_user_idx`, `ALTER TABLE account_sessions DROP COLUMN site_id`} {
		if _, err = s.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if ok, err := s.columnExists("account_sessions", "site_id"); err != nil || ok {
		t.Fatal("legacy schema not simulated", ok, err)
	}
	if err = s.migrateSessions(); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.columnExists("account_sessions", "site_id"); err != nil || !ok {
		t.Fatal("site column not restored", ok, err)
	}
	var site int64
	if err = s.DB.QueryRow(`SELECT site_id FROM account_sessions WHERE account_id=?`, id).Scan(&site); err != nil || site != 1 {
		t.Fatal("site not backfilled", site, err)
	}
	var indexes int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='account_sessions_site_user_idx'`).Scan(&indexes); err != nil || indexes != 1 {
		t.Fatal("unique index missing", indexes, err)
	}
	other, err := s.CreateAccount(ctx, domain.Account{SiteID: 1, Name: "second", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`INSERT INTO account_sessions(account_id,site_id,upstream_user_id) VALUES(?,?,?)`, other, 1, 4242); err == nil {
		t.Fatal("upgraded database accepted a duplicate upstream identity")
	}
}

// A database that already split one upstream user across two accounts must not
// be silently rewritten: startup names the conflict instead.
func TestSessionIdentityMigrationReportsExistingDuplicate(t *testing.T) {
	s, _, _, _ := managementStore(t)
	ctx := context.Background()
	uid := int64(4242)
	if _, err := s.CreateSessionAccount(ctx, 1, "first", "access", "refresh", nil, &uid); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateSessionAccount(ctx, 1, "second", "access2", "refresh2", nil, intPtr(7))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`DROP INDEX account_sessions_site_user_idx`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`UPDATE account_sessions SET upstream_user_id=? WHERE account_id=?`, 4242, other); err != nil {
		t.Fatal(err)
	}
	err = s.migrateSessions()
	if err == nil || !strings.Contains(err.Error(), "site 1 / upstream user 4242") {
		t.Fatalf("duplicate identity not reported: %v", err)
	}
}
