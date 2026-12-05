package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// The same upstream user must not be bound to two local accounts of one site:
// that would split one credential across two concurrency/cooldown/balance
// domains.
func TestBindSessionIdentityRejectsCrossAccountDuplicate(t *testing.T) {
	s, accountA, _, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, accountA)
	require.NoError(t, err)
	accountB, err := s.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "second", Enabled: true}, "")
	require.NoError(t, err)
	err = s.BindSessionIdentity(ctx, accountA, 4242)
	require.NoError(t, err)
	err = s.BindSessionIdentity(ctx, accountB, 4242)
	require.True(t, errors.Is(err, ErrSessionAccountDuplicate), "duplicate binding accepted: %v", err)
	// Re-binding the owning account stays idempotent.
	err = s.BindSessionIdentity(ctx, accountA, 4242)
	require.NoError(t, err, "rebind failed: %v", err)
}

func TestPatchSessionCASRejectsCrossAccountDuplicate(t *testing.T) {
	s, accountA, _, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, accountA)
	require.NoError(t, err)
	err = s.BindSessionIdentity(ctx, accountA, 4242)
	require.NoError(t, err)
	accountB, err := s.CreateSessionAccount(ctx, site.ID, "other", "access-b", "refresh-b", nil, intPtr(7))
	require.NoError(t, err)
	// The duplicate binding the patch must reject cannot exist as data any more:
	// UNIQUE(site_id, upstream_user_id) refuses it. Clearing the binding keeps
	// the patch on the same path a fresh account takes.
	_, err = s.DB.ExecContext(ctx, `UPDATE account_sessions SET upstream_user_id=NULL WHERE account_id=?`, accountB)
	require.NoError(t, err)
	err = s.PatchSessionCAS(ctx, accountB, "access-b", "refresh-b", 4242, nil, nil, false)
	require.True(t, errors.Is(err, ErrSessionAccountDuplicate), "patch accepted duplicate identity: %v", err)
}

