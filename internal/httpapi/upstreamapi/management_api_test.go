package upstreamapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
)

// M4 管理 API 测试助手与用例（docs/plan-m4.md §7）：
// 覆盖 verify/connect、会话 GET/PUT/refresh、management GET/PUT、credential 三态与身份规则、
// key-groups/keys/bulk。断言一律使用稳定错误码与响应形状；凭证不得出现在任何响应中。

const (
	testMgmtAccess  = "mgmt-access-token"
	testMgmtRefresh = "mgmt-refresh-token"
	testMgmtKey     = "sk-upstream-key-secret"
)

func f64(value float64) *float64 { return &value }
func i64(value int64) *int64     { return &value }

// mgmtMockOptions 构造带 Sub2API 管理面的 mock 上游：
// 默认两个标准分组（1: g-standard 带用户覆盖倍率 1.2；2: g-extra 无覆盖），用户 7。
func mgmtMockOptions(keys ...mockupstream.ManagementKeyConfig) (mockupstream.Options, *mockupstream.ManagementConfig) {
	rate := 1.0
	userRate := 1.2
	cfg := &mockupstream.ManagementConfig{
		AccessToken:  testMgmtAccess,
		RefreshToken: testMgmtRefresh,
		UserID:       7,
		Username:     "upstream-user",
		Groups: []mockupstream.ManagementGroupConfig{
			{ID: 1, Name: "g-standard", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: &rate, UserRate: &userRate},
			{ID: 2, Name: "g-extra", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: &rate},
		},
		Keys: keys,
	}
	return mockupstream.Options{Models: []string{"m1", "m2"}, Management: cfg}, cfg
}

func mgmtKey(id int64, name, secret string, groupID int64, quota *float64, expiresAt string) mockupstream.ManagementKeyConfig {
	return mockupstream.ManagementKeyConfig{
		ID: id, Name: name, Secret: secret, Status: "active",
		GroupID: i64(groupID), Quota: quota, ExpiresAt: expiresAt,
	}
}

// assertNoLeak 断言响应不含给定凭证/密钥/上游原文。
func assertNoLeak(t *testing.T, body []byte, where string, secrets ...string) {
	t.Helper()
	text := string(body)
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("%s leaked %q in response: %s", where, secret, text)
		}
	}
}

// mustJSON 把任意值编码为 JSON（用于对已解码对象做"不泄漏"断言）。
func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

// createMgmtSite 建一个 Sub2API 站点（指向 env.mock）并返回站点 ID。
func createMgmtSite(t *testing.T, env *apiEnv) int64 {
	t.Helper()
	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-mgmt", "platform": "sub2api", "baseUrl": env.siteURL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	return nestedID(t, body, "site")
}

// connectViaAPI 走 /sites/{id}/accounts/connect 建会话账号并返回账号 ID。
func connectViaAPI(t *testing.T, env *apiEnv, siteID int64, body map[string]any) int64 {
	t.Helper()
	status, raw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/connect", body)
	if status != http.StatusCreated {
		t.Fatalf("connect account: %d %s", status, raw)
	}
	payload := decodeMap(t, raw)
	id, _ := payload["id"].(float64)
	if id <= 0 {
		t.Fatalf("connect account missing id: %s", raw)
	}
	return int64(id)
}

// tokensOf 列出账号下的 Key（走 API，验证富化形状）。
func tokensOf(t *testing.T, env *apiEnv, accountID int64) []map[string]any {
	t.Helper()
	status, body := env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", nil)
	if status != http.StatusOK {
		t.Fatalf("list tokens: %d %s", status, body)
	}
	raw, _ := decodeMap(t, body)["tokens"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(map[string]any))
	}
	return out
}

// tokenIDByUpstream 在账号 Key 列表中找指定上游编号的本地 ID。
func tokenIDByUpstream(t *testing.T, env *apiEnv, accountID, upstreamID int64) int64 {
	t.Helper()
	for _, token := range tokensOf(t, env, accountID) {
		if id, _ := token["upstreamId"].(float64); int64(id) == upstreamID {
			local, _ := token["id"].(float64)
			return int64(local)
		}
	}
	t.Fatalf("token with upstreamId=%d not found for account %d", upstreamID, accountID)
	return 0
}

// getGateway 读取 Key 的计费设置（走 API，验证响应形状含 windowRate/windowRateSource）。
func getGateway(t *testing.T, env *apiEnv, tokenID int64) map[string]any {
	t.Helper()
	status, body := env.do(http.MethodGet, "/api/v1/admin/tokens/"+itoa(tokenID)+"/gateway", nil)
	if status != http.StatusOK {
		t.Fatalf("get gateway: %d %s", status, body)
	}
	return decodeMap(t, body)
}

// getSession 读取账号会话状态（验证不泄漏凭证）。
func getSession(t *testing.T, env *apiEnv, accountID int64) map[string]any {
	t.Helper()
	status, body := env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID)+"/session", nil)
	if status != http.StatusOK {
		t.Fatalf("get session: %d %s", status, body)
	}
	assertNoLeak(t, body, "get session", testMgmtAccess, testMgmtRefresh)
	return decodeMap(t, body)
}

// getManagement 读取账号管理状态。
func getManagement(t *testing.T, env *apiEnv, accountID int64) map[string]any {
	t.Helper()
	status, body := env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID)+"/management", nil)
	if status != http.StatusOK {
		t.Fatalf("get management: %d %s", status, body)
	}
	return decodeMap(t, body)
}

// keyGroupsOf 读取账号上游分组视图。
func keyGroupsOf(t *testing.T, env *apiEnv, accountID int64) map[string]any {
	t.Helper()
	status, body := env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID)+"/key-groups", nil)
	if status != http.StatusOK {
		t.Fatalf("key-groups: %d %s", status, body)
	}
	return decodeMap(t, body)
}

