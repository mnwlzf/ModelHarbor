package upstreamapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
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
	"modelharbor/internal/upstreamsync"
)

// 写回 / 删除 / 核验 / 同步 / sync-jobs / 单账号读取 的测试（docs/plan-m4.md §7）。
// 需要注入上游故障或请求前钩子时，用 newHookedEnv 包装 mockupstream.NewHandler。

// newHookedEnv 建一个以自定义 httptest.Server 为上游的 env（可包装请求钩子/故障注入）。
func newHookedEnv(t *testing.T, opts mockupstream.Options, wrap func(http.Handler) http.Handler) *apiEnv {
	t.Helper()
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
	upstreamHandler := mockupstream.NewHandler(opts)
	if wrap != nil {
		upstreamHandler = wrap(upstreamHandler)
	}
	srv := httptest.NewServer(upstreamHandler)
	t.Cleanup(func() {
		srv.Close()
		_ = store.Close()
	})
	clock := bizclock.New(time.UTC)
	adapter := platform.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := &upstreamsync.Service{Store: store, Vault: vault, Clock: clock, Adapter: adapter, Logger: logger}
	auth := managementauth.New(store, clock, logger)
	mgmt := upstreamsync.NewManagementService(store, clock, auth, logger, nil, svc.DiscoverToken)
	mux := http.NewServeMux()
	Mount(mux, Deps{
		Store: store, Vault: vault, Clock: clock, Adapter: adapter, Sync: svc,
		Auth: auth, Management: mgmt, Logger: logger,
	})
	return &apiEnv{t: t, store: store, vault: vault, mux: mux, dbPath: dbPath, upstreamURL: srv.URL}
}

