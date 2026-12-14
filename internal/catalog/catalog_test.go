package catalog

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// ----------------------------- 测试替身与夹具 -----------------------------

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(now time.Time) *fakeClock { return &fakeClock{now: now} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newStore(t *testing.T) *persistence.Store {
	t.Helper()
	store, err := persistence.Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

type fixture struct {
	store     *persistence.Store
	site      domain.Site
	account   domain.Account
	token     domain.UpstreamToken
	alpha     domain.Route
	beta      domain.Route
	otherSite domain.Site
}

// seed 构造一条完整静态链路：站点→账号→上游 Key→目录→计费→路由→渠道→证据。
func seed(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	store := newStore(t)
	site := must(store.CreateSite(ctx, domain.Site{
		Name: "prod", Platform: domain.PlatformSub2API, BaseURL: "https://prod.example.com", Enabled: true,
	}))
	other := must(store.CreateSite(ctx, domain.Site{
		Name: "other", Platform: domain.PlatformNewAPI, BaseURL: "https://other.example.com", Enabled: true,
	}))
	account := must(store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "team", Credential: "account-cipher", Enabled: true,
	}))
	token := must(store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "prod-1", Credential: "token-cipher", Enabled: true,
	}))
	must(store.ReplaceTokenModels(ctx, token.ID, []string{"alpha-upstream", "beta-upstream"}))
	validUntil := time.Now().Add(24 * time.Hour)
	rate := 1.0
	if err := store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{
		BillingMode:       domain.BillingBalance,
		BillingValidUntil: &validUntil,
		ManualRate:        &rate,
	}); err != nil {
		t.Fatalf("put token settings: %v", err)
	}
	alpha := must(store.CreateRoute(ctx, "alpha", domain.StrategyPriority))
	beta := must(store.CreateRoute(ctx, "beta", domain.StrategyPriority))
	must(store.UpsertChannel(ctx, alpha.ID, token.ID, "alpha-upstream", 1))
	must(store.UpsertChannel(ctx, beta.ID, token.ID, "beta-upstream", 1))
	for _, model := range []string{"alpha-upstream", "beta-upstream"} {
		if err := store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: token.ID, Model: model,
			ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
			Feature: "basic", Status: domain.SupportSupported,
			TestedAt: time.Now(), ValidUntil: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatalf("upsert evidence: %v", err)
		}
	}
	if _, err := store.BumpCatalog(ctx); err != nil {
		t.Fatalf("bump catalog: %v", err)
	}
	return fixture{store: store, site: site, account: account, token: token, alpha: alpha, beta: beta, otherSite: other}
}

func enabledKey() domain.KeyPolicy {
	return domain.KeyPolicy{ID: 1, Name: "key", Enabled: true}
}

