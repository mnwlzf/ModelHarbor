package persistence

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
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
	err := s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	err = s.BindSessionIdentity(ctx, id, 77)
	require.NoError(t, err)
	settings := `{"billingMode":"balance","billingSource":"sub2api_key_group","groupKey":"5","validUntil":"2999-01-01T00:00:00Z"}`
	_, err = s.DB.ExecContext(ctx, `INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`, manualToken, settings)
	require.NoError(t, err)
	var epochBefore int64
	err = s.DB.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, id).Scan(&epochBefore)
	require.NoError(t, err)

	rotated := "management-secret-2"
	err = s.RenewAccountCredential(ctx, id, "renewed", rotated, management, nil)
	require.NoError(t, err, "verified renewal rejected: %v", err)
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
	err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(upstream_id),0) FROM account_tokens WHERE account_id=?`, id).Scan(&upstream)
	require.NoError(t, err)
	require.EqualValues(t, 900, upstream, "renewal lost the upstream key binding: %d", upstream)
	err = s.DB.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, id).Scan(&epochAfter)
	require.NoError(t, err)
	require.Equal(t, epochBefore, epochAfter, "renewal bumped the management epoch (%d -> %d), detaching reconciled bills", epochBefore, epochAfter)
	var stored string
	err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, manualToken).Scan(&stored)
	require.NoError(t, err)
	require.Equal(t, settings, stored, "renewal rewrote key billing metadata: %s", stored)
	// A sync still holding the replaced credential must not commit; the new
	// credential must be able to.
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.True(t, errors.Is(err, ErrManagementChanged), "stale sync accepted after renewal: %v", err)
	err = s.SaveManagementSnapshot(ctx, id, snap, rotated)
	require.NoError(t, err, "renewed credential could not commit a sync: %v", err)
}

// Session rows written before the identity column carried only a snapshot. The
// migration learns the owner from that snapshot so the uniqueness guard and the
// credential-identity check apply to legacy accounts too.
func TestMigrateSessionsBackfillsUpstreamIdentityFromSnapshot(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77, Status: "active"}}
	err := s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO account_sessions(account_id,site_id,refresh,upstream_user_id) SELECT a.id,a.site_id,'',NULL FROM accounts a WHERE a.id=? ON CONFLICT(account_id) DO UPDATE SET upstream_user_id=NULL`, id)
	require.NoError(t, err)
	err = s.migrateSessions()
	require.NoError(t, err)
	session, err := s.AccountSession(ctx, id)
	if err != nil || session.UpstreamUserID == nil || *session.UpstreamUserID != 77 {
		t.Fatalf("snapshot identity not backfilled: %+v %v", session, err)
	}
	// A sibling account whose snapshot claims the same upstream user must not be
	// bound a second time, and must not make startup fail either.
	sibling, err := s.CreateAccount(ctx, domain.Account{SiteID: 1, Name: "sibling", Enabled: true}, "sibling-management")
	require.NoError(t, err)
	err = s.SaveManagementSnapshot(ctx, sibling, snap, "sibling-management")
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO account_sessions(account_id,site_id,refresh,upstream_user_id) SELECT a.id,a.site_id,'',NULL FROM accounts a WHERE a.id=? ON CONFLICT(account_id) DO UPDATE SET upstream_user_id=NULL`, sibling)
	require.NoError(t, err)
	err = s.migrateSessions()
	require.NoError(t, err, "conflicting snapshot broke startup: %v", err)
	var user sql.NullInt64
	err = s.DB.QueryRowContext(ctx, `SELECT upstream_user_id FROM account_sessions WHERE account_id=?`, sibling).Scan(&user)
	require.NoError(t, err)
	require.False(t, user.Valid, "duplicate upstream identity bound to two accounts: %d", user.Int64)
	// The snapshot claim is still visible to the API guard.
	bound, err := s.IdentityBoundElsewhere(ctx, 1, 77, sibling)
	if err != nil || !bound {
		t.Fatalf("snapshot identity not counted as bound elsewhere: %v %v", bound, err)
	}
	if bound, err = s.IdentityBoundElsewhere(ctx, 1, 78, id); err != nil || bound {
		t.Fatalf("unrelated identity reported as bound elsewhere: %v %v", bound, err)
	}
}

// The upstream identity check happens before the account lock, so the stored
// credential can move between verification and the write. A renewal decided on
// the credential it verified must fail as a conflict instead of overwriting the
// newer write (last-writer-wins silently dropped a rename or a fresh credential).
func TestRenewalRejectsCredentialReplacedAfterVerification(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, id)
	require.NoError(t, err)
	expiry := time.Now().Add(time.Hour).Unix()
	_, err = s.DB.ExecContext(ctx, `INSERT OR REPLACE INTO account_sessions(account_id,site_id,refresh,expires_at,upstream_user_id,metadata) VALUES(?,?,'',?,?,?)`,
		id, site.ID, expiry, 77, sessionSuccessMetadata())
	require.NoError(t, err)

	// B verified and committed first.
	err = s.RenewAccountCredential(ctx, id, "renamed-by-b", "management-secret-b", management, &expiry)
	require.NoError(t, err)
	type state struct {
		name, credential, metadata string
		expires                    sql.NullInt64
	}
	read := func() state {
		t.Helper()
		var v state
		require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT name,credential FROM accounts WHERE id=?`, id).Scan(&v.name, &v.credential))
		require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT metadata,expires_at FROM account_sessions WHERE account_id=?`, id).Scan(&v.metadata, &v.expires))
		return v
	}
	before := read()

	// A still holds the credential it verified before B committed.
	err = s.RenewAccountCredential(ctx, id, "renamed-by-a", "management-secret-a", management, nil)
	require.True(t, errors.Is(err, ErrManagementChanged), "stale renewal accepted: %v", err)
	after := read()
	require.Equal(t, before.name, after.name, "stale renewal renamed the account: %+v", after)
	require.Equal(t, before.credential, after.credential, "stale renewal replaced the credential")
	require.Equal(t, before.metadata, after.metadata, "stale renewal rewrote the session metadata")
	require.Equal(t, before.expires, after.expires, "stale renewal rewrote the expiry")
	if _, _, current, err := s.AccountConnection(ctx, id); err != nil || current != "management-secret-b" {
		t.Fatalf("credential lost: %q %v", current, err)
	}
}

// A management-only account has a snapshot but no session row. An inner join on
// account_sessions kept it out of both the identity backfill and the unique index
// for good, and a non-integer id in the snapshot must be ignored rather than
// failing the scan or silently disabling the uniqueness guard.
func TestMigrateSessionsBindsSnapshotOnlyAccounts(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 77, Status: "active"}}
	require.NoError(t, s.SaveManagementSnapshot(ctx, id, snap, management))
	require.NoError(t, s.migrateSessions())
	var site int64
	var user sql.NullInt64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT site_id,upstream_user_id FROM account_sessions WHERE account_id=?`, id).Scan(&site, &user))
	require.True(t, user.Valid && user.Int64 == 77, "snapshot-only account not bound: %+v", user)
	require.EqualValues(t, 1, site, "session row missing its site: %d", site)

	// A string id is not an upstream user id: it must not be bound nor counted.
	other, err := s.CreateAccount(ctx, domain.Account{SiteID: 1, Name: "string-id", Enabled: true}, "string-id-management")
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO account_management(account_id,settings,snapshot) VALUES(?,?,?)`,
		other, `{"autoSync":false,"intervalMinutes":30,"notes":""}`, `{"profile":{"id":"99","status":"active"}}`)
	require.NoError(t, err)
	require.NoError(t, s.migrateSessions(), "string id broke the migration")
	var count int
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_sessions WHERE account_id=?`, other).Scan(&count))
	require.EqualValues(t, 0, count, "string id bound a session")
	bound, err := s.IdentityBoundElsewhere(ctx, 1, 99, other)
	require.NoError(t, err)
	require.False(t, bound, "string id counted as a bound identity")
}
