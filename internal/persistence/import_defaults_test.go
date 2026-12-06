package persistence

import (
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

func TestImportedKeyBillingRequiresVerifiedGroup(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	groupID := int64(4)
	rate := 1.5
	key := domain.ManagementKey{ID: 2, GroupID: &groupID, Status: "active"}
	base := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Groups: []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard", Rate: &rate}}}
	for _, tt := range []struct {
		name   string
		mutate func(*domain.ManagementSnapshot, *domain.ManagementKey)
		want   string
	}{
		{"standard", func(*domain.ManagementSnapshot, *domain.ManagementKey) {}, "balance"},
		{"subscription", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) {
			s.Groups[0].SubscriptionType = "subscription"
		}, "subscription"},
		{"unknown type", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Groups[0].SubscriptionType = "" }, "unknown"},
		{"wrong source", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Source = "manual" }, "unknown"},
		{"missing profile id", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Profile.ID = 0 }, "unknown"},
		{"missing key id", func(_ *domain.ManagementSnapshot, k *domain.ManagementKey) { k.ID = 0 }, "unknown"},
		{"empty profile status", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Profile.Status = "" }, "unknown"},
		{"empty key status", func(_ *domain.ManagementSnapshot, k *domain.ManagementKey) { k.Status = "" }, "unknown"},
		{"empty group status", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Groups[0].Status = "" }, "unknown"},
		{"unrelated group", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Groups[0].ID++ }, "unknown"},
		{"disabled profile", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Profile.Status = "disabled" }, "unknown"},
		{"disabled key", func(_ *domain.ManagementSnapshot, k *domain.ManagementKey) { k.Status = "disabled" }, "unknown"},
		{"disabled group", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Groups[0].Status = "disabled" }, "unknown"},
		{"missing group", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Groups = nil }, "unknown"},
		{"duplicate group", func(s *domain.ManagementSnapshot, _ *domain.ManagementKey) { s.Groups = append(s.Groups, s.Groups[0]) }, "unknown"},
		{"expired key", func(_ *domain.ManagementSnapshot, k *domain.ManagementKey) {
			k.ExpiresAt = now.Add(-time.Minute).Format(time.RFC3339)
		}, "unknown"},
		{"invalid expiry", func(_ *domain.ManagementSnapshot, k *domain.ManagementKey) { k.ExpiresAt = "invalid" }, "unknown"},
		{"missing group id", func(_ *domain.ManagementSnapshot, k *domain.ManagementKey) { k.GroupID = nil }, "unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			snap, k := base, key
			snap.Groups = append([]domain.ManagementGroup(nil), base.Groups...)
			tt.mutate(&snap, &k)
			v := importedKeyBilling(k, snap, now, 30, true)
			if v.BillingMode != tt.want || v.EffectiveRate != nil || v.BillingSource != "sub2api_management_import" || v.MaxAccountInflight != 2 || v.MaxKeyInflight != 2 {
				t.Fatalf("billing=%+v", v)
			}
			if tt.want == "balance" || tt.want == "subscription" {
				if v.GroupID != "4" || v.GroupRate == nil || *v.GroupRate != rate || v.ValidUntil != now.Add(time.Hour).Format(time.RFC3339) {
					t.Fatalf("billing=%+v", v)
				}
			} else {
				require.EqualValues(t, "", v.ValidUntil, "unknown billing authorized: %+v", v)
			}
		})
	}
	base.Groups[0].Rate = ptrFloat(math.Inf(1))
	key.ExpiresAt = now.Add(10 * time.Minute).Format(time.RFC3339)
	v := importedKeyBilling(key, base, now, 30, true)
	if v.GroupRate != nil || v.ValidUntil != key.ExpiresAt {
		t.Fatalf("invalid rate or expiry: %+v", v)
	}
}

// A manually synced account has no background refresh. Its confirmation must not
// expire an hour after the operator synced, because that turned a healthy pool
// into "billing_required" and 503s until someone synced again.
func TestImportedKeyBillingKeepsManualConfirmationUsable(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	groupID := int64(4)
	key := domain.ManagementKey{ID: 2, GroupID: &groupID, Status: "active"}
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Groups: []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard"}}}

	manual := importedKeyBilling(key, snap, now, 30, false)
	until, err := time.Parse(time.RFC3339, manual.ValidUntil)
	require.NoError(t, err)
	require.Equal(t, now.Add(manualBillingWindow), until, "manual sync keeps a long window")
	require.False(t, until.Before(now.Add(2*time.Hour)), "manual window must outlive an operator's hour")

	// An explicit key expiry still caps the window: the upstream key really does
	// stop working at that moment, whatever the sync policy says.
	key.ExpiresAt = now.Add(48 * time.Hour).Format(time.RFC3339)
	capped := importedKeyBilling(key, snap, now, 30, false)
	require.Equal(t, key.ExpiresAt, capped.ValidUntil)

	// Background sync keeps the bounded window: a stalled sync must surface, even
	// when the upstream key itself would live longer.
	auto := importedKeyBilling(key, snap, now, 30, true)
	require.Equal(t, now.Add(time.Hour).Format(time.RFC3339), auto.ValidUntil)
	auto = importedKeyBilling(domain.ManagementKey{ID: 2, GroupID: &groupID, Status: "active"}, snap, now, 30, true)
	require.Equal(t, now.Add(time.Hour).Format(time.RFC3339), auto.ValidUntil)
}

