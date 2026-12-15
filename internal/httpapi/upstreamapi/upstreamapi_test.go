package upstreamapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/mockupstream"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
	"modelharbor/internal/upstreamsync"
)

const (
	testManagementSecret = "mgmt-secret-should-never-leak"
	testUpstreamKey      = "sk-upstream-should-never-leak"
)

type apiEnv struct {
	t           *testing.T
	store       *persistence.Store
	vault       *secure.Vault
	mock        *mockupstream.Server
	mux         *http.ServeMux
	dbPath      string
	upstreamURL string
}

// siteURL 返回 mock 上游地址（普通 env 用 mockupstream.Server，hook env 用 httptest.Server）。
func (e *apiEnv) siteURL() string {
	if e.upstreamURL != "" {
		return e.upstreamURL
	}
	return e.mock.URL()
}

func newAPIEnv(t *testing.T, opts mockupstream.Options) *apiEnv {
	t.Helper()
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	vault, err := secure.Open(dir)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	// M4：持久层内的凭证加密/解密/常量时间比对（会话、导入、轮换）依赖主密钥注入。
	store.SetVault(vault)
	mock := mockupstream.New(opts)
	t.Cleanup(func() {
		mock.Close()
		_ = store.Close()
	})
	clock := bizclock.New(time.UTC)
	adapter := platform.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := &upstreamsync.Service{
		Store: store, Vault: vault, Clock: clock, Adapter: adapter, Logger: logger,
	}
	// M4：会话托管与管理快照同步共享同一 Manager（每账号互斥同时覆盖续期与同步）。
	auth := managementauth.New(store, clock, logger)
	mgmt := upstreamsync.NewManagementService(store, clock, auth, logger, nil, svc.DiscoverToken)
	mux := http.NewServeMux()
	Mount(mux, Deps{
		Store: store, Vault: vault, Clock: clock, Adapter: adapter, Sync: svc,
		Auth: auth, Management: mgmt, Logger: logger,
	})
	return &apiEnv{t: t, store: store, vault: vault, mock: mock, mux: mux, dbPath: filepath.Join(dir, "test.db"), upstreamURL: mock.URL()}
}

