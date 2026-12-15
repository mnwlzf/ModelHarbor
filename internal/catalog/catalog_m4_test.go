package catalog

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// M4 可见性 / 倍率窗口测试（docs/plan-m4.md §8；FR-DK-023、FR-DK-035、不变量 8）。
//
// 夹具与 catalog_test.go 的区别：账号/上游 Key 凭证经 vault 加密，可以保存管理快照，
// 构造快照倍率/实际有效倍率/上游状态等 M4 证据。

const catalogM4Access = "access-catalog-m4"
const catalogM4Model = "alpha-upstream"

type catalogM4Fixture struct {
	t       *testing.T
	ctx     context.Context
	store   *persistence.Store
	vault   *secure.Vault
	now     time.Time
	site    domain.Site
	account domain.Account
	token   domain.UpstreamToken
	route   domain.Route
}

func newCatalogM4Fixture(t *testing.T) *catalogM4Fixture {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	store := newStore(t)
	vault, err := secure.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	store.SetVault(vault)

	site, err := store.CreateSite(ctx, domain.Site{
		Name: "prod-m4", Platform: domain.PlatformSub2API, BaseURL: "https://prod.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	accessCipher, err := vault.Encrypt(catalogM4Access)
	if err != nil {
		t.Fatalf("encrypt account credential: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "team-m4", Credential: accessCipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	tokenCipher, err := vault.Encrypt("sk-key")
	if err != nil {
		t.Fatalf("encrypt token credential: %v", err)
	}
	token, err := store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "prod-1", Credential: tokenCipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if _, err := store.ReplaceTokenModels(ctx, token.ID, []string{catalogM4Model}); err != nil {
		t.Fatalf("replace token models: %v", err)
	}
	validUntil := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
		TokenID: token.ID, Model: catalogM4Model,
		ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
		Feature: "basic", Status: domain.SupportSupported,
		TestedAt: now, ValidUntil: validUntil, Source: "probe", SiteID: site.ID,
	}); err != nil {
		t.Fatalf("upsert evidence: %v", err)
	}
	route, err := store.CreateRoute(ctx, "alpha", domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	if _, err := store.UpsertChannel(ctx, route.ID, token.ID, catalogM4Model, 1); err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	if _, err := store.BumpCatalog(ctx); err != nil {
		t.Fatalf("bump catalog: %v", err)
	}
	return &catalogM4Fixture{
		t: t, ctx: ctx, store: store, vault: vault, now: now,
		site: site, account: account, token: token, route: route,
	}
}

func (f *catalogM4Fixture) putSettings(t *testing.T, settings domain.TokenGatewaySettings) {
	t.Helper()
	if err := f.store.PutTokenSettings(f.ctx, f.token.ID, settings); err != nil {
		t.Fatalf("put token settings: %v", err)
	}
}

func (f *catalogM4Fixture) saveSnapshot(t *testing.T, snap domain.ManagementSnapshot) {
	t.Helper()
	if _, err := f.store.SaveManagementSnapshot(f.ctx, f.account.ID, snap, catalogM4Access, f.now); err != nil {
		t.Fatalf("save management snapshot: %v", err)
	}
}

func catalogM4Group(rate float64) domain.ManagementGroup {
	return domain.ManagementGroup{
		ID: 1, Name: "standard", Platform: "openai", Status: "active",
		SubscriptionType: "standard", Rate: &rate,
	}
}

func catalogM4Key() domain.ManagementKey {
	groupID := int64(1)
	return domain.ManagementKey{ID: 101, Name: "prod-1", GroupID: &groupID, Status: "active", Secret: "sk-key"}
}

func catalogM4Snapshot(profileStatus string, balance float64, group domain.ManagementGroup, key domain.ManagementKey) domain.ManagementSnapshot {
	if key.ID == 0 {
		key.ID = 101
	}
	if key.Name == "" {
		key.Name = "prod-1"
	}
	if key.Status == "" {
		key.Status = "active"
	}
	if key.Secret == "" {
		key.Secret = "sk-key"
	}
	return domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{
			ID: 42, Username: "up-user", Status: profileStatus, Balance: &balance,
		},
		Groups: []domain.ManagementGroup{group},
		Keys:   []domain.ManagementKey{key},
	}
}

func rateWindowKey(min, max float64) domain.KeyPolicy {
	key := enabledKey()
	key.MinRate = &min
	key.MaxRate = &max
	return key
}

// logRateStore 在持久层读取之上注入一条"24h 内实测日志倍率"（token_log_rates 的瞬时字段），
// 使 catalog 可以验证 log 来源与 24h 失效顺序，而不必在目录测试里重放整套账单对账链路。
type logRateStore struct {
	*persistence.Store
	tokenID int64
	logRate float64
	logAt   string
}

func (s *logRateStore) GetTokenSettings(ctx context.Context, tokenID int64) (domain.TokenGatewaySettings, error) {
	settings, err := s.Store.GetTokenSettings(ctx, tokenID)
	if err != nil {
		return settings, err
	}
	if tokenID == s.tokenID {
		rate := s.logRate
		settings.LogRate = &rate
		settings.LogRateAt = s.logAt
		settings.LogRateMatchedAt = s.logAt
	}
	return settings, nil
}

// 可见性倍率窗口（FR-DK-023 / FR-DK-035）：使用 WindowRate 的四来源顺序。
func TestVisibilityRateWindowUsesWindowRateSources(t *testing.T) {
	t.Run("snapshot rate makes key visible", func(t *testing.T) {
		f := newCatalogM4Fixture(t)
		f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
		f.saveSnapshot(t, catalogM4Snapshot("active", 25, catalogM4Group(0.5), catalogM4Key()))
		cat := New(f.store, newFakeClock(f.now))
		visible, reason := cat.Explain(f.ctx, rateWindowKey(0.4, 0.6), "alpha")
		if !visible || reason != "" {
			t.Fatalf("explain = (%v, %q), want visible (snapshot rate 0.5 in [0.4,0.6])", visible, reason)
		}
		facts, err := cat.Snapshot(f.ctx)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		rate, source := facts.WindowRate(f.token.ID)
		if rate == nil || !domain.SameRate(*rate, 0.5) || source != domain.RateSourceSnapshot {
			t.Fatalf("facts.WindowRate = (%v, %q), want (0.5, snapshot)", rate, source)
		}
		tokenFacts, ok := facts.Token(f.token.ID)
		if !ok || tokenFacts.WindowRateSource != domain.RateSourceSnapshot || tokenFacts.WindowRate == nil || !domain.SameRate(*tokenFacts.WindowRate, 0.5) {
			t.Fatalf("TokenFacts window rate = %+v", tokenFacts)
		}
	})

	t.Run("fresh log rate wins over out-of-window manual rate", func(t *testing.T) {
		f := newCatalogM4Fixture(t)
		f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance, ManualRate: ptrRate(5.0)})
		f.saveSnapshot(t, catalogM4Snapshot("active", 25, catalogM4Group(0.5), catalogM4Key()))
		store := &logRateStore{Store: f.store, tokenID: f.token.ID, logRate: 0.75, logAt: f.now.Add(-time.Hour).Format(time.RFC3339Nano)}
		cat := New(store, newFakeClock(f.now))
		if visible, reason := cat.Explain(f.ctx, rateWindowKey(0.7, 0.8), "alpha"); !visible || reason != "" {
			t.Fatalf("explain = (%v, %q), want visible (fresh log 0.75 beats manual 5.0)", visible, reason)
		}
		facts, err := cat.Snapshot(f.ctx)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		rate, source := facts.WindowRate(f.token.ID)
		if rate == nil || !domain.SameRate(*rate, 0.75) || source != domain.RateSourceLog {
			t.Fatalf("facts.WindowRate = (%v, %q), want (0.75, log)", rate, source)
		}
	})

	t.Run("stale log rate falls back to manual", func(t *testing.T) {
		f := newCatalogM4Fixture(t)
		f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance, ManualRate: ptrRate(0.5)})
		f.saveSnapshot(t, catalogM4Snapshot("active", 25, catalogM4Group(0.5), catalogM4Key()))
		store := &logRateStore{Store: f.store, tokenID: f.token.ID, logRate: 0.75,
			logAt: f.now.Add(-domain.LogRateFreshWindow - time.Minute).Format(time.RFC3339Nano)}
		cat := New(store, newFakeClock(f.now))
		// 过期日志 0.75 在窗口内；回退人工 0.5 → 低于下限。
		visible, reason := cat.Explain(f.ctx, rateWindowKey(0.6, 0.8), "alpha")
		if visible || reason != domain.ReasonRateBelowMinimum {
			t.Fatalf("explain = (%v, %q), want (false, %q)", visible, reason, domain.ReasonRateBelowMinimum)
		}
		facts, err := cat.Snapshot(f.ctx)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		rate, source := facts.WindowRate(f.token.ID)
		if rate == nil || !domain.SameRate(*rate, 0.5) || source != domain.RateSourceManual {
			t.Fatalf("facts.WindowRate = (%v, %q), want (0.5, manual)", rate, source)
		}
	})

	t.Run("manual rate wins over snapshot rate", func(t *testing.T) {
		f := newCatalogM4Fixture(t)
		f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance, ManualRate: ptrRate(0.9)})
		f.saveSnapshot(t, catalogM4Snapshot("active", 25, catalogM4Group(0.5), catalogM4Key()))
		cat := New(f.store, newFakeClock(f.now))
		if visible, reason := cat.Explain(f.ctx, rateWindowKey(0.8, 1.0), "alpha"); !visible || reason != "" {
			t.Fatalf("explain = (%v, %q), want visible (manual 0.9 wins over snapshot 0.5)", visible, reason)
		}
		facts, err := cat.Snapshot(f.ctx)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		rate, source := facts.WindowRate(f.token.ID)
		if rate == nil || !domain.SameRate(*rate, 0.9) || source != domain.RateSourceManual {
			t.Fatalf("facts.WindowRate = (%v, %q), want (0.9, manual)", rate, source)
		}
	})

	t.Run("snapshot rate wins over effective rate", func(t *testing.T) {
		f := newCatalogM4Fixture(t)
		f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
		f.saveSnapshot(t, catalogM4Snapshot("active", 25, catalogM4Group(0.5), catalogM4Key()))
		validUntil := f.now.Add(24 * time.Hour)
		if _, err := f.store.ApplyBillingInspection(f.ctx, f.token.ID, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceInspection,
			BillingValidUntil: &validUntil, EffectiveRate: ptrRate(0.9),
		}, 0); err != nil {
			t.Fatalf("apply billing inspection: %v", err)
		}
		cat := New(f.store, newFakeClock(f.now))
		if visible, reason := cat.Explain(f.ctx, rateWindowKey(0.4, 0.6), "alpha"); !visible || reason != "" {
			t.Fatalf("explain = (%v, %q), want visible (snapshot 0.5 wins over effective 0.9)", visible, reason)
		}
		// 若误用实际有效倍率 0.9，会落到 [0.8,1.0] 内；正确口径用快照 0.5 → 低于下限。
		if visible, reason := cat.Explain(f.ctx, rateWindowKey(0.8, 1.0), "alpha"); visible || reason != domain.ReasonRateBelowMinimum {
			t.Fatalf("explain = (%v, %q), want (false, %q)", visible, reason, domain.ReasonRateBelowMinimum)
		}
		facts, err := cat.Snapshot(f.ctx)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		rate, source := facts.WindowRate(f.token.ID)
		if rate == nil || !domain.SameRate(*rate, 0.5) || source != domain.RateSourceSnapshot {
			t.Fatalf("facts.WindowRate = (%v, %q), want (0.5, snapshot)", rate, source)
		}
	})

	t.Run("effective rate is used when no log manual or snapshot", func(t *testing.T) {
		f := newCatalogM4Fixture(t)
		validUntil := f.now.Add(24 * time.Hour)
		f.putSettings(t, domain.TokenGatewaySettings{
			BillingMode: domain.BillingBalance, BillingValidUntil: &validUntil, EffectiveRate: ptrRate(0.3),
		})
		cat := New(f.store, newFakeClock(f.now))
		if visible, reason := cat.Explain(f.ctx, rateWindowKey(0.2, 0.4), "alpha"); !visible || reason != "" {
			t.Fatalf("explain = (%v, %q), want visible (effective 0.3)", visible, reason)
		}
		facts, err := cat.Snapshot(f.ctx)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		rate, source := facts.WindowRate(f.token.ID)
		if rate == nil || !domain.SameRate(*rate, 0.3) || source != domain.RateSourceEffective {
			t.Fatalf("facts.WindowRate = (%v, %q), want (0.3, effective)", rate, source)
		}
	})

	t.Run("no evidence stays unknown and out of range", func(t *testing.T) {
		f := newCatalogM4Fixture(t)
		validUntil := f.now.Add(24 * time.Hour)
		f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance, BillingValidUntil: &validUntil})
		cat := New(f.store, newFakeClock(f.now))
		visible, reason := cat.Explain(f.ctx, rateWindowKey(0.2, 0.4), "alpha")
		if visible || reason != domain.ReasonRateUnknown {
			t.Fatalf("explain = (%v, %q), want (false, %q)", visible, reason, domain.ReasonRateUnknown)
		}
		facts, err := cat.Snapshot(f.ctx)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		rate, source := facts.WindowRate(f.token.ID)
		if rate != nil || source != "unknown" {
			t.Fatalf("facts.WindowRate = (%v, %q), want (nil, unknown)", rate, source)
		}
	})
}

