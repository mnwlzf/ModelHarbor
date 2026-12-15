package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 管理快照同步测试（docs/plan-m4.md §4）。所有上游均由 httptest 自建，不依赖 mockupstream。

const managementTestToken = "management-secret"

type managementRequestRecord struct {
	Method        string
	Path          string
	RawQuery      string
	Query         url.Values
	Authorization string
	Accept        string
	UserAgent     string
	XSiteTest     string
}

type managementTestServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []managementRequestRecord
}

func (s *managementTestServer) Requests() []managementRequestRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]managementRequestRecord(nil), s.requests...)
}

func defaultManagementProfile() map[string]any {
	return map[string]any{
		"id": 1, "username": "owner", "status": "active", "balance": 12.5,
		"frozen_balance": 0, "concurrency": 5, "rpm_limit": 0,
		"allowed_groups": []any{2}, "password": "must-not-export",
	}
}

func defaultManagementGroups() []any {
	return []any{defaultManagementGroup(2, "group-openai", "openai", 1.2)}
}

func defaultManagementGroup(id int64, name, platform string, rate float64) map[string]any {
	return map[string]any{
		"id": id, "name": name, "platform": platform, "status": "active",
		"subscription_type": "standard", "rate_multiplier": rate,
		"peak_rate_enabled": true, "peak_start": "18:00", "peak_end": "21:00",
		"peak_rate_multiplier": 1.5, "rpm_limit": 3,
	}
}

func defaultManagementUsage() map[string]any {
	return map[string]any{
		"today_actual_cost": 1.2, "total_actual_cost": 3.4,
		"today_cost": 2.4, "total_cost": 6.8,
		"today_requests": 1, "total_requests": 2,
		"today_tokens": 3, "total_tokens": 6,
	}
}

func defaultManagementKey(id int64, name, secret string) map[string]any {
	return map[string]any{
		"id": id, "user_id": 1, "name": name, "key": secret, "status": "active",
		"group_id": 2, "quota": 0, "quota_used": 1, "expires_at": nil,
		"ip_whitelist": []any{}, "ip_blacklist": []any{},
		"rate_limit_5h": 0, "rate_limit_1d": 0, "rate_limit_7d": 0,
	}
}

func defaultManagementKeysPage(page int) map[string]any {
	if page < 1 {
		page = 1
	}
	items := []any{}
	for i := (page-1)*2 + 1; i <= page*2 && i <= 3; i++ {
		items = append(items, defaultManagementKey(int64(i), fmt.Sprintf("key-%d", i), fmt.Sprintf("sk-key-secret-%d", i)))
	}
	return map[string]any{"items": items, "total": 3, "page": page, "page_size": 2, "pages": 2}
}

func defaultManagementData(r *http.Request) any {
	switch r.URL.Path {
	case "/api/v1/auth/me":
		return defaultManagementProfile()
	case "/api/v1/groups/available":
		return defaultManagementGroups()
	case "/api/v1/groups/rates":
		return map[string]any{"2": 0.8}
	case "/api/v1/usage/dashboard/stats":
		return defaultManagementUsage()
	case "/api/v1/keys":
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		return defaultManagementKeysPage(page)
	default:
		return nil
	}
}

// newManagementTestServer 启动一个会校验管理 Bearer、记录请求并按路径返回默认数据的上游。
// mutate 可在响应前修改信封（用于构造缺字段/错分页/非法密钥等畸形响应）。
func newManagementTestServer(t *testing.T, mutate func(r *http.Request, envelope map[string]any)) *managementTestServer {
	t.Helper()
	ts := &managementTestServer{}
	ts.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.mu.Lock()
		ts.requests = append(ts.requests, managementRequestRecord{
			Method:        r.Method,
			Path:          r.URL.Path,
			RawQuery:      r.URL.RawQuery,
			Query:         r.URL.Query(),
			Authorization: r.Header.Get("Authorization"),
			Accept:        r.Header.Get("Accept"),
			UserAgent:     r.Header.Get("User-Agent"),
			XSiteTest:     r.Header.Get("X-Site-Test"),
		})
		ts.mu.Unlock()
		if r.URL.Path != "/api/v1/auth/refresh" && r.Header.Get("Authorization") != "Bearer "+managementTestToken {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 401, "message": "management unauthorized"})
			return
		}
		envelope := map[string]any{"code": 0, "data": defaultManagementData(r)}
		if mutate != nil {
			mutate(r, envelope)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(envelope)
	}))
	t.Cleanup(ts.srv.Close)
	return ts
}

