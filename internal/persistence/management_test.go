package persistence

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

// T2 持久层契约测试（docs/plan-m4.md §5）：管理快照/导入/设置重算/凭证轮换/会话/状态/
// Key 管理/计费代次。测试统一用 t.TempDir()+secure.Open 建主密钥并注入 Store。

type mgmtFixture struct {
	t     *testing.T
	ctx   context.Context
	store *Store
	vault *secure.Vault
	site  domain.Site
	now   time.Time
}

func newMgmtFixture(t *testing.T) *mgmtFixture {
	t.Helper()
	vault, err := secure.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	store, err := Open(filepath.Join(t.TempDir(), "mgmt.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	store.SetVault(vault)
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	site, err := store.CreateSite(ctx, domain.Site{
		Name: "mgmt-site", Platform: domain.PlatformSub2API,
		BaseURL: "https://up.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	return &mgmtFixture{t: t, ctx: ctx, store: store, vault: vault, site: site, now: now}
}

func mgmtF64(v float64) *float64 { return &v }
func mgmtI64(v int64) *int64     { return &v }

// mgmtExp 返回相对真实当前时间的毫秒到期（AccountSession/Describe 内部用 time.Now()，
// 与固定夹具 now 解耦，避免测试随实际日期漂移）。
func mgmtExp(d time.Duration) *int64 {
	v := time.Now().Add(d).UnixMilli()
	return &v
}

func (f *mgmtFixture) newAccount(t *testing.T, name, access string) domain.Account {
	t.Helper()
	cipher, err := f.vault.Encrypt(access)
	if err != nil {
		t.Fatalf("encrypt access: %v", err)
	}
	acc, err := f.store.CreateAccount(f.ctx, domain.Account{
		SiteID: f.site.ID, Name: name, Credential: cipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account %s: %v", name, err)
	}
	return acc
}

func (f *mgmtFixture) newToken(t *testing.T, accountID int64, name, secret string, upstreamID int64) domain.UpstreamToken {
	t.Helper()
	cipher, err := f.vault.Encrypt(secret)
	if err != nil {
		t.Fatalf("encrypt token: %v", err)
	}
	tok, err := f.store.CreateToken(f.ctx, domain.UpstreamToken{
		AccountID: accountID, Name: name, Credential: cipher, Enabled: true, UpstreamID: upstreamID,
	})
	if err != nil {
		t.Fatalf("create token %s: %v", name, err)
	}
	return tok
}

func (f *mgmtFixture) putSettings(t *testing.T, tokenID int64, s domain.TokenGatewaySettings) {
	t.Helper()
	if err := f.store.PutTokenSettings(f.ctx, tokenID, s); err != nil {
		t.Fatalf("put settings for %d: %v", tokenID, err)
	}
}

func (f *mgmtFixture) settings(t *testing.T, tokenID int64) domain.TokenGatewaySettings {
	t.Helper()
	s, err := f.store.GetTokenSettings(f.ctx, tokenID)
	if err != nil {
		t.Fatalf("get settings for %d: %v", tokenID, err)
	}
	return s
}

// mgmtGroups 是测试快照的固定分组：1=standard(1.0)、2=subscription(2.0)、3=standard+用户覆盖+高峰。
func mgmtGroups() []domain.ManagementGroup {
	return []domain.ManagementGroup{
		{ID: 1, Name: "standard", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: mgmtF64(1.0)},
		{ID: 2, Name: "subscription", Platform: "openai", Status: "active", SubscriptionType: "subscription", Rate: mgmtF64(2.0)},
		{ID: 3, Name: "peak", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: mgmtF64(0.5),
			UserRate: mgmtF64(0.4), PeakEnabled: true, PeakRate: mgmtF64(0.8)},
	}
}

func mgmtSnapshot(profileID int64, keys ...domain.ManagementKey) domain.ManagementSnapshot {
	return domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: profileID, Username: "up-user", Status: "active", Balance: mgmtF64(25)},
		Groups:  mgmtGroups(),
		Keys:    keys,
	}
}

func mgmtTokenID(t *testing.T, tokens []domain.UpstreamToken, name string) domain.UpstreamToken {
	t.Helper()
	for _, tok := range tokens {
		if tok.Name == name {
			return tok
		}
	}
	t.Fatalf("token %q not found in %v", name, tokenNames(tokens))
	return domain.UpstreamToken{}
}

func tokenNames(tokens []domain.UpstreamToken) []string {
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		out = append(out, tok.Name)
	}
	return out
}

func containsInt64(list []int64, want int64) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// TestSaveManagementSnapshotImportMatchAndSettings 覆盖 §5.1 第 3–5 步：
// 完整密钥匹配、新 Key 加密导入默认启用、名称冲突后缀、人工配置不覆盖、设置重算
// （balance/subscription/unknown、快照倍率、到期封顶）、快照无密钥落库、身份绑定。
func TestSaveManagementSnapshotImportMatchAndSettings(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "main", "access-1")

	// 已存在、按完整密钥匹配的本地 Key：手工名称/开关保留，设置重算保留操作员字段。
	localMatched := f.newToken(t, acc.ID, "手动Key", "sk-existing", 0)
	f.putSettings(t, localMatched.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, Concurrency: 2, ManualRate: mgmtF64(0.6),
	})
	// 人工配置（manual）不得被同步覆盖。
	localManual := f.newToken(t, acc.ID, "人工Key", "sk-manual", 0)
	manualValid := f.now.Add(5 * time.Hour)
	f.putSettings(t, localManual.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceManual,
		Concurrency: 3, RPMLimit: 5, ManualRate: mgmtF64(0.9), BillingValidUntil: &manualValid,
		EffectiveRate: mgmtF64(1.5), GroupID: "9", GroupRate: mgmtF64(1.5), SnapshotRate: mgmtF64(1.5),
	})
	// 本地手动停用的 Key：普通同步不重新启用（FR-UP-017），但绑定与设置仍维护。
	localDisabled := f.newToken(t, acc.ID, "停用Key", "sk-disabled", 0)
	if err := f.store.SetTokenEnabled(ctx, localDisabled.ID, false); err != nil {
		t.Fatalf("disable local token: %v", err)
	}

	shortExpiry := f.now.Add(10 * time.Minute)
	snap := mgmtSnapshot(42,
		domain.ManagementKey{ID: 101, Name: "上游名A", GroupID: mgmtI64(1), Status: "active", Secret: "sk-existing", ExpiresAt: "2027-01-01T00:00:00Z"},
		domain.ManagementKey{ID: 102, Name: "", GroupID: mgmtI64(1), Status: "active", Secret: "sk-new"},
		domain.ManagementKey{ID: 103, Name: "人工上游名", GroupID: mgmtI64(1), Status: "active", Secret: "sk-manual"},
		domain.ManagementKey{ID: 104, Name: "订阅Key", GroupID: mgmtI64(2), Status: "active", Secret: "sk-sub"},
		domain.ManagementKey{ID: 105, Name: "无组Key", GroupID: nil, Status: "active", Secret: "sk-nogroup"},
		domain.ManagementKey{ID: 106, Name: "高峰Key", GroupID: mgmtI64(3), Status: "active", Secret: "sk-peak"},
		domain.ManagementKey{ID: 107, Name: "手动Key", GroupID: mgmtI64(1), Status: "active", Secret: "sk-dupname"},
		domain.ManagementKey{ID: 108, Name: "短到期", GroupID: mgmtI64(1), Status: "active", Secret: "sk-short",
			ExpiresAt: shortExpiry.Format(time.RFC3339)},
		domain.ManagementKey{ID: 109, Name: "上游停用名", GroupID: mgmtI64(1), Status: "active", Secret: "sk-disabled"},
	)

	res, err := f.store.SaveManagementSnapshot(ctx, acc.ID, snap, "access-1", f.now)
	if err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	if len(res.ImportedTokenIDs) != 6 {
		t.Fatalf("imported = %v, want 6 new tokens", res.ImportedTokenIDs)
	}
	if len(res.BoundTokenIDs) != 9 {
		t.Fatalf("bound = %v, want 9 snapshot keys", res.BoundTokenIDs)
	}
	if !containsInt64(res.BoundTokenIDs, localMatched.ID) || !containsInt64(res.BoundTokenIDs, localManual.ID) ||
		!containsInt64(res.BoundTokenIDs, localDisabled.ID) {
		t.Fatalf("matched local keys missing from bound: %v", res.BoundTokenIDs)
	}
	// 调用方传入的快照不得被就地改写。
	if snap.Keys[0].Secret != "sk-existing" || snap.Keys[0].LocalTokenID != 0 {
		t.Fatalf("caller snapshot mutated: %+v", snap.Keys[0])
	}

	tokens, err := f.store.ListTokens(ctx, acc.ID)
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	// 已匹配 Key：本地名称/开关/默认标记保留，只更新 upstream_id。
	matched := mgmtTokenID(t, tokens, "手动Key")
	if matched.ID != localMatched.ID || matched.UpstreamID != 101 || !matched.Enabled || matched.IsDefault {
		t.Fatalf("matched token = %+v", matched)
	}
	manual := mgmtTokenID(t, tokens, "人工Key")
	if manual.ID != localManual.ID || manual.UpstreamID != 103 {
		t.Fatalf("manual token = %+v", manual)
	}
	// 本地停用的 Key 保持停用（同步不重新启用）、名称保留，但绑定与设置照常维护。
	disabledTok := mgmtTokenID(t, tokens, "停用Key")
	if disabledTok.ID != localDisabled.ID || disabledTok.UpstreamID != 109 || disabledTok.Enabled {
		t.Fatalf("locally disabled token = %+v", disabledTok)
	}
	disabledSettings := f.settings(t, localDisabled.ID)
	if disabledSettings.BillingSource != domain.BillingSourceSnapshot || disabledSettings.GroupID != "1" {
		t.Fatalf("disabled token settings = %+v", disabledSettings)
	}
	// 新导入 Key：名称（空→同步 Key <id>；冲突→(同步 N)）、默认启用、非默认、上游编号。
	newBySecret := map[int64]string{102: "sk-new", 104: "sk-sub", 105: "sk-nogroup", 106: "sk-peak", 107: "sk-dupname", 108: "sk-short"}
	newByUpstream := map[int64]domain.UpstreamToken{}
	for _, tok := range tokens {
		if tok.ID == localMatched.ID || tok.ID == localManual.ID || tok.ID == localDisabled.ID {
			continue
		}
		newByUpstream[tok.UpstreamID] = tok
		if !tok.Enabled || tok.IsDefault {
			t.Fatalf("imported token %q enabled=%v default=%v, want enabled & non-default", tok.Name, tok.Enabled, tok.IsDefault)
		}
	}
	wantNames := map[int64]string{102: "同步 Key 102", 104: "订阅Key", 105: "无组Key", 106: "高峰Key", 107: "手动Key (同步 1)", 108: "短到期"}
	for upstreamID, secret := range newBySecret {
		tok, ok := newByUpstream[upstreamID]
		if !ok {
			t.Fatalf("no imported token with upstream_id %d (have %v)", upstreamID, tokenNames(tokens))
		}
		if tok.Name != wantNames[upstreamID] {
			t.Fatalf("imported token %d name = %q, want %q", upstreamID, tok.Name, wantNames[upstreamID])
		}
		if !containsInt64(res.ImportedTokenIDs, tok.ID) {
			t.Fatalf("imported token %d not in result %v", tok.ID, res.ImportedTokenIDs)
		}
		plain, err := f.store.TokenSecret(ctx, tok.ID)
		if err != nil || plain != secret {
			t.Fatalf("imported token %d secret = %q, %v; want %q", upstreamID, plain, err, secret)
		}
		// 新导入 Key 写入默认 model_pool_config 行。
		var poolRows int
		if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM model_pool_config WHERE token_id=?`, tok.ID).Scan(&poolRows); err != nil || poolRows != 1 {
			t.Fatalf("imported token %d model_pool_config rows = %d, err=%v", tok.ID, poolRows, err)
		}
	}
	// 已匹配 Key 的 upstream_id 写回。
	var upstream int64
	if err := f.store.db.QueryRowContext(ctx, `SELECT upstream_id FROM account_tokens WHERE id=?`, localMatched.ID).Scan(&upstream); err != nil || upstream != 101 {
		t.Fatalf("matched token upstream_id = %d, %v", upstream, err)
	}

	// 设置重算（间隔默认 15 → TTL 30 分钟）。
	ttl := f.now.Add(30 * time.Minute)
	matchedSettings := f.settings(t, localMatched.ID)
	if matchedSettings.BillingMode != domain.BillingBalance || matchedSettings.BillingSource != domain.BillingSourceSnapshot {
		t.Fatalf("matched settings mode/source = %+v", matchedSettings)
	}
	if matchedSettings.GroupID != "1" || matchedSettings.GroupRate == nil || *matchedSettings.GroupRate != 1.0 {
		t.Fatalf("matched group = %+v", matchedSettings)
	}
	if matchedSettings.SnapshotRate == nil || *matchedSettings.SnapshotRate != 1.0 || matchedSettings.EffectiveRate != nil {
		t.Fatalf("matched rates = %+v", matchedSettings)
	}
	if matchedSettings.BillingValidUntil == nil || !matchedSettings.BillingValidUntil.Equal(ttl) {
		t.Fatalf("matched validUntil = %v, want %v", matchedSettings.BillingValidUntil, ttl)
	}
	if matchedSettings.Concurrency != 2 || matchedSettings.ManualRate == nil || *matchedSettings.ManualRate != 0.6 {
		t.Fatalf("matched operator fields not preserved: %+v", matchedSettings)
	}

	// manual 完全保留。
	manualSettings := f.settings(t, localManual.ID)
	if manualSettings.BillingSource != domain.BillingSourceManual || manualSettings.BillingMode != domain.BillingBalance {
		t.Fatalf("manual settings overwritten: %+v", manualSettings)
	}
	if manualSettings.Concurrency != 3 || manualSettings.RPMLimit != 5 || manualSettings.ManualRate == nil || *manualSettings.ManualRate != 0.9 ||
		manualSettings.EffectiveRate == nil || *manualSettings.EffectiveRate != 1.5 || manualSettings.GroupID != "9" ||
		manualSettings.BillingValidUntil == nil || !manualSettings.BillingValidUntil.Equal(manualValid) {
		t.Fatalf("manual settings changed: %+v", manualSettings)
	}

	// 新 Key 设置。
	std := f.settings(t, newByUpstream[102].ID)
	if std.BillingMode != domain.BillingBalance || std.BillingSource != domain.BillingSourceSnapshot ||
		std.GroupID != "1" || std.GroupRate == nil || *std.GroupRate != 1.0 || std.SnapshotRate == nil || *std.SnapshotRate != 1.0 ||
		std.BillingValidUntil == nil || !std.BillingValidUntil.Equal(ttl) {
		t.Fatalf("new standard key settings = %+v", std)
	}
	if std.Concurrency != 0 || std.RPMLimit != 0 || std.ManualRate != nil || std.EffectiveRate != nil {
		t.Fatalf("new standard key unexpected fields: %+v", std)
	}
	sub := f.settings(t, newByUpstream[104].ID)
	if sub.BillingMode != domain.BillingSubscription || sub.BillingSource != domain.BillingSourceSnapshot || sub.GroupID != "2" ||
		sub.SnapshotRate == nil || *sub.SnapshotRate != 2.0 {
		t.Fatalf("subscription key settings = %+v", sub)
	}
	noGroup := f.settings(t, newByUpstream[105].ID)
	if noGroup.BillingMode != domain.BillingUnknown || noGroup.BillingSource != domain.BillingSourceSnapshot ||
		noGroup.GroupID != "" || noGroup.GroupRate != nil || noGroup.SnapshotRate != nil ||
		noGroup.BillingValidUntil == nil || !noGroup.BillingValidUntil.Equal(ttl) {
		t.Fatalf("group-less key settings = %+v", noGroup)
	}
	peak := f.settings(t, newByUpstream[106].ID)
	if peak.BillingMode != domain.BillingBalance || peak.GroupID != "3" || peak.GroupRate == nil || *peak.GroupRate != 0.5 ||
		peak.SnapshotRate == nil || *peak.SnapshotRate != 0.8 {
		t.Fatalf("peak key settings = %+v", peak)
	}
	short := f.settings(t, newByUpstream[108].ID)
	if short.BillingValidUntil == nil || !short.BillingValidUntil.Equal(shortExpiry) {
		t.Fatalf("short expiry key validUntil = %v, want capped at %v", short.BillingValidUntil, shortExpiry)
	}

	// 快照落库：syncedAt/source/localTokenId，且不含任何密钥明文。
	state, err := f.store.ManagementState(ctx, acc.ID)
	if err != nil {
		t.Fatalf("management state: %v", err)
	}
	if state.Snapshot == nil {
		t.Fatal("snapshot not stored")
	}
	if state.Snapshot.SyncedAt != FormatTime(f.now) || state.Snapshot.Source != "sub2api-management" {
		t.Fatalf("snapshot syncedAt/source = %q/%q", state.Snapshot.SyncedAt, state.Snapshot.Source)
	}
	if state.LastAttemptAt != FormatTime(f.now) || state.LastError != "" {
		t.Fatalf("last attempt/error = %q/%q", state.LastAttemptAt, state.LastError)
	}
	if state.Settings.IntervalMinutes != domain.DefaultManagementIntervalMinutes {
		t.Fatalf("default interval = %d", state.Settings.IntervalMinutes)
	}
	storedKey101 := state.Snapshot.KeyByUpstreamID(101)
	if storedKey101 == nil || storedKey101.LocalTokenID != localMatched.ID || storedKey101.Secret != "" {
		t.Fatalf("stored key 101 = %+v", storedKey101)
	}
	storedKey102 := state.Snapshot.KeyByUpstreamID(102)
	if storedKey102 == nil || storedKey102.LocalTokenID != newByUpstream[102].ID {
		t.Fatalf("stored key 102 = %+v", storedKey102)
	}
	var rawSnapshot string
	if err := f.store.db.QueryRowContext(ctx, `SELECT snapshot FROM account_management WHERE account_id=?`, acc.ID).Scan(&rawSnapshot); err != nil {
		t.Fatalf("read raw snapshot: %v", err)
	}
	if strings.Contains(rawSnapshot, "sk-") || strings.Contains(rawSnapshot, `"secret"`) {
		t.Fatalf("snapshot leaked secret material: %s", rawSnapshot)
	}
	if !strings.Contains(rawSnapshot, `"localTokenId"`) {
		t.Fatalf("snapshot missing localTokenId: %s", rawSnapshot)
	}

	// 身份绑定：account_sessions.upstream_user_id = profile.id；账号管理凭证/代次可读。
	session, err := f.store.AccountSession(ctx, acc.ID)
	if err != nil {
		t.Fatalf("account session: %v", err)
	}
	if session.UpstreamUserID == nil || *session.UpstreamUserID != 42 {
		t.Fatalf("session upstream user = %v", session.UpstreamUserID)
	}
	if session.HasRefreshToken || session.ManagementEpoch != 0 {
		t.Fatalf("session = %+v", session)
	}
	account, err := f.store.GetAccount(ctx, acc.ID)
	if err != nil || !account.HasManagementCredential || account.ManagementEpoch != 0 {
		t.Fatalf("account = %+v, %v", account, err)
	}
	site, gotAccount, plain, err := f.store.AccountConnection(ctx, acc.ID)
	if err != nil || plain != "access-1" || site.ID != f.site.ID || gotAccount.ID != acc.ID {
		t.Fatalf("account connection = %+v %+v %q %v", site, gotAccount, plain, err)
	}
}

// TestSaveManagementSnapshotRateRefresh 覆盖设置重算的续期与"保 manual/保核验倍率"：
// 核验过的 effectiveRate 在同分组且基础倍率未变时保留，基础倍率变化/切到订阅组时清空；
// manual 始终不被覆盖。
func TestSaveManagementSnapshotRateRefresh(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "main", "access-1")
	inspected := f.newToken(t, acc.ID, "核验Key", "sk-inspected", 0)
	manual := f.newToken(t, acc.ID, "人工Key", "sk-manual", 0)
	manualValid := f.now.Add(24 * time.Hour)
	f.putSettings(t, manual.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceManual,
		Concurrency: 7, BillingValidUntil: &manualValid, ManualRate: mgmtF64(0.5),
	})
	// 先做一次同步建立快照与绑定。
	base := func(rate float64, keyGroup int64) domain.ManagementSnapshot {
		snap := mgmtSnapshot(42,
			domain.ManagementKey{ID: 201, Name: "核验Key", GroupID: mgmtI64(keyGroup), Status: "active", Secret: "sk-inspected"},
			domain.ManagementKey{ID: 203, Name: "人工Key", GroupID: mgmtI64(1), Status: "active", Secret: "sk-manual"},
		)
		snap.Groups = []domain.ManagementGroup{
			{ID: 1, Name: "standard", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: mgmtF64(rate)},
			{ID: 2, Name: "subscription", Platform: "openai", Status: "active", SubscriptionType: "subscription", Rate: mgmtF64(2.0)},
		}
		return snap
	}
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, base(1.0, 1), "access-1", f.now); err != nil {
		t.Fatalf("initial snapshot: %v", err)
	}
	// 模拟现场核验写回：BillingSource=sub2api_key_group + EffectiveRate。
	validUntil := f.now.Add(time.Hour)
	f.putSettings(t, inspected.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceInspection,
		EffectiveRate: mgmtF64(1.25), GroupID: "1", GroupRate: mgmtF64(1.0), SnapshotRate: mgmtF64(1.0),
		Concurrency: 4, RPMLimit: 9, ManualRate: mgmtF64(0.7), BillingValidUntil: &validUntil,
	})

	// 第 2 次同步：同分组、基础倍率未变 → 保留核验来源与实际倍率，续期窗口。
	res2, err := f.store.SaveManagementSnapshot(ctx, acc.ID, base(1.0, 1), "access-1", f.now.Add(time.Minute))
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	if len(res2.ImportedTokenIDs) != 0 {
		t.Fatalf("second snapshot must not import: %v", res2.ImportedTokenIDs)
	}
	kept := f.settings(t, inspected.ID)
	if kept.BillingSource != domain.BillingSourceInspection || kept.BillingMode != domain.BillingBalance {
		t.Fatalf("inspection source/mode not preserved: %+v", kept)
	}
	if kept.EffectiveRate == nil || *kept.EffectiveRate != 1.25 || kept.GroupID != "1" ||
		kept.GroupRate == nil || *kept.GroupRate != 1.0 || kept.SnapshotRate == nil || *kept.SnapshotRate != 1.0 {
		t.Fatalf("inspection rates not preserved: %+v", kept)
	}
	if kept.Concurrency != 4 || kept.RPMLimit != 9 || kept.ManualRate == nil || *kept.ManualRate != 0.7 {
		t.Fatalf("operator fields not preserved: %+v", kept)
	}
	wantUntil := f.now.Add(time.Minute).Add(30 * time.Minute)
	if kept.BillingValidUntil == nil || !kept.BillingValidUntil.Equal(wantUntil) {
		t.Fatalf("validUntil = %v, want %v", kept.BillingValidUntil, wantUntil)
	}
	if got := f.settings(t, manual.ID); got.BillingSource != domain.BillingSourceManual || got.Concurrency != 7 || got.ManualRate == nil || *got.ManualRate != 0.5 {
		t.Fatalf("manual settings overwritten by sync: %+v", got)
	}

	// 第 3 次同步：分组基础倍率变化 1.0 → 1.5 → 核验倍率失效，其余操作员字段保留。
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, base(1.5, 1), "access-1", f.now.Add(2*time.Minute)); err != nil {
		t.Fatalf("third snapshot: %v", err)
	}
	repriced := f.settings(t, inspected.ID)
	if repriced.BillingSource != domain.BillingSourceSnapshot || repriced.EffectiveRate != nil {
		t.Fatalf("repriced settings must drop effective rate: %+v", repriced)
	}
	if repriced.GroupRate == nil || *repriced.GroupRate != 1.5 || repriced.SnapshotRate == nil || *repriced.SnapshotRate != 1.5 ||
		repriced.BillingMode != domain.BillingBalance {
		t.Fatalf("repriced rates/mode = %+v", repriced)
	}
	if repriced.Concurrency != 4 || repriced.RPMLimit != 9 || repriced.ManualRate == nil || *repriced.ManualRate != 0.7 {
		t.Fatalf("operator fields dropped on reprice: %+v", repriced)
	}

	// 第 4 次同步：Key 移到订阅分组 → 模式变 subscription，核验倍率清空。
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, base(1.5, 2), "access-1", f.now.Add(3*time.Minute)); err != nil {
		t.Fatalf("fourth snapshot: %v", err)
	}
	moved := f.settings(t, inspected.ID)
	if moved.BillingMode != domain.BillingSubscription || moved.BillingSource != domain.BillingSourceSnapshot ||
		moved.EffectiveRate != nil || moved.GroupID != "2" || moved.SnapshotRate == nil || *moved.SnapshotRate != 2.0 {
		t.Fatalf("moved-to-subscription settings = %+v", moved)
	}
	// manual 仍是人工配置。
	if got := f.settings(t, manual.ID); got.BillingSource != domain.BillingSourceManual || got.BillingValidUntil == nil || !got.BillingValidUntil.Equal(manualValid) {
		t.Fatalf("manual settings overwritten after later syncs: %+v", got)
	}
}

// TestSaveManagementSnapshotGuards 覆盖 §5.1 第 1–2 步的失败路径：
// 凭证 CAS、身份非法/变化、会话/快照重复绑定；失败时不得留下半成品。
func TestSaveManagementSnapshotGuards(t *testing.T) {
	f := newMgmtFixture(t)
	ctx := f.ctx
	acc := f.newAccount(t, "main", "access-1")

	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, mgmtSnapshot(42), "wrong-access", f.now); !errors.Is(err, ErrManagementChanged) {
		t.Fatalf("wrong management credential: err = %v, want ErrManagementChanged", err)
	}
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, mgmtSnapshot(0), "access-1", f.now); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("profile.id=0: err = %v, want ErrManagementIdentity", err)
	}
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, mgmtSnapshot(42), "access-1", f.now); err != nil {
		t.Fatalf("valid snapshot: %v", err)
	}
	if _, err := f.store.SaveManagementSnapshot(ctx, acc.ID, mgmtSnapshot(43), "access-1", f.now.Add(time.Minute)); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("profile id change: err = %v, want ErrManagementIdentity", err)
	}

	// 会话绑定的身份与快照 profile 不一致 → ErrManagementIdentity。
	accBound := f.newAccount(t, "bound", "access-2")
	if err := f.store.BindSessionIdentity(ctx, accBound.ID, 9); err != nil {
		t.Fatalf("bind 9: %v", err)
	}
	if _, err := f.store.SaveManagementSnapshot(ctx, accBound.ID, mgmtSnapshot(8), "access-2", f.now); !errors.Is(err, ErrManagementIdentity) {
		t.Fatalf("session identity mismatch: err = %v, want ErrManagementIdentity", err)
	}

	// 同站点另一账号已绑定（会话）→ ErrSessionAccountDuplicate。
	accSession := f.newAccount(t, "session-other", "access-3")
	if err := f.store.BindSessionIdentity(ctx, accSession.ID, 55); err != nil {
		t.Fatalf("bind 55: %v", err)
	}
	accDup := f.newAccount(t, "dup-session", "access-4")
	if _, err := f.store.SaveManagementSnapshot(ctx, accDup.ID, mgmtSnapshot(55), "access-4", f.now); !errors.Is(err, ErrSessionAccountDuplicate) {
		t.Fatalf("duplicate session identity: err = %v, want ErrSessionAccountDuplicate", err)
	}

	// 同站点另一账号的最近快照已绑定同一上游用户 → ErrSessionAccountDuplicate。
	accSnap := f.newAccount(t, "snap-other", "access-5")
	if _, err := f.store.SaveManagementSnapshot(ctx, accSnap.ID, mgmtSnapshot(66), "access-5", f.now); err != nil {
		t.Fatalf("snapshot other: %v", err)
	}
	accDup2 := f.newAccount(t, "dup-snapshot", "access-6")
	if _, err := f.store.SaveManagementSnapshot(ctx, accDup2.ID, mgmtSnapshot(66), "access-6", f.now); !errors.Is(err, ErrSessionAccountDuplicate) {
		t.Fatalf("duplicate snapshot identity: err = %v, want ErrSessionAccountDuplicate", err)
	}

	// 失败不得留下快照/Key/会话绑定半成品。
	for _, id := range []int64{accDup.ID, accDup2.ID} {
		state, err := f.store.ManagementState(ctx, id)
		if err != nil {
			t.Fatalf("state %d: %v", id, err)
		}
		if state.Snapshot != nil {
			t.Fatalf("failed save left snapshot for account %d: %+v", id, state.Snapshot)
		}
		session, err := f.store.AccountSession(ctx, id)
		if err != nil || session.UpstreamUserID != nil {
			t.Fatalf("failed save left session binding for account %d: %+v, %v", id, session, err)
		}
	}
	// 另一站点可绑定同一上游用户（唯一约束按站点）。
	otherSite, err := f.store.CreateSite(ctx, domain.Site{
		Name: "other-site", Platform: domain.PlatformSub2API, BaseURL: "https://other.example.com", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create other site: %v", err)
	}
	cipher, _ := f.vault.Encrypt("access-7")
	accOther, err := f.store.CreateAccount(ctx, domain.Account{SiteID: otherSite.ID, Name: "other-main", Credential: cipher, Enabled: true})
	if err != nil {
		t.Fatalf("create other account: %v", err)
	}
	if _, err := f.store.SaveManagementSnapshot(ctx, accOther.ID, mgmtSnapshot(42), "access-7", f.now); err != nil {
		t.Fatalf("same user on other site should be allowed: %v", err)
	}
	// 跨站点同一上游用户重复检查只按站点：其他站点账号仍保留原绑定。
	if bound, err := f.store.IdentityBoundElsewhere(ctx, f.site.ID, 42, 0); err != nil || !bound {
		t.Fatalf("IdentityBoundElsewhere(site, 42) = %v, %v; want true", bound, err)
	}
	if bound, err := f.store.IdentityBoundElsewhere(ctx, otherSite.ID, 42, 0); err != nil || !bound {
		t.Fatalf("IdentityBoundElsewhere(other site, 42) = %v, %v; want true", bound, err)
	}
	if bound, err := f.store.IdentityBoundElsewhere(ctx, f.site.ID, 42, acc.ID); err != nil || bound {
		t.Fatalf("IdentityBoundElsewhere must exclude self = %v, %v; want false", bound, err)
	}
}