func putCredential(t *testing.T, env *apiEnv, accountID int64, body map[string]any) (int, []byte) {
	t.Helper()
	return env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID)+"/credential", body)
}

// ----------------------------- verify / connect -----------------------------

func TestVerifyAccountSession(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions()
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)

	status, raw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/verify", map[string]any{
		"accessToken": testMgmtAccess,
	})
	if status != http.StatusOK {
		t.Fatalf("verify status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "verify", testMgmtAccess)
	payload := decodeMap(t, raw)
	if payload["id"].(float64) != 7 || payload["username"] != "upstream-user" ||
		payload["status"] != "active" || payload["balance"].(float64) != 100 {
		t.Fatalf("verify payload = %#v", payload)
	}

	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/verify", map[string]any{
		"accessToken": "wrong-access",
	})
	if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeSessionVerificationFailed {
		t.Fatalf("verify bad token status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/verify", map[string]any{
		"accessToken": "  ",
	})
	if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeSessionVerificationFailed {
		t.Fatalf("verify blank token status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/999/accounts/verify", map[string]any{
		"accessToken": testMgmtAccess,
	})
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeSiteNotFound {
		t.Fatalf("verify missing site status=%d body=%s", status, raw)
	}
	// New API 站点不支持管理会话校验。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-newapi", "platform": "new-api", "baseUrl": "https://newapi.example.com",
	})
	if status != http.StatusCreated {
		t.Fatalf("create new-api site: %d %s", status, raw)
	}
	newSiteID := nestedID(t, raw, "site")
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(newSiteID)+"/accounts/verify", map[string]any{
		"accessToken": testMgmtAccess,
	})
	if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeSyncUnsupported {
		t.Fatalf("verify new-api status=%d body=%s", status, raw)
	}
}

func TestConnectSessionAccount(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, f64(50), ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)

	// 成功：验证 → 建号 → 初始快照同步（导入 1 个 Key 并自动核验计费）。
	status, raw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/connect", map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
		"tokenExpiresAt": time.Now().Add(time.Hour).UnixMilli(),
	})
	if status != http.StatusCreated {
		t.Fatalf("connect status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "connect", testMgmtAccess, testMgmtRefresh, testMgmtKey)
	payload := decodeMap(t, raw)
	if payload["initialized"] != true {
		t.Fatalf("connect initialized = %#v", payload["initialized"])
	}
	if payload["sessionStatus"] != "ready" || payload["message"] == "" {
		t.Fatalf("connect session info = %#v", payload)
	}
	if payload["modelInitialization"] != "background_first_check" {
		t.Fatalf("modelInitialization = %#v", payload["modelInitialization"])
	}
	if _, hasWarning := payload["warning"]; hasWarning {
		t.Fatalf("connect warning = %#v", payload["warning"])
	}
	accountID := int64(payload["id"].(float64))

	// 快照导入的 Key：上游编号/状态/分组/配额富化（只读本地快照）。
	tokens := tokensOf(t, env, accountID)
	if len(tokens) != 1 {
		t.Fatalf("tokens = %#v", tokens)
	}
	token := tokens[0]
	assertNoLeak(t, mustJSON(t, token), "enriched token", testMgmtAccess, testMgmtRefresh, testMgmtKey)
	if token["upstreamId"].(float64) != 101 || token["upstreamStatus"] != "active" ||
		token["groupName"] != "g-standard" || token["groupRate"].(float64) != 1.2 ||
		token["quota"].(float64) != 50 || token["upstreamSyncedAt"] == "" {
		t.Fatalf("enriched token = %#v", token)
	}

	// 快照与自动核验：balance + 快照倍率 1.2 + 实际倍率 1.2，窗口有效。
	settings := getGateway(t, env, int64(token["id"].(float64)))
	if settings["billingMode"] != domain.BillingBalance || settings["snapshotRate"].(float64) != 1.2 ||
		settings["effectiveRate"].(float64) != 1.2 || settings["billingSource"] != domain.BillingSourceInspection {
		t.Fatalf("gateway after connect = %#v", settings)
	}
	if settings["windowRate"].(float64) != 1.2 || settings["windowRateSource"] != domain.RateSourceSnapshot {
		t.Fatalf("windowRate after connect = %#v / %#v", settings["windowRate"], settings["windowRateSource"])
	}

	// 重复接入同一上游用户 → 409 duplicate_session_account。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/connect", map[string]any{
		"accessToken": testMgmtAccess,
	})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeDuplicateSessionAccount {
		t.Fatalf("duplicate connect status=%d body=%s", status, raw)
	}

	// 上游用户停用 → 400 session_account_disabled（不建号）。
	disabledOpts, disabledCfg := mgmtMockOptions()
	disabledCfg.Status = "disabled"
	disabledEnv := newAPIEnv(t, disabledOpts)
	disabledSite := createMgmtSite(t, disabledEnv)
	status, raw = disabledEnv.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(disabledSite)+"/accounts/connect", map[string]any{
		"accessToken": testMgmtAccess,
	})
	if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeSessionAccountDisabled {
		t.Fatalf("disabled user connect status=%d body=%s", status, raw)
	}

	// 验证失败 → 400 session_verification_failed；非法输入 → 400 invalid_session_account。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/connect", map[string]any{
		"name": "bad", "accessToken": "wrong-token",
	})
	if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeSessionVerificationFailed {
		t.Fatalf("bad token connect status=%d body=%s", status, raw)
	}
	for name, body := range map[string]map[string]any{
		"empty access":  {"accessToken": "  "},
		"zero expiry":   {"accessToken": testMgmtAccess, "tokenExpiresAt": 0},
		"oversize name": {"name": strings.Repeat("a", 201), "accessToken": testMgmtAccess},
	} {
		status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/connect", body)
		if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeInvalidSessionAccount {
			t.Fatalf("%s connect status=%d body=%s", name, status, raw)
		}
	}

	// 站点不存在 → 404。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/999/accounts/connect", map[string]any{"accessToken": testMgmtAccess})
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeSiteNotFound {
		t.Fatalf("missing site connect status=%d body=%s", status, raw)
	}

	// 名称重复（另一上游用户用同站点已有名称）→ 409 duplicate_record。
	cfg.UserID = 8
	cfg.AccessToken = "access-user-8"
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/connect", map[string]any{
		"name": "main", "accessToken": "access-user-8",
	})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeDuplicateRecord {
		t.Fatalf("duplicate name connect status=%d body=%s", status, raw)
	}
	// skipModelFetch：仍完成初始快照同步，modelInitialization 标记 skipped_first_check。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/connect", map[string]any{
		"name": "second", "accessToken": "access-user-8", "skipModelFetch": true,
	})
	if status != http.StatusCreated {
		t.Fatalf("skipModelFetch connect status=%d body=%s", status, raw)
	}
	skipPayload := decodeMap(t, raw)
	if skipPayload["initialized"] != true || skipPayload["modelInitialization"] != "skipped_first_check" {
		t.Fatalf("skipModelFetch payload = %#v", skipPayload)
	}
}

