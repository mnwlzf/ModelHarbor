package upstreamsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/mockupstream"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

// mgmtEnv 是管理同步测试环境：临时 dataDir + 真实 SQLite（已 SetVault）+ mock 上游管理面
// （可包装请求计数/前置钩子/响应拦截）。时间口径使用真实时钟；SyncDue 的到期判断通过
// 显式传入 now 控制。
type mgmtEnv struct {
	t           *testing.T
	dbPath      string
	store       *persistence.Store
	vault       *secure.Vault
	clock       *bizclock.Clock
	logger      *slog.Logger
	cfg         *mockupstream.ManagementConfig
	upstreamURL string
	auth        *managementauth.Manager
	svc         *ManagementService
	syncSvc     *Service

	mu        sync.Mutex
	counts    map[string]int
	pre       func(r *http.Request)
	intercept func(w http.ResponseWriter, r *http.Request) bool

	eventMu       sync.Mutex
	snapshotCalls []int64
	discovered    []int64
	discoverErr   error
	discoverNil   bool
}

func mgmtFloat(v float64) *float64 { return &v }
func mgmtInt64(v int64) *int64     { return &v }

// baseManagementConfig 构造标准 Sub2API 管理面：
//   - 分组 7：standard，基础倍率 1.0、用户覆盖 0.8 → 快照倍率/实际有效倍率 0.8；
//   - 分组 8：subscription，基础倍率 1.5（无逐 token 单价）；
//   - Key 11（sk-up-a，分组 7）、Key 12（sk-up-b，分组 8）。
func baseManagementConfig() *mockupstream.ManagementConfig {
	g7, g8 := int64(7), int64(8)
	r7, u7, r8 := 1.0, 0.8, 1.5
	return &mockupstream.ManagementConfig{
		AccessToken: "access-1", RefreshToken: "refresh-1", UserID: 7, Username: "alice", Balance: 10,
		Groups: []mockupstream.ManagementGroupConfig{
			{ID: g7, Name: "vip", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: &r7, UserRate: &u7},
			{ID: g8, Name: "plan", Platform: "openai", Status: "active", SubscriptionType: "subscription", Rate: &r8},
		},
		Keys: []mockupstream.ManagementKeyConfig{
			{ID: 11, Name: "key-a", Secret: "sk-up-a", Status: "active", GroupID: &g7},
			{ID: 12, Name: "key-b", Secret: "sk-up-b", Status: "active", GroupID: &g8},
		},
	}
}

func newMgmtEnv(t *testing.T, cfg *mockupstream.ManagementConfig) *mgmtEnv {
	t.Helper()
	if cfg == nil {
		cfg = baseManagementConfig()
	}
	if cfg.AccessToken == "" {
		cfg.AccessToken = "access-1"
	}
	if cfg.RefreshToken == "" {
		cfg.RefreshToken = "refresh-1"
	}
	if cfg.UserID <= 0 {
		cfg.UserID = 7
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	store, err := persistence.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	vault, err := secure.Open(dir)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	store.SetVault(vault)
	clock := bizclock.New(time.UTC)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	env := &mgmtEnv{
		t: t, dbPath: dbPath, store: store, vault: vault, clock: clock, logger: logger,
		cfg: cfg, counts: map[string]int{},
	}
	inner := mockupstream.NewHandler(mockupstream.Options{Models: []string{"m1", "m2"}, Management: cfg})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		env.mu.Lock()
		env.counts[key]++
		pre := env.pre
		intercept := env.intercept
		env.mu.Unlock()
		if pre != nil {
			pre(r)
		}
		if intercept != nil && intercept(w, r) {
			return
		}
		inner.ServeHTTP(w, r)
	})
	server := httptest.NewServer(handler)
	env.upstreamURL = server.URL
	t.Cleanup(func() {
		server.Close()
		_ = store.Close()
	})

	env.auth = managementauth.New(store, clock, logger)
	env.syncSvc = &Service{Store: store, Vault: vault, Clock: clock, Adapter: platform.New(), Logger: logger}
	env.svc = NewManagementService(store, clock, env.auth, logger,
		func(accountID int64) {
			env.eventMu.Lock()
			env.snapshotCalls = append(env.snapshotCalls, accountID)
			env.eventMu.Unlock()
		},
		func(ctx context.Context, tokenID int64) ([]domain.TokenModel, error) {
			env.eventMu.Lock()
			env.discovered = append(env.discovered, tokenID)
			discoverErr := env.discoverErr
			skip := env.discoverNil
			env.eventMu.Unlock()
			if skip {
				return nil, nil
			}
			if discoverErr != nil {
				return nil, discoverErr
			}
			return env.syncSvc.DiscoverToken(ctx, tokenID)
		},
	)
	return env
}

func (e *mgmtEnv) setPre(fn func(r *http.Request)) {
	e.mu.Lock()
	e.pre = fn
	e.mu.Unlock()
}

func (e *mgmtEnv) setIntercept(fn func(w http.ResponseWriter, r *http.Request) bool) {
	e.mu.Lock()
	e.intercept = fn
	e.mu.Unlock()
}

func (e *mgmtEnv) setDiscoverErr(err error) {
	e.eventMu.Lock()
	e.discoverErr = err
	e.eventMu.Unlock()
}

func (e *mgmtEnv) disableDiscover() {
	e.eventMu.Lock()
	e.discoverNil = true
	e.eventMu.Unlock()
}

func (e *mgmtEnv) count(key string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.counts[key]
}

func (e *mgmtEnv) countPrefix(prefix string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	total := 0
	for key, n := range e.counts {
		if strings.HasPrefix(key, prefix) {
			total += n
		}
	}
	return total
}

func (e *mgmtEnv) snapshotEvents() []int64 {
	e.eventMu.Lock()
	defer e.eventMu.Unlock()
	return append([]int64(nil), e.snapshotCalls...)
}

func (e *mgmtEnv) discoverEvents() []int64 {
	e.eventMu.Lock()
	defer e.eventMu.Unlock()
	return append([]int64(nil), e.discovered...)
}

func (e *mgmtEnv) createSite(name, platform string, enabled bool) domain.Site {
	e.t.Helper()
	site, err := e.store.CreateSite(context.Background(), domain.Site{
		Name: name, Platform: platform, BaseURL: e.upstreamURL, Enabled: enabled,
	})
	if err != nil {
		e.t.Fatalf("create site: %v", err)
	}
	return site
}

func (e *mgmtEnv) sub2apiSite(name string) domain.Site {
	return e.createSite(name, domain.PlatformSub2API, true)
}

func (e *mgmtEnv) createAccount(siteID int64, name, access string) domain.Account {
	e.t.Helper()
	cipher := ""
	if access != "" {
		sealed, err := e.vault.Encrypt(access)
		if err != nil {
			e.t.Fatalf("encrypt access: %v", err)
		}
		cipher = sealed
	}
	account, err := e.store.CreateAccount(context.Background(), domain.Account{
		SiteID: siteID, Name: name, Credential: cipher, Enabled: true,
	})
	if err != nil {
		e.t.Fatalf("create account: %v", err)
	}
	return account
}

func (e *mgmtEnv) createToken(accountID int64, name, secret string) domain.UpstreamToken {
	e.t.Helper()
	cipher := ""
	if secret != "" {
		sealed, err := e.vault.Encrypt(secret)
		if err != nil {
			e.t.Fatalf("encrypt token secret: %v", err)
		}
		cipher = sealed
	}
	token, err := e.store.CreateToken(context.Background(), domain.UpstreamToken{
		AccountID: accountID, Name: name, Credential: cipher, Enabled: true,
	})
	if err != nil {
		e.t.Fatalf("create token: %v", err)
	}
	return token
}

func (e *mgmtEnv) state(accountID int64) domain.ManagementState {
	e.t.Helper()
	state, err := e.store.ManagementState(context.Background(), accountID)
	if err != nil {
		e.t.Fatalf("management state: %v", err)
	}
	return state
}

func (e *mgmtEnv) settings(tokenID int64) domain.TokenGatewaySettings {
	e.t.Helper()
	settings, err := e.store.GetTokenSettings(context.Background(), tokenID)
	if err != nil {
		e.t.Fatalf("token settings: %v", err)
	}
	return settings
}

func (e *mgmtEnv) putSettings(tokenID int64, settings domain.TokenGatewaySettings) {
	e.t.Helper()
	if err := e.store.PutTokenSettings(context.Background(), tokenID, settings); err != nil {
		e.t.Fatalf("put token settings: %v", err)
	}
}

func (e *mgmtEnv) tokens(accountID int64) []domain.UpstreamToken {
	e.t.Helper()
	tokens, err := e.store.ListTokens(context.Background(), accountID)
	if err != nil {
		e.t.Fatalf("list tokens: %v", err)
	}
	return tokens
}

