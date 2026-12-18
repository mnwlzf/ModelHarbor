package requestapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// 业务时区固定为 UTC+8（与默认 Asia/Shanghai 同偏移），避免测试依赖 tzdata。
var businessZone = time.FixedZone("CST", 8*3600)

func newTestStore(t *testing.T) *persistence.Store {
	t.Helper()
	store, err := persistence.Open(filepath.Join(t.TempDir(), "requests.db"))
	if err != nil {
		t.Fatalf("打开测试库: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func newTestServer(t *testing.T, store *persistence.Store) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	Mount(mux, Deps{Store: store, Clock: bizclock.New(businessZone)})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// getJSON 发 GET 并把响应解到 out（out 为 nil 时只返回状态码）。
func getJSON(t *testing.T, srv *httptest.Server, path string, out any) int {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取 %s 响应: %v", path, err)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("解析 %s 响应 %s: %v", path, body, err)
		}
	}
	return resp.StatusCode
}

type errorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type listEnvelope struct {
	Page     int `json:"page"`
	PageSize int `json:"pageSize"`
	Total    int `json:"total"`
	Items    []struct {
		ID                    int64   `json:"id"`
		KeyID                 int64   `json:"keyId"`
		Status                string  `json:"status"`
		UpstreamActualCostUSD *string `json:"upstreamActualCostUsd"`
		Data                  struct {
			Model    string `json:"model"`
			Platform string `json:"platform"`
		} `json:"data"`
	} `json:"items"`
}

type summaryEnvelope struct {
	Page         int            `json:"page"`
	PageSize     int            `json:"pageSize"`
	Total        int            `json:"total"`
	Switched     int            `json:"switched"`
	ByStatus     map[string]int `json:"byStatus"`
	Reasons      map[string]int `json:"reasons"`
	Models       map[string]int `json:"models"`
	InputTokens  int64          `json:"inputTokens"`
	OutputTokens int64          `json:"outputTokens"`
	UsageKnown   int            `json:"usageKnown"`
	DurationMS   int64          `json:"durationMs"`
}

type detailEnvelope struct {
	ID                    int64   `json:"id"`
	Status                string  `json:"status"`
	ReservedMicro         *int64  `json:"reservedMicro"`
	SettledMicro          *int64  `json:"settledMicro"`
	UpstreamActualCostUSD *string `json:"upstreamActualCostUsd"`
	Attempts              []struct {
		ID       int64  `json:"id"`
		Sequence int    `json:"sequence"`
		Status   string `json:"status"`
	} `json:"attempts"`
	Data struct {
		Model    string `json:"model"`
		Protocol string `json:"protocol"`
	} `json:"data"`
}

// seedRequests 造 3 条请求：
//
//	id=1 gpt-a succeeded key=7 用量 100/50 switched（2 次尝试）12-14T01:00Z
//	id=2 gpt-a failed    key=7 无用量            12-14T02:00Z
//	id=3 gpt-b succeeded key=8 用量 10/5         12-13T01:00Z（不在 12-14 业务日）
func seedRequests(t *testing.T, store *persistence.Store) {
	t.Helper()
	ctx := context.Background()
	ptr := func(v int64) *int64 { return &v }

	records := []domain.RequestRecord{
		{
			KeyID: 7, StartedAt: time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC),
			Status: domain.RequestSucceeded, ReservedMicro: ptr(900), SettledMicro: ptr(350),
			Data: domain.RequestData{
				Model: "gpt-a", Protocol: domain.ProtocolChat, DurationMS: 120,
				Usage: &domain.Usage{PromptTokens: ptr(100), CompletionTokens: ptr(50), Source: "upstream_reported"},
				Attempts: []domain.Attempt{
					{Sequence: 1, TokenID: 11, ChannelID: 21, Status: domain.RequestFailed},
					{Sequence: 2, TokenID: 12, ChannelID: 22, Status: domain.RequestSucceeded},
				},
			},
		},
		{
			KeyID: 7, StartedAt: time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC),
			Status: domain.RequestFailed,
			Data: domain.RequestData{
				Model: "gpt-a", Protocol: domain.ProtocolChat, DurationMS: 0,
				Attempts: []domain.Attempt{{Sequence: 1, TokenID: 11, ChannelID: 21, Status: domain.RequestFailed}},
			},
		},
		{
			KeyID: 8, StartedAt: time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC),
			Status: domain.RequestSucceeded,
			Data: domain.RequestData{
				Model: "gpt-b", Protocol: domain.ProtocolResponses, DurationMS: 60,
				Usage:    &domain.Usage{PromptTokens: ptr(10), CompletionTokens: ptr(5), Source: "upstream_reported"},
				Attempts: []domain.Attempt{{Sequence: 1, TokenID: 13, ChannelID: 23, Status: domain.RequestSucceeded}},
			},
		},
	}
	for _, rec := range records {
		id, err := store.CreateRequest(ctx, rec)
		if err != nil {
			t.Fatalf("建请求: %v", err)
		}
		for _, attempt := range rec.Data.Attempts {
			attempt.RequestID = id
			if err := store.AddAttempt(ctx, attempt); err != nil {
				t.Fatalf("建尝试: %v", err)
			}
		}
	}
}

