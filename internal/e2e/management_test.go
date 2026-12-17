package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/app"
	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
)

// newManagementEnv 与 newEnv 相同，但允许注入 mockupstream 选项（管理面配置）。
func newManagementEnv(t *testing.T, opts mockupstream.Options) *env {
	t.Helper()
	mock := mockupstream.New(opts)
	t.Cleanup(mock.Close)

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Address:      "127.0.0.1:0",
		DataDir:      t.TempDir(),
		AdminToken:   adminToken,
		BusinessZone: "Asia/Shanghai",
		Location:     loc,
		LogLevel:     slog.LevelError,

		SSEMaxLineBytes:  1 << 20,
		SSEMaxEventBytes: 1 << 20,
		SSEMaxEventLines: 4096,

		BillingTickInterval:         10 * time.Millisecond,
		BillingFirstReadDelay:       0,
		BillingPageInterval:         0,
		BillingPageJitter:           0,
		BillingRoundInterval:        100 * time.Millisecond,
		BillingAccountBudgetPerHour: 100,
		BillingOriginBudgetPerHour:  100,
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	application, err := app.Build(cfg, "e2e", logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	srv := httptest.NewServer(application.Handler)
	t.Cleanup(srv.Close)
	e := &env{app: application, base: srv.URL, mock: mock}
	e.relaxFirstQueueLimits(t)
	return e
}

// adminRaw 与 admin 相同，但返回原始响应体，便于断言错误码与"不泄漏凭证"。
func (e *env) adminRaw(t *testing.T, method, path string, body any, out any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+adminToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: decode %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode, raw
}

func decodeBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return out
}

func errorCodeOf(t *testing.T, raw []byte) string {
	t.Helper()
	payload := decodeBody(t, raw)
	envelope, _ := payload["error"].(map[string]any)
	code, _ := envelope["code"].(string)
	return code
}