func TestConnectWarningWhenInitialSyncFails(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	// 注入快照同步失败：账号仍创建成功（201 + warning），不重复建号。
	cfg.FailPaths = map[string]int{"GET /api/v1/usage/dashboard/stats": http.StatusInternalServerError}

	status, raw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts/connect", map[string]any{
		"name": "main", "accessToken": testMgmtAccess,
	})
	if status != http.StatusCreated {
		t.Fatalf("connect status=%d body=%s", status, raw)
	}
	payload := decodeMap(t, raw)
	if payload["initialized"] != false || payload["warning"] != domain.CodeManagementSyncFailed {
		t.Fatalf("connect payload = %#v", payload)
	}
	accountID := int64(payload["id"].(float64))
	if accountID <= 0 {
		t.Fatalf("account not created: %s", raw)
	}
	// 账号已存在；管理状态记录了失败码且没有快照。
	status, raw = env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID)+"/management", nil)
	if status != http.StatusOK {
		t.Fatalf("management status=%d body=%s", status, raw)
	}
	state := decodeMap(t, raw)
	if state["snapshot"] != nil || state["lastError"] != "sync_failed" {
		t.Fatalf("management after failed sync = %#v", state)
	}
}

// ----------------------------- 会话端点 -----------------------------

func TestAccountSessionEndpoints(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	expires := time.Now().Add(time.Hour).UnixMilli()
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh, "tokenExpiresAt": expires,
	})

	// GET：状态 ready、已绑定上游用户、有 Refresh Token、到期时间、代次 0。
	session := getSession(t, env, accountID)
	if session["status"] != "ready" || session["hasRefreshToken"] != true ||
		int64(session["upstreamUserId"].(float64)) != 7 || int64(session["tokenExpiresAt"].(float64)) != expires ||
		session["managementEpoch"].(float64) != 0 {
		t.Fatalf("session = %#v", session)
	}

	// PUT：补录新的 Refresh Token 与到期时间（当前 access 校验通过）。
	future := time.Now().Add(2 * time.Hour).UnixMilli()
	status, raw := env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID)+"/session", map[string]any{
		"refreshToken": "new-refresh-token", "tokenExpiresAt": future,
	})
	if status != http.StatusOK {
		t.Fatalf("put session status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "put session", "new-refresh-token", testMgmtRefresh)
	session = decodeMap(t, raw)
	if session["hasRefreshToken"] != true || int64(session["tokenExpiresAt"].(float64)) != future || session["status"] != "ready" {
		t.Fatalf("session after put = %#v", session)
	}

	// 清除 Refresh Token：hasRefreshToken=false、状态 unmanaged。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID)+"/session", map[string]any{
		"clearRefreshToken": true,
	})
	if status != http.StatusOK {
		t.Fatalf("clear session status=%d body=%s", status, raw)
	}
	session = decodeMap(t, raw)
	if session["hasRefreshToken"] != false || session["status"] != "unmanaged" {
		t.Fatalf("session after clear = %#v", session)
	}

	// 无可用 Refresh Token → POST refresh 409 reauth_required。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/session/refresh", nil)
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeReauthRequired {
		t.Fatalf("refresh without token status=%d body=%s", status, raw)
	}

	// 非法设置：清除与写入互斥 / 到期非法 / Refresh Token 含空白 → 400 invalid_session_settings。
	for name, body := range map[string]map[string]any{
		"clear+refresh": {"clearRefreshToken": true, "refreshToken": "x"},
		"zero expiry":   {"tokenExpiresAt": 0},
		"blank refresh": {"refreshToken": " padded "},
	} {
		status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID)+"/session", body)
		if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeInvalidSessionSettings {
			t.Fatalf("%s status=%d body=%s", name, status, raw)
		}
	}

	// 404：账号不存在。
	status, raw = env.do(http.MethodGet, "/api/v1/admin/accounts/999/session", nil)
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeAccountNotFound {
		t.Fatalf("get missing session status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/999/session/refresh", nil)
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeAccountNotFound {
		t.Fatalf("refresh missing session status=%d body=%s", status, raw)
	}
}