// TestListRequestsPagination 锁定 page/pageSize/total/items 与"最新在前"。
func TestListRequestsPagination(t *testing.T) {
	store := newTestStore(t)
	seedRequests(t, store)
	srv := newTestServer(t, store)

	var page1 listEnvelope
	status := getJSON(t, srv, "/api/v1/admin/requests?page=1&pageSize=2", &page1)
	if status != http.StatusOK {
		t.Fatalf("status = %d，想要 200", status)
	}
	if page1.Page != 1 || page1.PageSize != 2 || page1.Total != 3 {
		t.Errorf("分页元信息 = page:%d pageSize:%d total:%d，想要 1/2/3",
			page1.Page, page1.PageSize, page1.Total)
	}
	if len(page1.Items) != 2 {
		t.Fatalf("items = %d，想要 2", len(page1.Items))
	}
	// ORDER BY id DESC：id=3 在前。
	if page1.Items[0].ID != 3 || page1.Items[1].ID != 2 {
		t.Errorf("顺序 = %d,%d，想要 3,2", page1.Items[0].ID, page1.Items[1].ID)
	}

	var page2 listEnvelope
	getJSON(t, srv, "/api/v1/admin/requests?page=2&pageSize=2", &page2)
	if len(page2.Items) != 1 || page2.Items[0].ID != 1 {
		t.Errorf("第二页 = %+v，想要只剩 id=1", page2.Items)
	}

	// 未给 pageSize 时默认 20。
	var defaults listEnvelope
	getJSON(t, srv, "/api/v1/admin/requests", &defaults)
	if defaults.Page != 1 || defaults.PageSize != 20 || defaults.Total != 3 {
		t.Errorf("默认分页 = %d/%d/%d，想要 1/20/3", defaults.Page, defaults.PageSize, defaults.Total)
	}

	// 越界页返回空数组而不是 null。
	var beyond listEnvelope
	getJSON(t, srv, "/api/v1/admin/requests?page=99&pageSize=2", &beyond)
	if beyond.Items == nil || len(beyond.Items) != 0 {
		t.Errorf("越界页 items = %+v，想要空数组", beyond.Items)
	}
}

// TestListRequestsInvalidPagination pageSize 上限 100、page ≥ 1，超限 400（MH-SPEC-10 §1.3）。
func TestListRequestsInvalidPagination(t *testing.T) {
	srv := newTestServer(t, newTestStore(t))
	for _, query := range []string{
		"?pageSize=101",
		"?pageSize=0",
		"?pageSize=-1",
		"?pageSize=abc",
		"?page=0",
		"?page=-2",
		"?page=abc",
	} {
		var env errorEnvelope
		status := getJSON(t, srv, "/api/v1/admin/requests"+query, &env)
		if status != http.StatusBadRequest {
			t.Errorf("%s status = %d，想要 400", query, status)
			continue
		}
		if env.Error.Code != domain.CodeInvalidPagination {
			t.Errorf("%s code = %q，想要 %q", query, env.Error.Code, domain.CodeInvalidPagination)
		}
	}
	// 边界 100 必须被接受。
	if status := getJSON(t, srv, "/api/v1/admin/requests?pageSize=100", nil); status != http.StatusOK {
		t.Errorf("pageSize=100 status = %d，想要 200", status)
	}
}