// doHeaders 发请求并返回状态码/响应体/响应头（用于断言 no-store）。
func (e *apiEnv) doHeaders(method, path string, body any) (int, []byte, http.Header) {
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
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

// bumpAccountEpoch 通过第二个 SQLite 连接直接把账号代次 +1（模拟核验期间凭证换绑）。
func bumpAccountEpoch(t *testing.T, dbPath string, accountID int64) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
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

// ----------------------------- 写回 -----------------------------

func TestTokenWritebackAndEcho(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, f64(0), ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})
	tokenID := tokenIDByUpstream(t, env, accountID, 101)

	// GET /tokens/{id}：返回对象（含富化字段），可直接原样回显 PUT。
	status, raw := env.do(http.MethodGet, "/api/v1/admin/tokens/"+itoa(tokenID), nil)
	if status != http.StatusOK {
		t.Fatalf("get token status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "get token", testMgmtAccess, testMgmtKey)
	tokenView := decodeMap(t, raw)
	if tokenView["upstreamId"].(float64) != 101 || tokenView["upstreamStatus"] != "active" ||
		tokenView["groupName"] != "g-standard" || tokenView["name"] != "key-a" {
		t.Fatalf("token view = %#v", tokenView)
	}

	// 回显 PUT（GET 对象原样回传）：不得触发上游写（用 PUT /keys/101 失败注入证明）。
	cfg.FailPaths = map[string]int{"PUT /api/v1/keys/101": http.StatusInternalServerError}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), tokenView)
	if status != http.StatusOK {
		t.Fatalf("echo token PUT status=%d body=%s", status, raw)
	}
	if synced, ok := decodeMap(t, raw)["upstreamSynced"].(bool); !ok || !synced {
		t.Fatalf("echo token PUT upstreamSynced = %#v", decodeMap(t, raw)["upstreamSynced"])
	}
	cfg.FailPaths = nil
	if cfg.Keys[0].Name != "key-a" || (cfg.Keys[0].Quota != nil && *cfg.Keys[0].Quota != 0) {
		t.Fatalf("echo PUT changed upstream key: %+v", cfg.Keys[0])
	}

	// 写回配额 + 到期（改名未变）：上游生效，本地快照尽力刷新，返回 upstreamSynced=true。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{
		"name": "key-a", "quota": 5.0, "expiresAt": "2030-01-01T00:00:00Z",
	})
	if status != http.StatusOK {
		t.Fatalf("quota writeback status=%d body=%s", status, raw)
	}
	if synced, _ := decodeMap(t, raw)["upstreamSynced"].(bool); !synced {
		t.Fatalf("quota writeback upstreamSynced = %s", raw)
	}
	assertNoLeak(t, raw, "quota writeback", testMgmtAccess, testMgmtKey)
	if cfg.Keys[0].Quota == nil || *cfg.Keys[0].Quota != 5 || cfg.Keys[0].ExpiresAt != "2030-01-01T00:00:00Z" {
		t.Fatalf("upstream key after quota writeback = %+v", cfg.Keys[0])
	}
	// 写回后快照已刷新：GET management 的 Key 配额/到期与上游一致，本地列表富化同步。
	state, err := env.store.ManagementState(t.Context(), accountID)
	if err != nil || state.Snapshot == nil {
		t.Fatalf("management state after writeback: %+v err=%v", state, err)
	}
	key := state.Snapshot.KeyByUpstreamID(101)
	if key == nil || key.Quota == nil || *key.Quota != 5 || key.ExpiresAt != "2030-01-01T00:00:00Z" {
		t.Fatalf("snapshot key after writeback = %+v", key)
	}
	tokens := tokensOf(t, env, accountID)
	if len(tokens) != 1 || tokens[0]["quota"].(float64) != 5 || tokens[0]["upstreamExpiresAt"] != "2030-01-01T00:00:00Z" {
		t.Fatalf("tokens after writeback = %#v", tokens)
	}

	// 改名：上游生效，本地名称与快照同步更新。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{"name": "renamed-key"})
	if status != http.StatusOK {
		t.Fatalf("rename status=%d body=%s", status, raw)
	}
	if cfg.Keys[0].Name != "renamed-key" {
		t.Fatalf("upstream key name = %q", cfg.Keys[0].Name)
	}
	tokens = tokensOf(t, env, accountID)
	if tokens[0]["name"] != "renamed-key" {
		t.Fatalf("local name after rename = %#v", tokens[0]["name"])
	}
	state, _ = env.store.ManagementState(t.Context(), accountID)
	if key := state.Snapshot.KeyByUpstreamID(101); key == nil || key.Name != "renamed-key" {
		t.Fatalf("snapshot name after rename = %+v", key)
	}

	// 启停写回：PATCH {enabled:false} → 上游 inactive；再启用 → active。
	status, raw = env.do(http.MethodPatch, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{"enabled": false})
	if status != http.StatusOK || cfg.Keys[0].Status != "inactive" {
		t.Fatalf("disable writeback status=%d body=%s upstream=%+v", status, raw, cfg.Keys[0])
	}
	tokens = tokensOf(t, env, accountID)
	if tokens[0]["enabled"] != false || tokens[0]["upstreamStatus"] != "inactive" {
		t.Fatalf("local after disable = %#v", tokens[0])
	}
	status, raw = env.do(http.MethodPatch, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{"enabled": true})
	if status != http.StatusOK || cfg.Keys[0].Status != "active" {
		t.Fatalf("enable writeback status=%d body=%s upstream=%+v", status, raw, cfg.Keys[0])
	}

	// 清空到期时间（expiresAt=""）→ 上游清除；本地快照同步为空。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{
		"name": "renamed-key", "expiresAt": "",
	})
	if status != http.StatusOK || cfg.Keys[0].ExpiresAt != "" {
		t.Fatalf("clear expiry status=%d body=%s upstream=%+v", status, raw, cfg.Keys[0])
	}
	state, _ = env.store.ManagementState(t.Context(), accountID)
	if key := state.Snapshot.KeyByUpstreamID(101); key == nil || key.ExpiresAt != "" {
		t.Fatalf("snapshot expiresAt after clear = %+v", key)
	}

	// 已绑定 Key 改密钥 → 400 invalid_token_edit（不触达上游）。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{
		"name": "renamed-key", "credential": "sk-other",
	})
	if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeInvalidTokenEdit {
		t.Fatalf("bound credential edit status=%d body=%s", status, raw)
	}

	// 上游 404 → 404 upstream_key_gone（身份校验时 Key 已不存在）。
	cfg.FailPaths = map[string]int{"GET /api/v1/keys/101": http.StatusNotFound}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{"name": "gone-name"})
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeUpstreamKeyGone {
		t.Fatalf("upstream gone status=%d body=%s", status, raw)
	}
	cfg.FailPaths = nil

	// 上游 403 → 409 upstream_forbidden。
	cfg.FailPaths = map[string]int{"GET /api/v1/keys/101": http.StatusForbidden}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{"name": "forbidden-name"})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeUpstreamForbidden {
		t.Fatalf("upstream forbidden status=%d body=%s", status, raw)
	}
	cfg.FailPaths = nil

	// 上游 500 → 502 upstream_write_failed；本地名称不变（先写上游）。
	cfg.FailPaths = map[string]int{"PUT /api/v1/keys/101": http.StatusInternalServerError}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{"name": "should-not-apply"})
	if status != http.StatusBadGateway || errorCode(t, raw) != domain.CodeUpstreamWriteFailed {
		t.Fatalf("upstream write failure status=%d body=%s", status, raw)
	}
	cfg.FailPaths = nil
	tokens = tokensOf(t, env, accountID)
	if tokens[0]["name"] != "renamed-key" {
		t.Fatalf("local name changed on failed upstream write: %#v", tokens[0])
	}

	// 仅改名 + 会话不可用（账号停用）→ 本地生效、upstreamSynced=false。
	if err := env.store.SetAccountEnabled(t.Context(), accountID, false); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{"name": "local-rename"})
	if status != http.StatusOK {
		t.Fatalf("local rename fallback status=%d body=%s", status, raw)
	}
	if synced, ok := decodeMap(t, raw)["upstreamSynced"].(bool); !ok || synced {
		t.Fatalf("local rename upstreamSynced = %s", raw)
	}
	if cfg.Keys[0].Name != "renamed-key" {
		t.Fatalf("local rename must not write upstream: %q", cfg.Keys[0].Name)
	}
	tokens = tokensOf(t, env, accountID)
	if tokens[0]["name"] != "local-rename" {
		t.Fatalf("local name after fallback = %#v", tokens[0]["name"])
	}
	// 带启停变更而会话不可用 → 409 management_session_required（不是仅改名）。
	status, raw = env.do(http.MethodPatch, "/api/v1/admin/tokens/"+itoa(tokenID), map[string]any{"enabled": false})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeManagementSessionRequired {
		t.Fatalf("status writeback with disabled account status=%d body=%s", status, raw)
	}
	if err := env.store.SetAccountEnabled(t.Context(), accountID, true); err != nil {
		t.Fatalf("re-enable account: %v", err)
	}

	// 未绑定 Key：改名仅本地（upstreamSynced=false）；quota/到期 → 409 upstream_sync_required；
	// 密钥可本地替换（明文只在 /secret 返回）。先验证 credential 为空 → 400 invalid_account_token。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{"name": "empty-key"})
	if status != http.StatusBadRequest || errorCode(t, raw) != codeInvalidAccountToken {
		t.Fatalf("create token without credential status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "manual-key", "credential": "sk-manual-key",
	})
	if status != http.StatusCreated {
		t.Fatalf("create manual token status=%d body=%s", status, raw)
	}
	manualID := nestedID(t, raw, "token")
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(manualID), map[string]any{"name": "manual-key", "quota": 5.0})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeUpstreamSyncRequired {
		t.Fatalf("unbound quota status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(manualID), map[string]any{"name": "manual-key", "expiresAt": "2030-01-01T00:00:00Z"})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeUpstreamSyncRequired {
		t.Fatalf("unbound expiresAt status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(manualID), map[string]any{"name": "manual-renamed"})
	if status != http.StatusOK {
		t.Fatalf("unbound rename status=%d body=%s", status, raw)
	}
	if synced, ok := decodeMap(t, raw)["upstreamSynced"].(bool); !ok || synced {
		t.Fatalf("unbound rename upstreamSynced = %s", raw)
	}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(manualID), map[string]any{"credential": "sk-manual-new"})
	if status != http.StatusOK {
		t.Fatalf("unbound credential status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "unbound credential update", "sk-manual-new", "sk-manual-key")
	status, raw = env.do(http.MethodGet, "/api/v1/admin/tokens/"+itoa(manualID)+"/secret", nil)
	if status != http.StatusOK || !strings.Contains(string(raw), "sk-manual-new") {
		t.Fatalf("secret after credential update status=%d body=%s", status, raw)
	}

	// 参数校验：quota 非法/expiresAt 非法/未知字段/缺名称（各 400）；404。
	for name, tc := range map[string]struct {
		body map[string]any
		code string
	}{
		"negative quota": {map[string]any{"name": "manual-renamed", "quota": -1.0}, domain.CodeInvalidTokenEdit},
		"bad expiry":     {map[string]any{"name": "manual-renamed", "expiresAt": "not-a-time"}, domain.CodeInvalidExpiry},
		"unknown field":  {map[string]any{"name": "manual-renamed", "bogus": 1}, domain.CodeInvalidJSON},
	} {
		status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(manualID), tc.body)
		if status != http.StatusBadRequest || errorCode(t, raw) != tc.code {
			t.Fatalf("%s status=%d body=%s (want %s)", name, status, raw, tc.code)
		}
	}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/999", map[string]any{"name": "x"})
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeTokenNotFound {
		t.Fatalf("missing token update status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodGet, "/api/v1/admin/tokens/999", nil)
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeTokenNotFound {
		t.Fatalf("missing token get status=%d body=%s", status, raw)
	}
}

// ----------------------------- 删除写回 -----------------------------

func TestDeleteTokenWriteback(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""), mgmtKey(102, "key-b", "sk-upstream-b", 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})
	tokenID := tokenIDByUpstream(t, env, accountID, 101)
	ctx := t.Context()

	// 被路由引用 → 409 token_in_use，不触发上游删除。
	route, err := env.store.CreateRoute(ctx, "route-m4", domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	if _, err := env.store.UpsertChannel(ctx, route.ID, tokenID, "m1", 0); err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	status, raw := env.do(http.MethodDelete, "/api/v1/admin/tokens/"+itoa(tokenID), nil)
	if status != http.StatusConflict || errorCode(t, raw) != "token_in_use" {
		t.Fatalf("delete routed status=%d body=%s", status, raw)
	}
	if len(cfg.Keys) != 2 {
		t.Fatalf("upstream key deleted while routed: %+v", cfg.Keys)
	}
	if err := env.store.DeleteRoute(ctx, route.ID); err != nil {
		t.Fatalf("delete route: %v", err)
	}

	// 上游删除失败（500）→ 502 upstream_write_failed；本地 Key 保留。
	cfg.FailPaths = map[string]int{"DELETE /api/v1/keys/101": http.StatusInternalServerError}
	status, raw = env.do(http.MethodDelete, "/api/v1/admin/tokens/"+itoa(tokenID), nil)
	if status != http.StatusBadGateway || errorCode(t, raw) != domain.CodeUpstreamWriteFailed {
		t.Fatalf("delete upstream failure status=%d body=%s", status, raw)
	}
	if _, err := env.store.GetToken(ctx, tokenID); err != nil {
		t.Fatalf("local token removed on failed upstream delete: %v", err)
	}
	cfg.FailPaths = nil

	// 成功：上游 Key 删除、本地记录删除（204）。
	status, raw = env.do(http.MethodDelete, "/api/v1/admin/tokens/"+itoa(tokenID), nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete bound token status=%d body=%s", status, raw)
	}
	for _, key := range cfg.Keys {
		if key.ID == 101 {
			t.Fatalf("upstream key 101 still exists after delete: %+v", cfg.Keys)
		}
	}
	if _, err := env.store.GetToken(ctx, tokenID); !isNotFound(err) {
		t.Fatalf("local token still exists after delete: %v", err)
	}

	// 上游已不存在（404/409 → ErrKeyGone）视为已删：本地仍可删除。
	tokenB := tokenIDByUpstream(t, env, accountID, 102)
	cfg.Keys = nil // 模拟上游 Key 已消失
	status, raw = env.do(http.MethodDelete, "/api/v1/admin/tokens/"+itoa(tokenB), nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete gone upstream token status=%d body=%s", status, raw)
	}

	// 未绑定 Key：直接删本地，不触达上游。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "manual-key", "credential": "sk-manual-delete",
	})
	if status != http.StatusCreated {
		t.Fatalf("create manual token status=%d body=%s", status, raw)
	}
	manualID := nestedID(t, raw, "token")
	status, raw = env.do(http.MethodDelete, "/api/v1/admin/tokens/"+itoa(manualID), nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete unbound token status=%d body=%s", status, raw)
	}
	if len(cfg.Keys) != 0 {
		t.Fatalf("unbound delete touched upstream keys: %+v", cfg.Keys)
	}
	// 404：Key 不存在。
	status, raw = env.do(http.MethodDelete, "/api/v1/admin/tokens/999", nil)
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeTokenNotFound {
		t.Fatalf("delete missing token status=%d body=%s", status, raw)
	}
}

func isNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not found")
}