func (f fixture) build(t *testing.T, clock Clock) *Catalog {
	t.Helper()
	return New(f.store, clock)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ----------------------------- 可见性 -----------------------------

func TestVisibleModelsOnlyStaticConditions(t *testing.T) {
	ctx := context.Background()
	f := seed(t)
	cat := f.build(t, nil)
	names, err := cat.Visible(ctx, enabledKey())
	if err != nil {
		t.Fatalf("visible: %v", err)
	}
	if want := []string{"alpha", "beta"}; !equalStrings(names, want) {
		t.Fatalf("visible = %v, want %v", names, want)
	}

	// FR-DK-031：站点停用后模型立即消失（store 版本变化触发重建）。
	if err := f.store.SetSiteEnabled(ctx, f.site.ID, false); err != nil {
		t.Fatalf("disable site: %v", err)
	}
	if _, err := f.store.BumpCatalog(ctx); err != nil {
		t.Fatalf("bump: %v", err)
	}
	names, err = cat.Visible(ctx, enabledKey())
	if err != nil {
		t.Fatalf("visible after disable: %v", err)
	}
	if len(names) != 0 {
		t.Fatalf("disabled site still visible: %v", names)
	}
	if visible, reason := cat.Explain(ctx, enabledKey(), "alpha"); visible || reason != domain.ReasonSiteDisabled {
		t.Fatalf("explain = (%v, %q), want (false, %q)", visible, reason, domain.ReasonSiteDisabled)
	}
}

func TestCooldownDoesNotAffectVisibility(t *testing.T) {
	ctx := context.Background()
	f := seed(t)
	cat := f.build(t, nil)
	// 冷却只是健康提示，不参与可见性（FR-DK-031，不变量 8）。
	if err := f.store.SetCooldown(ctx, "channel:1", time.Now().Add(10*time.Minute), "rate_limited"); err != nil {
		t.Fatalf("set cooldown: %v", err)
	}
	if _, err := f.store.BumpCatalog(ctx); err != nil {
		t.Fatalf("bump: %v", err)
	}
	names, err := cat.Visible(ctx, enabledKey())
	if err != nil {
		t.Fatalf("visible: %v", err)
	}
	if want := []string{"alpha", "beta"}; !equalStrings(names, want) {
		t.Fatalf("cooldown changed visibility: %v", names)
	}
}

func TestScopeAndLegacyModels(t *testing.T) {
	ctx := context.Background()
	f := seed(t)
	cat := f.build(t, nil)

	scoped := enabledKey()
	scoped.Scope = &domain.ModelScope{Mode: "allow", Allow: []string{"alp*"}, Exclude: []string{"*beta*"}}
	names, err := cat.Visible(ctx, scoped)
	if err != nil {
		t.Fatalf("visible scoped: %v", err)
	}
	if want := []string{"alpha"}; !equalStrings(names, want) {
		t.Fatalf("scope visible = %v, want %v", names, want)
	}
	if visible, reason := cat.Explain(ctx, scoped, "beta"); visible || reason != ReasonModelDisallowed {
		t.Fatalf("scope explain = (%v, %q), want model_disallowed", visible, reason)
	}

	legacy := enabledKey()
	legacy.Models = []string{"alpha"}
	names, err = cat.Visible(ctx, legacy)
	if err != nil {
		t.Fatalf("visible legacy: %v", err)
	}
	if want := []string{"alpha"}; !equalStrings(names, want) {
		t.Fatalf("legacy visible = %v, want %v", names, want)
	}
}

func TestSourceAuthorizationAndKeyState(t *testing.T) {
	ctx := context.Background()
	f := seed(t)
	cat := f.build(t, nil)

	restricted := enabledKey()
	restricted.SiteIDs = []int64{f.otherSite.ID}
	if visible, reason := cat.Explain(ctx, restricted, "alpha"); visible || reason != domain.ReasonSourceNotAllowed {
		t.Fatalf("source explain = (%v, %q), want source_not_allowed", visible, reason)
	}

	disabled := enabledKey()
	disabled.Enabled = false
	names, err := cat.Visible(ctx, disabled)
	if err != nil {
		t.Fatalf("visible disabled key: %v", err)
	}
	if len(names) != 0 {
		t.Fatalf("disabled key sees models: %v", names)
	}
	expiredAt := time.Now().Add(-time.Minute)
	expired := enabledKey()
	expired.ExpiresAt = &expiredAt
	if visible, reason := cat.Explain(ctx, expired, "alpha"); visible || reason != ReasonKeyExpired {
		t.Fatalf("expired explain = (%v, %q), want key_expired", visible, reason)
	}
}

func TestEvidenceBillingAndRateReasons(t *testing.T) {
	ctx := context.Background()
	f := seed(t)
	cat := f.build(t, nil)

	// 证据制：删掉协议的 supported 证据 → protocol_unsupported（FR-POOL-030）。
	if err := f.store.DeleteProbesByModel(ctx, f.token.ID, "beta-upstream"); err != nil {
		t.Fatalf("delete evidence: %v", err)
	}
	if _, err := f.store.BumpCatalog(ctx); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if visible, reason := cat.Explain(ctx, enabledKey(), "beta"); visible || reason != ReasonProtocolUnsupported {
		t.Fatalf("evidence explain = (%v, %q), want protocol_unsupported", visible, reason)
	}

	// 计费未知 → 静态排除（FR-POOL-002）。
	if err := f.store.PutTokenSettings(ctx, f.token.ID, domain.TokenGatewaySettings{BillingMode: domain.BillingUnknown}); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	if _, err := f.store.BumpCatalog(ctx); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if visible, reason := cat.Explain(ctx, enabledKey(), "alpha"); visible || reason != domain.ReasonBillingUnverified {
		t.Fatalf("billing explain = (%v, %q), want billing_mode_unverified", visible, reason)
	}

	// 倍率窗口 + 未知倍率 → effective_rate_unknown（FR-DK-023）。
	validUntil := time.Now().Add(24 * time.Hour)
	if err := f.store.PutTokenSettings(ctx, f.token.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingValidUntil: &validUntil,
	}); err != nil {
		t.Fatalf("put settings without rate: %v", err)
	}
	if _, err := f.store.BumpCatalog(ctx); err != nil {
		t.Fatalf("bump: %v", err)
	}
	maxRate := 1.0
	windowed := enabledKey()
	windowed.MaxRate = &maxRate
	if visible, reason := cat.Explain(ctx, windowed, "alpha"); visible || reason != domain.ReasonRateUnknown {
		t.Fatalf("rate explain = (%v, %q), want effective_rate_unknown", visible, reason)
	}
}