// TestListRequestsFilters 覆盖 keyId / status / model / switched 四个筛选。
func TestListRequestsFilters(t *testing.T) {
	store := newTestStore(t)
	seedRequests(t, store)
	srv := newTestServer(t, store)

	cases := []struct {
		name      string
		query     string
		wantTotal int
		wantID    int64
	}{
		{"按模型", "?model=gpt-a", 2, 0},
		{"按模型单条", "?model=gpt-b", 1, 3},
		{"按 keyId", "?keyId=8", 1, 3},
		{"按状态", "?status=failed", 1, 2},
		{"切换过的请求", "?switched=true", 1, 1},
		{"组合筛选", "?model=gpt-a&status=succeeded", 1, 1},
		{"无匹配", "?model=not-exist", 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var list listEnvelope
			if status := getJSON(t, srv, "/api/v1/admin/requests"+c.query, &list); status != http.StatusOK {
				t.Fatalf("status = %d，想要 200", status)
			}
			if list.Total != c.wantTotal {
				t.Fatalf("total = %d，想要 %d", list.Total, c.wantTotal)
			}
			if c.wantID != 0 {
				if len(list.Items) != 1 || list.Items[0].ID != c.wantID {
					t.Errorf("items = %+v，想要唯一 id=%d", list.Items, c.wantID)
				}
			}
		})
	}
}

func TestListRequestsInvalidFilters(t *testing.T) {
	srv := newTestServer(t, newTestStore(t))
	for _, query := range []string{
		"?keyId=abc",
		"?keyId=0",
		"?status=whatever",
		"?switched=maybe",
		"?from=2026-13-01",
		"?to=not-a-time",
		"?from=2026-12-15&to=2026-12-14",
	} {
		var env errorEnvelope
		status := getJSON(t, srv, "/api/v1/admin/requests"+query, &env)
		if status != http.StatusBadRequest {
			t.Errorf("%s status = %d，想要 400", query, status)
			continue
		}
		if env.Error.Code != domain.CodeInvalidFilter {
			t.Errorf("%s code = %q，想要 %q", query, env.Error.Code, domain.CodeInvalidFilter)
		}
	}
}

// TestListRequestsBusinessTimeFilter 验证时间按业务时区解析、存储按 UTC 比较。
func TestListRequestsBusinessTimeFilter(t *testing.T) {
	store := newTestStore(t)
	seedRequests(t, store)
	srv := newTestServer(t, store)

	// 业务日 2026-12-14（UTC+8）= [2026-12-13T16:00Z, 2026-12-14T16:00Z)：
	// id=1、id=2 在内，id=3 在外。
	var list listEnvelope
	if status := getJSON(t, srv, "/api/v1/admin/requests?from=2026-12-14&to=2026-12-15", &list); status != http.StatusOK {
		t.Fatalf("status = %d，想要 200", status)
	}
	if list.Total != 2 {
		t.Errorf("业务日筛选 total = %d，想要 2", list.Total)
	}
	if len(list.Items) == 2 {
		for _, item := range list.Items {
			if item.ID == 3 {
				t.Errorf("id=3 不在业务日窗口内，却被选出")
			}
		}
	}
}

// TestSummaryRequests 验证概览聚合（FR-RT-032 的本地口径）。
func TestSummaryRequests(t *testing.T) {
	store := newTestStore(t)
	seedRequests(t, store)
	srv := newTestServer(t, store)

	var summary summaryEnvelope
	if status := getJSON(t, srv, "/api/v1/admin/requests/summary?keyId=7", &summary); status != http.StatusOK {
		t.Fatalf("status = %d，想要 200", status)
	}
	if summary.Page != 1 || summary.PageSize != 20 {
		t.Errorf("page/pageSize = %d/%d，想要 1/20", summary.Page, summary.PageSize)
	}
	if summary.Total != 2 {
		t.Errorf("total = %d，想要 2", summary.Total)
	}
	if summary.Switched != 1 {
		t.Errorf("switched = %d，想要 1", summary.Switched)
	}
	if summary.ByStatus[domain.RequestSucceeded] != 1 || summary.ByStatus[domain.RequestFailed] != 1 {
		t.Errorf("byStatus = %v，想要 succeeded=1/failed=1", summary.ByStatus)
	}
	if summary.Models["gpt-a"] != 2 {
		t.Errorf("models = %v，想要 gpt-a=2", summary.Models)
	}
	if summary.Models["gpt-b"] != 0 {
		t.Errorf("models 应被 keyId 筛掉 gpt-b：%v", summary.Models)
	}
	// 只累加实报用量：id=1 有 100/50，id=2 无 usage（不按 0 计入 usageKnown）。
	if summary.InputTokens != 100 || summary.OutputTokens != 50 || summary.UsageKnown != 1 {
		t.Errorf("用量 = in:%d out:%d known:%d，想要 100/50/1",
			summary.InputTokens, summary.OutputTokens, summary.UsageKnown)
	}
	if summary.DurationMS != 60 {
		t.Errorf("durationMs = %d，想要 (120+0)/2 = 60", summary.DurationMS)
	}

	// summary 同样受非法参数约束。
	var env errorEnvelope
	if status := getJSON(t, srv, "/api/v1/admin/requests/summary?pageSize=101", &env); status != http.StatusBadRequest {
		t.Errorf("summary 非法分页 status = %d，想要 400", status)
	}
}

