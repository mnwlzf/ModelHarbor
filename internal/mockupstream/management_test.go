package mockupstream

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// TestManagementEndpoints 覆盖 M4 mock 管理面的基本行为（快照 5 类 GET、令牌轮换、
// Key 写回与可选 billing 端点）；平台层对字段/分页/错误形状的严格测试在
// internal/platform 自己的测试里，这里只验证替身本身一致。
func TestManagementEndpoints(t *testing.T) {
	groupID := int64(7)
	rate := 1.25
	userRate := 0.9
	mgmt := &ManagementConfig{
		AccessToken:  "mgmt-access",
		RefreshToken: "mgmt-refresh",
		UserID:       42,
		Username:     "alice",
		Groups: []ManagementGroupConfig{{
			ID: 7, Name: "vip", Platform: "openai", Status: "active",
			SubscriptionType: "standard", Rate: &rate, UserRate: &userRate,
		}},
		Keys: []ManagementKeyConfig{{
			ID: 11, Name: "key-a", Secret: "sk-mock-key-a", Status: "active", GroupID: &groupID,
		}},
	}
	server := New(Options{Models: []string{"m1"}, Management: mgmt})
	defer server.Close()

	do := func(method, path, token, body string) (int, map[string]any, string) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, server.URL()+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		return resp.StatusCode, payload, string(raw)
	}

	// 管理鉴权：缺/错令牌 → 401。
	if status, _, _ := do(http.MethodGet, "/api/v1/auth/me", "", ""); status != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d", status)
	}
	status, payload, raw := do(http.MethodGet, "/api/v1/auth/me", "mgmt-access", "")
	if status != http.StatusOK {
		t.Fatalf("auth/me = %d %s", status, raw)
	}
	data := payload["data"].(map[string]any)
	if data["id"].(float64) != 42 || data["username"] != "alice" || data["balance"].(float64) != 100 {
		t.Fatalf("auth/me data = %#v", data)
	}

	// groups / rates / stats。
	status, payload, raw = do(http.MethodGet, "/api/v1/groups/available?page=1&page_size=100", "mgmt-access", "")
	if status != http.StatusOK {
		t.Fatalf("groups = %d %s", status, raw)
	}
	groups := payload["data"].(map[string]any)
	items := groups["items"].([]any)
	if len(items) != 1 || groups["total"].(float64) != 1 {
		t.Fatalf("groups = %#v", groups)
	}
	if rate := items[0].(map[string]any)["rate_multiplier"].(float64); rate != 1.25 {
		t.Fatalf("group rate = %v", rate)
	}
	status, payload, raw = do(http.MethodGet, "/api/v1/groups/rates", "mgmt-access", "")
	if status != http.StatusOK || payload["data"].(map[string]any)["7"].(float64) != 0.9 {
		t.Fatalf("group rates = %d %s", status, raw)
	}
	status, _, raw = do(http.MethodGet, "/api/v1/usage/dashboard/stats", "mgmt-access", "")
	if status != http.StatusOK || !strings.Contains(raw, "today_actual_cost") {
		t.Fatalf("stats = %d %s", status, raw)
	}

	// keys 列表 + 详情（含 group）。
	status, payload, raw = do(http.MethodGet, "/api/v1/keys?page=1&page_size=100", "mgmt-access", "")
	if status != http.StatusOK {
		t.Fatalf("keys = %d %s", status, raw)
	}
	if payload["data"].(map[string]any)["total"].(float64) != 1 {
		t.Fatalf("keys = %s", raw)
	}
	status, payload, raw = do(http.MethodGet, "/api/v1/keys/11", "mgmt-access", "")
	if status != http.StatusOK {
		t.Fatalf("key detail = %d %s", status, raw)
	}
	detail := payload["data"].(map[string]any)
	if detail["group"].(map[string]any)["subscription_type"] != "standard" {
		t.Fatalf("key detail group = %#v", detail)
	}

	// 创建 Key → 列表增加；更新 → 生效；删除 → 404。
	status, payload, raw = do(http.MethodPost, "/api/v1/keys", "mgmt-access", `{"name":"new-key","group_id":7}`)
	if status != http.StatusOK {
		t.Fatalf("create key = %d %s", status, raw)
	}
	created := payload["data"].(map[string]any)
	createdID := int64(created["id"].(float64))
	if createdID <= 0 || created["key"] == "" {
		t.Fatalf("created key = %#v", created)
	}
	status, payload, raw = do(http.MethodPut, "/api/v1/keys/11", "mgmt-access", `{"quota":5,"status":"inactive","name":"renamed"}`)
	if status != http.StatusOK {
		t.Fatalf("update key = %d %s", status, raw)
	}
	updated := payload["data"].(map[string]any)
	if updated["name"] != "renamed" || updated["status"] != "inactive" || updated["quota"].(float64) != 5 {
		t.Fatalf("updated key = %#v", updated)
	}
	status, _, raw = do(http.MethodDelete, "/api/v1/keys/"+itoa(createdID), "mgmt-access", "")
	if status != http.StatusNoContent {
		t.Fatalf("delete key = %d %s", status, raw)
	}
	if status, _, _ = do(http.MethodGet, "/api/v1/keys/"+itoa(createdID), "mgmt-access", ""); status != http.StatusNotFound {
		t.Fatalf("deleted key status = %d", status)
	}

	// billing 端点：用调用密钥鉴权，返回有效倍率（用户覆盖 0.9）。
	status, payload, raw = do(http.MethodGet, "/v1/sub2api/billing", "sk-mock-key-a", "")
	if status != http.StatusOK {
		t.Fatalf("billing = %d %s", status, raw)
	}
	bill := payload
	if bill["object"] != "sub2api.key_billing" || bill["schema_version"].(float64) != 1 || bill["billing_scope"] != "token" {
		t.Fatalf("billing = %#v", bill)
	}
	if eff := bill["effective_rate_multiplier"].(float64); eff != 0.9 {
		t.Fatalf("effective rate = %v", eff)
	}
	if status, _, _ = do(http.MethodGet, "/v1/sub2api/billing", "wrong-key", ""); status != http.StatusUnauthorized {
		t.Fatalf("billing wrong key status = %d", status)
	}

	// refresh：轮换令牌，旧 access 失效，新 access 可用。
	status, payload, raw = do(http.MethodPost, "/api/v1/auth/refresh", "", `{"refresh_token":"mgmt-refresh"}`)
	if status != http.StatusOK {
		t.Fatalf("refresh = %d %s", status, raw)
	}
	next := payload["data"].(map[string]any)
	nextAccess := next["access_token"].(string)
	nextRefresh := next["refresh_token"].(string)
	if nextAccess == "" || nextRefresh == "" || next["token_type"] != "Bearer" {
		t.Fatalf("refresh data = %#v", next)
	}
	if status, _, _ = do(http.MethodGet, "/api/v1/auth/me", "mgmt-access", ""); status != http.StatusUnauthorized {
		t.Fatalf("old access should be rejected, status = %d", status)
	}
	if status, _, raw = do(http.MethodGet, "/api/v1/auth/me", nextAccess, ""); status != http.StatusOK {
		t.Fatalf("new access = %d %s", status, raw)
	}
	if status, _, _ = do(http.MethodPost, "/api/v1/auth/refresh", "", `{"refresh_token":"mgmt-refresh"}`); status != http.StatusUnauthorized {
		t.Fatalf("old refresh should be rejected, status = %d", status)
	}

	// 失败注入。
	mgmt.FailPaths = map[string]int{"GET /api/v1/auth/me": http.StatusInternalServerError}
	if status, _, _ = do(http.MethodGet, "/api/v1/auth/me", nextAccess, ""); status != http.StatusInternalServerError {
		t.Fatalf("injected failure status = %d", status)
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