func (e *apiEnv) do(method, path string, body any) (int, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func decodeMap(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return payload
}

func nestedID(t *testing.T, body []byte, key string) int64 {
	t.Helper()
	payload := decodeMap(t, body)
	nested, ok := payload[key].(map[string]any)
	if !ok {
		t.Fatalf("response missing %q object: %s", key, body)
	}
	id, ok := nested["id"].(float64)
	if !ok {
		t.Fatalf("response %q missing id: %s", key, body)
	}
	return int64(id)
}

func assertNoSecret(t *testing.T, body []byte, where string) {
	t.Helper()
	text := string(body)
	for _, secret := range []string{testManagementSecret, testUpstreamKey} {
		if strings.Contains(text, secret) {
			t.Fatalf("%s leaked credential %q in response: %s", where, secret, text)
		}
	}
}

// 全链路：建站 → 建号（凭证加密）→ 建 Key → mock 上游目录刷新 → 目录/探测目标 → 计费设置。
// 断言凭证不出现在任何管理响应中（FR-UP-021）。
func TestUpstreamLifecycle(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{
		Models:     []string{"m1", "m2"},
		RequireKey: testUpstreamKey,
	})

	// 建站（FR-UP-001）
	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name":     "site-1",
		"platform": "sub2api",
		"baseUrl":  env.mock.URL(),
		"options":  map[string]any{"customHeaders": map[string]string{"X-Trace": "1"}},
	})
	if status != http.StatusCreated {
		t.Fatalf("create site status = %d body=%s", status, body)
	}
	assertNoSecret(t, body, "create site")
	siteID := nestedID(t, body, "site")

	// 站点列表带 no-store（NFR-SEC-005）
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/sites", nil)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list sites status = %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}

	// 建号：管理凭证加密存储，响应不出现明文（FR-UP-021）
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "account-1", "credential": testManagementSecret,
	})
	if status != http.StatusCreated {
		t.Fatalf("create account status = %d body=%s", status, body)
	}
	assertNoSecret(t, body, "create account")
	accountID := nestedID(t, body, "account")

	account, err := env.store.GetAccount(context.Background(), accountID)
	if err != nil {
		t.Fatalf("get account: %v", err)
	}
	if account.Credential == "" || account.Credential == testManagementSecret {
		t.Fatalf("account credential not encrypted: %q", account.Credential)
	}
	plain, err := env.vault.Decrypt(account.Credential)
	if err != nil || plain != testManagementSecret {
		t.Fatalf("decrypt account credential = %q, %v", plain, err)
	}

	// 建 Key：密钥加密存储（FR-UP-026）
	status, body = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "key-1", "credential": testUpstreamKey,
	})
	if status != http.StatusCreated {
		t.Fatalf("create token status = %d body=%s", status, body)
	}
	assertNoSecret(t, body, "create token")
	tokenID := nestedID(t, body, "token")

	// /secret 是唯一允许返回明文的地方（FR-UP-027）
	status, body = env.do(http.MethodGet, "/api/v1/admin/tokens/"+itoa(tokenID)+"/secret", nil)
	if status != http.StatusOK || !strings.Contains(string(body), testUpstreamKey) {
		t.Fatalf("secret status=%d body=%s", status, body)
	}

	// 刷新目录（FR-UP-028）：mock 上游 GET /v1/models
	status, body = env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/models", nil)
	if status != http.StatusOK {
		t.Fatalf("refresh models status = %d body=%s", status, body)
	}
	models := decodeMap(t, body)["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("models = %#v", models)
	}
	assertNoSecret(t, body, "refresh models")
	if last := env.mock.LastRequest(); last.Path != "/v1/models" || last.Authorization != "Bearer "+testUpstreamKey {
		t.Fatalf("upstream request = %#v", last)
	}

	// 本地目录读取（不联网）
	status, body = env.do(http.MethodGet, "/api/v1/admin/tokens/"+itoa(tokenID)+"/models", nil)
	if status != http.StatusOK {
		t.Fatalf("list models status = %d body=%s", status, body)
	}
	assertNoSecret(t, body, "list models")

	// 探测目标：2 模型 × 3 默认协议（FR-UP-030）
	status, body = env.do(http.MethodGet, "/api/v1/admin/tokens/"+itoa(tokenID)+"/probe-targets", nil)
	if status != http.StatusOK {
		t.Fatalf("probe targets status = %d body=%s", status, body)
	}
	targetPayload := decodeMap(t, body)
	if got := targetPayload["total"].(float64); got != 2 {
		t.Fatalf("probe targets total = %v", got)
	}
	protocols := targetPayload["protocols"].([]any)
	if len(protocols) != 3 {
		t.Fatalf("protocols = %#v", protocols)
	}

	// 手动禁用 + 刷新后仍禁用（FR-UP-029）
	status, body = env.do(http.MethodPatch, "/api/v1/admin/tokens/"+itoa(tokenID)+"/models", map[string]any{
		"names": []string{"m2"}, "enabled": false,
	})
	if status != http.StatusOK {
		t.Fatalf("patch models status = %d body=%s", status, body)
	}
	status, body = env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/models", nil)
	if status != http.StatusOK {
		t.Fatalf("refresh after disable status = %d body=%s", status, body)
	}
	status, body = env.do(http.MethodGet, "/api/v1/admin/tokens/"+itoa(tokenID)+"/models", nil)
	if status != http.StatusOK {
		t.Fatalf("list models status = %d", status)
	}
	for _, raw := range decodeMap(t, body)["models"].([]any) {
		model := raw.(map[string]any)
		if model["name"] == "m2" && model["enabled"] == true {
			t.Fatalf("manual disable overwritten: %#v", model)
		}
	}

	// 计费与并发（FR-UP-031）
	status, body = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", map[string]any{
		"billingMode":       "balance",
		"concurrency":       2,
		"rpmLimit":          0,
		"manualRate":        1.5,
		"billingValidUntil": "2027-01-01T00:00:00Z",
	})
	if status != http.StatusOK {
		t.Fatalf("put gateway status = %d body=%s", status, body)
	}
	status, body = env.do(http.MethodGet, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", nil)
	if status != http.StatusOK {
		t.Fatalf("get gateway status = %d body=%s", status, body)
	}
	settings := decodeMap(t, body)
	if settings["billingMode"] != "balance" || settings["concurrency"].(float64) != 2 {
		t.Fatalf("gateway settings = %#v", settings)
	}

	// 非法计费模式 → 400 invalid_gateway_settings
	status, body = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", map[string]any{
		"billingMode": "free",
	})
	if status != http.StatusBadRequest || errorCode(t, body) != domain.CodeInvalidGatewaySettings {
		t.Fatalf("invalid gateway status=%d body=%s", status, body)
	}
}