// 契约数字：单请求 15s、同步整体 60s、单响应 4 MiB、最多 100 页/10000 项、页大小 100。
func TestManagementAdapterContractLimits(t *testing.T) {
	if managementRequestTimeout != 15*time.Second {
		t.Fatalf("request timeout = %v", managementRequestTimeout)
	}
	if managementSyncTimeout != 60*time.Second {
		t.Fatalf("sync timeout = %v", managementSyncTimeout)
	}
	if managementResponseLimit != 4<<20 {
		t.Fatalf("response limit = %d", managementResponseLimit)
	}
	if managementMaxPages != 100 || managementMaxItems != 10000 || managementPageSize != 100 {
		t.Fatalf("pagination limits = %d/%d/%d", managementMaxPages, managementMaxItems, managementPageSize)
	}
}

func TestSyncSub2APIForSiteCompleteWhitelistAndPagination(t *testing.T) {
	ts := newManagementTestServer(t, nil)
	snapshot, err := SyncSub2APIForSite(context.Background(), domain.Site{BaseURL: ts.srv.URL}, managementTestToken)
	if err != nil {
		t.Fatalf("SyncSub2APIForSite: %v", err)
	}
	if snapshot.Source != "sub2api-management" {
		t.Fatalf("source = %q", snapshot.Source)
	}
	if _, err := time.Parse(time.RFC3339, snapshot.SyncedAt); err != nil {
		t.Fatalf("syncedAt = %q: %v", snapshot.SyncedAt, err)
	}
	p := snapshot.Profile
	if p.ID != 1 || p.Username != "owner" || p.Status != "active" || p.Balance == nil || *p.Balance != 12.5 ||
		p.FrozenBalance == nil || *p.FrozenBalance != 0 || p.Concurrency == nil || *p.Concurrency != 5 ||
		p.RPMLimit == nil || *p.RPMLimit != 0 || len(p.AllowedGroups) != 1 || p.AllowedGroups[0] != 2 {
		t.Fatalf("bad profile: %+v", p)
	}
	if len(snapshot.Groups) != 1 {
		t.Fatalf("groups = %+v", snapshot.Groups)
	}
	g := snapshot.Groups[0]
	if g.ID != 2 || g.Name != "group-openai" || g.Platform != "openai" || g.Status != "active" ||
		g.SubscriptionType != "standard" || g.Rate == nil || *g.Rate != 1.2 ||
		g.UserRate == nil || *g.UserRate != 0.8 || !g.PeakEnabled || g.PeakStart != "18:00" || g.PeakEnd != "21:00" ||
		g.PeakRate == nil || *g.PeakRate != 1.5 || g.RPMLimit == nil || *g.RPMLimit != 3 {
		t.Fatalf("bad group: %+v", g)
	}
	u := snapshot.Usage
	if u.Timezone != "upstream-server" || u.TodayActualCost == nil || *u.TodayActualCost != 1.2 ||
		u.TotalActualCost == nil || *u.TotalActualCost != 3.4 ||
		u.TodayOriginalCost == nil || *u.TodayOriginalCost != 2.4 ||
		u.TotalOriginalCost == nil || *u.TotalOriginalCost != 6.8 ||
		u.TodayRequests == nil || *u.TodayRequests != 1 || u.TotalRequests == nil || *u.TotalRequests != 2 ||
		u.TodayTokens == nil || *u.TodayTokens != 3 || u.TotalTokens == nil || *u.TotalTokens != 6 {
		t.Fatalf("bad usage: %+v", u)
	}
	if len(snapshot.Keys) != 3 {
		t.Fatalf("keys = %+v", snapshot.Keys)
	}
	// 分页合并顺序：第 1 页 1,2；第 2 页 3。
	for i, wantID := range []int64{1, 2, 3} {
		k := snapshot.Keys[i]
		if k.ID != wantID || k.Name != fmt.Sprintf("key-%d", wantID) ||
			k.Status != "active" || k.GroupID == nil || *k.GroupID != 2 ||
			k.Quota == nil || *k.Quota != 0 || k.QuotaUsed == nil || *k.QuotaUsed != 1 || k.ExpiresAt != "" {
			t.Fatalf("bad key[%d]: %+v", i, k)
		}
	}
	// 密钥只在内存保留，供导入匹配；不进入 JSON（json:"-"）与响应。
	if snapshot.Keys[0].Secret != "sk-key-secret-1" || snapshot.Keys[2].Secret != "sk-key-secret-3" {
		t.Fatal("internal key secret not retained for import matching")
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	for _, secret := range []string{managementTestToken, "sk-key-secret-1", "sk-key-secret-2", "sk-key-secret-3", "must-not-export", "password"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("snapshot JSON leaked %q", secret)
		}
	}

	reqs := ts.Requests()
	if len(reqs) != 6 {
		t.Fatalf("request count = %d: %+v", len(reqs), reqs)
	}
	wantPaths := []string{
		"/api/v1/auth/me", "/api/v1/groups/available", "/api/v1/groups/rates",
		"/api/v1/usage/dashboard/stats", "/api/v1/keys", "/api/v1/keys",
	}
	for i, r := range reqs {
		if r.Method != http.MethodGet || r.Path != wantPaths[i] {
			t.Fatalf("request[%d] = %s %s, want GET %s", i, r.Method, r.Path, wantPaths[i])
		}
		if r.Authorization != "Bearer "+managementTestToken {
			t.Fatalf("request[%d] authorization = %q", i, r.Authorization)
		}
		if r.Accept != "application/json" || r.UserAgent != "modelharbor" {
			t.Fatalf("request[%d] headers = accept %q ua %q", i, r.Accept, r.UserAgent)
		}
	}
	// /usage/dashboard/stats 带业务时区名（上游可忽略，但请求保持诚实）。
	if got := reqs[3].Query.Get("timezone"); got == "" || got != UsageTimezone() {
		t.Fatalf("stats timezone = %q, want %q", got, UsageTimezone())
	}
	// 分页参数：page/page_size=100/sort_by=id/sort_order=asc。
	for _, idx := range []int{1, 4, 5} {
		q := reqs[idx].Query
		if q.Get("page_size") != "100" || q.Get("sort_by") != "id" || q.Get("sort_order") != "asc" {
			t.Fatalf("request[%d] pagination query = %q", idx, reqs[idx].RawQuery)
		}
	}
	if reqs[1].Query.Get("page") != "1" || reqs[4].Query.Get("page") != "1" || reqs[5].Query.Get("page") != "2" {
		t.Fatalf("unexpected page sequence: %q / %q / %q", reqs[1].RawQuery, reqs[4].RawQuery, reqs[5].RawQuery)
	}
}