// ----------------------------- inspect-billing -----------------------------

func TestInspectBillingEndpoint(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})
	tokenID := tokenIDByUpstream(t, env, accountID, 101)

	// 成功：写回 effectiveRate/groupId/groupRate；响应含 windowRate/windowRateSource；不泄漏凭证。
	status, raw := env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/inspect-billing", map[string]any{"upstreamId": 101})
	if status != http.StatusOK {
		t.Fatalf("inspect status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "inspect billing", testMgmtAccess, testMgmtRefresh, testMgmtKey)
	settings := decodeMap(t, raw)
	if settings["effectiveRate"].(float64) != 1.2 || settings["billingSource"] != domain.BillingSourceInspection ||
		settings["groupId"] != "1" || settings["groupRate"].(float64) != 1.0 || settings["billingMode"] != domain.BillingBalance {
		t.Fatalf("inspect settings = %#v", settings)
	}
	if settings["windowRate"].(float64) != 1.2 || settings["windowRateSource"] != domain.RateSourceSnapshot {
		t.Fatalf("inspect windowRate = %#v / %#v", settings["windowRate"], settings["windowRateSource"])
	}

	// upstreamId 非法（<=0 / 与本地绑定不一致 / 缺失）→ 400 invalid_billing。
	for name, body := range map[string]map[string]any{
		"zero":     {"upstreamId": 0},
		"negative": {"upstreamId": -1},
		"mismatch": {"upstreamId": 999},
	} {
		status, raw = env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/inspect-billing", body)
		if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeInvalidBilling {
			t.Fatalf("%s status=%d body=%s", name, status, raw)
		}
	}

	// 人工锁定后核验 → 409 billing_manual_locked，人工设置保留。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", map[string]any{
		"billingMode": "balance", "concurrency": 1, "rpmLimit": 0, "manualRate": 1.0,
	})
	if status != http.StatusOK {
		t.Fatalf("manual gateway put status=%d body=%s", status, raw)
	}
	manualSettings := decodeMap(t, raw)
	if manualSettings["billingSource"] != domain.BillingSourceManual || manualSettings["windowRate"].(float64) != 1.0 ||
		manualSettings["windowRateSource"] != domain.RateSourceManual {
		t.Fatalf("manual gateway = %#v", manualSettings)
	}
	// 人工设置以当前设置为底：保留快照/核验字段（snapshotRate/effectiveRate/group*）。
	if manualSettings["snapshotRate"].(float64) != 1.2 || manualSettings["effectiveRate"].(float64) != 1.2 ||
		manualSettings["groupId"] != "1" {
		t.Fatalf("manual gateway dropped snapshot fields: %#v", manualSettings)
	}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/inspect-billing", map[string]any{"upstreamId": 101})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeBillingManualLocked {
		t.Fatalf("inspect manual status=%d body=%s", status, raw)
	}
	// GET gateway 同样含计算字段且 billingSource 仍 manual。
	gateway := getGateway(t, env, tokenID)
	if gateway["billingSource"] != domain.BillingSourceManual || gateway["windowRate"].(float64) != 1.0 ||
		gateway["windowRateSource"] != domain.RateSourceManual {
		t.Fatalf("gateway after manual put = %#v", gateway)
	}

	// 非 Sub2API → 400 unsupported_billing_inspection（先于 upstreamId/凭证校验）。
	newSiteStatus, newSiteRaw := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-newapi", "platform": "new-api", "baseUrl": "https://newapi.example.com",
	})
	if newSiteStatus != http.StatusCreated {
		t.Fatalf("create new-api site: %d %s", newSiteStatus, newSiteRaw)
	}
	newSiteID := nestedID(t, newSiteRaw, "site")
	newAccStatus, newAccRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(newSiteID)+"/accounts", map[string]any{
		"name": "newapi-acc", "credential": "newapi-cred",
	})
	if newAccStatus != http.StatusCreated {
		t.Fatalf("create new-api account: %d %s", newAccStatus, newAccRaw)
	}
	newAccID := nestedID(t, newAccRaw, "account")
	newTokStatus, newTokRaw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(newAccID)+"/tokens", map[string]any{
		"name": "newapi-key", "credential": "sk-newapi",
	})
	if newTokStatus != http.StatusCreated {
		t.Fatalf("create new-api token: %d %s", newTokStatus, newTokRaw)
	}
	newTokenID := nestedID(t, newTokRaw, "token")
	status, raw = env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(newTokenID)+"/inspect-billing", map[string]any{"upstreamId": 1})
	if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeUnsupportedBillingInspection {
		t.Fatalf("new-api inspect status=%d body=%s", status, raw)
	}

	// 无管理凭证 → 409 management_session_required。
	noCredStatus, noCredRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{"name": "no-cred"})
	if noCredStatus != http.StatusCreated {
		t.Fatalf("create no-cred account: %d %s", noCredStatus, noCredRaw)
	}
	noCredID := nestedID(t, noCredRaw, "account")
	noCredTokStatus, noCredTokRaw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(noCredID)+"/tokens", map[string]any{
		"name": "local-key", "credential": "sk-local",
	})
	if noCredTokStatus != http.StatusCreated {
		t.Fatalf("create local token: %d %s", noCredTokStatus, noCredTokRaw)
	}
	noCredTokenID := nestedID(t, noCredTokRaw, "token")
	status, raw = env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(noCredTokenID)+"/inspect-billing", map[string]any{"upstreamId": 1})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeManagementSessionRequired {
		t.Fatalf("inspect without credential status=%d body=%s", status, raw)
	}

	// 404：Key 不存在。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/tokens/999/inspect-billing", map[string]any{"upstreamId": 1})
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeTokenNotFound {
		t.Fatalf("inspect missing token status=%d body=%s", status, raw)
	}
}