func (e *mgmtEnv) tokenByUpstream(accountID, upstreamID int64) domain.UpstreamToken {
	e.t.Helper()
	for _, token := range e.tokens(accountID) {
		if token.UpstreamID == upstreamID {
			return token
		}
	}
	e.t.Fatalf("no local token bound to upstream id %d", upstreamID)
	return domain.UpstreamToken{}
}

func mgmtParseTime(t *testing.T, raw string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("parse time %q: %v", raw, err)
	}
	return parsed
}

func mgmtRequireRate(t *testing.T, label string, got *float64) float64 {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: rate is nil", label)
	}
	return *got
}

func mgmtRequireWithin(t *testing.T, label string, got, want time.Time, slack time.Duration) {
	t.Helper()
	if diff := got.Sub(want); diff > slack || diff < -slack {
		t.Fatalf("%s: got %v, want ~%v (diff %v)", label, got, want, diff)
	}
}

// setupSyncedAccount 建立一个已成功同步过一次（confirmBilling=false）的账号，供失败用例使用。
func setupSyncedAccount(t *testing.T, cfg *mockupstream.ManagementConfig) (*mgmtEnv, domain.Account) {
	t.Helper()
	env := newMgmtEnv(t, cfg)
	site := env.sub2apiSite("site-synced")
	account := env.createAccount(site.ID, "acc", "access-1")
	env.createToken(account.ID, "local-a", "sk-up-a")
	result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
	if err != nil || !result.OK {
		t.Fatalf("initial sync failed: result=%+v err=%v", result, err)
	}
	return env, account
}

// FR-UP-013/017/018/019/032：快照同步导入新 Key、重算并保留设置、回调 OnSnapshot、刷新目录，
// 自动核验只确认 balance+effectiveRate+有效窗口的 Key，其它 Key 计失败。
func TestSyncAccountImportsSnapshotAndConfirmsBilling(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-main")
	account := env.createAccount(site.ID, "acc-a", "access-1")
	localA := env.createToken(account.ID, "local-a", "sk-up-a")
	orphan := env.createToken(account.ID, "orphan", "sk-orphan")
	// 预先存在的操作员/快照配置：并发、RPM、人工倍率必须保留。
	env.putSettings(localA.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingUnknown,
		Concurrency: 5,
		RPMLimit:    60,
		ManualRate:  mgmtFloat(1.2),
	})

	start := time.Now().UTC()
	result, err := env.svc.SyncAccount(context.Background(), account.ID, true)
	if err != nil {
		t.Fatalf("SyncAccount: %v", err)
	}
	if !result.OK || result.Error != "" || result.AccountID != account.ID || result.Name != "acc-a" {
		t.Fatalf("result = %+v", result)
	}
	if result.ImportedTokens != 1 {
		t.Fatalf("ImportedTokens = %d, want 1 (key-b)", result.ImportedTokens)
	}
	if result.BillingConfirmed != 1 || result.BillingFailed != 2 {
		t.Fatalf("billing counts = %d/%d, want 1/2", result.BillingConfirmed, result.BillingFailed)
	}

	// 快照状态与安全：成功写 last_attempt_at、清 last_error、快照不含密钥。
	state := env.state(account.ID)
	if state.LastError != "" || state.LastAttemptAt == "" || state.Snapshot == nil {
		t.Fatalf("management state = %+v", state)
	}
	if state.Snapshot.Profile.ID != 7 || len(state.Snapshot.Keys) != 2 {
		t.Fatalf("snapshot = %+v", state.Snapshot)
	}
	if state.Snapshot.SyncedAt != result.SnapshotSyncedAt || result.SnapshotSyncedAt == "" {
		t.Fatalf("snapshot syncedAt = %q, result = %q", state.Snapshot.SyncedAt, result.SnapshotSyncedAt)
	}
	for _, key := range state.Snapshot.Keys {
		if key.LocalTokenID <= 0 {
			t.Fatalf("snapshot key %d not bound locally", key.ID)
		}
		if key.Secret != "" {
			t.Fatalf("snapshot key %d retained secret in memory", key.ID)
		}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	for _, secret := range []string{"sk-up-a", "sk-up-b", "sk-orphan", "access-1"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("management state JSON leaks secret %q", secret)
		}
	}

	// 已有本地 Key 按完整密钥匹配绑定上游编号。
	tokens := env.tokens(account.ID)
	if len(tokens) != 3 {
		t.Fatalf("tokens = %d, want 3 (local-a + imported key-b + orphan)", len(tokens))
	}
	if got := env.tokenByUpstream(account.ID, 11); got.ID != localA.ID {
		t.Fatalf("local-a bound to %d, want %d", got.ID, localA.ID)
	}
	imported := env.tokenByUpstream(account.ID, 12)
	if imported.ID == localA.ID || imported.ID == orphan.ID {
		t.Fatalf("imported token id reused: %d", imported.ID)
	}
	if !imported.Enabled || imported.IsDefault || imported.Name != "key-b" {
		t.Fatalf("imported token = %+v", imported)
	}
	secret, err := env.store.TokenSecret(context.Background(), imported.ID)
	if err != nil || secret != "sk-up-b" {
		t.Fatalf("imported token secret = %q err=%v", secret, err)
	}

	// 新导入 Key 自动刷新目录并入探（Service.DiscoverToken）。
	models, err := env.store.ListTokenModels(context.Background(), imported.ID)
	if err != nil || len(models) != 2 {
		t.Fatalf("imported token models = %d err=%v, want 2", len(models), err)
	}
	probes, err := env.store.ListProbesByToken(context.Background(), imported.ID)
	if err != nil || len(probes) != 2*len(domain.DefaultModelPoolConfig().Protocols) {
		t.Fatalf("imported token probes = %d err=%v", len(probes), err)
	}
	if got := env.snapshotEvents(); len(got) != 1 || got[0] != account.ID {
		t.Fatalf("OnSnapshot = %v, want [%d]", got, account.ID)
	}
	if got := env.discoverEvents(); len(got) != 1 || got[0] != imported.ID {
		t.Fatalf("Discover = %v, want [%d]", got, imported.ID)
	}

	// local-a：快照重算保留并发/RPM/人工倍率，核验写入实际有效倍率与窗口（15m 间隔 → 30m）。
	settingsA := env.settings(localA.ID)
	if settingsA.BillingMode != domain.BillingBalance || settingsA.BillingSource != domain.BillingSourceInspection {
		t.Fatalf("local-a billing = %+v", settingsA)
	}
	if settingsA.GroupID != "7" || mgmtRequireRate(t, "groupRate", settingsA.GroupRate) != 1.0 ||
		mgmtRequireRate(t, "effectiveRate", settingsA.EffectiveRate) != 0.8 ||
		mgmtRequireRate(t, "snapshotRate", settingsA.SnapshotRate) != 0.8 {
		t.Fatalf("local-a rates = %+v", settingsA)
	}
	if settingsA.Concurrency != 5 || settingsA.RPMLimit != 60 || mgmtRequireRate(t, "manualRate", settingsA.ManualRate) != 1.2 {
		t.Fatalf("local-a preserved fields = %+v", settingsA)
	}
	if settingsA.BillingValidUntil == nil {
		t.Fatal("local-a billing window missing")
	}
	mgmtRequireWithin(t, "local-a window", *settingsA.BillingValidUntil, start.Add(30*time.Minute), 2*time.Minute)

	// key-b（subscription）：快照写入模式/倍率/窗口，但没有逐 token 单价 → 计失败、不核验。
	settingsB := env.settings(imported.ID)
	if settingsB.BillingMode != domain.BillingSubscription || settingsB.BillingSource != domain.BillingSourceSnapshot {
		t.Fatalf("imported billing = %+v", settingsB)
	}
	if settingsB.GroupID != "8" || mgmtRequireRate(t, "groupRate", settingsB.GroupRate) != 1.5 ||
		mgmtRequireRate(t, "snapshotRate", settingsB.SnapshotRate) != 1.5 || settingsB.EffectiveRate != nil {
		t.Fatalf("imported rates = %+v", settingsB)
	}
	if settingsB.BillingValidUntil == nil {
		t.Fatal("imported billing window missing")
	}
	mgmtRequireWithin(t, "imported window", *settingsB.BillingValidUntil, start.Add(30*time.Minute), 2*time.Minute)

	// 未绑定本地 Key：无上游编号，不假设已确认。
	if got := env.settings(orphan.ID); got.BillingMode != domain.BillingUnknown || got.EffectiveRate != nil {
		t.Fatalf("orphan settings = %+v", got)
	}

	// 核验只触达应核验的 Key：balance Key 一次详情 + 一次 billing；subscription/孤儿 Key 不触达。
	if got := env.count("GET /api/v1/keys/11"); got != 1 {
		t.Fatalf("key 11 detail inspections = %d, want 1", got)
	}
	if got := env.count("GET /api/v1/keys/12"); got != 0 {
		t.Fatalf("key 12 detail inspections = %d, want 0", got)
	}
	if got := env.countPrefix("GET /api/v1/keys/"); got != 1 {
		t.Fatalf("total detail inspections = %d, want 1", got)
	}
	if got := env.count("GET /v1/sub2api/billing"); got != 1 {
		t.Fatalf("billing reads = %d, want 1", got)
	}

	// 目录版本已递增（快照/目录写操作）。
	version, err := env.store.CatalogVersion(context.Background())
	if err != nil || version == 0 {
		t.Fatalf("catalog version = %d err=%v", version, err)
	}
}