// TestListRequestsPlatformFilter 覆盖 FR-UI-015 的模型平台筛选：
// 平台按归一后的公开模型名归类，列表与概览使用同一筛选，未知 platform 明确 400。
func TestListRequestsPlatformFilter(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	models := []string{
		"DeepSeek-V4.1-Flash", "Kimi-K2", "moonshotai/Kimi-K2", "gemini-2.5-pro",
		"gpt-5", "o3-mini", "claude-sonnet-4", "Qwen3-Max", "unknown-model",
	}
	base := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	for i, model := range models {
		if _, err := store.CreateRequest(ctx, domain.RequestRecord{
			KeyID: 1, StartedAt: base.Add(time.Duration(i) * time.Minute),
			Status: domain.RequestSucceeded,
			Data:   domain.RequestData{Model: model, Protocol: domain.ProtocolChat},
		}); err != nil {
			t.Fatalf("create request %q: %v", model, err)
		}
	}
	srv := newTestServer(t, store)

	cases := []struct {
		name      string
		query     string
		wantTotal int
		wantModel []string
	}{
		{"DeepSeek 大小写归一", "?platform=DeepSeek&pageSize=50", 1, []string{"deepseek-v4.1-flash"}},
		{"Kimi 含命名空间与别名写法", "?platform=kimi&pageSize=50", 2, []string{"kimi-k2", "moonshotai/kimi-k2"}},
		{"Gemini", "?platform=gemini&pageSize=50", 1, []string{"gemini-2.5-pro"}},
		{"OpenAI 覆盖 gpt 与 o 系列", "?platform=openai&pageSize=50", 2, []string{"gpt-5", "o3-mini"}},
		{"Claude", "?platform=claude&pageSize=50", 1, []string{"claude-sonnet-4"}},
		{"Qwen 大小写不敏感", "?platform=qwen&pageSize=50", 1, []string{"qwen3-max"}},
		{"其他", "?platform=other&pageSize=50", 1, []string{"unknown-model"}},
		{"模型与平台组合", "?platform=kimi&model=Kimi-K2&pageSize=50", 1, []string{"kimi-k2"}},
		{"无匹配", "?platform=deepseek&model=gpt-5&pageSize=50", 0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var list listEnvelope
			status := getJSON(t, srv, "/api/v1/admin/requests"+tc.query, &list)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if list.Total != tc.wantTotal || len(list.Items) != tc.wantTotal {
				t.Fatalf("total/items = %d/%d, want %d/%d", list.Total, len(list.Items), tc.wantTotal, tc.wantTotal)
			}
			got := make(map[string]bool, len(list.Items))
			for _, item := range list.Items {
				got[item.Data.Model] = true
				if item.Data.Platform == "" {
					t.Errorf("request %d missing derived platform for model %q", item.ID, item.Data.Model)
				}
			}
			for _, model := range tc.wantModel {
				if !got[model] {
					t.Errorf("missing model %q in %v", model, got)
				}
			}
		})
	}

	// 概览与列表共享同一套 platform 筛选。
	var summary summaryEnvelope
	if status := getJSON(t, srv, "/api/v1/admin/requests/summary?platform=openai", &summary); status != http.StatusOK {
		t.Fatalf("summary platform status = %d, want 200", status)
	}
	if summary.Total != 2 || summary.Models["gpt-5"] != 1 || summary.Models["o3-mini"] != 1 || len(summary.Models) != 2 {
		t.Fatalf("openai summary = total:%d models:%v, want gpt-5/o3-mini each 1", summary.Total, summary.Models)
	}
	var other summaryEnvelope
	if status := getJSON(t, srv, "/api/v1/admin/requests/summary?platform=other", &other); status != http.StatusOK {
		t.Fatalf("other summary status = %d, want 200", status)
	}
	if other.Total != 1 || other.Models["unknown-model"] != 1 || len(other.Models) != 1 {
		t.Fatalf("other summary = total:%d models:%v", other.Total, other.Models)
	}

	for _, query := range []string{
		"?platform=unknown", "?platform=deepseek-v4", "?platform=sub2api",
		"summary?platform=unknown",
	} {
		var env errorEnvelope
		path := "/api/v1/admin/requests" + query
		if query[0] != '?' {
			path = "/api/v1/admin/requests/" + query
		}
		status := getJSON(t, srv, path, &env)
		if status != http.StatusBadRequest || env.Error.Code != domain.CodeInvalidFilter {
			t.Errorf("%s = status %d code %q, want 400 invalid_filter", query, status, env.Error.Code)
		}
	}
}