func TestSessionRefreshAndBackoff(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
		"tokenExpiresAt": time.Now().Add(time.Hour).UnixMilli(),
	})

	// 显式续期：mock 轮换 Access/Refresh，存储更新，session 仍 ready（到期时间更新）。
	status, raw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/session/refresh", nil)
	if status != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "refresh", "mock-access-1", "mock-refresh-1", testMgmtRefresh)
	session := decodeMap(t, raw)
	if session["hasRefreshToken"] != true || session["status"] != "ready" || session["lastRefreshAt"] == "" {
		t.Fatalf("session after refresh = %#v", session)
	}
	// 存储的新 access 是 mock 轮换后的值，旧 access 不再有效。
	_, _, storedAccess, err := env.store.AccountConnection(t.Context(), accountID)
	if err != nil || storedAccess != "mock-access-1" {
		t.Fatalf("stored access = %q err=%v", storedAccess, err)
	}

	// 明确失败（Refresh 被上游拒绝）→ 502 session_update_failed，并写入退避。
	cfg.RefreshToken = "rotated-elsewhere"
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/session/refresh", nil)
	if status != http.StatusBadGateway || errorCode(t, raw) != domain.CodeSessionUpdateFailed {
		t.Fatalf("refresh failure status=%d body=%s", status, raw)
	}
	session = getSession(t, env, accountID)
	if session["status"] != "refresh_backoff" || session["refreshRetryAt"] == nil || session["lastRefreshError"] != "refresh_failed" {
		t.Fatalf("session after failed refresh = %#v", session)
	}
	// 退避期内再次续期 → 409 refresh_backoff（不重复打上游）。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/session/refresh", nil)
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeRefreshBackoff {
		t.Fatalf("refresh backoff status=%d body=%s", status, raw)
	}
}

// ----------------------------- management GET/PUT -----------------------------

func TestAccountManagementSettings(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})

	// GET：默认 15 分钟；快照 + 计算字段 snapshotExpiresAt / nextAttemptAt；不泄漏凭证/密钥。
	status, raw := env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID)+"/management", nil)
	if status != http.StatusOK {
		t.Fatalf("get management status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "management", testMgmtAccess, testMgmtRefresh, testMgmtKey)
	state := decodeMap(t, raw)
	settings := state["settings"].(map[string]any)
	if settings["intervalMinutes"].(float64) != 15 {
		t.Fatalf("default interval = %#v", settings)
	}
	if state["snapshot"] == nil || state["lastAttemptAt"] == "" || state["lastError"] != "" {
		t.Fatalf("management state = %#v", state)
	}
	snapshot := state["snapshot"].(map[string]any)
	profile := snapshot["profile"].(map[string]any)
	if profile["id"].(float64) != 7 || len(snapshot["groups"].([]any)) != 2 || len(snapshot["keys"].([]any)) != 1 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if state["snapshotExpiresAt"] == nil || state["nextAttemptAt"] == nil {
		t.Fatalf("computed fields missing: %#v", state)
	}
	// 快照有效期 = syncedAt + 2×15m（clamp 30m）；下次尝试 = lastAttemptAt + 15m + jitter。
	syncedAt, syncedErr := time.Parse(time.RFC3339Nano, snapshot["syncedAt"].(string))
	expiresAt, expiresErr := time.Parse(time.RFC3339Nano, state["snapshotExpiresAt"].(string))
	if syncedErr != nil || expiresErr != nil || expiresAt.Sub(syncedAt) != 30*time.Minute {
		t.Fatalf("snapshotExpiresAt = %v (syncedAt=%v)", state["snapshotExpiresAt"], snapshot["syncedAt"])
	}
	lastAttempt, lastErr := time.Parse(time.RFC3339Nano, state["lastAttemptAt"].(string))
	nextAttempt, nextErr := time.Parse(time.RFC3339Nano, state["nextAttemptAt"].(string))
	wantNext := lastAttempt.Add(15*time.Minute + domain.SyncJitter(accountID))
	if lastErr != nil || nextErr != nil || !nextAttempt.Equal(wantNext) {
		t.Fatalf("nextAttemptAt = %v, want %v", state["nextAttemptAt"], wantNext)
	}

	// PUT：间隔 30 + 备注；计算字段随间隔重算；响应含最新快照。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID)+"/management", map[string]any{
		"intervalMinutes": 30, "notes": "nightly sync",
	})
	if status != http.StatusOK {
		t.Fatalf("put management status=%d body=%s", status, raw)
	}
	state = decodeMap(t, raw)
	settings = state["settings"].(map[string]any)
	if settings["intervalMinutes"].(float64) != 30 || settings["notes"] != "nightly sync" {
		t.Fatalf("settings after put = %#v", settings)
	}
	snapshot = state["snapshot"].(map[string]any)
	syncedAt, _ = time.Parse(time.RFC3339Nano, snapshot["syncedAt"].(string))
	expiresAt, _ = time.Parse(time.RFC3339Nano, state["snapshotExpiresAt"].(string))
	if expiresAt.Sub(syncedAt) != 60*time.Minute {
		t.Fatalf("snapshotExpiresAt after interval change = %v", state["snapshotExpiresAt"])
	}
	lastAttempt, _ = time.Parse(time.RFC3339Nano, state["lastAttemptAt"].(string))
	nextAttempt, _ = time.Parse(time.RFC3339Nano, state["nextAttemptAt"].(string))
	if want := lastAttempt.Add(30*time.Minute + domain.SyncJitter(accountID)); !nextAttempt.Equal(want) {
		t.Fatalf("nextAttemptAt after interval change = %v, want %v", nextAttempt, want)
	}

	// 校验：间隔越界 / 备注超 2000 字节 / 0 值 → 400 invalid_sync_settings。
	for name, body := range map[string]map[string]any{
		"too small":      {"intervalMinutes": 4},
		"too large":      {"intervalMinutes": 1441},
		"zero":           {"intervalMinutes": 0},
		"notes too long": {"intervalMinutes": 15, "notes": strings.Repeat("a", 2001)},
	} {
		status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID)+"/management", body)
		if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeInvalidSyncSettings {
			t.Fatalf("%s status=%d body=%s", name, status, raw)
		}
	}
	// 边界：备注 2000 字节可保存。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID)+"/management", map[string]any{
		"intervalMinutes": 5, "notes": strings.Repeat("a", 2000),
	})
	if status != http.StatusOK {
		t.Fatalf("2000-byte notes status=%d body=%s", status, raw)
	}

	// 404：账号不存在。
	status, raw = env.do(http.MethodGet, "/api/v1/admin/accounts/999/management", nil)
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeAccountNotFound {
		t.Fatalf("missing account management status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/999/management", map[string]any{"intervalMinutes": 15})
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeAccountNotFound {
		t.Fatalf("missing account management put status=%d body=%s", status, raw)
	}

	// 非 Sub2API：GET/PUT 均 200 默认状态，不落库。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-newapi", "platform": "new-api", "baseUrl": "https://newapi.example.com",
	})
	if status != http.StatusCreated {
		t.Fatalf("create new-api site: %d %s", status, raw)
	}
	newSiteID := nestedID(t, raw, "site")
	status, raw = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(newSiteID)+"/accounts", map[string]any{
		"name": "local", "credential": "newapi-credential",
	})
	if status != http.StatusCreated {
		t.Fatalf("create new-api account: %d %s", status, raw)
	}
	newAccountID := nestedID(t, raw, "account")
	status, raw = env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(newAccountID)+"/management", nil)
	if status != http.StatusOK {
		t.Fatalf("new-api management status=%d body=%s", status, raw)
	}
	state = decodeMap(t, raw)
	if state["snapshot"] != nil || state["settings"].(map[string]any)["intervalMinutes"].(float64) != 15 {
		t.Fatalf("new-api management = %#v", state)
	}
	if _, ok := state["snapshotExpiresAt"]; ok {
		t.Fatalf("new-api management should omit snapshotExpiresAt: %#v", state)
	}
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(newAccountID)+"/management", map[string]any{
		"intervalMinutes": 20,
	})
	if status != http.StatusOK {
		t.Fatalf("new-api management put status=%d body=%s", status, raw)
	}
	state = decodeMap(t, raw)
	if state["settings"].(map[string]any)["intervalMinutes"].(float64) != 15 {
		t.Fatalf("new-api management put should return default state: %#v", state)
	}
}