// A verified key-group rate must stop being renewed as soon as the group's price
// can no longer be the number that was verified: a per-user override moves the
// effective price without touching the base rate, and a peak multiplier means the
// flat rate only covers off-peak hours.
func TestBillingStillMatchesRejectsPeakAndUserRateChanges(t *testing.T) {
	groupID := int64(4)
	base, override := 1.2, 0.8
	key := domain.ManagementKey{ID: 2, GroupID: &groupID, Status: "active"}
	verified := domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "sub2api_key_group", GroupID: "4", GroupRate: &base, EffectiveRate: &base}
	snapshot := func(mutate func(*domain.ManagementGroup)) domain.ManagementSnapshot {
		group := domain.ManagementGroup{ID: groupID, Status: "active", SubscriptionType: "standard", Rate: &base}
		mutate(&group)
		return domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Groups: []domain.ManagementGroup{group}}
	}
	require.True(t, billingStillMatches(verified, key, snapshot(func(*domain.ManagementGroup) {})), "unchanged group rejected")
	require.False(t, billingStillMatches(verified, key, snapshot(func(g *domain.ManagementGroup) { g.UserRate = &override })), "user rate change renewed a stale price")
	require.False(t, billingStillMatches(verified, key, snapshot(func(g *domain.ManagementGroup) { g.PeakEnabled = true })), "peak group renewed a flat rate")
	repriced := 1.5
	require.False(t, billingStillMatches(verified, key, snapshot(func(g *domain.ManagementGroup) { g.Rate = &repriced })), "repriced group renewed the old rate")
	require.True(t, billingStillMatches(verified, key, snapshot(func(g *domain.ManagementGroup) { g.Rate = nil })), "group without a rate contradicted nothing")
}

// Only a balance (token-billed) group has a per-token rate. Renewing a verified
// rate onto a subscription group invented a price for a plan that is not billed
// per token.
func TestRefreshImportedKeyBillingRequiresBalanceMode(t *testing.T) {
	s, _, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	rate := 0.08
	err := s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "sub2api_key_group", EffectiveRate: &rate, GroupRate: &rate, GroupID: "80", ValidUntil: now.Add(time.Hour).Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2})
	require.NoError(t, err)
	groupID := int64(80)
	key := domain.ManagementKey{ID: 1, GroupID: &groupID, Status: "active"}
	// The key moved to a subscription group; the reported rate itself did not move.
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Groups: []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "subscription", Rate: &rate}}}
	tx, err := s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, refreshImportedKeyBilling(ctx, tx, token, key, snap, now))
	require.NoError(t, tx.Commit())
	got, err := s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	require.Equal(t, "subscription", got.BillingMode, "billing mode not re-derived: %+v", got)
	require.Nil(t, got.EffectiveRate, "subscription group inherited a balance rate: %+v", got)
	require.Equal(t, "sub2api_management_import", got.BillingSource, "%+v", got)
}

func TestInitializeImportedKeyDefaultsPreservesExplicitSettings(t *testing.T) {
	s, _, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	groupID := int64(4)
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Groups: []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard"}}}
	key := domain.ManagementKey{ID: 1, GroupID: &groupID, Status: "active"}
	initialize := func() {
		t.Helper()
		tx, err := s.DB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		err = initializeImportedKeyDefaults(ctx, tx, token, key, snap, now)
		require.NoError(t, err)
		err = tx.Commit()
		require.NoError(t, err)
	}
	initialize()
	cfg, err := s.PoolConfig(ctx, token)
	wantConfig := defaultPoolConfig()
	wantConfig.Enabled, wantConfig.AutoProbe = true, true
	if err != nil || !reflect.DeepEqual(cfg, wantConfig) {
		t.Fatalf("config=%+v want=%+v err=%v", cfg, wantConfig, err)
	}
	// Repeated imports must not refresh billing freshness or change pool versions.
	var rawPool, rawBilling string
	err = s.DB.QueryRowContext(ctx, `SELECT config FROM model_pool_config WHERE token_id=?`, token).Scan(&rawPool)
	require.NoError(t, err)
	err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&rawBilling)
	require.NoError(t, err)
	now = now.Add(2 * time.Hour)
	initialize()
	bill, err := s.TokenGatewaySettings(ctx, token)
	if err != nil || bill.BillingMode != "balance" || bill.EffectiveRate != nil || bill.BillingSource != "sub2api_management_import" {
		t.Fatalf("billing=%+v err=%v", bill, err)
	}
	var afterPool, afterBilling string
	err = s.DB.QueryRowContext(ctx, `SELECT config FROM model_pool_config WHERE token_id=?`, token).Scan(&afterPool)
	require.NoError(t, err)
	err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&afterBilling)
	require.NoError(t, err)
	if rawPool != afterPool || rawBilling != afterBilling {
		t.Fatal("re-import overwrote initialized defaults")
	}
	cfg.Enabled, cfg.AutoProbe, cfg.ProbeDailyLimit = false, false, 3
	err = s.SetPoolConfig(ctx, token, cfg)
	require.NoError(t, err)
	manual := domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "manual", MaxKeyInflight: 7}
	err = s.SetTokenGatewaySettings(ctx, token, manual)
	require.NoError(t, err)
	initialize()
	cfg, err = s.PoolConfig(ctx, token)
	if err != nil || cfg.Enabled || cfg.AutoProbe || cfg.ProbeDailyLimit != 3 {
		t.Fatalf("operator config overwritten: %+v err=%v", cfg, err)
	}
	bill, err = s.TokenGatewaySettings(ctx, token)
	if err != nil || bill.BillingMode != "unknown" || bill.BillingSource != "manual" || bill.MaxKeyInflight != 7 {
		t.Fatalf("manual billing overwritten: %+v err=%v", bill, err)
	}
}
