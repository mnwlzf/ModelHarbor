package persistence

import (
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"modelharbor/internal/domain"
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
			v := importedKeyBilling(k, snap, now, 30)
			if v.BillingMode != tt.want || v.EffectiveRate != nil || v.BillingSource != "sub2api_management_import" || v.MaxAccountInflight != 2 || v.MaxKeyInflight != 2 {
				t.Fatalf("billing=%+v", v)
			}
			if tt.want == "balance" || tt.want == "subscription" {
				if v.GroupID != "4" || v.GroupRate == nil || *v.GroupRate != rate || v.ValidUntil != now.Add(time.Hour).Format(time.RFC3339) {
					t.Fatalf("billing=%+v", v)
				}
			} else if v.ValidUntil != "" {
				t.Fatalf("unknown billing authorized: %+v", v)
			}
		})
	}
	base.Groups[0].Rate = ptrFloat(math.Inf(1))
	key.ExpiresAt = now.Add(10 * time.Minute).Format(time.RFC3339)
	v := importedKeyBilling(key, base, now, 30)
	if v.GroupRate != nil || v.ValidUntil != key.ExpiresAt {
		t.Fatalf("invalid rate or expiry: %+v", v)
	}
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
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = initializeImportedKeyDefaults(ctx, tx, token, key, snap, now); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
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
	if err = s.DB.QueryRowContext(ctx, `SELECT config FROM model_pool_config WHERE token_id=?`, token).Scan(&rawPool); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&rawBilling); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	initialize()
	bill, err := s.TokenGatewaySettings(ctx, token)
	if err != nil || bill.BillingMode != "balance" || bill.EffectiveRate != nil || bill.BillingSource != "sub2api_management_import" {
		t.Fatalf("billing=%+v err=%v", bill, err)
	}
	var afterPool, afterBilling string
	if err = s.DB.QueryRowContext(ctx, `SELECT config FROM model_pool_config WHERE token_id=?`, token).Scan(&afterPool); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&afterBilling); err != nil {
		t.Fatal(err)
	}
	if rawPool != afterPool || rawBilling != afterBilling {
		t.Fatal("re-import overwrote initialized defaults")
	}
	cfg.Enabled, cfg.AutoProbe, cfg.ProbeDailyLimit = false, false, 3
	if err = s.SetPoolConfig(ctx, token, cfg); err != nil {
		t.Fatal(err)
	}
	manual := domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "manual", MaxKeyInflight: 7}
	if err = s.SetTokenGatewaySettings(ctx, token, manual); err != nil {
		t.Fatal(err)
	}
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