func TestSyncSub2APIForSitePaginatedGroups(t *testing.T) {
	ts := newManagementTestServer(t, func(r *http.Request, envelope map[string]any) {
		switch r.URL.Path {
		case "/api/v1/groups/available":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			items := []any{}
			switch page {
			case 1:
				items = append(items, defaultManagementGroups()...)
			case 2:
				items = append(items, defaultManagementGroup(3, "group-anthropic", "anthropic", 2.0))
			}
			envelope["data"] = map[string]any{"items": items, "total": 2, "page": page, "page_size": 1, "pages": 2}
		case "/api/v1/groups/rates":
			envelope["data"] = map[string]any{"2": 0.8, "3": 1.1}
		}
	})
	snapshot, err := SyncSub2APIForSite(context.Background(), domain.Site{BaseURL: ts.srv.URL}, managementTestToken)
	if err != nil {
		t.Fatalf("SyncSub2APIForSite: %v", err)
	}
	if len(snapshot.Groups) != 2 {
		t.Fatalf("groups = %+v", snapshot.Groups)
	}
	g := snapshot.Groups[1]
	if g.ID != 3 || g.Name != "group-anthropic" || g.Platform != "anthropic" || g.Rate == nil || *g.Rate != 2.0 {
		t.Fatalf("second group = %+v", g)
	}
	if g.UserRate == nil || *g.UserRate != 1.1 {
		t.Fatalf("second group userRate = %+v", g.UserRate)
	}
	var groupPages []string
	for _, r := range ts.Requests() {
		if r.Path == "/api/v1/groups/available" {
			groupPages = append(groupPages, r.Query.Get("page"))
		}
	}
	if len(groupPages) != 2 || groupPages[0] != "1" || groupPages[1] != "2" {
		t.Fatalf("group pages = %v", groupPages)
	}
}

