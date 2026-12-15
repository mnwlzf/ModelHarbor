package persistence

import (
	"errors"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// T2 上游 Key 管理与计费核验测试（docs/plan-m4.md §5.4；FR-UP-026/027/031/032/037）。

func TestTokenUpstreamIDOwnerSecret(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "acc", "access-1")

	// 列上的 upstream_id 直接返回。
	tokenA := f.newToken(t, acc.ID, "KeyA", "sk-a", 101)
	if got, err := f.store.TokenUpstreamID(ctx, tokenA.ID); err != nil || got != 101 {
		t.Fatalf("TokenUpstreamID(column) = %d, %v; want 101", got, err)
	}
	// 列为 0 时回退到快照 localTokenId 对应的 Key ID。
	tokenB := f.newToken(t, acc.ID, "KeyB", "sk-b", 0)
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, mgmtSnapshot(42,
		domain.ManagementKey{ID: 555, Name: "KeyB", GroupID: mgmtI64(1), Status: "active", Secret: "sk-b"},
	), "access-1", f.now); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE account_tokens SET upstream_id=0 WHERE id=?`, tokenB.ID); err != nil {
		t.Fatalf("clear upstream id: %v", err)
	}
	if got, err := f.store.TokenUpstreamID(ctx, tokenB.ID); err != nil || got != 555 {
		t.Fatalf("TokenUpstreamID(snapshot fallback) = %d, %v; want 555", got, err)
	}
	// 未绑定也不在快照中 → 0。
	tokenC := f.newToken(t, acc.ID, "KeyC", "sk-c", 0)
	if got, err := f.store.TokenUpstreamID(ctx, tokenC.ID); err != nil || got != 0 {
		t.Fatalf("TokenUpstreamID(unbound) = %d, %v; want 0", got, err)
	}
	if _, err := f.store.TokenUpstreamID(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing token upstream id err = %v, want ErrNotFound", err)
	}

	// TokenSecret：解密成功 / 无密钥副本 / 不存在。
	if got, err := f.store.TokenSecret(ctx, tokenA.ID); err != nil || got != "sk-a" {
		t.Fatalf("TokenSecret = %q, %v; want sk-a", got, err)
	}
	empty := f.newToken(t, acc.ID, "Empty", "", 0)
	if _, err := f.store.TokenSecret(ctx, empty.ID); !errors.Is(err, ErrSecretUnavailable) {
		t.Fatalf("empty token secret err = %v, want ErrSecretUnavailable", err)
	}
	if _, err := f.store.TokenSecret(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing token secret err = %v, want ErrNotFound", err)
	}

	// TokenOwner：站点（含选项）+ 账号（代次/凭证标记），不解密凭证。
	site, err := f.store.CreateSite(ctx, domain.Site{
		Name: "owner-site", Platform: domain.PlatformSub2API, BaseURL: "https://owner.example.com", Enabled: true,
		Options: domain.SiteOptions{CustomHeaders: map[string]string{"X-Owner": "yes"}},
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	cipher, _ := f.vault.Encrypt("access-owner")
	ownerAcc, err := f.store.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "owner", Credential: cipher, Enabled: true})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	ownerTok := f.newToken(t, ownerAcc.ID, "OwnerKey", "sk-owner", 7)
	gotSite, gotAcc, err := f.store.TokenOwner(ctx, ownerTok.ID)
	if err != nil {
		t.Fatalf("TokenOwner: %v", err)
	}
	if gotSite.ID != site.ID || gotSite.Name != "owner-site" || gotSite.Platform != domain.PlatformSub2API ||
		gotSite.BaseURL != "https://owner.example.com" || !gotSite.Enabled || gotSite.Options.CustomHeaders["X-Owner"] != "yes" {
		t.Fatalf("TokenOwner site = %+v", gotSite)
	}
	if gotAcc.ID != ownerAcc.ID || gotAcc.Name != "owner" || gotAcc.SiteID != site.ID || !gotAcc.Enabled ||
		!gotAcc.HasManagementCredential || gotAcc.ManagementEpoch != 0 || gotAcc.Credential != cipher {
		t.Fatalf("TokenOwner account = %+v", gotAcc)
	}
	if _, _, err := f.store.TokenOwner(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing token owner err = %v, want ErrNotFound", err)
	}
}

func TestUpdateTokenNameEnableByUpstreamAndRouted(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "acc", "access-1")
	token1 := f.newToken(t, acc.ID, "k1", "sk-1", 1)
	token2 := f.newToken(t, acc.ID, "k2", "sk-2", 2)
	token3 := f.newToken(t, acc.ID, "k3", "sk-3", 3)
	if err := f.store.SetTokenEnabled(ctx, token2.ID, false); err != nil {
		t.Fatalf("disable token2: %v", err)
	}
	other := f.newAccount(t, "other", "access-2")
	otherTok := f.newToken(t, other.ID, "k-other", "sk-other", 2)
	if err := f.store.SetTokenEnabled(ctx, otherTok.ID, false); err != nil {
		t.Fatalf("disable other token: %v", err)
	}

	// EnableTokensByUpstream：只启用本账号匹配 upstream_id 的停用 Key；去重、忽略非正数。
	enabled, err := f.store.EnableTokensByUpstream(ctx, acc.ID, []int64{1, 2, 2, 0, -1, 3})
	if err != nil {
		t.Fatalf("EnableTokensByUpstream: %v", err)
	}
	if enabled != 1 {
		t.Fatalf("enabled = %d, want 1", enabled)
	}
	for _, tc := range []struct {
		id   int64
		want bool
	}{{token1.ID, true}, {token2.ID, true}, {token3.ID, true}, {otherTok.ID, false}} {
		tok, err := f.store.GetToken(ctx, tc.id)
		if err != nil || tok.Enabled != tc.want {
			t.Fatalf("token %d enabled = %v, %v; want %v", tc.id, tok.Enabled, err, tc.want)
		}
	}
	if enabled, err := f.store.EnableTokensByUpstream(ctx, acc.ID, nil); err != nil || enabled != 0 {
		t.Fatalf("empty EnableTokensByUpstream = %d, %v", enabled, err)
	}

	// UpdateTokenName：修剪/空/超长/重名/不存在。
	if err := f.store.UpdateTokenName(ctx, token1.ID, "  renamed  "); err != nil {
		t.Fatalf("UpdateTokenName: %v", err)
	}
	if tok, _ := f.store.GetToken(ctx, token1.ID); tok.Name != "renamed" {
		t.Fatalf("renamed token name = %q", tok.Name)
	}
	if err := f.store.UpdateTokenName(ctx, token1.ID, "  "); mgmtValidationCode(t, err) != domain.CodeInvalidTokenName {
		t.Fatalf("empty name err = %v", err)
	}
	if err := f.store.UpdateTokenName(ctx, token1.ID, strings.Repeat("x", 181)); mgmtValidationCode(t, err) != domain.CodeInvalidTokenName {
		t.Fatalf("long name err = %v", err)
	}
	if err := f.store.UpdateTokenName(ctx, token1.ID, "k2"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate token name err = %v, want ErrDuplicate", err)
	}
	if err := f.store.UpdateTokenName(ctx, 9999, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing token rename err = %v, want ErrNotFound", err)
	}

	// TokenRouted：仅被 route_channels 引用时为真。
	if routed, err := f.store.TokenRouted(ctx, token1.ID); err != nil || routed {
		t.Fatalf("unrouted token = %v, %v; want false", routed, err)
	}
	route, err := f.store.CreateRoute(ctx, "route-status", domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	channelID, err := f.store.UpsertChannel(ctx, route.ID, token1.ID, "model-x", 0)
	if err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	if routed, err := f.store.TokenRouted(ctx, token1.ID); err != nil || !routed {
		t.Fatalf("routed token = %v, %v; want true", routed, err)
	}
	if routed, err := f.store.TokenRouted(ctx, token2.ID); err != nil || routed {
		t.Fatalf("unrouted other token = %v, %v; want false", routed, err)
	}
	if err := f.store.DeleteChannel(ctx, channelID); err != nil {
		t.Fatalf("delete channel: %v", err)
	}
	if routed, err := f.store.TokenRouted(ctx, token1.ID); err != nil || routed {
		t.Fatalf("after channel delete routed = %v, %v; want false", routed, err)
	}
}

// TestGetTokenSettingsLogRateAndTransientFields 覆盖 §5.4：GetTokenSettings 从
// token_log_rates 取最近一条（按 occurred_at 时间序）填瞬时字段；PutTokenSettings 清空瞬时字段。
func TestGetTokenSettingsLogRateAndTransientFields(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "acc", "access-1")
	tok := f.newToken(t, acc.ID, "k", "sk-k", 0)

	// 无设置行、无日志倍率：未知默认 + 空瞬时字段。
	settings, err := f.store.GetTokenSettings(ctx, tok.ID)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if settings.BillingMode != domain.BillingUnknown || settings.LogRate != nil || settings.LogRateAt != "" || settings.LogRateMatchedAt != "" {
		t.Fatalf("default settings = %+v", settings)
	}

	// Put 落库前清空瞬时字段。
	if err := f.store.PutTokenSettings(ctx, tok.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceManual,
		Concurrency: 2, LogRate: mgmtF64(9.9), LogRateAt: "2026-01-01T00:00:00Z", LogRateMatchedAt: "2026-01-01T00:01:00Z",
	}); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	var raw string
	if err := f.store.db.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tok.ID).Scan(&raw); err != nil {
		t.Fatalf("read raw settings: %v", err)
	}
	if strings.Contains(raw, "logRate") {
		t.Fatalf("transient log rate leaked into settings JSON: %s", raw)
	}
	settings, _ = f.store.GetTokenSettings(ctx, tok.ID)
	if settings.LogRate != nil || settings.LogRateAt != "" || settings.LogRateMatchedAt != "" {
		t.Fatalf("GetTokenSettings must not invent log rate: %+v", settings)
	}
	if settings.Concurrency != 2 || settings.BillingSource != domain.BillingSourceManual {
		t.Fatalf("settings after put = %+v", settings)
	}

	// 最近一条按 occurred_at 时间序（而非字符串字典序）：".1Z" 字典序更大但时间更早。
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO token_log_rates(token_id, rate, occurred_at, matched_at, request_id) VALUES(?,?,?,?,?)`,
		tok.ID, "0.10", "2026-12-15T10:00:00.1Z", "2026-12-15T10:05:00Z", 1); err != nil {
		t.Fatalf("insert log rate 1: %v", err)
	}
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO token_log_rates(token_id, rate, occurred_at, matched_at, request_id) VALUES(?,?,?,?,?)`,
		tok.ID, "0.12", "2026-12-15T10:00:00.12Z", "2026-12-15T10:06:00Z", 2); err != nil {
		t.Fatalf("insert log rate 2: %v", err)
	}
	settings, err = f.store.GetTokenSettings(ctx, tok.ID)
	if err != nil {
		t.Fatalf("get settings with log rate: %v", err)
	}
	if settings.LogRate == nil || *settings.LogRate != 0.12 {
		t.Fatalf("LogRate = %v, want 0.12 (latest occurred_at)", settings.LogRate)
	}
	if settings.LogRateAt != "2026-12-15T10:00:00.12Z" || settings.LogRateMatchedAt != "2026-12-15T10:06:00Z" {
		t.Fatalf("LogRateAt/MatchedAt = %q/%q", settings.LogRateAt, settings.LogRateMatchedAt)
	}
	// 再次 Put（带瞬时字段）后仍以 token_log_rates 为准，且不落库。
	if err := f.store.PutTokenSettings(ctx, tok.ID, settings); err != nil {
		t.Fatalf("put settings with transient: %v", err)
	}
	if err := f.store.db.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tok.ID).Scan(&raw); err != nil {
		t.Fatalf("read raw settings: %v", err)
	}
	if strings.Contains(raw, "logRate") {
		t.Fatalf("transient log rate leaked on second put: %s", raw)
	}
	settings, _ = f.store.GetTokenSettings(ctx, tok.ID)
	if settings.LogRate == nil || *settings.LogRate != 0.12 {
		t.Fatalf("LogRate after put = %v, want 0.12", settings.LogRate)
	}

	// 无设置行但有日志倍率：仍填瞬时字段，计费模式为未知。
	tokB := f.newToken(t, acc.ID, "kB", "sk-kb", 0)
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO token_log_rates(token_id, rate, occurred_at, matched_at, request_id) VALUES(?,?,?,?,?)`,
		tokB.ID, "0.75", "2026-12-15T09:00:00Z", "2026-12-15T09:01:00Z", 3); err != nil {
		t.Fatalf("insert log rate B: %v", err)
	}
	settingsB, err := f.store.GetTokenSettings(ctx, tokB.ID)
	if err != nil {
		t.Fatalf("get settings B: %v", err)
	}
	if settingsB.BillingMode != domain.BillingUnknown || settingsB.LogRate == nil || *settingsB.LogRate != 0.75 || settingsB.LogRateAt != "2026-12-15T09:00:00Z" {
		t.Fatalf("settingsB = %+v", settingsB)
	}
}