// TestManagementPlane 跑通 M4 Wave C 管理面闭环（docs/plan-m4.md §11）：
//
//	会话接入 → 快照导入 → 计费核验 → 探路由 → 转发
//	→ 上游 Key 停用/余额耗尽退出选路（原因码可见）→ 恢复
//	→ 401 刷新续期 + 未知结果 reauth_required + 重新认证恢复
//	→ Key 写回（改名/配额/到期/停用/删除，回显不写上游）
//	→ 按分组创建、现场核验（manual 锁定）、未绑定/已绑定边界
//	→ 无法验证换绑（无 Key 允许、有 Key 拒绝）与身份不符拒绝。
func TestManagementPlane(t *testing.T) {
	groupVIP, groupOther := int64(7), int64(8)
	rate, userRate := 1.0, 1.2
	mgmt := &mockupstream.ManagementConfig{
		AccessToken:  "mgmt-access",
		RefreshToken: "mgmt-refresh",
		UserID:       42,
		Username:     "e2e-user",
		Groups: []mockupstream.ManagementGroupConfig{
			{ID: groupVIP, Name: "vip", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: &rate, UserRate: &userRate},
			{ID: groupOther, Name: "other", Platform: "openai", Status: "active", SubscriptionType: "standard", Rate: &rate},
		},
		Keys: []mockupstream.ManagementKeyConfig{{
			ID: 11, Name: "key-a", Secret: "sk-upstream", Status: "active", GroupID: &groupVIP,
		}},
	}
	e := newManagementEnv(t, mockupstream.Options{
		Models:     []string{"deepseek-v4-pro", "qwen-max"},
		RequireKey: "",
		Management: mgmt,
	})
	ctx := context.Background()

	// 1) 建站 + 验证 + 会话接入。
	var siteResp struct {
		Site domain.Site `json:"site"`
	}
	mustOK(t, e.admin(t, http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "mgmt-e2e", "platform": "sub2api", "baseUrl": e.mock.URL(), "enabled": true,
	}, &siteResp), nil)

	var profile struct {
		ID       int64    `json:"id"`
		Username string   `json:"username"`
		Balance  *float64 `json:"balance"`
		Status   string   `json:"status"`
	}
	status, raw := e.adminRaw(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/sites/%d/accounts/verify", siteResp.Site.ID),
		map[string]any{"accessToken": "mgmt-access"}, &profile)
	if status != http.StatusOK || profile.ID != 42 || profile.Username != "e2e-user" || profile.Status != "active" {
		t.Fatalf("verify = %d %s profile=%+v", status, raw, profile)
	}

	expiresAt := time.Now().Add(time.Hour).UnixMilli()
	var connectResp struct {
		ID                  int64  `json:"id"`
		Initialized         bool   `json:"initialized"`
		SessionStatus       string `json:"sessionStatus"`
		ModelInitialization string `json:"modelInitialization"`
		Warning             string `json:"warning"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/sites/%d/accounts/connect", siteResp.Site.ID), map[string]any{
		"name": "main", "accessToken": "mgmt-access", "refreshToken": "mgmt-refresh", "tokenExpiresAt": expiresAt,
	}, &connectResp), nil)
	if connectResp.ID == 0 || !connectResp.Initialized {
		t.Fatalf("connect = %+v", connectResp)
	}
	accountID := connectResp.ID

	// 2) 快照导入：profile/groups/keys 落库，密钥不入快照；本地 Key 与上游编号绑定。
	var state struct {
		Settings  domain.ManagementSettings  `json:"settings"`
		Snapshot  *domain.ManagementSnapshot `json:"snapshot"`
		LastError string                     `json:"lastError"`
	}
	status, raw = e.adminRaw(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/management", accountID), nil, &state)
	if status != http.StatusOK || state.Snapshot == nil {
		t.Fatalf("management = %d %s", status, raw)
	}
	if state.Snapshot.Profile.ID != 42 || len(state.Snapshot.Groups) != 2 || len(state.Snapshot.Keys) != 1 {
		t.Fatalf("snapshot = %+v", state.Snapshot)
	}
	if state.Snapshot.Keys[0].LocalTokenID == 0 || state.Snapshot.Keys[0].ID != 11 {
		t.Fatalf("snapshot key binding = %+v", state.Snapshot.Keys[0])
	}
	for _, secret := range []string{"mgmt-access", "mgmt-refresh", "sk-upstream"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("management response leaked %q: %s", secret, raw)
		}
	}

	var tokensResp struct {
		Tokens []domain.UpstreamToken `json:"tokens"`
		Total  int                    `json:"total"`
	}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/tokens", accountID), nil, &tokensResp), nil)
	if len(tokensResp.Tokens) != 1 {
		t.Fatalf("tokens = %+v", tokensResp)
	}
	token := tokensResp.Tokens[0]
	if token.UpstreamID != 11 || token.UpstreamStatus != "active" || token.GroupName != "vip" ||
		token.GroupRate == nil || *token.GroupRate != 1.2 {
		t.Fatalf("enriched token = %+v", token)
	}

	// 3) 计费设置由快照重算并自动核验：balance + 快照倍率 1.2 + 实际倍率 1.2。
	var settings domain.TokenGatewaySettings
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/tokens/%d/gateway", token.ID), nil, &settings), nil)
	if settings.BillingMode != domain.BillingBalance || settings.SnapshotRate == nil || *settings.SnapshotRate != 1.2 {
		t.Fatalf("gateway settings after snapshot = %+v", settings)
	}
	if settings.EffectiveRate == nil || *settings.EffectiveRate != 1.2 {
		t.Fatalf("auto billing inspection did not set effectiveRate = %+v", settings)
	}
	if settings.BillingValidUntil == nil || !settings.BillingValidUntil.After(time.Now()) {
		t.Fatalf("billing window = %+v", settings.BillingValidUntil)
	}

	// 4) 手动同步：管理结果 + 目录刷新结果兼容结构；再跑同步不应重复导入。
	var syncResp struct {
		Results    []map[string]any `json:"results"`
		Total      int              `json:"total"`
		Failed     int              `json:"failed"`
		Accounts   int              `json:"accounts"`
		Synced     int              `json:"synced"`
		Management []struct {
			AccountID        int64 `json:"accountId"`
			OK               bool  `json:"ok"`
			BillingConfirmed int   `json:"billingConfirmed"`
			BillingFailed    int   `json:"billingFailed"`
			ImportedTokens   int   `json:"importedTokens"`
		} `json:"management"`
	}
	status, raw = e.adminRaw(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/sync", accountID), nil, &syncResp)
	if status != http.StatusOK || len(syncResp.Management) == 0 || !syncResp.Management[0].OK {
		t.Fatalf("sync = %d %s", status, raw)
	}
	if syncResp.Management[0].BillingConfirmed < 1 {
		t.Fatalf("billingConfirmed = %d (want >= 1)", syncResp.Management[0].BillingConfirmed)
	}
	if syncResp.Management[0].ImportedTokens != 0 {
		t.Fatalf("re-sync imported %d tokens, want 0", syncResp.Management[0].ImportedTokens)
	}
	if syncResp.Total < 1 {
		t.Fatalf("sync catalog results missing: %s", raw)
	}

	// 5) 目录刷新已在导入时自动完成（pending 已入首探队列）；主动探测负责维护，
	//    首探队列每 Key 每轮探 1 件，直到自动生成路由与渠道（FR-POOL-038）。
	var routes []domain.Route
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := e.app.Worker.RunOnce(ctx); err != nil {
			t.Fatalf("worker run: %v", err)
		}
		if err := e.app.First.RunOnce(ctx); err != nil {
			t.Fatalf("first queue run: %v", err)
		}
		var routesResp struct {
			Routes []domain.Route `json:"routes"`
		}
		mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/routes", nil, &routesResp), nil)
		routes = routesResp.Routes
		ready := len(routes) == 2
		probes, _ := e.app.Store.ListProbesByToken(ctx, token.ID)
		chatPassed := map[string]bool{}
		for _, p := range probes {
			if p.Protocol == domain.ProtocolChat && p.Status == domain.ProbePassed {
				chatPassed[p.Model] = true
			}
		}
		for _, r := range routes {
			if len(r.Channels) == 0 || !chatPassed[r.Name] {
				ready = false
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("routes not ready: routes=%+v probes=%+v", routes, probes)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 6) 配置渠道单价并签发分发 Key。
	for _, route := range routes {
		var routeSettings domain.RouteGatewaySettings
		mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), nil, &routeSettings), nil)
		channels := make([]map[string]any, 0, len(route.Channels))
		for _, ch := range route.Channels {
			channels = append(channels, map[string]any{
				"channelId": ch.ID, "inputPriceMicro": 1_000_000, "outputPriceMicro": 2_000_000,
			})
		}
		mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), map[string]any{
			"strategy": "priority", "maxAttempts": 3, "timeoutSeconds": 60,
			"allowConversion": false, "channels": channels, "version": routeSettings.Version,
		}, nil), nil)
	}
	var keyResp struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	mustOK(t, e.admin(t, http.MethodPost, "/api/v1/admin/downstream-keys", map[string]any{
		"name": "mgmt-key", "enabled": true, "budgetMicro": int64(100_000_000),
		"scope": map[string]any{"mode": "all"},
	}, &keyResp), nil)
	secret := keyResp.Secret

	chat := func() (int, []byte) {
		resp, body := e.gateway(t, http.MethodPost, "/v1/chat/completions", secret, map[string]any{
			"model": "deepseek-v4-pro", "max_tokens": 16,
			"messages": []map[string]any{{"role": "user", "content": "hello"}},
		})
		return resp.StatusCode, body
	}
	if code, body := chat(); code != http.StatusOK {
		t.Fatalf("chat before status gates = %d %s", code, body)
	}

	// 预演与真实请求共用规划器：无 eligible 时请求不落库（网关直接 503），原因码从预演读取。
	var chatRouteID int64
	for _, route := range routes {
		if route.Name == "deepseek-v4-pro" {
			chatRouteID = route.ID
		}
	}
	if chatRouteID == 0 {
		t.Fatalf("chat route not found: %+v", routes)
	}
	previewReasons := func() []string {
		t.Helper()
		var preview struct {
			Candidates []domain.Candidate `json:"candidates"`
		}
		mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/routes/%d/gateway-preview", chatRouteID), map[string]any{
			"keyId": keyResp.Key.ID, "protocol": "chat", "input": 10, "output": 10,
		}, &preview), nil)
		out := make([]string, 0, len(preview.Candidates))
		for _, c := range preview.Candidates {
			out = append(out, c.Reason)
		}
		return out
	}
	hasReason := func(reasons []string, want string) bool {
		for _, reason := range reasons {
			if reason == want {
				return true
			}
		}
		return false
	}
	syncNow := func() {
		t.Helper()
		status, body := e.adminRaw(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/sync?billing=false", accountID), nil, nil)
		if status != http.StatusOK {
			t.Fatalf("sync = %d %s", status, body)
		}
	}

	// 7) 上游 Key 停用 → 退出选路，原因码在预演可见；恢复后可用。
	mgmt.Keys[0].Status = "inactive"
	syncNow()
	if code, body := chat(); code == http.StatusOK {
		t.Fatalf("chat should fail when upstream key inactive: %s", body)
	}
	if reasons := previewReasons(); !hasReason(reasons, domain.ReasonUpstreamKeyUnavailable) {
		t.Fatalf("preview reasons = %v, want %s", reasons, domain.ReasonUpstreamKeyUnavailable)
	}
	mgmt.Keys[0].Status = "active"

	// 8) 上游余额耗尽（真实 0，不是未知）→ 退出选路；恢复后可用。
	mgmt.Balance = 0
	mgmt.BalanceSet = true
	syncNow()
	if code, body := chat(); code == http.StatusOK {
		t.Fatalf("chat should fail when upstream balance exhausted: %s", body)
	}
	if reasons := previewReasons(); !hasReason(reasons, domain.ReasonUpstreamBalanceExhausted) {
		t.Fatalf("preview reasons = %v, want %s", reasons, domain.ReasonUpstreamBalanceExhausted)
	}
	mgmt.Balance = 100
	mgmt.BalanceSet = false
	syncNow()
	if code, body := chat(); code != http.StatusOK {
		t.Fatalf("chat after restoring upstream = %d %s", code, body)
	}

	// 9) 会话续期：旧 Access 被上游拒绝（401）→ 自动 Refresh 后重试成功。
	mgmt.AccessToken = "stale-access-token"
	syncNow()
	var session domain.AccountSession
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/session", accountID), nil, &session), nil)
	if !session.HasRefreshToken || session.TokenExpiresAt == nil || session.UpstreamUserID == nil || *session.UpstreamUserID != 42 {
		t.Fatalf("session after refresh = %+v", session)
	}
	if session.Status == "reauth_required" || session.RefreshRecoveryRequired {
		t.Fatalf("session should be healthy after automatic refresh: %+v", session)
	}

	// 10) 未知续期结果：Refresh 5xx → 409 reauth_required 且保留 recovery，不重复使用旧 Refresh。
	validAccess := mgmt.AccessToken
	mgmt.AccessToken = "stale-again"
	mgmt.FailPaths = map[string]int{"POST /api/v1/auth/refresh": http.StatusInternalServerError}
	status, raw = e.adminRaw(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/sync?billing=false", accountID), nil, nil)
	if status != http.StatusConflict || errorCodeOf(t, raw) != domain.CodeReauthRequired {
		t.Fatalf("unknown refresh outcome = %d %s, want 409 reauth_required", status, raw)
	}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/session", accountID), nil, &session), nil)
	if session.Status != "reauth_required" || !session.RefreshRecoveryRequired {
		t.Fatalf("session after unknown refresh = %+v", session)
	}
	// 用有效的新凭据整套更新恢复（身份一致 → 同用户续期，清 recovery）。
	mgmt.FailPaths = nil
	mgmt.AccessToken = "recovered-access"
	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/accounts/%d/credential", accountID), map[string]any{
		"accessToken": "recovered-access", "refreshToken": validAccess,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("credential recovery = %d %s", status, raw)
	}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/session", accountID), nil, &session), nil)
	if session.RefreshRecoveryRequired || session.Status == "reauth_required" {
		t.Fatalf("session not recovered: %+v", session)
	}
	syncNow()

	// 11) Key 写回：配额/到期/改名/启停；回显 PUT 不触发上游写。
	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d", token.ID), map[string]any{
		"name": "key-a", "quota": 5.0, "expiresAt": "2030-01-01T00:00:00Z",
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("token writeback = %d %s", status, raw)
	}
	if mgmt.Keys[0].Quota == nil || *mgmt.Keys[0].Quota != 5 || mgmt.Keys[0].ExpiresAt != "2030-01-01T00:00:00Z" {
		t.Fatalf("upstream key after writeback = %+v", mgmt.Keys[0])
	}
	mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d", token.ID), map[string]any{
		"name": "renamed-key",
	}, nil), nil)
	if mgmt.Keys[0].Name != "renamed-key" {
		t.Fatalf("upstream key name = %q", mgmt.Keys[0].Name)
	}
	// 回显 GET 对象 PUT 回去：不应触发上游写（用失败注入证明）。
	var tokenView map[string]any
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/tokens/%d", token.ID), nil, &tokenView), nil)
	mgmt.FailPaths = map[string]int{"PUT /api/v1/keys/11": http.StatusInternalServerError}
	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d", token.ID), tokenView, nil)
	if status != http.StatusOK {
		t.Fatalf("echo token PUT should not write upstream: %d %s", status, raw)
	}
	mgmt.FailPaths = nil

	// 启停写回。
	status, raw = e.adminRaw(t, http.MethodPatch, fmt.Sprintf("/api/v1/admin/tokens/%d", token.ID), map[string]any{"enabled": false}, nil)
	if status != http.StatusOK || mgmt.Keys[0].Status != "inactive" {
		t.Fatalf("disable writeback = %d %s upstream=%+v", status, raw, mgmt.Keys[0])
	}
	status, raw = e.adminRaw(t, http.MethodPatch, fmt.Sprintf("/api/v1/admin/tokens/%d", token.ID), map[string]any{"enabled": true}, nil)
	if status != http.StatusOK || mgmt.Keys[0].Status != "active" {
		t.Fatalf("enable writeback = %d %s upstream=%+v", status, raw, mgmt.Keys[0])
	}

	// 12) 按分组创建：group 8 无 Key → 创建 → 同步导入并启用 → 删除写回。
	var groupsResp struct {
		Groups []struct {
			GroupID  int64 `json:"groupId"`
			KeyCount int   `json:"keyCount"`
		} `json:"groups"`
		RequiresSync bool `json:"requiresSync"`
	}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/key-groups", accountID), nil, &groupsResp), nil)
	if groupsResp.RequiresSync || len(groupsResp.Groups) != 2 {
		t.Fatalf("key groups = %+v", groupsResp)
	}
	for _, g := range groupsResp.Groups {
		if g.GroupID == groupOther && g.KeyCount != 0 {
			t.Fatalf("group 8 keyCount = %d", g.KeyCount)
		}
	}
	var bulkResp struct {
		Created []struct {
			GroupID    int64 `json:"groupId"`
			UpstreamID int64 `json:"upstreamId"`
		} `json:"created"`
		Failed       []map[string]any `json:"failed"`
		EnabledLocal int              `json:"enabledLocal"`
		SyncWarning  string           `json:"syncWarning"`
	}
	status, raw = e.adminRaw(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/keys/bulk", accountID),
		map[string]any{"groupIds": []int64{groupOther}}, &bulkResp)
	if status != http.StatusOK || len(bulkResp.Created) != 1 || bulkResp.SyncWarning != "" {
		t.Fatalf("bulk create = %d %s", status, raw)
	}
	createdUpstreamID := bulkResp.Created[0].UpstreamID
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/tokens", accountID), nil, &tokensResp), nil)
	var createdTokenID int64
	for _, item := range tokensResp.Tokens {
		if item.UpstreamID == createdUpstreamID {
			createdTokenID = item.ID
		}
	}
	if createdTokenID == 0 {
		t.Fatalf("bulk-created key not imported: %+v", tokensResp.Tokens)
	}
	// 删除写回：上游 Key 消失、本地记录删除。
	status, raw = e.adminRaw(t, http.MethodDelete, fmt.Sprintf("/api/v1/admin/tokens/%d", createdTokenID), nil, nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete bound token = %d %s", status, raw)
	}
	for _, key := range mgmt.Keys {
		if key.ID == createdUpstreamID {
			t.Fatalf("upstream key %d still exists after delete", createdUpstreamID)
		}
	}

	// 13) 现场核验与人工锁定：manual 设置优先，核验返回 409 billing_manual_locked。
	status, raw = e.adminRaw(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/tokens/%d/inspect-billing", token.ID),
		map[string]any{"upstreamId": 11}, nil)
	if status != http.StatusOK || !bytes.Contains(raw, []byte(`"effectiveRate"`)) {
		t.Fatalf("inspect billing = %d %s", status, raw)
	}
	validUntil := time.Now().Add(24 * time.Hour).UTC()
	mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d/gateway", token.ID), map[string]any{
		"billingMode": "balance", "billingValidUntil": validUntil, "concurrency": 1, "rpmLimit": 0, "manualRate": 1.0,
	}, nil), nil)
	var gateway map[string]any
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/tokens/%d/gateway", token.ID), nil, &gateway), nil)
	if gateway["billingSource"] != domain.BillingSourceManual {
		t.Fatalf("gateway after manual PUT = %#v", gateway)
	}
	if w, _ := gateway["windowRate"].(float64); w != 1.0 {
		t.Fatalf("windowRate = %#v (want 1.0 manual)", gateway["windowRate"])
	}
	if gateway["windowRateSource"] != domain.RateSourceManual {
		t.Fatalf("windowRateSource = %#v", gateway["windowRateSource"])
	}
	status, raw = e.adminRaw(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/tokens/%d/inspect-billing", token.ID),
		map[string]any{"upstreamId": 11}, nil)
	if status != http.StatusConflict || errorCodeOf(t, raw) != domain.CodeBillingManualLocked {
		t.Fatalf("inspect-billing on manual key = %d %s, want 409 billing_manual_locked", status, raw)
	}

	// 14) 未绑定 Key 与已绑定 Key 的写回边界。
	var manualResp struct {
		Token domain.UpstreamToken `json:"token"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/tokens", accountID),
		map[string]any{"name": "manual-key", "credential": "sk-manual"}, &manualResp), nil)
	manualID := manualResp.Token.ID
	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d", manualID),
		map[string]any{"name": "manual-key", "quota": 5.0}, nil)
	if status != http.StatusConflict || errorCodeOf(t, raw) != domain.CodeUpstreamSyncRequired {
		t.Fatalf("unbound quota writeback = %d %s, want 409 upstream_sync_required", status, raw)
	}
	var updateResp struct {
		UpstreamSynced *bool `json:"upstreamSynced"`
	}
	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d", manualID),
		map[string]any{"name": "manual-renamed"}, &updateResp)
	if status != http.StatusOK {
		t.Fatalf("unbound rename = %d %s", status, raw)
	}
	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d", token.ID),
		map[string]any{"name": "renamed-key", "credential": "sk-other"}, nil)
	if status != http.StatusBadRequest || errorCodeOf(t, raw) != domain.CodeInvalidTokenEdit {
		t.Fatalf("bound credential edit = %d %s, want 400 invalid_token_edit", status, raw)
	}
	_ = manualID

	// 15) 身份与换绑：
	//   a) 新凭证验证为另一上游用户 → 409 management_identity_mismatch；
	//   b) 无法验证且账号有 Key → 409 account_has_keys；
	//   c) 无法验证且账号无 Key → 允许替换：清快照/Refresh/上游编号/计费确认，代次 +1。
	mgmt.UserID = 99
	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/accounts/%d/credential", accountID),
		map[string]any{"accessToken": mgmt.AccessToken, "refreshToken": mgmt.RefreshToken}, nil)
	if status != http.StatusConflict || errorCodeOf(t, raw) != domain.CodeManagementIdentityMismatch {
		t.Fatalf("credential other user = %d %s, want 409 management_identity_mismatch", status, raw)
	}
	mgmt.UserID = 42

	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/accounts/%d/credential", accountID),
		map[string]any{"accessToken": "unverifiable-secret-1"}, nil)
	if status != http.StatusConflict || errorCodeOf(t, raw) != domain.CodeAccountHasKeys {
		t.Fatalf("unverified replacement with keys = %d %s, want 409 account_has_keys", status, raw)
	}

	// 新建一个无 Key 的本地账号（凭证随意），用无法验证的凭证替换 → 允许并清空/代次 +1。
	var accountB struct {
		Account domain.Account `json:"account"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/sites/%d/accounts", siteResp.Site.ID), map[string]any{
		"name": "side", "credential": "initial-side-secret",
	}, &accountB), nil)
	sideID := accountB.Account.ID
	var credResp struct {
		OK           bool   `json:"ok"`
		RefreshToken string `json:"refreshToken"`
	}
	status, raw = e.adminRaw(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/accounts/%d/credential", sideID),
		map[string]any{"accessToken": "unverifiable-secret-2"}, &credResp)
	if status != http.StatusOK || !credResp.OK || credResp.RefreshToken != "cleared" {
		t.Fatalf("unverified replacement without keys = %d %s", status, raw)
	}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/session", sideID), nil, &session), nil)
	if session.ManagementEpoch != 1 {
		t.Fatalf("side account epoch = %d, want 1", session.ManagementEpoch)
	}
	var sideState struct {
		Snapshot *domain.ManagementSnapshot `json:"snapshot"`
	}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d/management", sideID), nil, &sideState), nil)
	if sideState.Snapshot != nil && sideState.Snapshot.Profile.ID != 0 {
		t.Fatalf("side snapshot should be cleared: %+v", sideState.Snapshot)
	}

	// 16) 同步任务视图含管理同步行。
	var jobs struct {
		Management []struct {
			AccountID       int64  `json:"accountId"`
			IntervalMinutes int    `json:"intervalMinutes"`
			LastAttemptAt   string `json:"lastAttemptAt"`
		} `json:"management"`
		ManagementTotal int `json:"managementTotal"`
	}
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/sync-jobs", nil, &jobs), nil)
	foundJob := false
	for _, job := range jobs.Management {
		if job.AccountID == accountID && job.IntervalMinutes == 15 && job.LastAttemptAt != "" {
			foundJob = true
		}
	}
	if !foundJob {
		t.Fatalf("sync-jobs management = %+v", jobs)
	}
}