// FR-UP-003 / MH-SPEC-10 §5：有账号时改根地址 → 409 site_address_bound；平台不可改。
func TestSiteAddressBoundAndPlatformImmutable(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{Models: []string{"m1"}})

	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-bound", "platform": "sub2api", "baseUrl": env.mock.URL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	siteID := nestedID(t, body, "site")
	if status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "acc",
	}); status != http.StatusCreated {
		t.Fatalf("create account: %d %s", status, body)
	}

	status, body = env.do(http.MethodPut, "/api/v1/admin/sites/"+itoa(siteID), map[string]any{
		"name": "site-bound", "baseUrl": "https://new.example.com",
	})
	if status != http.StatusConflict || errorCode(t, body) != domain.CodeSiteAddressBound {
		t.Fatalf("address change status=%d body=%s", status, body)
	}

	status, body = env.do(http.MethodPut, "/api/v1/admin/sites/"+itoa(siteID), map[string]any{
		"name": "site-bound", "baseUrl": env.mock.URL(), "platform": "new-api",
	})
	if status != http.StatusBadRequest || errorCode(t, body) != domain.CodePlatformImmutable {
		t.Fatalf("platform change status=%d body=%s", status, body)
	}

	// PATCH 只改启停，不触发地址校验（FR-UP-004）
	status, body = env.do(http.MethodPatch, "/api/v1/admin/sites/"+itoa(siteID), map[string]any{"enabled": false})
	if status != http.StatusOK {
		t.Fatalf("patch site status=%d body=%s", status, body)
	}
	if site := decodeMap(t, body)["site"].(map[string]any); site["enabled"] != false {
		t.Fatalf("site not disabled: %#v", site)
	}

	// 新站点无账号时允许改根地址
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-free", "platform": "new-api", "baseUrl": "https://a.example.com",
	})
	if status != http.StatusCreated {
		t.Fatalf("create free site: %d %s", status, body)
	}
	freeID := nestedID(t, body, "site")
	status, body = env.do(http.MethodPut, "/api/v1/admin/sites/"+itoa(freeID), map[string]any{
		"name": "site-free", "baseUrl": "https://b.example.com",
	})
	if status != http.StatusOK {
		t.Fatalf("free site address change status=%d body=%s", status, body)
	}
}

// 同归属重名 → 409 duplicate_record（站点/账号/Key 三层）。
func TestDuplicateNames(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{Models: []string{"m1"}})

	if status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "dup-site", "platform": "sub2api", "baseUrl": env.mock.URL(),
	}); status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "dup-site", "platform": "sub2api", "baseUrl": env.mock.URL(),
	})
	if status != http.StatusConflict || errorCode(t, body) != domain.CodeDuplicateRecord {
		t.Fatalf("duplicate site status=%d body=%s", status, body)
	}

	siteID := int64(1)
	if sites, err := env.store.ListSites(context.Background()); err == nil && len(sites) == 1 {
		siteID = sites[0].ID
	}
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{"name": "dup-account"})
	if status != http.StatusCreated {
		t.Fatalf("create account: %d %s", status, body)
	}
	accountID := nestedID(t, body, "account")
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{"name": "dup-account"})
	if status != http.StatusConflict || errorCode(t, body) != domain.CodeDuplicateRecord {
		t.Fatalf("duplicate account status=%d body=%s", status, body)
	}

	status, body = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "dup-key", "credential": testUpstreamKey,
	})
	if status != http.StatusCreated {
		t.Fatalf("create token: %d %s", status, body)
	}
	status, body = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "dup-key", "credential": testUpstreamKey,
	})
	if status != http.StatusConflict || errorCode(t, body) != domain.CodeDuplicateRecord {
		t.Fatalf("duplicate token status=%d body=%s", status, body)
	}
}