// ----------------------------- 快照重建 -----------------------------

func TestSnapshotRebuildsOnTTLBumpAndVersion(t *testing.T) {
	ctx := context.Background()
	f := seed(t)
	clock := newFakeClock(time.Now())
	cat := f.build(t, clock)

	first, err := cat.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	again, err := cat.Snapshot(ctx)
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	if first != again {
		t.Fatal("snapshot must be reused while fresh (no per-request rebuild)")
	}

	// Bump 立即失效，下一次读取重建（FR-DK-010）。
	cat.Bump()
	afterBump, err := cat.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot after bump: %v", err)
	}
	if afterBump == first {
		t.Fatal("Bump did not invalidate snapshot")
	}

	// TTL 兜底：没有 bump 时，超过 30s 也重建。
	clock.Advance(DefaultTTL + time.Second)
	afterTTL, err := cat.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot after ttl: %v", err)
	}
	if afterTTL == afterBump {
		t.Fatal("TTL did not invalidate snapshot")
	}
	if !afterTTL.BuiltAt.After(afterBump.BuiltAt) {
		t.Fatalf("builtAt not advanced: %v -> %v", afterBump.BuiltAt, afterTTL.BuiltAt)
	}

	// Store.CatalogVersion 变化（别的包只写库）/ Bump 也触发重建。
	version, err := f.store.BumpCatalog(ctx)
	if err != nil {
		t.Fatalf("bump store: %v", err)
	}
	afterVersion, err := cat.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot after version: %v", err)
	}
	if afterVersion.CatalogVersion != version {
		t.Fatalf("catalog version = %d, want %d", afterVersion.CatalogVersion, version)
	}
	if afterVersion == afterTTL {
		t.Fatal("store version change did not rebuild snapshot")
	}
}

func TestPreviewReasonMapping(t *testing.T) {
	cases := map[string]string{
		domain.ReasonKeySourceDisabled:     "key_disabled",
		ReasonKeyExpired:                   "key_expired",
		domain.ReasonRouteDisabled:         "route_disabled",
		ReasonModelDisallowed:              "model_disallowed",
		domain.ReasonModelManuallyDisabled: "model_disabled",
		domain.ReasonModelNotAvailable:     "model_unavailable",
		domain.ReasonBillingExpired:        "billing_invalid",
		domain.ReasonRateAboveMaximum:      "rate_out_of_range",
		ReasonProtocolUnsupported:          "protocol_unsupported",
		domain.ReasonSiteDisabled:          "no_enabled_source",
		ReasonSourceKeyDisabled:            "no_enabled_source",
		ReasonCredentialMissing:            "no_enabled_source",
	}
	for reason, want := range cases {
		if got := PreviewReason(reason); got != want {
			t.Fatalf("PreviewReason(%q) = %q, want %q", reason, got, want)
		}
	}
}