// The database, not only the pre-checks, must refuse a second binding of the
// same upstream user on one site.
func TestSessionIdentityIsAUniqueIndex(t *testing.T) {
	s, accountA, _, _ := managementStore(t)
	ctx := context.Background()
	site, _, _, err := s.AccountConnection(ctx, accountA)
	require.NoError(t, err)
	err = s.BindSessionIdentity(ctx, accountA, 4242)
	require.NoError(t, err)
	accountB, err := s.CreateSessionAccount(ctx, site.ID, "other", "access-b", "refresh-b", nil, intPtr(7))
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE account_sessions SET upstream_user_id=4242 WHERE account_id=?`, accountB)
	require.Error(t, err, "database accepted a duplicate upstream identity")
	_, err = s.DB.ExecContext(ctx, `UPDATE account_sessions SET upstream_user_id=7 WHERE account_id=?`, accountB)
	require.NoError(t, err, "unchanged binding rejected", err)
}

// Auto-imported billing metadata must be renewed on every sync; otherwise the
// one-hour import validity silently expires the key.
func TestSyncRenewsImportedKeyBilling(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 77, Status: "active", Balance: ptrFloat(10)},
		Source:  "sub2api-management",
		Groups:  []domain.ManagementGroup{{ID: 5, Name: "g", Status: "active", SubscriptionType: "standard", Rate: ptrFloat(0.2)}},
		Keys:    []domain.ManagementKey{{ID: 900, Name: "remote", Status: "active", GroupID: intPtr(5), Secret: "remote-secret"}},
	}
	err := s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	var tokenID int64
	err = s.DB.QueryRowContext(ctx, `SELECT id FROM account_tokens WHERE account_id=? AND upstream_id=900`, id).Scan(&tokenID)
	require.NoError(t, err)
	// Operator turned concurrency into "unlimited" (0) and time passed.
	expired := domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", GroupID: "5",
		ValidUntil:         time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		MaxAccountInflight: 0, MaxKeyInflight: 0,
	}
	raw, _ := json.Marshal(expired)
	_, err = s.DB.ExecContext(ctx, `UPDATE token_gateway_settings SET settings=? WHERE token_id=?`, string(raw), tokenID)
	require.NoError(t, err)
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	var stored string
	err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tokenID).Scan(&stored)
	require.NoError(t, err)
	var got domain.TokenGatewaySettings
	err = json.Unmarshal([]byte(stored), &got)
	require.NoError(t, err)
	until, err := time.Parse(time.RFC3339, got.ValidUntil)
	if err != nil || !until.After(time.Now()) {
		t.Fatalf("validity not renewed: %q err=%v", got.ValidUntil, err)
	}
	if got.BillingMode != "balance" || got.BillingSource != "sub2api_management_import" {
		t.Fatalf("billing metadata not rebuilt: %+v", got)
	}
	if got.MaxAccountInflight != 0 || got.MaxKeyInflight != 0 {
		t.Fatalf("operator concurrency limits overwritten: %+v", got)
	}
}

// Billing metadata learned from a successful upstream inspection also expires;
// the periodic sync must renew it from the fresh snapshot.
func TestSyncRenewsInspectionDerivedBilling(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 77, Status: "active"},
		Source:  "sub2api-management",
		Groups:  []domain.ManagementGroup{{ID: 5, Name: "g", Status: "active", SubscriptionType: "standard", Rate: ptrFloat(0.2)}},
		Keys:    []domain.ManagementKey{{ID: 900, Name: "remote", Status: "active", GroupID: intPtr(5), Secret: "remote-secret"}},
	}
	err := s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	var tokenID int64
	err = s.DB.QueryRowContext(ctx, `SELECT id FROM account_tokens WHERE account_id=? AND upstream_id=900`, id).Scan(&tokenID)
	require.NoError(t, err)
	stale := domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_key_group", GroupID: "5",
		ValidUntil: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), MaxKeyInflight: 2,
	}
	raw, _ := json.Marshal(stale)
	_, err = s.DB.ExecContext(ctx, `UPDATE token_gateway_settings SET settings=? WHERE token_id=?`, string(raw), tokenID)
	require.NoError(t, err)
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	var stored string
	err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tokenID).Scan(&stored)
	require.NoError(t, err)
	var got domain.TokenGatewaySettings
	err = json.Unmarshal([]byte(stored), &got)
	require.NoError(t, err)
	until, err := time.Parse(time.RFC3339, got.ValidUntil)
	if err != nil || !until.After(time.Now()) {
		t.Fatalf("inspection-derived validity not renewed: %q", got.ValidUntil)
	}
}

// Operator-owned billing configuration must never be rewritten by sync.
func TestSyncPreservesManualBilling(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 77, Status: "active"},
		Groups:  []domain.ManagementGroup{{ID: 5, Name: "g", Status: "active", SubscriptionType: "standard", Rate: ptrFloat(0.2)}},
		Keys:    []domain.ManagementKey{{ID: 900, Name: "remote", Status: "active", GroupID: intPtr(5), Secret: "remote-secret"}},
	}
	err := s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	var tokenID int64
	err = s.DB.QueryRowContext(ctx, `SELECT id FROM account_tokens WHERE account_id=? AND upstream_id=900`, id).Scan(&tokenID)
	require.NoError(t, err)
	future := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	manual := domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "manual_final", ValidUntil: future,
		MaxAccountInflight: 7, MaxKeyInflight: 3,
	}
	raw, _ := json.Marshal(manual)
	_, err = s.DB.ExecContext(ctx, `UPDATE token_gateway_settings SET settings=? WHERE token_id=?`, string(raw), tokenID)
	require.NoError(t, err)
	err = s.SaveManagementSnapshot(ctx, id, snap, management)
	require.NoError(t, err)
	var stored string
	err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tokenID).Scan(&stored)
	require.NoError(t, err)
	var got domain.TokenGatewaySettings
	err = json.Unmarshal([]byte(stored), &got)
	require.NoError(t, err)
	if got.BillingSource != "manual_final" || got.ValidUntil != future || got.MaxKeyInflight != 3 {
		t.Fatalf("manual billing overwritten: %+v", got)
	}
}

func intPtr(v int64) *int64 { return &v }