// ----------------------------- credential 轮换 -----------------------------

func TestCredentialRotationStates(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
		"tokenExpiresAt": time.Now().Add(time.Hour).UnixMilli(),
	})

	// 1) 同用户续期 + 新 Refresh Token → stored；保留快照/上游编号/代次。
	cfg.AccessToken = "mgmt-access-2"
	status, raw := putCredential(t, env, accountID, map[string]any{
		"accessToken": "mgmt-access-2", "refreshToken": "new-refresh-2",
	})
	if status != http.StatusOK {
		t.Fatalf("same-user rotation status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "credential rotation", "mgmt-access-2", "new-refresh-2", testMgmtRefresh)
	payload := decodeMap(t, raw)
	if payload["ok"] != true || payload["refreshToken"] != "stored" {
		t.Fatalf("rotation payload = %#v", payload)
	}
	_, _, storedAccess, err := env.store.AccountConnection(t.Context(), accountID)
	if err != nil || storedAccess != "mgmt-access-2" {
		t.Fatalf("stored access = %q err=%v", storedAccess, err)
	}
	session := getSession(t, env, accountID)
	if session["managementEpoch"].(float64) != 0 || session["hasRefreshToken"] != true {
		t.Fatalf("session after renewal = %#v", session)
	}
	if state := getManagement(t, env, accountID); state["snapshot"] == nil {
		t.Fatalf("snapshot should be kept on same-user renewal: %#v", state)
	}

	// 2) 同用户仅换 Access（不给 Refresh）→ cleared；快照保留。
	cfg.AccessToken = "mgmt-access-3"
	status, raw = putCredential(t, env, accountID, map[string]any{"accessToken": "mgmt-access-3"})
	if status != http.StatusOK {
		t.Fatalf("access-only rotation status=%d body=%s", status, raw)
	}
	if decodeMap(t, raw)["refreshToken"] != "cleared" {
		t.Fatalf("access-only refreshToken = %s", raw)
	}
	session = getSession(t, env, accountID)
	if session["hasRefreshToken"] != false || session["managementEpoch"].(float64) != 0 {
		t.Fatalf("session after access-only rotation = %#v", session)
	}
	if state := getManagement(t, env, accountID); state["snapshot"] == nil {
		t.Fatalf("snapshot should be kept on same-user renewal: %#v", state)
	}

	// 3) 写入当前同一 Access（没有变化）→ unchanged；代次/快照不变。
	status, raw = putCredential(t, env, accountID, map[string]any{"accessToken": "mgmt-access-3"})
	if status != http.StatusOK {
		t.Fatalf("unchanged rotation status=%d body=%s", status, raw)
	}
	if decodeMap(t, raw)["refreshToken"] != "unchanged" {
		t.Fatalf("unchanged refreshToken = %s", raw)
	}
	session = getSession(t, env, accountID)
	if session["managementEpoch"].(float64) != 0 {
		t.Fatalf("epoch after unchanged rotation = %#v", session)
	}

	// 4) 验证为另一上游用户 → 409 management_identity_mismatch；快照/凭证不变。
	cfg.UserID = 99
	status, raw = putCredential(t, env, accountID, map[string]any{"accessToken": "mgmt-access-3"})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeManagementIdentityMismatch {
		t.Fatalf("other-user rotation status=%d body=%s", status, raw)
	}
	cfg.UserID = 7
	_, _, storedAccess, _ = env.store.AccountConnection(t.Context(), accountID)
	if storedAccess != "mgmt-access-3" {
		t.Fatalf("credential changed on rejected rotation: %q", storedAccess)
	}

	// 5) 无法验证且账号有 Key → 409 account_has_keys。
	status, raw = putCredential(t, env, accountID, map[string]any{"accessToken": "not-a-valid-token"})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeAccountHasKeys {
		t.Fatalf("unverified with keys status=%d body=%s", status, raw)
	}

	// 6) 无法验证且无 Key：允许替换，代次 +1，清空快照/上游编号/Refresh。
	localStatus, localRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "local-only", "credential": "local-old-secret",
	})
	if localStatus != http.StatusCreated {
		t.Fatalf("create local account: %d %s", localStatus, localRaw)
	}
	localID := nestedID(t, localRaw, "account")
	status, raw = putCredential(t, env, localID, map[string]any{"accessToken": "unverified-new", "name": "renamed-local"})
	if status != http.StatusOK {
		t.Fatalf("unverified replacement status=%d body=%s", status, raw)
	}
	payload = decodeMap(t, raw)
	if payload["ok"] != true || payload["refreshToken"] != "cleared" {
		t.Fatalf("unverified replacement payload = %#v", payload)
	}
	account, err := env.store.GetAccount(t.Context(), localID)
	if err != nil || account.Name != "renamed-local" || account.ManagementEpoch != 1 {
		t.Fatalf("account after replacement = %+v err=%v", account, err)
	}
	_, _, storedAccess, _ = env.store.AccountConnection(t.Context(), localID)
	if storedAccess != "unverified-new" {
		t.Fatalf("local credential = %q", storedAccess)
	}
	if state := getManagement(t, env, localID); state["snapshot"] != nil {
		t.Fatalf("snapshot should be cleared: %#v", state)
	}

	// 7) 无法验证且带 Refresh Token（无 Key）→ 409 credential_set_unverified。
	local2Status, local2Raw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "local-two", "credential": "local-old-secret-2",
	})
	if local2Status != http.StatusCreated {
		t.Fatalf("create local account 2: %d %s", local2Status, local2Raw)
	}
	local2ID := nestedID(t, local2Raw, "account")
	status, raw = putCredential(t, env, local2ID, map[string]any{
		"accessToken": "unverified-new-2", "refreshToken": "refresh-unverified",
	})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeCredentialSetUnverified {
		t.Fatalf("unverified refresh status=%d body=%s", status, raw)
	}

	// 8) 重复绑定：另一账号已绑定用户 9，本账号（无绑定身份）不能用用户 9 的凭证绑定 → 409 duplicate_session_account。
	cfg.UserID = 9
	cfg.AccessToken = "access-user-9"
	otherID := connectViaAPI(t, env, siteID, map[string]any{"name": "user-9", "accessToken": "access-user-9"})
	if otherID <= 0 {
		t.Fatal("connect user-9 failed")
	}
	local3Status, local3Raw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "local-three", "credential": "local-old-secret-3",
	})
	if local3Status != http.StatusCreated {
		t.Fatalf("create local account 3: %d %s", local3Status, local3Raw)
	}
	local3ID := nestedID(t, local3Raw, "account")
	cfg.AccessToken = "access-user-9b"
	status, raw = putCredential(t, env, local3ID, map[string]any{"accessToken": "access-user-9b"})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeDuplicateSessionAccount {
		t.Fatalf("duplicate identity status=%d body=%s", status, raw)
	}
	cfg.UserID = 7

	// 9) 参数校验 / 404。
	for name, body := range map[string]map[string]any{
		"empty access":  {"accessToken": "  "},
		"bad expiry":    {"accessToken": "x", "tokenExpiresAt": 0},
		"bad refresh":   {"accessToken": "x", "refreshToken": "bad\x00refresh"},
		"oversize name": {"accessToken": "x", "name": strings.Repeat("a", 201)},
	} {
		status, raw = putCredential(t, env, accountID, body)
		wantCode := domain.CodeInvalidCredential
		if name == "oversize name" {
			wantCode = codeInvalidAccount
		}
		if status != http.StatusBadRequest || errorCode(t, raw) != wantCode {
			t.Fatalf("%s status=%d body=%s (want %s)", name, status, raw, wantCode)
		}
	}
	status, raw = putCredential(t, env, 999, map[string]any{"accessToken": "whatever"})
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeAccountNotFound {
		t.Fatalf("missing account credential status=%d body=%s", status, raw)
	}
}