// FR-UP-037：被路由渠道引用的 Key 删除 → 409 token_in_use；解除引用后删除成功。
func TestTokenInUse(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{Models: []string{"m1"}})
	ctx := context.Background()

	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-in-use", "platform": "sub2api", "baseUrl": env.mock.URL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	siteID := nestedID(t, body, "site")
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{"name": "acc"})
	if status != http.StatusCreated {
		t.Fatalf("create account: %d %s", status, body)
	}
	accountID := nestedID(t, body, "account")
	status, body = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "key", "credential": testUpstreamKey,
	})
	if status != http.StatusCreated {
		t.Fatalf("create token: %d %s", status, body)
	}
	tokenID := nestedID(t, body, "token")

	route, err := env.store.CreateRoute(ctx, "route-1", domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	channelID, err := env.store.UpsertChannel(ctx, route.ID, tokenID, "m1", 0)
	if err != nil {
		t.Fatalf("upsert channel: %v", err)
	}

	status, body = env.do(http.MethodDelete, "/api/v1/admin/tokens/"+itoa(tokenID), nil)
	if status != http.StatusConflict || errorCode(t, body) != codeTokenInUse {
		t.Fatalf("delete token in use status=%d body=%s", status, body)
	}

	if err := env.store.DeleteChannel(ctx, channelID); err != nil {
		t.Fatalf("delete channel: %v", err)
	}
	if status, body = env.do(http.MethodDelete, "/api/v1/admin/tokens/"+itoa(tokenID), nil); status != http.StatusNoContent {
		t.Fatalf("delete token status=%d body=%s", status, body)
	}
}

// 目录刷新失败 → 502 upstream_models_failed 且保留旧目录（FR-UP-028 / MH-SPEC-10 §5）。
func TestRefreshFailureReturns502AndKeepsCatalog(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{Models: []string{"m1", "m2"}})
	ctx := context.Background()

	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-fail", "platform": "sub2api", "baseUrl": env.mock.URL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	siteID := nestedID(t, body, "site")
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{"name": "acc"})
	if status != http.StatusCreated {
		t.Fatalf("create account: %d %s", status, body)
	}
	accountID := nestedID(t, body, "account")
	status, body = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "key", "credential": testUpstreamKey,
	})
	if status != http.StatusCreated {
		t.Fatalf("create token: %d %s", status, body)
	}
	tokenID := nestedID(t, body, "token")

	if status, body = env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/models", nil); status != http.StatusOK {
		t.Fatalf("first refresh status=%d body=%s", status, body)
	}
	env.mock.Close()

	status, body = env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/models", nil)
	if status != http.StatusBadGateway || errorCode(t, body) != domain.CodeUpstreamModelsFailed {
		t.Fatalf("refresh failure status=%d body=%s", status, body)
	}
	models, err := env.store.ListTokenModels(ctx, tokenID)
	if err != nil || len(models) != 2 {
		t.Fatalf("old catalog not preserved: %d, %v", len(models), err)
	}
}

// FR-UP-002：探测端点返回 unknown + 原因，不阻止手工选平台；非法地址 400。
func TestDetectPlatformEndpoint(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{Models: []string{"m1"}})

	status, body := env.do(http.MethodPost, "/api/v1/admin/sites/detect", map[string]any{"baseUrl": env.mock.URL()})
	if status != http.StatusOK {
		t.Fatalf("detect status=%d body=%s", status, body)
	}
	result := decodeMap(t, body)
	if result["platform"] != "unknown" {
		t.Fatalf("detect result = %#v", result)
	}
	if reasons, ok := result["reasons"].([]any); !ok || len(reasons) == 0 {
		t.Fatalf("detect reasons = %#v", result)
	}

	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/detect", map[string]any{"baseUrl": "ftp://bad"})
	if status != http.StatusBadRequest || errorCode(t, body) != domain.CodeInvalidURL {
		t.Fatalf("invalid url status=%d body=%s", status, body)
	}
}

// 同步端点：逐 Key 结果、单失败不中断；sync-jobs 返回真实刷新游标（FR-UP-020）。
func TestSyncEndpoints(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{Models: []string{"m1"}})

	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-sync", "platform": "sub2api", "baseUrl": env.mock.URL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	siteID := nestedID(t, body, "site")
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{"name": "acc"})
	if status != http.StatusCreated {
		t.Fatalf("create account: %d %s", status, body)
	}
	accountID := nestedID(t, body, "account")
	status, body = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "key", "credential": testUpstreamKey,
	})
	if status != http.StatusCreated {
		t.Fatalf("create token: %d %s", status, body)
	}

	for _, path := range []string{
		"/api/v1/admin/accounts/" + itoa(accountID) + "/sync",
		"/api/v1/admin/sites/" + itoa(siteID) + "/sync",
		"/api/v1/admin/sync",
	} {
		status, body = env.do(http.MethodPost, path, nil)
		if status != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, status, body)
		}
		payload := decodeMap(t, body)
		if payload["total"].(float64) < 1 {
			t.Fatalf("%s results = %#v", path, payload)
		}
	}

	status, body = env.do(http.MethodGet, "/api/v1/admin/sync-jobs", nil)
	if status != http.StatusOK {
		t.Fatalf("sync-jobs status=%d body=%s", status, body)
	}
	if total := decodeMap(t, body)["total"].(float64); total < 1 {
		t.Fatalf("sync-jobs = %s", body)
	}
}

