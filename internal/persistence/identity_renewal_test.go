package persistence

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"modelharbor/internal/domain"
)

// A re-issued management credential for the *same* upstream user is a renewal,
// not a new identity: the snapshot, the session row, the upstream ids on keys,
// the management epoch and the billing metadata must all survive. Replacing them
// silently destroyed the binding (and every reconciled bill) on a plain JWT
// re-login.
func TestVerifiedRenewalKeepsIdentityAndBillingState(t *testing.T) {
	s, id, management, manualToken := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 77, Status: "active"},
		Keys:    []domain.ManagementKey{{ID: 900, Name: "remote", Secret: "remote-secret"}},
	}
	if err := s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	if err := s.BindSessionIdentity(ctx, id, 77); err != nil {
		t.Fatal(err)
	}
	settings := `{"billingMode":"balance","billingSource":"sub2api_key_group","groupKey":"5","validUntil":"2999-01-01T00:00:00Z"}`
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`, manualToken, settings); err != nil {
		t.Fatal(err)
	}
	var epochBefore int64
	if err := s.DB.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, id).Scan(&epochBefore); err != nil {
		t.Fatal(err)
	}

	rotated := "management-secret-2"
	if err := s.RenewAccountCredential(ctx, id, "renewed", rotated); err != nil {
		t.Fatalf("verified renewal rejected: %v", err)
	}
	_, account, current, err := s.AccountConnection(ctx, id)
	if err != nil || current != rotated || account.Name != "renewed" {
		t.Fatalf("renewal not stored: %+v %q %v", account, current, err)
	}
	state, err := s.ManagementState(ctx, id)
	if err != nil || state.Snapshot == nil || state.Snapshot.Profile.ID != 77 {
		t.Fatalf("renewal dropped the management snapshot: %+v %v", state.Snapshot, err)
	}
	session, err := s.AccountSession(ctx, id)
	if err != nil || session.UpstreamUserID == nil || *session.UpstreamUserID != 77 {
		t.Fatalf("renewal dropped the session identity: %+v %v", session, err)
	}
	var upstream, epochAfter int64
	if err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(upstream_id),0) FROM account_tokens WHERE account_id=?`, id).Scan(&upstream); err != nil {
		t.Fatal(err)
	}
	if upstream != 900 {
		t.Fatalf("renewal lost the upstream key binding: %d", upstream)
	}
	if err = s.DB.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, id).Scan(&epochAfter); err != nil {
		t.Fatal(err)
	}
	if epochAfter != epochBefore {
		t.Fatalf("renewal bumped the management epoch (%d -> %d), detaching reconciled bills", epochBefore, epochAfter)
	}
	var stored string
	if err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, manualToken).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != settings {
		t.Fatalf("renewal rewrote key billing metadata: %s", stored)
	}
	// A sync still holding the replaced credential must not commit; the new
	// credential must be able to.
	if err = s.SaveManagementSnapshot(ctx, id, snap, management); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("stale sync accepted after renewal: %v", err)
	}
	if err = s.SaveManagementSnapshot(ctx, id, snap, rotated); err != nil {
		t.Fatalf("renewed credential could not commit a sync: %v", err)
	}
}

// Session rows written before the identity column carried only a snapshot. The
// migration learns the owner from that snapshot so the uniqueness guard and the
// credential-identity check apply to legacy accounts too.
func TestMigrateSessionsBackfillsUpstreamIdentityFromSnapshot(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77, Status: "active"}}
	if err := s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO account_sessions(account_id,site_id,refresh,upstream_user_id) SELECT a.id,a.site_id,'',NULL FROM accounts a WHERE a.id=? ON CONFLICT(account_id) DO UPDATE SET upstream_user_id=NULL`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateSessions(); err != nil {
		t.Fatal(err)
	}
	session, err := s.AccountSession(ctx, id)
	if err != nil || session.UpstreamUserID == nil || *session.UpstreamUserID != 77 {
		t.Fatalf("snapshot identity not backfilled: %+v %v", session, err)
	}
	// A sibling account whose snapshot claims the same upstream user must not be
	// bound a second time, and must not make startup fail either.
	sibling, err := s.CreateAccount(ctx, domain.Account{SiteID: 1, Name: "sibling", Enabled: true}, "sibling-management")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveManagementSnapshot(ctx, sibling, snap, "sibling-management"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.ExecContext(ctx, `INSERT INTO account_sessions(account_id,site_id,refresh,upstream_user_id) SELECT a.id,a.site_id,'',NULL FROM accounts a WHERE a.id=? ON CONFLICT(account_id) DO UPDATE SET upstream_user_id=NULL`, sibling); err != nil {
		t.Fatal(err)
	}
	if err = s.migrateSessions(); err != nil {
		t.Fatalf("conflicting snapshot broke startup: %v", err)
	}
	var user sql.NullInt64
	if err = s.DB.QueryRowContext(ctx, `SELECT upstream_user_id FROM account_sessions WHERE account_id=?`, sibling).Scan(&user); err != nil {
		t.Fatal(err)
	}
	if user.Valid {
		t.Fatalf("duplicate upstream identity bound to two accounts: %d", user.Int64)
	}
	// The snapshot claim is still visible to the API guard.
	bound, err := s.IdentityBoundElsewhere(ctx, 1, 77, sibling)
	if err != nil || !bound {
		t.Fatalf("snapshot identity not counted as bound elsewhere: %v %v", bound, err)
	}
	if bound, err = s.IdentityBoundElsewhere(ctx, 1, 78, id); err != nil || bound {
		t.Fatalf("unrelated identity reported as bound elsewhere: %v %v", bound, err)
	}
}
