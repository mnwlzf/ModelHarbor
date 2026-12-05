package persistence

import (
	"context"
	"testing"
)

// Rotating a management credential must clear the stale refresh token: it belongs
// to the previous credential and would otherwise overwrite the fresh access token
// on the next refresh.
func TestRenewCredentialClearsStaleSessionRefresh(t *testing.T) {
	s, id, _, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO account_sessions(account_id,site_id,refresh,upstream_user_id) VALUES(?,?,?,?)`, id, site.ID, "refresh-old", 91); err != nil {
		t.Fatal(err)
	}
	if err = s.RenewAccountCredential(ctx, id, "", "replacement-management-credential"); err != nil {
		t.Fatal(err)
	}
	var refresh string
	if err = s.DB.QueryRowContext(ctx, `SELECT refresh FROM account_sessions WHERE account_id=?`, id).Scan(&refresh); err != nil {
		t.Fatal(err)
	}
	if refresh != "" {
		t.Fatalf("stale refresh token kept: %q", refresh)
	}
}