func TestInspectBillingStale(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	var hook func(*http.Request)
	var once sync.Once
	env := newHookedEnv(t, opts, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hook != nil {
				hook(r)
			}
			next.ServeHTTP(w, r)
		})
	})
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})
	tokenID := tokenIDByUpstream(t, env, accountID, 101)

	// 先把计费设置退到快照来源（无 effectiveRate），便于断言失败核验不写回证据。
	base := domain.TokenGatewaySettings{
		BillingMode:   domain.BillingBalance,
		BillingSource: domain.BillingSourceSnapshot,
		SnapshotRate:  f64(1.2),
	}
	if err := env.store.PutTokenSettings(t.Context(), tokenID, base); err != nil {
		t.Fatalf("reset token settings: %v", err)
	}

	// 核验期间账号代次变化（模拟凭证换绑）→ 409 billing_inspection_stale，证据不落库。
	hook = func(r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/keys/101" {
			once.Do(func() { bumpAccountEpoch(t, env.dbPath, accountID) })
		}
	}
	status, raw := env.do(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/inspect-billing", map[string]any{"upstreamId": 101})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeBillingInspectionStale {
		t.Fatalf("stale inspect status=%d body=%s", status, raw)
	}
	settled, err := env.store.GetTokenSettings(t.Context(), tokenID)
	if err != nil {
		t.Fatalf("get token settings: %v", err)
	}
	if settled.BillingSource != domain.BillingSourceSnapshot || settled.EffectiveRate != nil {
		t.Fatalf("stale inspection wrote evidence: %+v", settled)
	}
	account, err := env.store.GetAccount(t.Context(), accountID)
	if err != nil || account.ManagementEpoch != 1 {
		t.Fatalf("epoch = %+v err=%v", account, err)
	}
}

// ----------------------------- 同步响应 / sync-jobs -----------------------------