// FR-UP-017/032：自动核验跳过人工 Key 与已确认 Key，核验失败只计数不阻断同步。
func TestSyncAccountBillingConfirmationSkipsManualAndConfirmed(t *testing.T) {
	t.Parallel()
	g7 := int64(7)
	rate, userRate := 1.0, 0.8
	cfg := &mockupstream.ManagementConfig{
		AccessToken: "access-1", RefreshToken: "refresh-1", UserID: 7, Balance: 10,
		Groups: []mockupstream.ManagementGroupConfig{{
			ID: g7, Name: "vip", Platform: "openai", Status: "active",
			SubscriptionType: "standard", Rate: &rate, UserRate: &userRate,
		}},
		Keys: []mockupstream.ManagementKeyConfig{
			{ID: 21, Name: "manual", Secret: "sk-manual", Status: "active", GroupID: &g7},
			{ID: 22, Name: "confirmed", Secret: "sk-confirmed", Status: "active", GroupID: &g7},
			{ID: 23, Name: "failing", Secret: "sk-failing", Status: "active", GroupID: &g7},
			{ID: 24, Name: "good", Secret: "sk-good", Status: "active", GroupID: &g7},
		},
	}
	env := newMgmtEnv(t, cfg)
	site := env.sub2apiSite("site-confirm")
	account := env.createAccount(site.ID, "acc", "access-1")
	manual := env.createToken(account.ID, "manual", "sk-manual")
	confirmed := env.createToken(account.ID, "confirmed", "sk-confirmed")
	failing := env.createToken(account.ID, "failing", "sk-failing")
	good := env.createToken(account.ID, "good", "sk-good")

	future := time.Now().Add(2 * time.Hour)
	env.putSettings(manual.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceManual,
		EffectiveRate: mgmtFloat(1.5), BillingValidUntil: &future, Concurrency: 3,
	})
	// 已核验且分组/基础倍率未变：快照重算保留 inspection 证据，自动核验不再调用上游。
	env.putSettings(confirmed.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceInspection,
		GroupID: "7", GroupRate: mgmtFloat(1.0), EffectiveRate: mgmtFloat(0.7), BillingValidUntil: &future,
	})
	// 仅让 key 23 的详情核验失败；快照列表（/api/v1/keys）不受影响。
	cfg.FailPaths = map[string]int{"GET /api/v1/keys/23": 500}

	start := time.Now().UTC()
	result, err := env.svc.SyncAccount(context.Background(), account.ID, true)
	if err != nil {
		t.Fatalf("SyncAccount should not fail because of billing inspection: %v", err)
	}
	if !result.OK || result.Error != "" || result.ImportedTokens != 0 {
		t.Fatalf("result = %+v", result)
	}
	if result.BillingConfirmed != 2 || result.BillingFailed != 1 {
		t.Fatalf("billing counts = %d/%d, want 2/1", result.BillingConfirmed, result.BillingFailed)
	}
	if state := env.state(account.ID); state.LastError != "" {
		t.Fatalf("billing failure polluted last_error: %q", state.LastError)
	}

	// 人工 Key：完全跳过上游，设置在同步后原样保留。
	if got := env.count("GET /api/v1/keys/21"); got != 0 {
		t.Fatalf("manual key inspected %d times", got)
	}
	if got := env.settings(manual.ID); got.BillingSource != domain.BillingSourceManual ||
		mgmtRequireRate(t, "manual effective", got.EffectiveRate) != 1.5 || got.Concurrency != 3 {
		t.Fatalf("manual settings overwritten: %+v", got)
	}

	// 已确认 Key：不重复调用上游；快照刷新了窗口但保留 0.7 的 effectiveRate。
	if got := env.count("GET /api/v1/keys/22"); got != 0 {
		t.Fatalf("already-confirmed key inspected %d times", got)
	}
	confirmedSettings := env.settings(confirmed.ID)
	if confirmedSettings.BillingSource != domain.BillingSourceInspection ||
		mgmtRequireRate(t, "confirmed effective", confirmedSettings.EffectiveRate) != 0.7 ||
		confirmedSettings.GroupID != "7" || mgmtRequireRate(t, "confirmed groupRate", confirmedSettings.GroupRate) != 1.0 ||
		mgmtRequireRate(t, "confirmed snapshotRate", confirmedSettings.SnapshotRate) != 0.8 {
		t.Fatalf("confirmed settings = %+v", confirmedSettings)
	}
	if confirmedSettings.BillingValidUntil == nil {
		t.Fatal("confirmed window missing")
	}
	mgmtRequireWithin(t, "confirmed window", *confirmedSettings.BillingValidUntil, start.Add(30*time.Minute), 2*time.Minute)

	// 核验失败的 Key：失败不计入确认，设置保持快照重算结果；同步仍成功。
	if got := env.count("GET /api/v1/keys/23"); got != 1 {
		t.Fatalf("failing key inspections = %d, want 1", got)
	}
	failingSettings := env.settings(failing.ID)
	if failingSettings.BillingMode != domain.BillingBalance || failingSettings.BillingSource != domain.BillingSourceSnapshot ||
		failingSettings.EffectiveRate != nil || mgmtRequireRate(t, "failing snapshotRate", failingSettings.SnapshotRate) != 0.8 {
		t.Fatalf("failing settings = %+v", failingSettings)
	}

	// 正常 Key：核验成功并写回实际有效倍率。
	if got := env.count("GET /api/v1/keys/24"); got != 1 {
		t.Fatalf("good key inspections = %d, want 1", got)
	}
	goodSettings := env.settings(good.ID)
	if goodSettings.BillingSource != domain.BillingSourceInspection ||
		mgmtRequireRate(t, "good effective", goodSettings.EffectiveRate) != 0.8 ||
		mgmtRequireRate(t, "good snapshotRate", goodSettings.SnapshotRate) != 0.8 {
		t.Fatalf("good settings = %+v", goodSettings)
	}
	// 只有 key 24 走到 billing 端点（key 23 的详情已失败）。
	if got := env.count("GET /v1/sub2api/billing"); got != 1 {
		t.Fatalf("billing reads = %d, want 1", got)
	}
}