// ----------------------------- PUT/PATCH /accounts/{id} -----------------------------

func TestAccountUpdateRotationAndEnable(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
		"tokenExpiresAt": time.Now().Add(time.Hour).UnixMilli(),
	})

	// PATCH 启停：只改 enabled，不清凭证/快照/代次。
	status, raw := env.do(http.MethodPatch, "/api/v1/admin/accounts/"+itoa(accountID), map[string]any{"enabled": false})
	if status != http.StatusOK {
		t.Fatalf("disable account status=%d body=%s", status, raw)
	}
	account := decodeMap(t, raw)["account"].(map[string]any)
	if account["enabled"] != false || account["hasManagementCredential"] != true {
		t.Fatalf("account after disable = %#v", account)
	}
	if state := getManagement(t, env, accountID); state["snapshot"] == nil {
		t.Fatalf("snapshot lost on disable: %#v", state)
	}
	status, raw = env.do(http.MethodPatch, "/api/v1/admin/accounts/"+itoa(accountID), map[string]any{"enabled": true})
	if status != http.StatusOK || decodeMap(t, raw)["account"].(map[string]any)["enabled"] != true {
		t.Fatalf("re-enable account status=%d body=%s", status, raw)
	}

	// 仅改名（本地显示名）：不影响上游凭证与快照。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID), map[string]any{"name": "renamed-acc", "enabled": true})
	if status != http.StatusOK {
		t.Fatalf("rename account status=%d body=%s", status, raw)
	}
	account = decodeMap(t, raw)["account"].(map[string]any)
	if account["name"] != "renamed-acc" || account["enabled"] != true {
		t.Fatalf("account after rename = %#v", account)
	}
	if _, _, storedAccess, _ := env.store.AccountConnection(t.Context(), accountID); storedAccess != testMgmtAccess {
		t.Fatalf("rename touched credential: %q", storedAccess)
	}

	// 带 accessToken 走轮换（同用户 + 新 Refresh）→ 200 {account, refreshToken:"stored"}；快照保留。
	cfg.AccessToken = "mgmt-access-4"
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID), map[string]any{
		"name": "renamed-acc", "accessToken": "mgmt-access-4", "refreshToken": "refresh-4",
	})
	if status != http.StatusOK {
		t.Fatalf("account rotation status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "account rotation", "mgmt-access-4", "refresh-4", testMgmtRefresh)
	if decodeMap(t, raw)["refreshToken"] != "stored" {
		t.Fatalf("account rotation refreshToken = %s", raw)
	}
	_, _, storedAccess, _ := env.store.AccountConnection(t.Context(), accountID)
	if storedAccess != "mgmt-access-4" {
		t.Fatalf("stored access after account rotation = %q", storedAccess)
	}
	session := getSession(t, env, accountID)
	if session["managementEpoch"].(float64) != 0 || session["hasRefreshToken"] != true {
		t.Fatalf("session after account rotation = %#v", session)
	}
	if state := getManagement(t, env, accountID); state["snapshot"] == nil {
		t.Fatalf("snapshot lost on same-user account rotation: %#v", state)
	}

	// 非法凭证输入 → 400 invalid_credential。
	for name, body := range map[string]map[string]any{
		"empty credential": {"name": "renamed-acc", "credential": "  "},
		"refresh only":     {"name": "renamed-acc", "refreshToken": "x"},
		"expiry only":      {"name": "renamed-acc", "tokenExpiresAt": 12345},
		"mismatch":         {"name": "renamed-acc", "credential": "a", "accessToken": "b"},
	} {
		status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID), body)
		if status != http.StatusBadRequest || errorCode(t, raw) != domain.CodeInvalidCredential {
			t.Fatalf("%s status=%d body=%s", name, status, raw)
		}
	}

	// 无法验证且账号有 Key → 409 account_has_keys（经 PUT /accounts 路径）。
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(accountID), map[string]any{
		"name": "renamed-acc", "credential": "unverifiable-cred",
	})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeAccountHasKeys {
		t.Fatalf("account unverified replacement status=%d body=%s", status, raw)
	}

	// 重名 → 409 duplicate_record。
	secondStatus, secondRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "second", "credential": "second-cred",
	})
	if secondStatus != http.StatusCreated {
		t.Fatalf("create second account: %d %s", secondStatus, secondRaw)
	}
	secondID := nestedID(t, secondRaw, "account")
	status, raw = env.do(http.MethodPut, "/api/v1/admin/accounts/"+itoa(secondID), map[string]any{"name": "renamed-acc"})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeDuplicateRecord {
		t.Fatalf("rename duplicate status=%d body=%s", status, raw)
	}
	// 404。
	status, raw = env.do(http.MethodPatch, "/api/v1/admin/accounts/999", map[string]any{"enabled": true})
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeAccountNotFound {
		t.Fatalf("patch missing account status=%d body=%s", status, raw)
	}
}