func TestSyncResponsesAndSnapshotStatus(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(
		mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""),
		mgmtKey(102, "key-b", "sk-upstream-b", 2, nil, ""),
	)
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
		"tokenExpiresAt": time.Now().Add(time.Hour).UnixMilli(),
	})
	tokenA := tokenIDByUpstream(t, env, accountID, 101)
	tokenB := tokenIDByUpstream(t, env, accountID, 102)

	// 上游 Key 停用后同步：快照更新为 inactive，UpstreamStatusReason 给出原因码。
	cfg.Keys[0].Status = "inactive"
	status, raw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/sync", nil)
	if status != http.StatusOK {
		t.Fatalf("sync status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "sync", testMgmtAccess, testMgmtRefresh, testMgmtKey)
	payload := decodeMap(t, raw)
	if int(payload["total"].(float64)) != 2 || int(payload["failed"].(float64)) != 0 {
		t.Fatalf("sync catalog results = %#v", payload)
	}
	if int(payload["accounts"].(float64)) != 1 || int(payload["synced"].(float64)) != 1 {
		t.Fatalf("sync account summary = %#v", payload)
	}
	management := payload["management"].([]any)
	if len(management) != 1 {
		t.Fatalf("sync management = %#v", management)
	}
	item := management[0].(map[string]any)
	if int64(item["accountId"].(float64)) != accountID || item["ok"] != true ||
		int(item["importedTokens"].(float64)) != 0 || item["snapshotSyncedAt"] == "" {
		t.Fatalf("management item = %#v", item)
	}
	if int(item["billingConfirmed"].(float64)) < 1 {
		t.Fatalf("billingConfirmed = %#v", item["billingConfirmed"])
	}

	state, err := env.store.ManagementState(t.Context(), accountID)
	if err != nil || state.Snapshot == nil {
		t.Fatalf("management state after sync: %+v err=%v", state, err)
	}
	if key := state.Snapshot.KeyByUpstreamID(101); key == nil || key.Status != "inactive" {
		t.Fatalf("snapshot key after inactive sync = %+v", key)
	}
	reason, err := env.store.UpstreamStatusReason(t.Context(), tokenA, time.Now().UTC())
	if err != nil || reason != domain.ReasonUpstreamKeyUnavailable {
		t.Fatalf("UpstreamStatusReason = %q err=%v, want %s", reason, err, domain.ReasonUpstreamKeyUnavailable)
	}
	if reason, _ := env.store.UpstreamStatusReason(t.Context(), tokenB, time.Now().UTC()); reason != "" {
		t.Fatalf("active key reason = %q, want empty", reason)
	}

	// ?billing=false：跳过自动核验（计费计数为 0/0）。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/sync?billing=false", nil)
	if status != http.StatusOK {
		t.Fatalf("sync billing=false status=%d body=%s", status, raw)
	}
	item = decodeMap(t, raw)["management"].([]any)[0].(map[string]any)
	if int(item["billingConfirmed"].(float64)) != 0 || int(item["billingFailed"].(float64)) != 0 {
		t.Fatalf("billing=false item = %#v", item)
	}

	// 整站同步 / 全量同步：同一响应结构，管理结果含该账号。
	for _, path := range []string{
		"/api/v1/admin/sites/" + itoa(siteID) + "/sync",
		"/api/v1/admin/sync",
	} {
		status, raw = env.do(http.MethodPost, path, nil)
		if status != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, status, raw)
		}
		body := decodeMap(t, raw)
		if int(body["total"].(float64)) != 2 || len(body["management"].([]any)) != 1 ||
			body["management"].([]any)[0].(map[string]any)["ok"] != true {
			t.Fatalf("%s body = %#v", path, body)
		}
	}

	// 单账号管理同步失败：502 management_sync_failed，保留旧快照并记录 last_error。
	cfg.FailPaths = map[string]int{"GET /api/v1/usage/dashboard/stats": http.StatusInternalServerError}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/sync?billing=false", nil)
	if status != http.StatusBadGateway || errorCode(t, raw) != domain.CodeManagementSyncFailed {
		t.Fatalf("sync failure status=%d body=%s", status, raw)
	}
	state, _ = env.store.ManagementState(t.Context(), accountID)
	if state.Snapshot == nil || state.LastError != "sync_failed" {
		t.Fatalf("snapshot not preserved / lastError wrong: %+v", state)
	}
	cfg.FailPaths = nil

	// 批次单账号失败不中断：200 + management[0].ok=false + 稳定错误码，目录刷新仍执行。
	cfg.FailPaths = map[string]int{"GET /api/v1/usage/dashboard/stats": http.StatusInternalServerError}
	for _, path := range []string{
		"/api/v1/admin/sites/" + itoa(siteID) + "/sync?billing=false",
		"/api/v1/admin/sync?billing=false",
	} {
		status, raw = env.do(http.MethodPost, path, nil)
		if status != http.StatusOK {
			t.Fatalf("%s failing status=%d body=%s", path, status, raw)
		}
		body := decodeMap(t, raw)
		items := body["management"].([]any)
		if len(items) != 1 {
			t.Fatalf("%s management = %#v", path, items)
		}
		failedItem := items[0].(map[string]any)
		if failedItem["ok"] != false || failedItem["error"] != domain.CodeManagementSyncFailed {
			t.Fatalf("%s failed item = %#v", path, failedItem)
		}
		if int(body["total"].(float64)) != 2 || int(body["synced"].(float64)) != 0 || int(body["accounts"].(float64)) != 1 {
			t.Fatalf("%s body = %#v", path, body)
		}
	}
	cfg.FailPaths = nil

	// 续期被拒绝（401 + Refresh 5xx）→ 单账号同步 409 reauth_required。
	cfg.AccessToken = "rotated-away"
	cfg.FailPaths = map[string]int{"POST /api/v1/auth/refresh": http.StatusInternalServerError}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/sync?billing=false", nil)
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeReauthRequired {
		t.Fatalf("sync reauth status=%d body=%s", status, raw)
	}
	cfg.FailPaths = nil
	cfg.AccessToken = testMgmtAccess

	// 无管理凭证 / New API：仅目录刷新（旧行为），management 为空。
	newSiteStatus, newSiteRaw := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-newapi", "platform": "new-api", "baseUrl": "https://newapi.example.com",
	})
	if newSiteStatus != http.StatusCreated {
		t.Fatalf("create new-api site: %d %s", newSiteStatus, newSiteRaw)
	}
	newSiteID := nestedID(t, newSiteRaw, "site")
	newAccStatus, newAccRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(newSiteID)+"/accounts", map[string]any{
		"name": "newapi-acc", "credential": "newapi-cred",
	})
	if newAccStatus != http.StatusCreated {
		t.Fatalf("create new-api account: %d %s", newAccStatus, newAccRaw)
	}
	newAccID := nestedID(t, newAccRaw, "account")
	// New API 站点指向 mock 上游仅用于验证"仅目录刷新"路径（不触达管理面）。
	if _, err := env.store.CreateToken(t.Context(), domain.UpstreamToken{}); err == nil {
		t.Fatal("unexpected empty token creation")
	}
	tokStatus, tokRaw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(newAccID)+"/tokens", map[string]any{
		"name": "newapi-key", "credential": "sk-newapi",
	})
	if tokStatus != http.StatusCreated {
		t.Fatalf("create new-api token: %d %s", tokStatus, tokRaw)
	}
	// New API 站点 baseUrl 无法访问 mock；目录刷新失败也不影响 200 与 management 为空。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(newSiteID)+"/sync", nil)
	if status != http.StatusOK {
		t.Fatalf("new-api site sync status=%d body=%s", status, raw)
	}
	body := decodeMap(t, raw)
	if len(body["management"].([]any)) != 0 || int(body["accounts"].(float64)) != 0 || int(body["synced"].(float64)) != 0 {
		t.Fatalf("new-api sync body = %#v", body)
	}
	// 无管理凭证的 sub2api 账号：单账号同步仅目录刷新，management 为空。
	noCredStatus, noCredRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{"name": "no-cred"})
	if noCredStatus != http.StatusCreated {
		t.Fatalf("create no-cred account: %d %s", noCredStatus, noCredRaw)
	}
	noCredID := nestedID(t, noCredRaw, "account")
	noCredTokStatus, noCredTokRaw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(noCredID)+"/tokens", map[string]any{
		"name": "local-key", "credential": "sk-local",
	})
	if noCredTokStatus != http.StatusCreated {
		t.Fatalf("create local token: %d %s", noCredTokStatus, noCredTokRaw)
	}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(noCredID)+"/sync", nil)
	if status != http.StatusOK {
		t.Fatalf("no-cred account sync status=%d body=%s", status, raw)
	}
	body = decodeMap(t, raw)
	if len(body["management"].([]any)) != 0 || int(body["total"].(float64)) != 1 {
		t.Fatalf("no-cred sync body = %#v", body)
	}
}