// FR-UP-015/040：同步失败保留旧快照，并写入固定失败码（不写上游原文）；成功后清除 last_error。
func TestSyncAccountFailureKeepsSnapshotAndRecordsCode(t *testing.T) {
	t.Parallel()
	t.Run("upstream-error-writes-sync-failed-and-recovers", func(t *testing.T) {
		t.Parallel()
		env, account := setupSyncedAccount(t, baseManagementConfig())
		before := env.state(account.ID)
		env.cfg.FailPaths = map[string]int{"GET /api/v1/auth/me": 500}

		result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
		if err == nil {
			t.Fatal("SyncAccount should fail on upstream 500")
		}
		if result.OK || result.Error != "management_sync_failed" {
			t.Fatalf("result = %+v", result)
		}
		state := env.state(account.ID)
		if state.LastError != "sync_failed" {
			t.Fatalf("LastError = %q, want sync_failed", state.LastError)
		}
		if state.LastAttemptAt == "" || state.LastAttemptAt == before.LastAttemptAt {
			t.Fatalf("LastAttemptAt not updated: %q -> %q", before.LastAttemptAt, state.LastAttemptAt)
		}
		if state.Snapshot == nil || state.Snapshot.SyncedAt != before.Snapshot.SyncedAt || len(state.Snapshot.Keys) != 2 {
			t.Fatalf("old snapshot not preserved: %+v", state.Snapshot)
		}

		// 上游恢复后再次同步成功：last_error 清空、快照更新。
		env.cfg.FailPaths = nil
		result, err = env.svc.SyncAccount(context.Background(), account.ID, false)
		if err != nil || !result.OK {
			t.Fatalf("recovery sync: result=%+v err=%v", result, err)
		}
		state = env.state(account.ID)
		if state.LastError != "" {
			t.Fatalf("LastError not cleared after success: %q", state.LastError)
		}
		if state.Snapshot == nil || state.Snapshot.SyncedAt == before.Snapshot.SyncedAt {
			t.Fatalf("snapshot not refreshed after recovery: %+v", state.Snapshot)
		}
	})

	t.Run("unauthorized-writes-management-unauthorized", func(t *testing.T) {
		t.Parallel()
		env, account := setupSyncedAccount(t, baseManagementConfig())
		before := env.state(account.ID)
		env.cfg.FailPaths = map[string]int{"GET /api/v1/auth/me": 401}

		result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
		if err == nil || !errors.Is(err, managementauth.ErrReauthRequired) {
			t.Fatalf("err = %v, want ErrReauthRequired", err)
		}
		if result.OK || result.Error != "management_sync_failed" {
			t.Fatalf("result = %+v", result)
		}
		state := env.state(account.ID)
		if state.LastError != "management_unauthorized" {
			t.Fatalf("LastError = %q, want management_unauthorized", state.LastError)
		}
		if state.Snapshot == nil || state.Snapshot.SyncedAt != before.Snapshot.SyncedAt {
			t.Fatalf("old snapshot not preserved: %+v", state.Snapshot)
		}
		session, err := env.store.AccountSession(context.Background(), account.ID)
		if err != nil {
			t.Fatalf("account session: %v", err)
		}
		if session.AccessState != "rejected" || session.LastRefreshError != "reauth_required" {
			t.Fatalf("session lifecycle = %+v", session.SessionLifecycle)
		}
	})

	t.Run("invalid-response-writes-management-invalid-response", func(t *testing.T) {
		t.Parallel()
		env, account := setupSyncedAccount(t, baseManagementConfig())
		before := env.state(account.ID)
		env.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v1/auth/me" {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":0,"username":"x","status":"active","balance":1}}`)
			return true
		})

		result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
		if err == nil {
			t.Fatal("SyncAccount should fail on malformed profile")
		}
		if result.OK || result.Error != "management_sync_failed" {
			t.Fatalf("result = %+v", result)
		}
		state := env.state(account.ID)
		if state.LastError != "management_invalid_response" {
			t.Fatalf("LastError = %q, want management_invalid_response", state.LastError)
		}
		if state.Snapshot == nil || state.Snapshot.SyncedAt != before.Snapshot.SyncedAt {
			t.Fatalf("old snapshot not preserved: %+v", state.Snapshot)
		}
	})

	t.Run("identity-mismatch-writes-management-identity", func(t *testing.T) {
		t.Parallel()
		env, account := setupSyncedAccount(t, baseManagementConfig())
		before := env.state(account.ID)
		env.cfg.UserID = 8 // 同一凭证现在对应另一个上游用户

		result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
		if err == nil || !errors.Is(err, persistence.ErrManagementIdentity) {
			t.Fatalf("err = %v, want ErrManagementIdentity", err)
		}
		if result.OK || result.Error != "sync_identity_changed" {
			t.Fatalf("result = %+v", result)
		}
		state := env.state(account.ID)
		if state.LastError != "management_identity" {
			t.Fatalf("LastError = %q, want management_identity", state.LastError)
		}
		if state.Snapshot == nil || state.Snapshot.Profile.ID != 7 || state.Snapshot.SyncedAt != before.Snapshot.SyncedAt {
			t.Fatalf("old snapshot not preserved: %+v", state.Snapshot)
		}
	})

	t.Run("credential-changed-writes-management-changed", func(t *testing.T) {
		t.Parallel()
		env, account := setupSyncedAccount(t, baseManagementConfig())
		before := env.state(account.ID)
		var once sync.Once
		env.setPre(func(r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/keys" {
				return
			}
			once.Do(func() {
				sealed, encErr := env.vault.Encrypt("access-2")
				if encErr != nil {
					t.Errorf("encrypt new access: %v", encErr)
					return
				}
				if updErr := env.store.UpdateAccount(context.Background(), account.ID, account.Name, sealed); updErr != nil {
					t.Errorf("rotate account credential: %v", updErr)
				}
			})
		})

		result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
		if err == nil || !errors.Is(err, persistence.ErrManagementChanged) {
			t.Fatalf("err = %v, want ErrManagementChanged", err)
		}
		if result.OK || result.Error != "sync_identity_changed" {
			t.Fatalf("result = %+v", result)
		}
		state := env.state(account.ID)
		if state.LastError != "management_changed" {
			t.Fatalf("LastError = %q, want management_changed", state.LastError)
		}
		if state.Snapshot == nil || state.Snapshot.SyncedAt != before.Snapshot.SyncedAt {
			t.Fatalf("old snapshot not preserved: %+v", state.Snapshot)
		}
	})

	t.Run("timeout-writes-sync-timeout", func(t *testing.T) {
		t.Parallel()
		env, account := setupSyncedAccount(t, baseManagementConfig())
		before := env.state(account.ID)
		env.setPre(func(r *http.Request) {
			if r.URL.Path == "/api/v1/auth/me" {
				<-r.Context().Done()
			}
		})

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		started := time.Now()
		result, err := env.svc.SyncAccount(ctx, account.ID, false)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want deadline exceeded", err)
		}
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Fatalf("SyncAccount ignored the deadline: %v", elapsed)
		}
		if result.OK || result.Error != "management_sync_failed" {
			t.Fatalf("result = %+v", result)
		}
		state := env.state(account.ID)
		if state.LastError != "sync_timeout" {
			t.Fatalf("LastError = %q, want sync_timeout", state.LastError)
		}
		if state.Snapshot == nil || state.Snapshot.SyncedAt != before.Snapshot.SyncedAt {
			t.Fatalf("old snapshot not preserved: %+v", state.Snapshot)
		}
	})
}

// 单飞互斥：同账号并发同步只有一个执行，另一个立即 ErrSyncBusy 且不写 last_error；
// 首次完成后互斥释放。
func TestSyncAccountSingleflight(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-busy")
	account := env.createAccount(site.ID, "acc", "access-1")

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	env.setPre(func(r *http.Request) {
		if r.URL.Path != "/api/v1/auth/me" {
			return
		}
		once.Do(func() {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
	})

	type outcome struct {
		result SyncResult
		err    error
	}
	first := make(chan outcome, 1)
	go func() {
		result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
		first <- outcome{result: result, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first sync never reached the upstream")
	}

	// 第二次同步：单飞命中，立即返回 ErrSyncBusy，不写 last_error。
	start := time.Now()
	busyCtx, busyCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer busyCancel()
	busyResult, busyErr := env.svc.SyncAccount(busyCtx, account.ID, false)
	if !errors.Is(busyErr, ErrSyncBusy) {
		t.Fatalf("second sync err = %v, want ErrSyncBusy", busyErr)
	}
	if busyResult.OK || busyResult.Error != "sync_busy" || busyResult.Name != "acc" {
		t.Fatalf("busy result = %+v", busyResult)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("busy sync blocked for %v", elapsed)
	}
	if state := env.state(account.ID); state.LastError != "" || state.LastAttemptAt != "" {
		t.Fatalf("busy attempt recorded a failure: %+v", state)
	}

	close(release)
	select {
	case got := <-first:
		if got.err != nil || !got.result.OK {
			t.Fatalf("first sync: result=%+v err=%v", got.result, got.err)
		}
		if got.result.ImportedTokens != 2 {
			t.Fatalf("first sync ImportedTokens = %d, want 2", got.result.ImportedTokens)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first sync did not finish")
	}
	if got := env.snapshotEvents(); len(got) != 1 {
		t.Fatalf("OnSnapshot calls = %d, want 1", len(got))
	}
	if got := env.count("GET /api/v1/auth/me"); got != 1 {
		t.Fatalf("auth/me calls = %d, want 1", got)
	}

	// 完成后单飞锁释放：再次同步可以执行。
	result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
	if err != nil || !result.OK {
		t.Fatalf("sync after completion: result=%+v err=%v", result, err)
	}
	if got := env.count("GET /api/v1/auth/me"); got != 2 {
		t.Fatalf("auth/me calls after re-sync = %d, want 2", got)
	}
	if got := env.snapshotEvents(); len(got) != 2 {
		t.Fatalf("OnSnapshot calls after re-sync = %d, want 2", len(got))
	}
}

// 禁用/停用/无凭证/不支持不计错误（不写 last_error、不触达上游）；缺失账号返回 not found。
func TestSyncAccountDisabledAndUnsupportedNotRecorded(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-checks")
	disabled := env.createAccount(site.ID, "disabled", "access-1")
	if err := env.store.SetAccountEnabled(context.Background(), disabled.ID, false); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	noCredential := env.createAccount(site.ID, "no-credential", "")
	disabledSite := env.createSite("site-disabled", domain.PlatformSub2API, false)
	onDisabledSite := env.createAccount(disabledSite.ID, "on-disabled-site", "access-1")
	newAPISite := env.createSite("site-newapi", "new-api", true)
	onNewAPI := env.createAccount(newAPISite.ID, "on-newapi", "access-1")
	wrongAccess := env.createAccount(site.ID, "wrong-access", "wrong-access")

	cases := []struct {
		name       string
		id         int64
		wantErr    error
		wantResult string
	}{
		{name: "disabled-account", id: disabled.ID, wantErr: ErrSyncDisabled, wantResult: "sync_disabled"},
		{name: "no-credential", id: noCredential.ID, wantErr: ErrSyncDisabled, wantResult: "sync_disabled"},
		{name: "disabled-site", id: onDisabledSite.ID, wantErr: ErrSyncDisabled, wantResult: "sync_disabled"},
		{name: "unsupported-platform", id: onNewAPI.ID, wantErr: ErrSyncUnsupported, wantResult: "sync_unsupported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := env.svc.SyncAccount(context.Background(), tc.id, false)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if result.OK || result.Error != tc.wantResult {
				t.Fatalf("result = %+v", result)
			}
			state := env.state(tc.id)
			if state.LastError != "" || state.LastAttemptAt != "" || state.Snapshot != nil {
				t.Fatalf("disabled/unsupported account was recorded as failed: %+v", state)
			}
		})
	}

	// 真实失败（401）仍写固定码。
	result, err := env.svc.SyncAccount(context.Background(), wrongAccess.ID, false)
	if err == nil || !errors.Is(err, managementauth.ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
	if result.OK || result.Error != "management_sync_failed" {
		t.Fatalf("result = %+v", result)
	}
	if state := env.state(wrongAccess.ID); state.LastError != "management_unauthorized" {
		t.Fatalf("LastError = %q, want management_unauthorized", state.LastError)
	}

	// 缺失账号。
	result, err = env.svc.SyncAccount(context.Background(), 999999, false)
	if !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("missing account err = %v, want ErrNotFound", err)
	}
	if result.Error != "account_not_found" || result.OK {
		t.Fatalf("missing account result = %+v", result)
	}

	// 禁用/不支持前置校验均未触达上游管理接口。
	if got := env.count("GET /api/v1/auth/me"); got != 1 {
		t.Fatalf("auth/me calls = %d, want 1 (only the 401 account)", got)
	}
}

// 批量：SyncAccounts / SyncSite / SyncAll 单账号失败不中断；跳过停用/无凭证/非 sub2api。
func TestManagementBatchSyncContinuesOnFailure(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-batch")
	bad := env.createAccount(site.ID, "bad", "wrong-access")
	good := env.createAccount(site.ID, "good", "access-1")
	disabled := env.createAccount(site.ID, "disabled", "access-1")
	if err := env.store.SetAccountEnabled(context.Background(), disabled.ID, false); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	localOnly := env.createAccount(site.ID, "local-only", "")

	newAPISite := env.createSite("site-batch-newapi", "new-api", true)
	newAPIAccount := env.createAccount(newAPISite.ID, "newapi-account", "access-1")
	disabledSite := env.createSite("site-batch-disabled", domain.PlatformSub2API, false)
	disabledSiteAccount := env.createAccount(disabledSite.ID, "disabled-site-account", "access-1")

	// SyncSite：只同步启用且有管理凭证的账号；bad 失败不阻断 good。
	results, err := env.svc.SyncSite(context.Background(), site.ID, false)
	if err != nil {
		t.Fatalf("SyncSite: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("SyncSite results = %d, want 2 (bad, good): %+v", len(results), results)
	}
	if results[0].AccountID != bad.ID || results[0].OK || results[0].Error != "management_sync_failed" {
		t.Fatalf("bad result = %+v", results[0])
	}
	if results[1].AccountID != good.ID || !results[1].OK || results[1].Error != "" || results[1].ImportedTokens != 2 {
		t.Fatalf("good result = %+v", results[1])
	}
	if state := env.state(bad.ID); state.LastError != "management_unauthorized" {
		t.Fatalf("bad LastError = %q", state.LastError)
	}
	if state := env.state(good.ID); state.LastError != "" || state.Snapshot == nil || state.Snapshot.Profile.ID != 7 {
		t.Fatalf("good state = %+v", state)
	}
	for name, id := range map[string]int64{
		"disabled": disabled.ID, "local-only": localOnly.ID,
		"newapi": newAPIAccount.ID, "disabled-site": disabledSiteAccount.ID,
	} {
		if state := env.state(id); state.LastError != "" || state.LastAttemptAt != "" || state.Snapshot != nil {
			t.Fatalf("skipped account %s was touched: %+v", name, state)
		}
	}

	// SyncAccounts：显式 ID 列表，逐个执行；不存在账号与失败账号都不中断后续。
	results = env.svc.SyncAccounts(context.Background(), []int64{good.ID, 888888, bad.ID}, false)
	if len(results) != 3 {
		t.Fatalf("SyncAccounts results = %d, want 3", len(results))
	}
	if !results[0].OK || results[0].AccountID != good.ID || results[0].ImportedTokens != 0 {
		t.Fatalf("SyncAccounts[0] = %+v", results[0])
	}
	if results[1].OK || results[1].Error != "account_not_found" || results[1].AccountID != 888888 {
		t.Fatalf("SyncAccounts[1] = %+v", results[1])
	}
	if results[2].OK || results[2].Error != "management_sync_failed" || results[2].AccountID != bad.ID {
		t.Fatalf("SyncAccounts[2] = %+v", results[2])
	}

	// SyncAll：只包含启用 sub2api 站点的可管理账号；其它站点/账号被跳过且不写 last_error。
	results, err = env.svc.SyncAll(context.Background(), false)
	if err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("SyncAll results = %d, want 2 (bad, good): %+v", len(results), results)
	}
	for _, result := range results {
		if result.AccountID != bad.ID && result.AccountID != good.ID {
			t.Fatalf("SyncAll included unexpected account: %+v", result)
		}
	}
	for name, id := range map[string]int64{
		"disabled": disabled.ID, "local-only": localOnly.ID,
		"newapi": newAPIAccount.ID, "disabled-site": disabledSiteAccount.ID,
	} {
		if state := env.state(id); state.LastError != "" || state.LastAttemptAt != "" {
			t.Fatalf("SyncAll touched skipped account %s: %+v", name, state)
		}
	}

	// 站点级前置错误。
	if _, err := env.svc.SyncSite(context.Background(), 777777, false); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("SyncSite missing site err = %v, want ErrNotFound", err)
	}
	if _, err := env.svc.SyncSite(context.Background(), disabledSite.ID, false); !errors.Is(err, ErrSyncDisabled) {
		t.Fatalf("SyncSite disabled site err = %v, want ErrSyncDisabled", err)
	}
	if _, err := env.svc.SyncSite(context.Background(), newAPISite.ID, false); !errors.Is(err, ErrSyncUnsupported) {
		t.Fatalf("SyncSite new-api site err = %v, want ErrSyncUnsupported", err)
	}

	// 取消的批处理：每个账号返回 cancelled，不触达上游、不写 last_error。
	authBefore := env.count("GET /api/v1/auth/me")
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	results = env.svc.SyncAccounts(canceledCtx, []int64{good.ID, bad.ID}, false)
	if len(results) != 2 {
		t.Fatalf("cancelled SyncAccounts results = %d, want 2", len(results))
	}
	for _, result := range results {
		if result.OK || result.Error != "cancelled" {
			t.Fatalf("cancelled result = %+v", result)
		}
	}
	if got := env.count("GET /api/v1/auth/me"); got != authBefore {
		t.Fatalf("cancelled batch reached upstream: %d -> %d", authBefore, got)
	}
	if state := env.state(good.ID); state.LastError != "" {
		t.Fatalf("cancelled batch wrote last_error: %q", state.LastError)
	}
}

// FR-UP-014：SyncDue 按"间隔 + 确定性抖动"到期；未到期不触发；到期后逐个同步。
func TestSyncDueUsesIntervalAndJitter(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-due")
	account := env.createAccount(site.ID, "acc-due", "access-1")

	if result, err := env.svc.SyncAccount(context.Background(), account.ID, false); err != nil || !result.OK {
		t.Fatalf("initial sync: result=%+v err=%v", result, err)
	}
	state := env.state(account.ID)
	last := mgmtParseTime(t, state.LastAttemptAt)
	jitter := domain.SyncJitter(account.ID)
	if jitter <= 0 {
		t.Fatalf("test account jitter = %v, want > 0", jitter)
	}
	interval := time.Duration(domain.DefaultManagementIntervalMinutes) * time.Minute
	dueAt := last.Add(interval + jitter)
	authCalls := env.count("GET /api/v1/auth/me")
	syncedBefore := state.Snapshot.SyncedAt

	// 差 1 秒到期：不触发同步。
	if err := env.svc.SyncDue(context.Background(), dueAt.Add(-time.Second)); err != nil {
		t.Fatalf("SyncDue before due: %v", err)
	}
	if got := env.count("GET /api/v1/auth/me"); got != authCalls {
		t.Fatalf("not-yet-due account synced: auth/me %d -> %d", authCalls, got)
	}
	if got := env.state(account.ID); got.LastAttemptAt != state.LastAttemptAt || got.Snapshot.SyncedAt != syncedBefore {
		t.Fatalf("not-yet-due account state changed: %+v", got)
	}

	// 恰好到期：触发同步（间隔 15m + 抖动）。
	if err := env.svc.SyncDue(context.Background(), dueAt); err != nil {
		t.Fatalf("SyncDue at due: %v", err)
	}
	if got := env.count("GET /api/v1/auth/me"); got != authCalls+1 {
		t.Fatalf("due account not synced: auth/me %d -> %d", authCalls, got)
	}
	state = env.state(account.ID)
	last2 := mgmtParseTime(t, state.LastAttemptAt)
	if !last2.After(last) || state.Snapshot.SyncedAt == syncedBefore {
		t.Fatalf("due sync did not refresh state: %+v", state)
	}

	// 改成 5 分钟间隔：到期时间按新间隔 + 抖动计算（TTL 变 15 分钟）。
	if err := env.store.SetManagementSettings(context.Background(), account.ID, domain.ManagementSettings{IntervalMinutes: 5}, time.Now()); err != nil {
		t.Fatalf("set management settings: %v", err)
	}
	due2 := last2.Add(5*time.Minute + jitter)
	authCalls = env.count("GET /api/v1/auth/me")
	if err := env.svc.SyncDue(context.Background(), due2.Add(-time.Second)); err != nil {
		t.Fatalf("SyncDue before new due: %v", err)
	}
	if got := env.count("GET /api/v1/auth/me"); got != authCalls {
		t.Fatalf("new interval not respected: auth/me %d -> %d", authCalls, got)
	}
	if err := env.svc.SyncDue(context.Background(), due2); err != nil {
		t.Fatalf("SyncDue at new due: %v", err)
	}
	if got := env.count("GET /api/v1/auth/me"); got != authCalls+1 {
		t.Fatalf("new interval due not synced: auth/me %d -> %d", authCalls, got)
	}
}

// SyncDue 单账号失败不影响其他账号；同步调用带 confirmBilling=true。
func TestSyncDueContinuesAcrossAccountFailure(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-due-failure")
	bad := env.createAccount(site.ID, "bad", "wrong-access")
	good := env.createAccount(site.ID, "good", "access-1")
	disabled := env.createAccount(site.ID, "disabled", "access-1")
	if err := env.store.SetAccountEnabled(context.Background(), disabled.ID, false); err != nil {
		t.Fatalf("disable account: %v", err)
	}

	if err := env.svc.SyncDue(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("SyncDue should ignore per-account failures: %v", err)
	}
	badState := env.state(bad.ID)
	if badState.LastError != "management_unauthorized" || badState.LastAttemptAt == "" || badState.Snapshot != nil {
		t.Fatalf("bad state = %+v", badState)
	}
	goodState := env.state(good.ID)
	if goodState.LastError != "" || goodState.Snapshot == nil || goodState.Snapshot.Profile.ID != 7 {
		t.Fatalf("good account not synced after earlier failure: %+v", goodState)
	}
	// SyncDue 使用 confirmBilling=true：good 的 balance Key 被自动核验确认。
	tokens := env.tokens(good.ID)
	if len(tokens) != 2 {
		t.Fatalf("good tokens = %d, want 2", len(tokens))
	}
	balanceToken := env.tokenByUpstream(good.ID, 11)
	settings := env.settings(balanceToken.ID)
	if settings.BillingSource != domain.BillingSourceInspection || mgmtRequireRate(t, "due effective", settings.EffectiveRate) != 0.8 {
		t.Fatalf("SyncDue did not confirm billing: %+v", settings)
	}
	if state := env.state(disabled.ID); state.LastError != "" || state.LastAttemptAt != "" {
		t.Fatalf("disabled account touched by SyncDue: %+v", state)
	}
}

// FR-UP-019：新导入 Key 的目录刷新失败只记日志，不影响快照同步；Discover 为 nil 时跳过。
func TestSyncAccountDiscoverFailureDoesNotFailSync(t *testing.T) {
	t.Parallel()
	t.Run("discover-error", func(t *testing.T) {
		t.Parallel()
		env := newMgmtEnv(t, baseManagementConfig())
		site := env.sub2apiSite("site-discover")
		account := env.createAccount(site.ID, "acc", "access-1")
		env.setDiscoverErr(errors.New("discover unavailable"))

		result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
		if err != nil || !result.OK {
			t.Fatalf("discover failure must not fail sync: result=%+v err=%v", result, err)
		}
		if result.ImportedTokens != 2 {
			t.Fatalf("ImportedTokens = %d, want 2", result.ImportedTokens)
		}
		if got := env.discoverEvents(); len(got) != 2 {
			t.Fatalf("Discover calls = %d, want 2", len(got))
		}
		if state := env.state(account.ID); state.Snapshot == nil || state.LastError != "" {
			t.Fatalf("snapshot not committed: %+v", state)
		}
		// 发现失败：导入 Key 的目录为空，但 Key 本身已导入。
		for _, token := range env.tokens(account.ID) {
			models, err := env.store.ListTokenModels(context.Background(), token.ID)
			if err != nil || len(models) != 0 {
				t.Fatalf("token %d models = %d err=%v, want 0", token.ID, len(models), err)
			}
		}
	})
	t.Run("discover-nil-and-onsnapshot-nil", func(t *testing.T) {
		t.Parallel()
		env := newMgmtEnv(t, baseManagementConfig())
		site := env.sub2apiSite("site-discover-nil")
		account := env.createAccount(site.ID, "acc", "access-1")
		env.disableDiscover()
		env.svc.OnSnapshot = nil

		result, err := env.svc.SyncAccount(context.Background(), account.ID, false)
		if err != nil || !result.OK || result.ImportedTokens != 2 {
			t.Fatalf("nil hooks should be skipped: result=%+v err=%v", result, err)
		}
		if state := env.state(account.ID); state.Snapshot == nil || state.LastError != "" {
			t.Fatalf("snapshot not committed: %+v", state)
		}
	})
}

// 人工来源 Key 的现场核验直接 ErrBillingManual 且不触达上游；平台不支持/非法编号/缺失 Key。
func TestInspectTokenBillingManualAndUnsupported(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-inspect")
	account := env.createAccount(site.ID, "acc", "access-1")
	token := env.createToken(account.ID, "local-a", "sk-up-a")
	future := time.Now().Add(2 * time.Hour)
	env.putSettings(token.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceManual,
		EffectiveRate: mgmtFloat(1.5), BillingValidUntil: &future, Concurrency: 2,
	})

	_, err := env.svc.InspectTokenBilling(context.Background(), token.ID, 11)
	if !errors.Is(err, persistence.ErrBillingManual) {
		t.Fatalf("err = %v, want ErrBillingManual", err)
	}
	if got := env.count("GET /api/v1/keys/11"); got != 0 {
		t.Fatalf("manual key reached upstream: %d detail reads", got)
	}
	if got := env.count("GET /v1/sub2api/billing"); got != 0 {
		t.Fatalf("manual key reached billing endpoint: %d reads", got)
	}
	if settings := env.settings(token.ID); settings.BillingSource != domain.BillingSourceManual ||
		mgmtRequireRate(t, "manual effective", settings.EffectiveRate) != 1.5 || settings.Concurrency != 2 {
		t.Fatalf("manual settings changed: %+v", settings)
	}

	// 非法上游编号：invalid_billing，且不触达上游。
	_, err = env.svc.InspectTokenBilling(context.Background(), token.ID, 0)
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Code != domain.CodeInvalidBilling {
		t.Fatalf("err = %v, want invalid_billing", err)
	}
	if got := env.count("GET /api/v1/keys/11"); got != 0 {
		t.Fatalf("invalid upstream id reached upstream: %d", got)
	}

	// 缺失 Key。
	_, err = env.svc.InspectTokenBilling(context.Background(), 888888, 11)
	if !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("missing key err = %v, want ErrNotFound", err)
	}

	// 非 Sub2API 平台：ErrBillingUnsupported。
	newAPISite := env.createSite("site-inspect-newapi", "new-api", true)
	newAPIAccount := env.createAccount(newAPISite.ID, "newapi-acc", "access-1")
	newAPIToken := env.createToken(newAPIAccount.ID, "newapi-key", "sk-newapi")
	_, err = env.svc.InspectTokenBilling(context.Background(), newAPIToken.ID, 11)
	if !errors.Is(err, ErrBillingUnsupported) {
		t.Fatalf("new-api err = %v, want ErrBillingUnsupported", err)
	}
}

// FR-UP-016/032：核验窗口 = min(now + SnapshotTTLForInterval(interval), Key 到期)；
// Key 已到期时窗口当场失效，不计确认。
func TestInspectTokenBillingWindowCappedByKeyExpiry(t *testing.T) {
	t.Parallel()
	t.Run("expiring-key-caps-window", func(t *testing.T) {
		t.Parallel()
		g7 := int64(7)
		rate, userRate := 1.0, 0.8
		keyExpiry := time.Now().UTC().Add(10 * time.Minute)
		cfg := &mockupstream.ManagementConfig{
			AccessToken: "access-1", RefreshToken: "refresh-1", UserID: 7, Balance: 10,
			Groups: []mockupstream.ManagementGroupConfig{{
				ID: g7, Name: "vip", Platform: "openai", Status: "active",
				SubscriptionType: "standard", Rate: &rate, UserRate: &userRate,
			}},
			Keys: []mockupstream.ManagementKeyConfig{{
				ID: 11, Name: "key-a", Secret: "sk-up-a", Status: "active", GroupID: &g7,
				ExpiresAt: keyExpiry.Format(time.RFC3339),
			}},
		}
		env := newMgmtEnv(t, cfg)
		site := env.sub2apiSite("site-expiry")
		account := env.createAccount(site.ID, "acc", "access-1")
		token := env.createToken(account.ID, "local-a", "sk-up-a")

		result, err := env.svc.SyncAccount(context.Background(), account.ID, true)
		if err != nil || !result.OK {
			t.Fatalf("SyncAccount: result=%+v err=%v", result, err)
		}
		if result.BillingConfirmed != 1 || result.BillingFailed != 0 {
			t.Fatalf("billing counts = %d/%d, want 1/0", result.BillingConfirmed, result.BillingFailed)
		}
		settings := env.settings(token.ID)
		if settings.BillingSource != domain.BillingSourceInspection || mgmtRequireRate(t, "effective", settings.EffectiveRate) != 0.8 {
			t.Fatalf("settings = %+v", settings)
		}
		if settings.BillingValidUntil == nil {
			t.Fatal("window missing")
		}
		// 10 分钟到期 < 15m 间隔的 30m TTL：窗口必须被 Key 到期封顶。
		mgmtRequireWithin(t, "capped window", *settings.BillingValidUntil, keyExpiry, time.Minute)
		if settings.BillingValidUntil.After(time.Now().Add(20 * time.Minute)) {
			t.Fatalf("window not capped by key expiry: %v", settings.BillingValidUntil)
		}
	})

	t.Run("expired-key-not-confirmed", func(t *testing.T) {
		t.Parallel()
		g7 := int64(7)
		rate, userRate := 1.0, 0.8
		expired := time.Now().UTC().Add(-time.Minute)
		cfg := &mockupstream.ManagementConfig{
			AccessToken: "access-1", RefreshToken: "refresh-1", UserID: 7, Balance: 10,
			Groups: []mockupstream.ManagementGroupConfig{{
				ID: g7, Name: "vip", Platform: "openai", Status: "active",
				SubscriptionType: "standard", Rate: &rate, UserRate: &userRate,
			}},
			Keys: []mockupstream.ManagementKeyConfig{{
				ID: 11, Name: "key-a", Secret: "sk-up-a", Status: "active", GroupID: &g7,
				ExpiresAt: expired.Format(time.RFC3339),
			}},
		}
		env := newMgmtEnv(t, cfg)
		site := env.sub2apiSite("site-expired")
		account := env.createAccount(site.ID, "acc", "access-1")
		token := env.createToken(account.ID, "local-a", "sk-up-a")

		result, err := env.svc.SyncAccount(context.Background(), account.ID, true)
		if err != nil || !result.OK {
			t.Fatalf("SyncAccount: result=%+v err=%v", result, err)
		}
		if result.BillingConfirmed != 0 || result.BillingFailed != 1 {
			t.Fatalf("billing counts = %d/%d, want 0/1 (expired window is not a confirmation)", result.BillingConfirmed, result.BillingFailed)
		}
		if settings := env.settings(token.ID); settings.BillingValidUntil == nil || settings.BillingValidUntil.After(time.Now()) {
			t.Fatalf("expired key window = %v, want expired", settings.BillingValidUntil)
		}
	})
}

// 核验期间账号代次变化 → ErrBillingInspectionStale，证据不落库；自动核验计失败但不阻断同步。
// 核验期间被操作员锁定为人工 → ErrBillingManual，不覆盖人工配置。
func TestInspectTokenBillingStaleAndManualRace(t *testing.T) {
	t.Parallel()

	bumpEpoch := func(t *testing.T, env *mgmtEnv, accountID int64) {
		t.Helper()
		db, err := sql.Open("sqlite", env.dbPath)
		if err != nil {
			t.Errorf("open second sqlite handle: %v", err)
			return
		}
		defer db.Close()
		if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
			t.Errorf("set busy_timeout: %v", err)
			return
		}
		if _, err := db.Exec(`UPDATE accounts SET management_epoch = management_epoch + 1 WHERE id = ?`, accountID); err != nil {
			t.Errorf("bump management epoch: %v", err)
		}
	}

	t.Run("stale-inspection-not-applied", func(t *testing.T) {
		t.Parallel()
		env := newMgmtEnv(t, baseManagementConfig())
		site := env.sub2apiSite("site-stale")
		account := env.createAccount(site.ID, "acc", "access-1")
		token := env.createToken(account.ID, "local-a", "sk-up-a")
		var once sync.Once
		env.setPre(func(r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/api/v1/keys/11" {
				once.Do(func() { bumpEpoch(t, env, account.ID) })
			}
		})

		_, err := env.svc.InspectTokenBilling(context.Background(), token.ID, 11)
		if !errors.Is(err, persistence.ErrBillingInspectionStale) {
			t.Fatalf("err = %v, want ErrBillingInspectionStale", err)
		}
		settings := env.settings(token.ID)
		if settings.EffectiveRate != nil || settings.BillingSource == domain.BillingSourceInspection {
			t.Fatalf("stale evidence was written: %+v", settings)
		}
	})

	t.Run("stale-inspection-counted-as-billing-failure", func(t *testing.T) {
		t.Parallel()
		env, account := setupSyncedAccount(t, baseManagementConfig())
		var once sync.Once
		env.setPre(func(r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/api/v1/keys/11" {
				once.Do(func() { bumpEpoch(t, env, account.ID) })
			}
		})

		result, err := env.svc.SyncAccount(context.Background(), account.ID, true)
		if err != nil || !result.OK {
			t.Fatalf("stale billing inspection must not fail the sync: result=%+v err=%v", result, err)
		}
		// key 11 balance（核验过期 → 失败）+ key 12 subscription（非 token 计费 → 失败）。
		if result.BillingConfirmed != 0 || result.BillingFailed != 2 {
			t.Fatalf("billing counts = %d/%d, want 0/2", result.BillingConfirmed, result.BillingFailed)
		}
		if state := env.state(account.ID); state.LastError != "" {
			t.Fatalf("stale billing inspection polluted last_error: %q", state.LastError)
		}
	})

	t.Run("manual-locked-during-inspection", func(t *testing.T) {
		t.Parallel()
		env := newMgmtEnv(t, baseManagementConfig())
		site := env.sub2apiSite("site-manual-race")
		account := env.createAccount(site.ID, "acc", "access-1")
		token := env.createToken(account.ID, "local-a", "sk-up-a")
		future := time.Now().Add(2 * time.Hour)
		var once sync.Once
		env.setPre(func(r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/keys/11" {
				return
			}
			once.Do(func() {
				manual := domain.TokenGatewaySettings{
					BillingMode: domain.BillingBalance, BillingSource: domain.BillingSourceManual,
					EffectiveRate: mgmtFloat(1.9), BillingValidUntil: &future, Concurrency: 4,
				}
				if err := env.store.PutTokenSettings(context.Background(), token.ID, manual); err != nil {
					t.Errorf("lock manual settings: %v", err)
				}
			})
		})

		_, err := env.svc.InspectTokenBilling(context.Background(), token.ID, 11)
		if !errors.Is(err, persistence.ErrBillingManual) {
			t.Fatalf("err = %v, want ErrBillingManual", err)
		}
		settings := env.settings(token.ID)
		if settings.BillingSource != domain.BillingSourceManual ||
			mgmtRequireRate(t, "manual effective", settings.EffectiveRate) != 1.9 || settings.Concurrency != 4 {
			t.Fatalf("manual settings overwritten by in-flight inspection: %+v", settings)
		}
	})
}

// Run 每 60 秒 tick、不做隐藏 goroutine，ctx 取消后可退出（不等待首个 tick 的隐藏行为）。
func TestManagementServiceRunStopsOnCancel(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-run")
	env.createAccount(site.ID, "acc", "access-1") // 从未同步：若启动立即执行会触达上游

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		env.svc.Run(ctx)
		close(done)
	}()
	time.Sleep(80 * time.Millisecond)
	if got := env.count("GET /api/v1/auth/me"); got != 0 {
		cancel()
		<-done
		t.Fatalf("Run synced before the first 60s tick: %d auth/me calls", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after context cancellation")
	}
}

// T3 联动（FR-UP-025）：管理会话 401 → Manager 续期并重试一次 → 快照同步成功；
// 新 access/refresh 落库、会话标记 usable。
func TestSyncAccountRefreshesUnauthorizedSession(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-refresh-sync")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	userID := int64(7)
	accountID, err := env.store.CreateSessionAccount(context.Background(), site.ID, "acc",
		"stale-access", "refresh-1", &expiry, &userID, time.Now().UTC())
	if err != nil {
		t.Fatalf("create session account: %v", err)
	}
	env.createToken(accountID, "local-a", "sk-up-a")

	result, err := env.svc.SyncAccount(context.Background(), accountID, false)
	if err != nil || !result.OK {
		t.Fatalf("sync after 401 refresh: result=%+v err=%v", result, err)
	}
	if result.ImportedTokens != 1 {
		t.Fatalf("ImportedTokens = %d, want 1 (key-b)", result.ImportedTokens)
	}
	state := env.state(accountID)
	if state.LastError != "" || state.Snapshot == nil || state.Snapshot.Profile.ID != 7 {
		t.Fatalf("management state = %+v", state)
	}
	session, err := env.store.AccountSession(context.Background(), accountID)
	if err != nil {
		t.Fatalf("account session: %v", err)
	}
	if session.AccessState != "usable" || session.RefreshRecoveryRequired || session.LastRefreshAt == "" {
		t.Fatalf("session lifecycle = %+v", session.SessionLifecycle)
	}
	if session.RefreshToken != "mock-refresh-1" {
		t.Fatalf("refresh token not rotated: %q", session.RefreshToken)
	}
	_, _, access, err := env.store.AccountConnection(context.Background(), accountID)
	if err != nil || access != "mock-access-1" {
		t.Fatalf("stored access = %q err=%v, want rotated token", access, err)
	}
	// 401（首次调用）→ 续期 → 校验身份 → 重试同步，共 3 次 /auth/me。
	if got := env.count("GET /api/v1/auth/me"); got != 3 {
		t.Fatalf("auth/me calls = %d, want 3 (401 + verify + retry)", got)
	}
	if got := env.count("POST /api/v1/auth/refresh"); got != 1 {
		t.Fatalf("refresh calls = %d, want 1", got)
	}
}

// T3 联动（FR-UP-025）：续期结果未知 → 保留 recovery、转重认证；同步失败写
// management_unauthorized 且不写快照、不复用旧 Refresh Token。
func TestSyncAccountRefreshUnknownRequiresReauth(t *testing.T) {
	t.Parallel()
	env := newMgmtEnv(t, baseManagementConfig())
	site := env.sub2apiSite("site-refresh-unknown")
	expiry := time.Now().Add(time.Hour).UnixMilli()
	userID := int64(7)
	accountID, err := env.store.CreateSessionAccount(context.Background(), site.ID, "acc",
		"stale-access", "refresh-1", &expiry, &userID, time.Now().UTC())
	if err != nil {
		t.Fatalf("create session account: %v", err)
	}
	env.cfg.FailPaths = map[string]int{
		"GET /api/v1/auth/me":       401,
		"POST /api/v1/auth/refresh": 500,
	}

	result, err := env.svc.SyncAccount(context.Background(), accountID, false)
	if err == nil || !errors.Is(err, managementauth.ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
	if result.OK || result.Error != "management_sync_failed" {
		t.Fatalf("result = %+v", result)
	}
	state := env.state(accountID)
	if state.LastError != "management_unauthorized" || state.Snapshot != nil {
		t.Fatalf("management state = %+v", state)
	}
	session, err := env.store.AccountSession(context.Background(), accountID)
	if err != nil {
		t.Fatalf("account session: %v", err)
	}
	if !session.RefreshRecoveryRequired || session.AccessState != "rejected" {
		t.Fatalf("session lifecycle = %+v", session.SessionLifecycle)
	}
	if session.LastRefreshAt != "" {
		t.Fatalf("refresh marked as succeeded: %+v", session.SessionLifecycle)
	}
	_, _, access, err := env.store.AccountConnection(context.Background(), accountID)
	if err != nil || access != "stale-access" {
		t.Fatalf("access = %q err=%v, want unchanged stale access", access, err)
	}
}

// 错误分类：固定码集合、禁用/不支持/取消不落库、日志分类不泄漏原文。
func TestSyncFailureClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		resultCode string
		storedCode string
		record     bool
	}{
		{name: "busy", err: ErrSyncBusy, resultCode: "sync_busy"},
		{name: "disabled", err: ErrSyncDisabled, resultCode: "sync_disabled"},
		{name: "unsupported", err: ErrSyncUnsupported, resultCode: "sync_unsupported"},
		{name: "cancelled", err: context.Canceled, resultCode: "cancelled"},
		{name: "timeout", err: context.DeadlineExceeded, resultCode: "management_sync_failed", storedCode: "sync_timeout", record: true},
		{name: "management-changed", err: persistence.ErrManagementChanged, resultCode: "sync_identity_changed", storedCode: "management_changed", record: true},
		{name: "management-identity", err: persistence.ErrManagementIdentity, resultCode: "sync_identity_changed", storedCode: "management_identity", record: true},
		{name: "duplicate-session", err: persistence.ErrSessionAccountDuplicate, resultCode: "sync_identity_changed", storedCode: "management_identity", record: true},
		{name: "unauthorized", err: platform.ErrManagementUnauthorized, resultCode: "management_sync_failed", storedCode: "management_unauthorized", record: true},
		{name: "forbidden", err: platform.ErrManagementForbidden, resultCode: "management_sync_failed", storedCode: "management_unauthorized", record: true},
		{name: "reauth", err: managementauth.ErrReauthRequired, resultCode: "management_sync_failed", storedCode: "management_unauthorized", record: true},
		{name: "refresh-backoff", err: managementauth.ErrRefreshBackoff, resultCode: "management_sync_failed", storedCode: "management_unauthorized", record: true},
		{name: "invalid-response", err: errors.New("Sub2API 管理数据格式不完整或无效"), resultCode: "management_sync_failed", storedCode: "management_invalid_response", record: true},
		{name: "pagination-invalid", err: errors.New("Sub2API 分页元数据无效"), resultCode: "management_sync_failed", storedCode: "management_invalid_response", record: true},
		{name: "unknown", err: errors.New("boom"), resultCode: "management_sync_failed", storedCode: "sync_failed", record: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifySyncFailure(tc.err)
			if got.resultCode != tc.resultCode || got.storedCode != tc.storedCode || got.record != tc.record {
				t.Fatalf("classifySyncFailure(%v) = %+v, want result=%q stored=%q record=%v",
					tc.err, got, tc.resultCode, tc.storedCode, tc.record)
			}
		})
	}
	// 日志分类不输出原始错误文本/凭证（NFR-SEC-010）。
	secret := "sk-secret-value-should-not-leak"
	if got := syncErrorClass(errors.New(secret)); got != "failed" || strings.Contains(got, secret) {
		t.Fatalf("syncErrorClass leaked raw error: %q", got)
	}
	if got := syncErrorClass(platform.ErrManagementUnauthorized); got != "management_unauthorized" {
		t.Fatalf("syncErrorClass = %q", got)
	}
}