// ----------------------------- key-groups / keys/bulk -----------------------------

func TestKeyGroupsAndBulkCreate(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions(mgmtKey(101, "key-a", testMgmtKey, 1, nil, ""))
	env := newAPIEnv(t, opts)
	siteID := createMgmtSite(t, env)
	accountID := connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})

	// key-groups：两个分组；分组 1 已有 1 个 Key，分组 2 为空；倍率用户覆盖优先（1.2）。
	groups := keyGroupsOf(t, env, accountID)
	if groups["requiresSync"] != false || groups["syncedAt"] == "" {
		t.Fatalf("key-groups = %#v", groups)
	}
	list := groups["groups"].([]any)
	if len(list) != 2 {
		t.Fatalf("key-groups groups = %#v", list)
	}
	first := list[0].(map[string]any)
	second := list[1].(map[string]any)
	if first["groupId"].(float64) != 1 || first["keyCount"].(float64) != 1 || first["rate"].(float64) != 1.2 ||
		first["subscriptionType"] != "standard" {
		t.Fatalf("group 1 = %#v", first)
	}
	if second["groupId"].(float64) != 2 || second["keyCount"].(float64) != 0 || second["rate"].(float64) != 1.0 {
		t.Fatalf("group 2 = %#v", second)
	}

	// 前缀非法 / 选择非法 → 400。
	for name, tc := range map[string]struct {
		body map[string]any
		code string
	}{
		"prefix too long": {map[string]any{"groupIds": []int64{2}, "namePrefix": strings.Repeat("a", 61)}, domain.CodeInvalidPrefix},
		"prefix crlf":     {map[string]any{"groupIds": []int64{2}, "namePrefix": "a\r\nb"}, domain.CodeInvalidPrefix},
		"empty selection": {map[string]any{}, domain.CodeInvalidSelection},
		"unknown group":   {map[string]any{"groupIds": []int64{99}}, domain.CodeInvalidSelection},
		"duplicate group": {map[string]any{"groupIds": []int64{2, 2}}, domain.CodeInvalidSelection},
		"too many groups": {map[string]any{"groupIds": []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21}}, domain.CodeInvalidSelection},
	} {
		status, raw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/keys/bulk", tc.body)
		if status != http.StatusBadRequest || errorCode(t, raw) != tc.code {
			t.Fatalf("%s status=%d body=%s (want %s)", name, status, raw, tc.code)
		}
	}

	// 显式选择 [1,2]：分组 1 已有 Key → skipped；分组 2 创建成功 → 同步导入并启用。
	status, raw := env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/keys/bulk", map[string]any{
		"groupIds": []int64{1, 2}, "namePrefix": "bulk",
	})
	if status != http.StatusOK {
		t.Fatalf("bulk create status=%d body=%s", status, raw)
	}
	assertNoLeak(t, raw, "bulk create", testMgmtAccess, testMgmtRefresh)
	result := decodeMap(t, raw)
	created := result["created"].([]any)
	if len(created) != 1 || len(result["skipped"].([]any)) != 1 || result["enabledLocal"].(float64) != 1 {
		t.Fatalf("bulk result = %#v", result)
	}
	createdItem := created[0].(map[string]any)
	if createdItem["groupId"].(float64) != 2 || createdItem["groupName"] != "g-extra" || createdItem["upstreamId"].(float64) != 1000 {
		t.Fatalf("bulk created = %#v", createdItem)
	}
	if result["syncWarning"] != nil {
		t.Fatalf("bulk syncWarning = %#v", result["syncWarning"])
	}
	if len(result["failed"].([]any)) != 0 {
		t.Fatalf("bulk failed = %#v", result["failed"])
	}
	// 上游 Key 名带前缀；本地已导入并启用。
	if len(cfg.Keys) != 2 || cfg.Keys[1].Name != "bulk-g-extra" || cfg.Keys[1].ID != 1000 {
		t.Fatalf("upstream keys after bulk = %+v", cfg.Keys)
	}
	tokens := tokensOf(t, env, accountID)
	if len(tokens) != 2 {
		t.Fatalf("local tokens after bulk = %#v", tokens)
	}
	found := false
	for _, token := range tokens {
		if token["upstreamId"].(float64) == 1000 && token["enabled"] == true && token["groupName"] == "g-extra" {
			found = true
		}
	}
	if !found {
		t.Fatalf("bulk-created token not enabled/enriched: %#v", tokens)
	}

	// 再次 createMissing：两个分组都已有 Key → created 为空、不再创建。
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(accountID)+"/keys/bulk", map[string]any{
		"createMissing": true,
	})
	if status != http.StatusOK || len(decodeMap(t, raw)["created"].([]any)) != 0 {
		t.Fatalf("second createMissing status=%d body=%s", status, raw)
	}
	if len(cfg.Keys) != 2 {
		t.Fatalf("createMissing duplicated keys: %+v", cfg.Keys)
	}

	// 无快照 → 409 sync_required（新账号未同步）。
	emptyStatus, emptyRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "no-snapshot", "credential": testMgmtAccess,
	})
	if emptyStatus != http.StatusCreated {
		t.Fatalf("create no-snapshot account: %d %s", emptyStatus, emptyRaw)
	}
	emptyID := nestedID(t, emptyRaw, "account")
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(emptyID)+"/keys/bulk", map[string]any{"createMissing": true})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeSyncRequired {
		t.Fatalf("bulk without snapshot status=%d body=%s", status, raw)
	}
	// 无快照的 key-groups → requiresSync=true、groups 为空。
	groups = keyGroupsOf(t, env, emptyID)
	if groups["requiresSync"] != true || len(groups["groups"].([]any)) != 0 {
		t.Fatalf("empty key-groups = %#v", groups)
	}

	// 无管理凭证 → 409 management_session_required。
	noCredStatus, noCredRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{"name": "no-cred"})
	if noCredStatus != http.StatusCreated {
		t.Fatalf("create no-cred account: %d %s", noCredStatus, noCredRaw)
	}
	noCredID := nestedID(t, noCredRaw, "account")
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(noCredID)+"/keys/bulk", map[string]any{"createMissing": true})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeManagementSessionRequired {
		t.Fatalf("bulk without credential status=%d body=%s", status, raw)
	}

	// 非 Sub2API → key-groups 409 unsupported_platform；bulk 409 unsupported_platform。
	newSiteStatus, newSiteRaw := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "site-other", "platform": "new-api", "baseUrl": "https://other.example.com",
	})
	if newSiteStatus != http.StatusCreated {
		t.Fatalf("create other site: %d %s", newSiteStatus, newSiteRaw)
	}
	otherSite := nestedID(t, newSiteRaw, "site")
	accStatus, accRaw := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(otherSite)+"/accounts", map[string]any{
		"name": "other-acc", "credential": "other-cred",
	})
	if accStatus != http.StatusCreated {
		t.Fatalf("create other account: %d %s", accStatus, accRaw)
	}
	otherAccount := nestedID(t, accRaw, "account")
	status, raw = env.do(http.MethodGet, "/api/v1/admin/accounts/"+itoa(otherAccount)+"/key-groups", nil)
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeUnsupportedPlatform {
		t.Fatalf("new-api key-groups status=%d body=%s", status, raw)
	}
	status, raw = env.do(http.MethodPost, "/api/v1/admin/accounts/"+itoa(otherAccount)+"/keys/bulk", map[string]any{"createMissing": true})
	if status != http.StatusConflict || errorCode(t, raw) != domain.CodeUnsupportedPlatform {
		t.Fatalf("new-api bulk status=%d body=%s", status, raw)
	}

	// 404：账号不存在。
	status, raw = env.do(http.MethodGet, "/api/v1/admin/accounts/999/key-groups", nil)
	if status != http.StatusNotFound || errorCode(t, raw) != domain.CodeAccountNotFound {
		t.Fatalf("missing account key-groups status=%d body=%s", status, raw)
	}
}