func TestSyncJobsManagementAndAccountGets(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})

	// GET /accounts/{id}：含 managementEpoch/hasManagementCredential/siteName。
	status, raw := env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID), nil)
	if status != http.StatusOK {
		t.Fatalf("get account status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "get account", testMgmtAccess, testMgmtRefresh, testMgmtKey)
	account := decodeMap(t, raw)["account"].(map[string]any)
	if account["name"] != "main" || account["siteName"] != "site-mgmt" || account["hasManagementCredential"] != true ||
		account["enabled"] != true {
		t.Fatalf("account = %#v", account)
	}
	status, raw = env.do(http.MethodGet, "/api/v1/admin/accounts/999", nil)
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeAccountNotFound {
		t.Fatalf("missing account status=%d body=%s", status, raw)
	}
	// 列表同样带只读字段（T2 已改 store，handler 直接输出）。
	status, raw = env.do(http.MethodGet, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", nil)
	if status != http.StatusOK {
		t.Fatalf("list accounts status=%d body=%s", status, raw)
	}
	listed := decodeMap(t, raw)["accounts"].([]any)[0].(map[string]any)
	if listed["hasManagementCredential"] != true {
		t.Fatalf("listed account = %#v", listed)
	}

	// sync-jobs：管理行由 state/clock 计算；nextAttemptAt = lastAttemptAt + interval + jitter。
	status, raw = env.do(http.MethodGet, "/api/v1/admin/sync-jobs", nil)
	if status != http.StatusOK {
		t.Fatalf("sync-jobs status=%d body=%s", status, raw)
	}
	jobs := decodeMap(t, raw)
	if jobs["managementTotal"].(float64) != 1 {
		t.Fatalf("sync-jobs managementTotal = %#v", jobs["managementTotal"])
	}
	if _, ok := jobs["jobs"]; !ok {
		t.Fatalf("sync-jobs missing jobs: %#v", jobs)
	}
	job := jobs["management"].([]any)[0].(map[string]any)
	if int64(job["accountId"].(float64)) != accountID || job["name"] != "main" ||
		job["intervalMinutes"].(float64) != 15 || job["lastAttemptAt"] == nil || job["nextAttemptAt"] == nil ||
		job["expiresAt"] == nil || job["syncedAt"] == nil {
		t.Fatalf("management job = %#v", job)
	}
	lastAttempt, lastErr := time.Parse(time.RFC3339Nano, job["lastAttemptAt"].(string))
	nextAttempt, nextErr := time.Parse(time.RFC3339Nano, job["nextAttemptAt"].(string))
	expiresAt, expErr := time.Parse(time.RFC3339Nano, job["expiresAt"].(string))
	syncedAt, syncErr := time.Parse(time.RFC3339Nano, job["syncedAt"].(string))
	if lastErr != nil || nextErr != nil || !nextAttempt.Equal(lastAttempt.Add(15*time.Minute+domain.SyncJitter(accountID))) {
		t.Fatalf("nextAttemptAt = %v (last=%v)", job["nextAttemptAt"], job["lastAttemptAt"])
	}
	if expErr != nil || syncErr != nil || expiresAt.Sub(syncedAt) != 30*time.Minute {
		t.Fatalf("expiresAt = %v (syncedAt=%v)", job["expiresAt"], job["syncedAt"])
	}
	if job["lastError"] != "" {
		t.Fatalf("management job lastError = %#v", job["lastError"])
	}

	// 新建无快照账号（有凭证）→ 出现在 management 行但时间点为 null；无凭证账号不出现。
	if s, r := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "never-synced", "credential": testMgmtAccess,
	}); s != http.StatusCreated {
		t.Fatalf("create never-synced account: %d %s", s, r)
	}
	if s, r := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "no-cred",
	}); s != http.StatusCreated {
		t.Fatalf("create no-cred account: %d %s", s, r)
	}
	status, raw = env.do(http.MethodGet, "/api/v1/admin/sync-jobs", nil)
	if status != http.StatusOK {
		t.Fatalf("sync-jobs second status=%d body=%s", status, raw)
	}
	jobs = decodeMap(t, raw)
	if jobs["managementTotal"].(float64) != 2 {
		t.Fatalf("managementTotal after local account = %#v", jobs["managementTotal"])
	}
	for _, rawJob := range jobs["management"].([]any) {
		item := rawJob.(map[string]any)
		if item["name"] == "never-synced" {
			if item["lastAttemptAt"] != nil || item["nextAttemptAt"] != nil || item["expiresAt"] != nil || item["syncedAt"] != nil {
				t.Fatalf("never-synced job = %#v", item)
			}
		}
		if item["name"] == "no-cred" {
			t.Fatalf("no-cred account should not have a management job: %#v", item)
		}
	}
}

// ----------------------------- no-store / 不泄漏 -----------------------------