func TestSyncSub2APIForSiteEmptyCollections(t *testing.T) {
	ts := newManagementTestServer(t, func(r *http.Request, envelope map[string]any) {
		switch r.URL.Path {
		case "/api/v1/groups/available":
			envelope["data"] = []any{}
		case "/api/v1/groups/rates":
			envelope["data"] = map[string]any{}
		case "/api/v1/keys":
			envelope["data"] = map[string]any{"items": []any{}, "total": 0, "page": 1, "page_size": 100, "pages": 1}
		}
	})
	snapshot, err := SyncSub2APIForSite(context.Background(), domain.Site{BaseURL: ts.srv.URL}, managementTestToken)
	if err != nil {
		t.Fatalf("SyncSub2APIForSite: %v", err)
	}
	if snapshot.Groups == nil || len(snapshot.Groups) != 0 {
		t.Fatalf("groups = %#v", snapshot.Groups)
	}
	if snapshot.Keys == nil || len(snapshot.Keys) != 0 {
		t.Fatalf("keys = %#v", snapshot.Keys)
	}
}

// /groups/rates 的 null（整表或单值）表示"无用户覆盖倍率"：保持 userRate=nil，不伪造 0 或 1。
func TestSyncSub2APIForSiteRatesNullMeansNoOverride(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rates any
	}{
		{name: "null map", rates: nil},
		{name: "empty map", rates: map[string]any{}},
		{name: "null override value", rates: map[string]any{"2": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := newManagementTestServer(t, func(r *http.Request, envelope map[string]any) {
				if r.URL.Path == "/api/v1/groups/rates" {
					envelope["data"] = tc.rates
				}
			})
			snapshot, err := SyncSub2APIForSite(context.Background(), domain.Site{BaseURL: ts.srv.URL}, managementTestToken)
			if err != nil {
				t.Fatalf("SyncSub2APIForSite: %v", err)
			}
			if len(snapshot.Groups) != 1 || snapshot.Groups[0].UserRate != nil {
				t.Fatalf("userRate = %+v, want nil", snapshot.Groups)
			}
		})
	}
}