// TestApplyBillingInspection 覆盖 §5.4 ApplyBillingInspection：
// 保留操作员/快照字段、manual 锁定、代次过期、Key 已删。
func TestApplyBillingInspection(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "acc", "access-1")
	tok := f.newToken(t, acc.ID, "k", "sk-k", 0)

	validUntil := f.now.Add(time.Hour)
	f.putSettings(t, tok.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceSnapshot,
		Concurrency: 3, RPMLimit: 7, ManualRate: mgmtF64(0.6), SnapshotRate: mgmtF64(0.8),
		MaxAccountInflight: 2, GroupID: "1", GroupRate: mgmtF64(1.0), BillingValidUntil: &validUntil,
	})
	if _, err := f.store.db.ExecContext(ctx, `
		INSERT INTO token_log_rates(token_id, rate, occurred_at, matched_at, request_id) VALUES(?,?,?,?,?)`,
		tok.ID, "0.95", "2026-12-15T09:00:00Z", "2026-12-15T09:05:00Z", 1); err != nil {
		t.Fatalf("insert log rate: %v", err)
	}
	newValid := f.now.Add(2 * time.Hour)
	next := domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceInspection,
		EffectiveRate: mgmtF64(1.2), GroupID: "1", GroupRate: mgmtF64(1.0), BillingValidUntil: &newValid,
		// 以下字段由存储层保留当前值，传入的零值应被忽略。
		Concurrency: 0, RPMLimit: 0, ManualRate: nil, SnapshotRate: nil, MaxAccountInflight: 0,
		LogRate: mgmtF64(5.5), LogRateAt: "should-not-persist", LogRateMatchedAt: "should-not-persist",
	}
	merged, err := f.store.ApplyBillingInspection(ctx, tok.ID, next, 0)
	if err != nil {
		t.Fatalf("ApplyBillingInspection: %v", err)
	}
	if merged.BillingSource != domain.BillingSourceInspection || merged.BillingMode != domain.BillingBalance ||
		merged.EffectiveRate == nil || *merged.EffectiveRate != 1.2 || merged.GroupID != "1" ||
		merged.GroupRate == nil || *merged.GroupRate != 1.0 || merged.BillingValidUntil == nil || !merged.BillingValidUntil.Equal(newValid) {
		t.Fatalf("merged inspection fields = %+v", merged)
	}
	if merged.Concurrency != 3 || merged.RPMLimit != 7 || merged.ManualRate == nil || *merged.ManualRate != 0.6 ||
		merged.SnapshotRate == nil || *merged.SnapshotRate != 0.8 || merged.MaxAccountInflight != 2 {
		t.Fatalf("ApplyBillingInspection must preserve operator/snapshot fields: %+v", merged)
	}
	if merged.LogRate == nil || *merged.LogRate != 0.95 || merged.LogRateAt != "2026-12-15T09:00:00Z" || merged.LogRateMatchedAt != "2026-12-15T09:05:00Z" {
		t.Fatalf("returned log rate fields = %+v", merged)
	}
	var raw string
	if err := f.store.db.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tok.ID).Scan(&raw); err != nil {
		t.Fatalf("read raw settings: %v", err)
	}
	if strings.Contains(raw, "logRate") || strings.Contains(raw, "should-not-persist") {
		t.Fatalf("inspection persisted transient fields: %s", raw)
	}
	got, err := f.store.GetTokenSettings(ctx, tok.ID)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if got.BillingSource != domain.BillingSourceInspection || got.EffectiveRate == nil || *got.EffectiveRate != 1.2 ||
		got.Concurrency != 3 || got.RPMLimit != 7 || got.LogRate == nil || *got.LogRate != 0.95 {
		t.Fatalf("stored settings after inspection = %+v", got)
	}

	// manual 锁定：返回当前设置 + ErrBillingManual，不覆盖。
	manualValid := f.now.Add(5 * time.Hour)
	f.putSettings(t, tok.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceManual,
		ManualRate: mgmtF64(0.9), Concurrency: 5, BillingValidUntil: &manualValid,
	})
	locked, err := f.store.ApplyBillingInspection(ctx, tok.ID, next, 0)
	if !errors.Is(err, ErrBillingManual) {
		t.Fatalf("manual inspection err = %v, want ErrBillingManual", err)
	}
	if locked.BillingSource != domain.BillingSourceManual || locked.Concurrency != 5 || locked.ManualRate == nil || *locked.ManualRate != 0.9 || locked.EffectiveRate != nil {
		t.Fatalf("manual settings returned = %+v", locked)
	}
	got, _ = f.store.GetTokenSettings(ctx, tok.ID)
	if got.BillingSource != domain.BillingSourceManual || got.Concurrency != 5 || got.EffectiveRate != nil {
		t.Fatalf("manual settings overwritten: %+v", got)
	}

	// 代次过期：账号代次变化后，旧基线结果 → ErrBillingInspectionStale。
	if _, err := f.store.db.ExecContext(ctx, `UPDATE accounts SET management_epoch=1 WHERE id=?`, acc.ID); err != nil {
		t.Fatalf("bump epoch: %v", err)
	}
	if _, err := f.store.ApplyBillingInspection(ctx, tok.ID, next, 0); !errors.Is(err, ErrBillingInspectionStale) {
		t.Fatalf("stale inspection err = %v, want ErrBillingInspectionStale", err)
	}
	if got, _ := f.store.GetTokenSettings(ctx, tok.ID); got.BillingSource != domain.BillingSourceManual {
		t.Fatalf("stale inspection wrote settings: %+v", got)
	}
	// 解除人工锁定（模拟操作员改回自动来源）后，新基线可写。
	revalidated := f.now.Add(4 * time.Hour)
	f.putSettings(t, tok.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceSnapshot,
		Concurrency: 4, BillingValidUntil: &revalidated,
	})
	mergedNew, err := f.store.ApplyBillingInspection(ctx, tok.ID, next, 1)
	if err != nil {
		t.Fatalf("inspection with current epoch: %v", err)
	}
	if mergedNew.Concurrency != 4 || mergedNew.BillingSource != domain.BillingSourceInspection || mergedNew.EffectiveRate == nil || *mergedNew.EffectiveRate != 1.2 {
		t.Fatalf("inspection with current epoch = %+v", mergedNew)
	}

	// 无设置行的新 Key：保留字段为零值，仍可写入。
	fresh := f.newToken(t, acc.ID, "fresh", "sk-fresh", 0)
	freshNext := next
	freshNext.EffectiveRate = mgmtF64(0.88)
	mergedFresh, err := f.store.ApplyBillingInspection(ctx, fresh.ID, freshNext, 1)
	if err != nil {
		t.Fatalf("inspection on fresh key: %v", err)
	}
	if mergedFresh.EffectiveRate == nil || *mergedFresh.EffectiveRate != 0.88 || mergedFresh.LogRate != nil || mergedFresh.Concurrency != 0 {
		t.Fatalf("fresh inspection merged = %+v", mergedFresh)
	}

	// Key 已删 → ErrBillingTokenGone。
	if err := f.store.DeleteToken(ctx, fresh.ID); err != nil {
		t.Fatalf("delete token: %v", err)
	}
	if _, err := f.store.ApplyBillingInspection(ctx, fresh.ID, freshNext, 1); !errors.Is(err, ErrBillingTokenGone) {
		t.Fatalf("gone token inspection err = %v, want ErrBillingTokenGone", err)
	}
}