func TestManagementEndpointsNoStore(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})
	tokenID := tokenIDByUpstream(t, env, accountID, 101)

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/admin/accounts/" + itoa(accountID), nil},
		{http.MethodGet, "/api/v1/admin/accounts/" + itoa(accountID) + "/session", nil},
		{http.MethodPut, "/api/v1/admin/accounts/" + itoa(accountID) + "/management", map[string]any{"intervalMinutes": 15}},
		{http.MethodGet, "/api/v1/admin/accounts/" + itoa(accountID) + "/management", nil},
		{http.MethodGet, "/api/v1/admin/accounts/" + itoa(accountID) + "/key-groups", nil},
		{http.MethodGet, "/api/v1/admin/accounts/" + itoa(accountID) + "/tokens", nil},
		{http.MethodGet, "/api/v1/admin/tokens/" + itoa(tokenID), nil},
		{http.MethodGet, "/api/v1/admin/tokens/" + itoa(tokenID) + "/gateway", nil},
		{http.MethodGet, "/api/v1/admin/sync-jobs", nil},
	}
	for _, tc := range cases {
		status, raw, headers := env.doHeaders(tc.method, tc.path, tc.body)
		if status >= 400 {
			t.Fatalf("%s %s status=%d body=%s", tc.method, tc.path, status, raw)
		}
		if got := headers.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s %s Cache-Control = %q", tc.method, tc.path, got)
		}
		assertNoLeak(t, raw, tc.method+" "+tc.path, testMgmtAccess, testMgmtRefresh, testMgmtKey)
	}
	// 错误响应同样 no-store。
	status, raw, headers := env.doHeaders(http.MethodPost, "/api/v1/admin/tokens/"+itoa(tokenID)+"/inspect-billing", map[string]any{"upstreamId": 0})
	if status != http.StatusBadRequest || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("error response status=%d cache=%q body=%s", status, headers.Get("Cache-Control"), raw)
	}
}

// insertLogRate 通过第二个 SQLite 连接写入一条实测日志倍率（模拟账单对账后的 24h 窗口证据）。
func insertLogRate(t *testing.T, dbPath string, tokenID int64, rate string, occurredAt time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatalf("busy_timeout: %v", err)
	}
	if _, err := db.Exec(`
		INSERT INTO token_log_rates(token_id, rate, occurred_at, matched_at, request_id) VALUES(?,?,?,?,0)`,
		tokenID, rate, persistence.FormatTime(occurredAt), persistence.FormatTime(time.Now().UTC())); err != nil {
		t.Fatalf("insert token_log_rates: %v", err)
	}
}