// 账号更新：改名重名 409、换凭证后旧密文被替换且响应不泄漏。
func TestAccountUpdate(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{Models: []string{"m1"}})

	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-update", "platform": "sub2api", "baseUrl": env.mock.URL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	siteID := nestedID(t, body, "site")
	token := func(name string) int64 {
		status, body := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
			"name": name, "credential": testManagementSecret,
		})
		if status != http.StatusCreated {
			t.Fatalf("create account %s: %d %s", name, status, body)
		}
		return nestedID(t, body, "account")
	}
	accA := token("acc-a")
	accB := token("acc-b")

	status, body = env.do(http.MethodPatch, "/api/v1/admin/accounts/"+itoa(accB), map[string]any{"name": "acc-a"})
	if status != http.StatusConflict || errorCode(t, body) != domain.CodeDuplicateRecord {
		t.Fatalf("rename duplicate status=%d body=%s", status, body)
	}

	status, body = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accA), map[string]any{
		"name": "acc-a", "credential": "rotated-management-secret",
	})
	if status != http.StatusOK {
		t.Fatalf("update account status=%d body=%s", status, body)
	}
	if strings.Contains(string(body), "rotated-management-secret") {
		t.Fatalf("updated credential leaked: %s", body)
	}
	account, err := env.store.GetAccount(context.Background(), accA)
	if err != nil {
		t.Fatalf("get account: %v", err)
	}
	plain, err := env.vault.Decrypt(account.Credential)
	if err != nil || plain != "rotated-management-secret" {
		t.Fatalf("credential not rotated: %q %v", plain, err)
	}
}

// MH-SPEC-10 §7：PUT 接受 GET 对象原样回传（只读字段忽略）。
func TestPutAcceptsReadOnlyEcho(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{Models: []string{"m1"}})

	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-echo", "platform": "sub2api", "baseUrl": env.mock.URL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	siteID := nestedID(t, body, "site")
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "acc", "credential": testManagementSecret,
	})
	if status != http.StatusCreated {
		t.Fatalf("create account: %d %s", status, body)
	}
	accountID := nestedID(t, body, "account")
	status, body = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "key", "credential": testUpstreamKey,
	})
	if status != http.StatusCreated {
		t.Fatalf("create token: %d %s", status, body)
	}
	tokenID := nestedID(t, body, "token")

	// GET 对象原样 PUT 回去
	_, body = env.do(http.MethodGet, "/api/v1/admin/sites", nil)
	siteObject := decodeMap(t, body)["sites"].([]any)[0]
	status, body = env.do(http.MethodPut, "/api/v1/admin/sites/"+itoa(siteID), siteObject)
	if status != http.StatusOK {
		t.Fatalf("site echo PUT status=%d body=%s", status, body)
	}

	_, body = env.do(http.MethodGet, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", nil)
	accountObject := decodeMap(t, body)["accounts"].([]any)[0]
	status, body = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID), accountObject)
	if status != http.StatusOK {
		t.Fatalf("account echo PUT status=%d body=%s", status, body)
	}
	assertNoSecret(t, body, "account echo PUT")

	_, body = env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", nil)
	tokenObject := decodeMap(t, body)["tokens"].([]any)[0]
	status, body = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), tokenObject)
	if status != http.StatusOK {
		t.Fatalf("token echo PUT status=%d body=%s", status, body)
	}
	assertNoSecret(t, body, "token echo PUT")
}

func itoa(id int64) string {
	return strconv.FormatInt(id, 10)
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	payload := decodeMap(t, body)
	envelope, ok := payload["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error envelope: %s", body)
	}
	code, _ := envelope["code"].(string)
	return code
}