// 任一字段/分页/身份异常 → 整体失败，不返回部分快照（FR-UP-015）。
func TestSyncSub2APIForSiteRejectsIncompleteOrUnstableSnapshots(t *testing.T) {
	dataOf := func(e map[string]any) map[string]any {
		m, _ := e["data"].(map[string]any)
		return m
	}
	pageOf := func(e map[string]any) map[string]any {
		return dataOf(e)
	}
	itemsOf := func(e map[string]any) []any {
		items, _ := pageOf(e)["items"].([]any)
		return items
	}
	itemOf := func(e map[string]any) map[string]any {
		m, _ := itemsOf(e)[0].(map[string]any)
		return m
	}
	cases := []struct {
		name   string
		mutate func(r *http.Request, e map[string]any)
	}{
		{"nonzero code", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/rates") {
				e["code"] = 1
				e["message"] = "secret upstream"
			}
		}},
		{"missing code", func(_ *http.Request, e map[string]any) { delete(e, "code") }},
		{"string code", func(_ *http.Request, e map[string]any) { e["code"] = "0" }},
		{"null data", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				e["data"] = nil
			}
		}},
		{"missing balance", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				delete(dataOf(e), "balance")
			}
		}},
		{"null balance", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				dataOf(e)["balance"] = nil
			}
		}},
		{"string balance", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				dataOf(e)["balance"] = "12.5"
			}
		}},
		{"missing status", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				delete(dataOf(e), "status")
			}
		}},
		{"invalid profile status", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				dataOf(e)["status"] = "suspended"
			}
		}},
		{"zero profile id", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				dataOf(e)["id"] = 0
			}
		}},
		{"negative frozen balance", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				dataOf(e)["frozen_balance"] = -1
			}
		}},
		{"negative concurrency", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				dataOf(e)["concurrency"] = -1
			}
		}},
		{"negative rpm", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				dataOf(e)["rpm_limit"] = -1
			}
		}},
		{"invalid allowed_groups", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/me") {
				dataOf(e)["allowed_groups"] = "2"
			}
		}},
		{"duplicate group ids", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				groups := e["data"].([]any)
				e["data"] = append(groups, groups[0])
			}
		}},
		{"group missing id", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				delete(e["data"].([]any)[0].(map[string]any), "id")
			}
		}},
		{"group missing name", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				delete(e["data"].([]any)[0].(map[string]any), "name")
			}
		}},
		{"group missing platform", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				delete(e["data"].([]any)[0].(map[string]any), "platform")
			}
		}},
		{"group missing status", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				delete(e["data"].([]any)[0].(map[string]any), "status")
			}
		}},
		{"group missing rate", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				delete(e["data"].([]any)[0].(map[string]any), "rate_multiplier")
			}
		}},
		{"group negative rate", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				e["data"].([]any)[0].(map[string]any)["rate_multiplier"] = -1
			}
		}},
		{"group negative peak", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				e["data"].([]any)[0].(map[string]any)["peak_rate_multiplier"] = -1
			}
		}},
		{"group negative rpm", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/available") {
				e["data"].([]any)[0].(map[string]any)["rpm_limit"] = -1
			}
		}},
		{"invalid rate override key", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/rates") {
				e["data"] = map[string]any{"oops": 1}
			}
		}},
		{"invalid rate override value", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/rates") {
				e["data"] = map[string]any{"2": -1}
			}
		}},
		{"invalid rate override type", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/rates") {
				e["data"] = map[string]any{"2": "x"}
			}
		}},
		{"missing today cost", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/stats") {
				delete(dataOf(e), "today_actual_cost")
			}
		}},
		{"negative total cost", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/stats") {
				dataOf(e)["total_cost"] = -1
			}
		}},
		{"negative original cost", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/stats") {
				dataOf(e)["today_cost"] = -1
			}
		}},
		{"missing requests", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/stats") {
				delete(dataOf(e), "today_requests")
			}
		}},
		{"negative tokens", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/stats") {
				dataOf(e)["today_tokens"] = -1
			}
		}},
		{"missing total", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				delete(pageOf(e), "total")
			}
		}},
		{"missing page", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				delete(pageOf(e), "page")
			}
		}},
		{"missing page_size", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				delete(pageOf(e), "page_size")
			}
		}},
		{"missing items", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				delete(pageOf(e), "items")
			}
		}},
		{"null items", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				pageOf(e)["items"] = nil
			}
		}},
		{"wrong page number", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				pageOf(e)["page"] = 1
			}
		}},
		{"total over limit", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				pageOf(e)["total"] = managementMaxItems + 1
			}
		}},
		{"pages over limit", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				p := pageOf(e)
				p["total"] = managementMaxPages + 1
				p["page_size"] = 1
				p["pages"] = managementMaxPages + 1
				p["items"] = itemsOf(e)[:1]
			}
		}},
		{"pages field mismatch", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				pageOf(e)["pages"] = 3
			}
		}},
		{"page_size over limit", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				pageOf(e)["page_size"] = 1001
			}
		}},
		{"page_size zero", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				pageOf(e)["page_size"] = 0
			}
		}},
		{"short page", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				pageOf(e)["items"] = []any{}
			}
		}},
		{"changed total between pages", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") && r.URL.Query().Get("page") == "2" {
				pageOf(e)["total"] = 4
			}
		}},
		{"changed page_size between pages", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") && r.URL.Query().Get("page") == "2" {
				pageOf(e)["page_size"] = 1
			}
		}},
		{"keys as array", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				e["data"] = []any{}
			}
		}},
		{"duplicate key ids", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") && r.URL.Query().Get("page") == "2" {
				itemOf(e)["id"] = 1
			}
		}},
		{"duplicate key secret", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") && r.URL.Query().Get("page") == "1" {
				items := itemsOf(e)
				items[1].(map[string]any)["key"] = items[0].(map[string]any)["key"]
			}
		}},
		{"wrong key owner", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") && r.URL.Query().Get("page") == "1" {
				itemOf(e)["user_id"] = 9
			}
		}},
		{"missing key name", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["name"] = ""
			}
		}},
		{"missing key status", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["status"] = ""
			}
		}},
		{"empty key secret", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["key"] = ""
			}
		}},
		{"masked key", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["key"] = "sk-***masked"
			}
		}},
		{"ellipsis masked key", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["key"] = "sk-...abcd"
			}
		}},
		{"whitespace key", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["key"] = "sk key secret 1"
			}
		}},
		{"control char key", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["key"] = "sk-key\x01secret"
			}
		}},
		{"missing quota", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				delete(itemOf(e), "quota")
			}
		}},
		{"null quota", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["quota"] = nil
			}
		}},
		{"negative quota", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["quota"] = -1
			}
		}},
		{"negative quota_used", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["quota_used"] = -1
			}
		}},
		{"negative rate limit", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["rate_limit_1d"] = -1
			}
		}},
		{"zero group_id", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["group_id"] = 0
			}
		}},
		{"bad expires_at", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				itemOf(e)["expires_at"] = "not-a-time"
			}
		}},
		{"missing key id", func(r *http.Request, e map[string]any) {
			if strings.HasSuffix(r.URL.Path, "/keys") {
				delete(itemOf(e), "id")
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := newManagementTestServer(t, tc.mutate)
			snapshot, err := SyncSub2APIForSite(context.Background(), domain.Site{BaseURL: ts.srv.URL}, managementTestToken)
			if err == nil {
				t.Fatalf("accepted partial/invalid snapshot: %+v", snapshot)
			}
			if snapshot.Source != "" || snapshot.Profile.ID != 0 || snapshot.Keys != nil || snapshot.Groups != nil {
				t.Fatalf("returned partial snapshot on error: %+v", snapshot)
			}
			for _, secret := range []string{managementTestToken, "sk-key-secret", "secret upstream", "password"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestSyncSub2APIForSiteHTTPStatusAndRedirect(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		checkErr func(error) bool
	}{
		{"401 unauthorized", http.StatusUnauthorized, func(err error) bool { return errors.Is(err, ErrManagementUnauthorized) }},
		{"403 forbidden", http.StatusForbidden, func(err error) bool {
			return err != nil && !errors.Is(err, ErrManagementUnauthorized) && !errors.Is(err, ErrManagementForbidden)
		}},
		{"404 not found", http.StatusNotFound, func(err error) bool { return err != nil }},
		{"409 conflict", http.StatusConflict, func(err error) bool { return err != nil }},
		{"500 server error", http.StatusInternalServerError, func(err error) bool { return err != nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"code":1,"message":"upstream secret body"}`))
			}))
			defer srv.Close()
			snapshot, err := SyncSub2APIForSite(context.Background(), domain.Site{BaseURL: srv.URL}, managementTestToken)
			if !tc.checkErr(err) {
				t.Fatalf("err = %v", err)
			}
			if snapshot.Source != "" {
				t.Fatalf("partial snapshot on error: %+v", snapshot)
			}
			if err != nil && strings.Contains(err.Error(), "upstream secret body") {
				t.Fatalf("error leaked upstream body: %v", err)
			}
		})
	}

	// 不跟随重定向：307 目标不得被访问。
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	snapshot, err := SyncSub2APIForSite(context.Background(), domain.Site{BaseURL: redirect.URL}, managementTestToken)
	if err == nil || snapshot.Source != "" {
		t.Fatalf("redirect accepted: %+v %v", snapshot, err)
	}
	if targetCalls.Load() != 0 {
		t.Fatalf("redirect followed: target calls = %d", targetCalls.Load())
	}
}

func TestSyncSub2APIForSiteMalformedBodies(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantErrIs error
	}{
		{name: "not json", status: http.StatusOK, body: "not json"},
		{name: "empty body", status: http.StatusOK, body: ""},
		{name: "oversized response", status: http.StatusOK, body: strings.Repeat("x", managementResponseLimit+1)},
		{name: "null data", status: http.StatusOK, body: `{"code":0,"data":null}`},
		{name: "array data", status: http.StatusOK, body: `{"code":0,"data":[]}`},
		{name: "nonzero code", status: http.StatusOK, body: `{"code":1,"data":{"id":1}}`},
		{name: "missing data", status: http.StatusOK, body: `{"code":0}`},
		{name: "401", status: http.StatusUnauthorized, body: `{}`, wantErrIs: ErrManagementUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			snapshot, err := SyncSub2APIForSite(context.Background(), domain.Site{BaseURL: srv.URL}, managementTestToken)
			if err == nil {
				t.Fatalf("accepted malformed body: %+v", snapshot)
			}
			if snapshot.Source != "" {
				t.Fatalf("partial snapshot: %+v", snapshot)
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("err = %v, want %v", err, tc.wantErrIs)
			}
		})
	}
}

func TestSyncSub2APIForSiteTimeoutAndCancellation(t *testing.T) {
	// 调用方短超时：请求应被取消并返回可判定为超时的错误（上层映射 sync_timeout）。
	blocked := newBlockingUpstream(t)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	snapshot, err := SyncSub2APIForSite(ctx, domain.Site{BaseURL: blocked.URL}, managementTestToken)
	elapsed := time.Since(start)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}
	if snapshot.Source != "" {
		t.Fatalf("partial snapshot on timeout: %+v", snapshot)
	}

	// 预先取消的 context：不访问上游。
	var calls atomic.Int32
	unreached := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer unreached.Close()
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	_, err = SyncSub2APIForSite(canceledCtx, domain.Site{BaseURL: unreached.URL}, managementTestToken)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("canceled request reached upstream: %d", calls.Load())
	}
}

func TestSyncSub2APIForSiteInvalidInputs(t *testing.T) {
	ts := newManagementTestServer(t, nil)
	cases := []struct {
		name  string
		site  domain.Site
		token string
	}{
		{name: "ftp site", site: domain.Site{BaseURL: "ftp://example.com"}, token: managementTestToken},
		{name: "site with query", site: domain.Site{BaseURL: ts.srv.URL + "/?token=secret"}, token: managementTestToken},
		{name: "empty site", site: domain.Site{}, token: managementTestToken},
		{name: "userinfo site", site: domain.Site{BaseURL: "http://user:pass@example.com"}, token: managementTestToken},
		{name: "empty token", site: domain.Site{BaseURL: ts.srv.URL}, token: ""},
		{name: "blank token", site: domain.Site{BaseURL: ts.srv.URL}, token: "   "},
		{name: "leading space token", site: domain.Site{BaseURL: ts.srv.URL}, token: " " + managementTestToken},
		{name: "newline token", site: domain.Site{BaseURL: ts.srv.URL}, token: "bad\ntoken"},
		{name: "oversized token", site: domain.Site{BaseURL: ts.srv.URL}, token: strings.Repeat("a", managementMaxSecretLen+1)},
		{name: "auth custom header", site: domain.Site{BaseURL: ts.srv.URL, Options: domain.SiteOptions{CustomHeaders: map[string]string{"Authorization": "Bearer evil"}}}, token: managementTestToken},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, err := SyncSub2APIForSite(context.Background(), tc.site, tc.token)
			if err == nil {
				t.Fatalf("accepted invalid input: %+v", snapshot)
			}
			if snapshot.Source != "" {
				t.Fatalf("partial snapshot: %+v", snapshot)
			}
		})
	}
	if reqs := ts.Requests(); len(reqs) != 0 {
		t.Fatalf("invalid input reached upstream: %+v", reqs)
	}
}

func TestSyncSub2APIForSiteAppliesCustomHeaders(t *testing.T) {
	ts := newManagementTestServer(t, nil)
	site := domain.Site{
		BaseURL: ts.srv.URL,
		Options: domain.SiteOptions{CustomHeaders: map[string]string{"X-Site-Test": "1"}},
	}
	if _, err := SyncSub2APIForSite(context.Background(), site, managementTestToken); err != nil {
		t.Fatalf("SyncSub2APIForSite: %v", err)
	}
	reqs := ts.Requests()
	if len(reqs) == 0 {
		t.Fatal("no upstream requests recorded")
	}
	for i, r := range reqs {
		if r.XSiteTest != "1" {
			t.Fatalf("request[%d] missing site custom header", i)
		}
	}
}