// TestGatewayWindowRateSourcesAndEcho 覆盖 FR-DK-023 倍率窗口在 gateway 端点的只读输出：
// 顺序 log（24h 内）→ manual → snapshot → effective；全无证据 → null + "unknown"；
// GET 对象回显 PUT 被接受且保留快照/核验字段（人工 PUT 强制 billingSource=manual）。
func TestGatewayWindowRateSourcesAndEcho(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})
	tokenID := tokenIDByUpstream(t, env, accountID, 101)

	// 初始：快照倍率 1.2 生效（无日志、无人工）。
	gateway := getGateway(t, env, tokenID)
	if gateway["windowRate"].(float64) != 1.2 || gateway["windowRateSource"] != domain.RateSourceSnapshot {
		t.Fatalf("gateway window = %#v / %#v", gateway["windowRate"], gateway["windowRateSource"])
	}

	// GET 对象原样 PUT 回去：接受只读字段（windowRate/windowRateSource/logRate*/...），
	// 强制 billingSource=manual，但保留快照/核验字段。
	status, raw := env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", gateway)
	if status != http.StatusOK {
		t.Fatalf("gateway echo PUT status=%d body=%s", status, raw)
	}
	echoed := decodeMap(t, raw)
	if echoed["billingSource"] != domain.BillingSourceManual ||
		echoed["snapshotRate"].(float64) != 1.2 || echoed["effectiveRate"].(float64) != 1.2 ||
		echoed["groupId"] != "1" || echoed["groupRate"].(float64) != 1.0 {
		t.Fatalf("gateway echo = %#v", echoed)
	}

	// 人工锁定 0.9 → windowRate=0.9 / manual。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", map[string]any{
		"billingMode": "balance", "concurrency": 2, "rpmLimit": 0, "manualRate": 0.9,
	})
	if status != http.StatusOK {
		t.Fatalf("manual gateway status=%d body=%s", status, raw)
	}
	gateway = decodeMap(t, raw)
	if gateway["windowRate"].(float64) != 0.9 || gateway["windowRateSource"] != domain.RateSourceManual {
		t.Fatalf("manual window = %#v / %#v", gateway["windowRate"], gateway["windowRateSource"])
	}

	// 24h 内日志倍率 0.8 → 最权威：windowRate=0.8 / log；响应含 logRate*（瞬时字段）。
	insertLogRate(t, env.dbPath, tokenID, "0.8", time.Now().UTC().Add(-time.Hour))
	gateway = getGateway(t, env, tokenID)
	if gateway["logRate"].(float64) != 0.8 || gateway["logRateAt"] == "" || gateway["logRateMatchedAt"] == "" {
		t.Fatalf("log rate fields = %#v", gateway)
	}
	if gateway["windowRate"].(float64) != 0.8 || gateway["windowRateSource"] != domain.RateSourceLog {
		t.Fatalf("log window = %#v / %#v", gateway["windowRate"], gateway["windowRateSource"])
	}
	// 人工 PUT 不把瞬时 logRate* 落库：重新读取仍来自 token_log_rates。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", map[string]any{
		"billingMode": "balance", "concurrency": 2, "rpmLimit": 0, "manualRate": 0.9,
	})
	if status != http.StatusOK {
		t.Fatalf("manual gateway with log rate status=%d body=%s", status, raw)
	}
	if got := decodeMap(t, raw)["windowRateSource"]; got != domain.RateSourceLog {
		t.Fatalf("window source after manual PUT with fresh log = %#v", got)
	}

	// 过期日志（>24h）不参与窗口判定：回落到人工 0.9 / manual。
	db, err := sql.Open("sqlite", env.dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM token_log_rates WHERE token_id = ?`, tokenID); err != nil {
		db.Close()
		t.Fatalf("delete fresh log rate: %v", err)
	}
	db.Close()
	insertLogRate(t, env.dbPath, tokenID, "3.0", time.Now().UTC().Add(-25*time.Hour))
	gateway = getGateway(t, env, tokenID)
	if gateway["logRate"].(float64) != 3.0 {
		t.Fatalf("stale log rate should still be reported as latest: %#v", gateway["logRate"])
	}
	if gateway["windowRate"].(float64) != 0.9 || gateway["windowRateSource"] != domain.RateSourceManual {
		t.Fatalf("stale log window = %#v / %#v", gateway["windowRate"], gateway["windowRateSource"])
	}

	// 全无证据（本地未绑定 Key、无设置）→ windowRate=null、windowRateSource="unknown"。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "no-settings", "credential": "sk-no-settings",
	})
	if status != http.StatusCreated {
		t.Fatalf("create no-settings token status=%d body=%s", status, raw)
	}
	plainID := nestedID(t, raw, "token")
	gateway = getGateway(t, env, plainID)
	value, present := gateway["windowRate"]
	if !present || value != nil {
		t.Fatalf("unknown windowRate = %#v (present=%v)", value, present)
	}
	if gateway["windowRateSource"] != "unknown" {
		t.Fatalf("unknown windowRateSource = %#v", gateway["windowRateSource"])
	}

	// 既有校验保持：billingMode 枚举 / concurrency / rpmLimit / manualRate 非负 / 未知字段。
	for name, tc := range map[string]struct {
		body map[string]any
		code string
	}{
		"bad mode":      {map[string]any{"billingMode": "free"}, domain.CodeInvalidGatewaySettings},
		"negative conc": {map[string]any{"billingMode": "balance", "concurrency": -1}, domain.CodeInvalidGatewaySettings},
		"negative rpm":  {map[string]any{"billingMode": "balance", "rpmLimit": -1}, domain.CodeInvalidGatewaySettings},
		"negative rate": {map[string]any{"billingMode": "balance", "manualRate": -0.5}, domain.CodeInvalidGatewaySettings},
		"unknown field": {map[string]any{"billingMode": "balance", "bogus": true}, domain.CodeInvalidJSON},
	} {
		status, raw = env.do(http.MethodPut, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", tc.body)
		if status != http.StatusBadRequest || errorCode(t, raw) != tc.code {
			t.Fatalf("%s status=%d body=%s (want %s)", name, status, raw, tc.code)
		}
	}
}

// TestSyncCatalogErrorUsesStableCodes 验证目录刷新失败在同步响应里用稳定错误码
// （results[].error 不写上游原文/URL；前端按 errors.json 本地化）。
func TestSyncCatalogErrorUsesStableCodes(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions()
	env := newAPIEnv(t, opts)
	status, raw := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-unreachable", "platform": "new-api", "baseUrl": "http://127.0.0.1:1",
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, raw)
	}
	siteID := nestedID(t, raw, "site")
	accStatus, accRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "acc", "credential": "sk-unreachable",
	})
	if accStatus != http.StatusCreated {
		t.Fatalf("create account: %d %s", accStatus, accRaw)
	}
	accountID := nestedID(t, accRaw, "account")
	tokStatus, tokRaw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", map[string]any{
		"name": "key", "credential": "sk-unreachable",
	})
	if tokStatus != http.StatusCreated {
		t.Fatalf("create token: %d %s", tokStatus, tokRaw)
	}

	// 单账号（无管理凭证 → 仅目录刷新）同步：目录读取失败 → 200 + failed=1 + 稳定码。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/sync", nil)
	if status != http.StatusOK {
		t.Fatalf("sync status=%d body=%s", status, raw)
	}
	body := decodeMap(t, raw)
	if int(body["total"].(float64)) != 1 || int(body["failed"].(float64)) != 1 {
		t.Fatalf("sync body = %#v", body)
	}
	results := body["results"].([]any)
	result := results[0].(map[string]any)
	if result["error"] != domain.CodeUpstreamModelsFailed {
		t.Fatalf("catalog error = %#v, want %s", result["error"], domain.CodeUpstreamModelsFailed)
	}
	text := string(raw)
	if strings.Contains(text, "127.0.0.1") || strings.Contains(text, "sk-unreachable") {
		t.Fatalf("sync response leaked upstream/credential: %s", raw)
	}
}

// ----------------------------- keys/bulk 部分失败 -----------------------------

func TestBulkCreatePartialFailure(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions() // 无 Key：两个分组都缺失
	var mu sync.Mutex
	attempts := map[int64]int{}
	env := newHookedEnv(t, opts, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/keys" {
				raw, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(raw))
				var body struct {
					Name    string `json:"name"`
					GroupID *int64 `json:"group_id"`
				}
				_ = json.Unmarshal(raw, &body)
				if body.GroupID != nil {
					mu.Lock()
					attempts[*body.GroupID]++
					mu.Unlock()
					if *body.GroupID == 2 {
						// 模拟上游对分组 2 建 Key 失败（500）：不得重试、不得当成功。
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = w.Write([]byte(`{"code":500,"message":"injected failure"}`))
						return
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
		"tokenExpiresAt": time.Now().Add(time.Hour).UnixMilli(),
	})
	_ = cfg

	status, raw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/keys/bulk", map[string]any{
		"createMissing": true,
	})
	if status != http.StatusOK {
		t.Fatalf("bulk partial status=%d body=%s", status, raw)
	}
	result := decodeMap(t, raw)
	created := result["created"].([]any)
	failed := result["failed"].([]any)
	if len(created) != 1 || len(failed) != 1 || result["enabledLocal"].(float64) != 1 {
		t.Fatalf("bulk partial result = %#v", result)
	}
	createdItem := created[0].(map[string]any)
	if createdItem["groupId"].(float64) != 1 || createdItem["upstreamId"].(float64) != 1000 {
		t.Fatalf("bulk partial created = %#v", createdItem)
	}
	failedItem := failed[0].(map[string]any)
	if failedItem["groupName"] != "g-extra" || failedItem["reason"] != domain.CodeUpstreamWriteFailed {
		t.Fatalf("bulk partial failed = %#v", failedItem)
	}
	// 失败的分组不重试（只尝试一次）；创建成功的分组已导入本地。
	mu.Lock()
	attempts2 := attempts[2]
	mu.Unlock()
	if attempts2 != 1 {
		t.Fatalf("failed group attempts = %d, want 1", attempts2)
	}
	tokens := tokensOf(t, env, accountID)
	if len(tokens) != 1 || tokens[0]["upstreamId"].(float64) != 1000 || tokens[0]["enabled"] != true {
		t.Fatalf("local tokens after bulk partial = %#v", tokens)
	}

	// 同步失败时 syncWarning 给稳定码，但已创建的 Key 仍导入（不丢已创建结果）。
	cfg.FailPaths = map[string]int{"GET /api/v1/usage/dashboard/stats": http.StatusInternalServerError}
	// 第二个分组仍无 Key：重试 createMissing 会再次尝试创建（新请求，允许重试上次失败的分组）。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/keys/bulk", map[string]any{
		"createMissing": true,
	})
	if status != http.StatusOK {
		t.Fatalf("bulk with sync failure status=%d body=%s", status, raw)
	}
	cfg.FailPaths = nil
}