// 可见性不含上游健康状态（不变量 8 / FR-DK-031）：管理快照过期、账号停用、余额耗尽、
// Key 停用/到期等只会进入规划器候选排除，不得改变 /v1/models 与目录可见性。
func TestVisibilityIgnoresUpstreamHealth(t *testing.T) {
	cases := []struct {
		name       string
		wantReason string
		setup      func(t *testing.T, f *catalogM4Fixture) time.Time // 返回可见性判定时刻
	}{
		{
			name:       "upstream key inactive",
			wantReason: domain.ReasonUpstreamKeyUnavailable,
			setup: func(t *testing.T, f *catalogM4Fixture) time.Time {
				f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
				key := catalogM4Key()
				key.Status = "inactive"
				f.saveSnapshot(t, catalogM4Snapshot("active", 25, catalogM4Group(1.0), key))
				return f.now
			},
		},
		{
			name:       "upstream balance exhausted",
			wantReason: domain.ReasonUpstreamBalanceExhausted,
			setup: func(t *testing.T, f *catalogM4Fixture) time.Time {
				f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
				f.saveSnapshot(t, catalogM4Snapshot("active", 0, catalogM4Group(1.0), catalogM4Key()))
				return f.now
			},
		},
		{
			name:       "upstream account disabled",
			wantReason: domain.ReasonUpstreamAccountUnavailable,
			setup: func(t *testing.T, f *catalogM4Fixture) time.Time {
				f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
				f.saveSnapshot(t, catalogM4Snapshot("disabled", 25, catalogM4Group(1.0), catalogM4Key()))
				return f.now
			},
		},
		{
			name:       "upstream key expired",
			wantReason: domain.ReasonUpstreamKeyExpired,
			setup: func(t *testing.T, f *catalogM4Fixture) time.Time {
				f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
				key := catalogM4Key()
				key.ExpiresAt = f.now.Add(-time.Hour).Format(time.RFC3339)
				f.saveSnapshot(t, catalogM4Snapshot("active", 25, catalogM4Group(1.0), key))
				// 快照重算按 Key 到期封顶会缩短计费窗口；这里只验证"上游健康不参与可见性"，
				// 因此保留独立的余额计费证据（静态计费条件仍成立）。
				validUntil := f.now.Add(24 * time.Hour)
				f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance, BillingValidUntil: &validUntil})
				return f.now
			},
		},
		{
			name:       "management snapshot expired",
			wantReason: domain.ReasonUpstreamStatusExpired,
			setup: func(t *testing.T, f *catalogM4Fixture) time.Time {
				// 先用 60 分钟间隔保存快照（计费窗口 120 分钟），再把同步间隔调回 5 分钟
				// （快照 TTL 15 分钟）；16 分钟后快照过期但静态计费仍有效。
				if err := f.store.SetManagementSettings(f.ctx, f.account.ID, domain.ManagementSettings{IntervalMinutes: 60}, f.now); err != nil {
					t.Fatalf("set management settings: %v", err)
				}
				f.putSettings(t, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance})
				f.saveSnapshot(t, catalogM4Snapshot("active", 25, catalogM4Group(1.0), catalogM4Key()))
				if err := f.store.SetManagementSettings(f.ctx, f.account.ID, domain.ManagementSettings{IntervalMinutes: 5}, f.now); err != nil {
					t.Fatalf("set management settings: %v", err)
				}
				return f.now.Add(16 * time.Minute)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCatalogM4Fixture(t)
			at := tc.setup(t, f)
			// 先证明上游状态层确实会排除该渠道（这是规划器的输入）。
			reason, err := f.store.UpstreamStatusReason(f.ctx, f.token.ID, at)
			if err != nil {
				t.Fatalf("upstream status reason: %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("upstream status reason = %q, want %q", reason, tc.wantReason)
			}
			// 可见性只看静态条件：上游健康/快照时效不参与（不变量 8）。
			cat := New(f.store, newFakeClock(at))
			names, err := cat.Visible(f.ctx, enabledKey())
			if err != nil {
				t.Fatalf("visible: %v", err)
			}
			if want := []string{"alpha"}; !equalStrings(names, want) {
				t.Fatalf("visible = %v, want %v (upstream status %q must not affect visibility)", names, want, reason)
			}
			if visible, explainReason := cat.Explain(f.ctx, enabledKey(), "alpha"); !visible || explainReason != "" {
				t.Fatalf("explain = (%v, %q), want visible", visible, explainReason)
			}
		})
	}
}

func ptrRate(v float64) *float64 { return &v }
