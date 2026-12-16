package upstreamapi

import (
	"net/http"
	"testing"

	"modelharbor/internal/mockupstream"
)

// AGENTS §3.1（未知 ≠ 0）：站点下的账号数来自 COUNT，已知为 0 时必须序列化成 0。
// 省略字段会让管理台把它读成"未知"并显示 —，把一个已知事实伪装成缺失。
func TestListSitesReportsZeroAccounts(t *testing.T) {
	t.Parallel()
	env := newAPIEnv(t, mockupstream.Options{})

	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name":     "empty-site",
		"platform": "sub2api",
		"baseUrl":  env.mock.URL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site status = %d body=%s", status, body)
	}

	status, body = env.do(http.MethodGet, "/api/v1/admin/sites", nil)
	if status != http.StatusOK {
		t.Fatalf("list sites status = %d body=%s", status, body)
	}
	sites, ok := decodeMap(t, body)["sites"].([]any)
	if !ok || len(sites) != 1 {
		t.Fatalf("sites payload = %s", body)
	}
	site, ok := sites[0].(map[string]any)
	if !ok {
		t.Fatalf("site payload = %s", body)
	}
	accounts, ok := site["accounts"].(float64)
	if !ok {
		t.Fatalf("site response omitted accounts (unknown instead of a known 0): %s", body)
	}
	if accounts != 0 {
		t.Fatalf("accounts = %v, want 0", accounts)
	}
}