// TestRequestDetail 验证详情返回请求快照 + 全部 attempts（FR-RT-032）。
func TestRequestDetail(t *testing.T) {
	store := newTestStore(t)
	seedRequests(t, store)
	srv := newTestServer(t, store)

	var detail detailEnvelope
	if status := getJSON(t, srv, "/api/v1/admin/requests/1", &detail); status != http.StatusOK {
		t.Fatalf("status = %d，想要 200", status)
	}
	if detail.ID != 1 || detail.Status != domain.RequestSucceeded {
		t.Errorf("详情 = id:%d status:%q", detail.ID, detail.Status)
	}
	if detail.Data.Model != "gpt-a" || detail.Data.Protocol != domain.ProtocolChat {
		t.Errorf("快照 = %+v", detail.Data)
	}
	if detail.ReservedMicro == nil || *detail.ReservedMicro != 900 {
		t.Errorf("reservedMicro = %v，想要 900", detail.ReservedMicro)
	}
	if detail.SettledMicro == nil || *detail.SettledMicro != 350 {
		t.Errorf("settledMicro = %v，想要 350", detail.SettledMicro)
	}
	if detail.UpstreamActualCostUSD != nil {
		t.Errorf("unmatched upstream actual cost = %v，想要 null", detail.UpstreamActualCostUSD)
	}
	if len(detail.Attempts) != 2 {
		t.Fatalf("attempts = %d，想要 2", len(detail.Attempts))
	}
	if detail.Attempts[0].Sequence != 1 || detail.Attempts[1].Sequence != 2 {
		t.Errorf("attempts 顺序 = %+v", detail.Attempts)
	}

	// 不存在的请求 → 404 request_not_found。
	var env errorEnvelope
	if status := getJSON(t, srv, "/api/v1/admin/requests/9999", &env); status != http.StatusNotFound {
		t.Errorf("缺失请求 status = %d，想要 404", status)
	}
	if env.Error.Code != domain.CodeRequestNotFound {
		t.Errorf("缺失请求 code = %q，想要 %q", env.Error.Code, domain.CodeRequestNotFound)
	}

	// 非法 ID → 400 invalid_id（MH-SPEC-10 §1.3）。
	if status := getJSON(t, srv, "/api/v1/admin/requests/abc", &env); status != http.StatusBadRequest {
		t.Errorf("非法 ID status = %d，想要 400", status)
	}
	if env.Error.Code != domain.CodeInvalidID {
		t.Errorf("非法 ID code = %q，想要 %q", env.Error.Code, domain.CodeInvalidID)
	}
}

// TestNilStore 存储未初始化时返回 500 storage_error，而不是 panic。
func TestNilStore(t *testing.T) {
	mux := http.NewServeMux()
	Mount(mux, Deps{})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var env errorEnvelope
	if status := getJSON(t, srv, "/api/v1/admin/requests", &env); status != http.StatusInternalServerError {
		t.Errorf("status = %d，想要 500", status)
	}
	if env.Error.Code != domain.CodeStorageError {
		t.Errorf("code = %q，想要 %q", env.Error.Code, domain.CodeStorageError)
	}
}
