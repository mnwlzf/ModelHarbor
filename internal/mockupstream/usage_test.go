package mockupstream

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

type usageResponseItem struct {
	ID                        int64   `json:"id"`
	RequestID                 string  `json:"request_id"`
	Model                     string  `json:"model"`
	CreatedAt                 string  `json:"created_at"`
	InputTokens               int64   `json:"input_tokens"`
	OutputTokens              int64   `json:"output_tokens"`
	TotalTokens               int64   `json:"total_tokens"`
	CacheReadTokens           int64   `json:"cache_read_tokens"`
	CacheCreationTokens       int64   `json:"cache_creation_tokens"`
	Quota                     *int64  `json:"quota"`
	DurationMS                *int64  `json:"duration_ms"`
	ActualCost                string  `json:"actual_cost"`
	TotalCost                 string  `json:"total_cost"`
	InputCost                 string  `json:"input_cost"`
	OutputCost                string  `json:"output_cost"`
	CacheReadCost             string  `json:"cache_read_cost"`
	CacheCreationCost         string  `json:"cache_creation_cost"`
	RateMultiplier            string  `json:"rate_multiplier"`
	LongContextBillingApplied *bool   `json:"long_context_billing_applied"`
	ServiceTier               *string `json:"service_tier"`
	BillingMode               *string `json:"billing_mode"`
}

type usageResponse struct {
	Code int `json:"code"`
	Data struct {
		Items    []usageResponseItem `json:"items"`
		Total    int                 `json:"total"`
		Page     int                 `json:"page"`
		PageSize int                 `json:"page_size"`
	} `json:"data"`
}

// readUsage 请求 GET /api/v1/usage 并返回解析结果与原始响应体；非 200 直接失败。
func readUsage(t *testing.T, s *Server, key, rawQuery string) (usageResponse, string) {
	t.Helper()
	resp := doJSON(t, http.MethodGet, s.URL()+"/api/v1/usage"+rawQuery, key, "")
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read usage body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("usage status = %d, body = %s", resp.StatusCode, raw)
	}
	var out usageResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode usage %q: %v", raw, err)
	}
	if out.Code != 0 {
		t.Fatalf("usage code = %d, want 0 (%s)", out.Code, raw)
	}
	return out, string(raw)
}

// consume 读完并关闭响应体，让 mock 侧处理函数完整结束。
func consume(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(raw)
}

// TestClientRequestIDHeaderOnAllProtocols 验证四种协议的正常（含流式）2xx 响应
// 都带唯一 X-Client-Request-ID，并各自记入 usage 账本，request_id = client:<id>。
func TestClientRequestIDHeaderOnAllProtocols(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	defer s.Close()

	calls := []struct {
		path  string
		body  string
		key   string
		model string
	}{
		{path: "/v1/chat/completions", body: `{"model":"m-chat"}`, model: "m-chat"},
		{path: "/v1/chat/completions", body: `{"model":"m-chat","stream":true}`, model: "m-chat"},
		{path: "/v1/messages", body: `{"model":"m-msg"}`, model: "m-msg"},
		{path: "/v1/messages", body: `{"model":"m-msg","stream":true}`, model: "m-msg"},
		{path: "/v1/responses", body: `{"model":"m-resp"}`, model: "m-resp"},
		{path: "/v1/responses", body: `{"model":"m-resp","stream":true}`, model: "m-resp"},
		{path: "/v1beta/models/gemini-pro:generateContent", body: `{"contents":[]}`, key: "x-goog-api-key", model: "gemini-pro"},
		{path: "/v1beta/models/gemini-pro:streamGenerateContent?alt=sse", body: `{"contents":[]}`, key: "x-goog-api-key", model: "gemini-pro"},
	}
	seen := map[string]bool{}
	for i, tc := range calls {
		var resp *http.Response
		if tc.key == "x-goog-api-key" {
			req, err := http.NewRequest(http.MethodPost, s.URL()+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			req.Header.Set("x-goog-api-key", "any")
			req.Header.Set("Content-Type", "application/json")
			resp, err = http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("call %d: %v", i, err)
			}
		} else {
			resp = doJSON(t, http.MethodPost, s.URL()+tc.path, "", tc.body)
		}
		consume(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("call %d (%s) status = %d", i, tc.path, resp.StatusCode)
		}
		id := resp.Header.Get("X-Client-Request-ID")
		wantID := fmt.Sprintf("mock-%d", i+1)
		if id != wantID {
			t.Fatalf("call %d header X-Client-Request-ID = %q, want %q", i, id, wantID)
		}
		if seen[id] {
			t.Fatalf("duplicate X-Client-Request-ID %q", id)
		}
		seen[id] = true
	}

	page, raw := readUsage(t, s, "", "?page_size=100&start_date=&end_date=")
	if page.Data.Total != len(calls) || len(page.Data.Items) != len(calls) {
		t.Fatalf("usage total/items = %d/%d, want %d: %s", page.Data.Total, len(page.Data.Items), len(calls), raw)
	}
	if page.Data.Page != 1 || page.Data.PageSize != 100 {
		t.Fatalf("page/page_size = %d/%d, want 1/100", page.Data.Page, page.Data.PageSize)
	}
	// items 按 id 倒序：最新调用在最前。
	for i, item := range page.Data.Items {
		wantID := int64(len(calls) - i)
		wantClientID := fmt.Sprintf("mock-%d", wantID)
		if item.ID != wantID {
			t.Fatalf("item[%d].id = %d, want %d", i, item.ID, wantID)
		}
		if item.RequestID != "client:"+wantClientID {
			t.Fatalf("item[%d].request_id = %q, want client:%s", i, item.RequestID, wantClientID)
		}
		wantModel := calls[wantID-1].model
		if item.Model != wantModel {
			t.Fatalf("item[%d].model = %q, want %q", i, item.Model, wantModel)
		}
		at, err := time.Parse(time.RFC3339Nano, item.CreatedAt)
		if err != nil || at.Location() != time.UTC {
			t.Fatalf("item[%d].created_at = %q (err %v), want UTC RFC3339Nano", i, item.CreatedAt, err)
		}
		if item.InputTokens != 3 || item.OutputTokens != 5 || item.TotalTokens != 8 {
			t.Fatalf("item[%d] tokens = %d/%d/%d, want 3/5/8", i, item.InputTokens, item.OutputTokens, item.TotalTokens)
		}
		if item.CacheReadTokens != 0 || item.CacheCreationTokens != 0 {
			t.Fatalf("item[%d] cache tokens = %d/%d, want 0/0", i, item.CacheReadTokens, item.CacheCreationTokens)
		}
		if item.Quota != nil {
			t.Fatalf("item[%d].quota = %v, want null", i, *item.Quota)
		}
		if item.DurationMS == nil || *item.DurationMS < 0 {
			t.Fatalf("item[%d].duration_ms = %v, want non-negative number", i, item.DurationMS)
		}
		if item.InputCost != "0.000003" || item.OutputCost != "0.00001" ||
			item.TotalCost != "0.000013" || item.ActualCost != "0.000013" ||
			item.CacheReadCost != "0" || item.CacheCreationCost != "0" || item.RateMultiplier != "1" {
			t.Fatalf("item[%d] costs = in=%s out=%s total=%s actual=%s cacheRead=%s cacheCreate=%s rate=%s",
				i, item.InputCost, item.OutputCost, item.TotalCost, item.ActualCost,
				item.CacheReadCost, item.CacheCreationCost, item.RateMultiplier)
		}
	}

	// 可选字段必须显式出现（false / ""），不能省略成缺键。
	var rawBody struct {
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &rawBody); err != nil {
		t.Fatalf("decode raw usage: %v", err)
	}
	first := rawBody.Data.Items[0]
	for _, key := range []string{"long_context_billing_applied", "service_tier", "billing_mode"} {
		if _, ok := first[key]; !ok {
			t.Fatalf("usage item missing optional field %q: %v", key, first)
		}
	}
	if first["long_context_billing_applied"] != false || first["service_tier"] != "" || first["billing_mode"] != "" {
		t.Fatalf("optional fields = %v/%v/%v, want false/\"\"/\"\"",
			first["long_context_billing_applied"], first["service_tier"], first["billing_mode"])
	}
}

// TestUsageNon2xxNotRecordedAndTruncatedStreams 验证状态码注入不记 usage；
// 断流（ForceStreamError）仍是 2xx，带关联头并记一条 usage。
func TestUsageNon2xxNotRecordedAndTruncatedStreams(t *testing.T) {
	t.Parallel()

	failing := New(Options{
		ChatStatus:      http.StatusTooManyRequests,
		MessagesStatus:  http.StatusUnauthorized,
		ResponsesStatus: http.StatusBadGateway,
		GeminiStatus:    http.StatusNotFound,
	})
	defer failing.Close()
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/v1/chat/completions", `{"model":"m"}`},
		{"/v1/messages", `{"model":"m"}`},
		{"/v1/responses", `{"model":"m"}`},
		{"/v1beta/models/gemini-pro:generateContent", `{}`},
	} {
		resp := doJSON(t, http.MethodPost, failing.URL()+tc.path, "", tc.body)
		consume(t, resp)
		if resp.StatusCode < 300 {
			t.Fatalf("%s status = %d, want error status", tc.path, resp.StatusCode)
		}
	}
	page, raw := readUsage(t, failing, "", "")
	if page.Data.Total != 0 || len(page.Data.Items) != 0 {
		t.Fatalf("non-2xx calls must not be recorded: %s", raw)
	}
	if !strings.Contains(raw, `"items":[]`) {
		t.Fatalf("empty items must encode as []: %s", raw)
	}

	truncated := New(Options{ForceStreamError: true})
	defer truncated.Close()
	wantPaths := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}
	for i, path := range wantPaths {
		resp := doJSON(t, http.MethodPost, truncated.URL()+path, "", `{"model":"m","stream":true}`)
		body := consume(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("truncated %s status = %d", path, resp.StatusCode)
		}
		if got := resp.Header.Get("X-Client-Request-ID"); got != fmt.Sprintf("mock-%d", i+1) {
			t.Fatalf("truncated %s header = %q", path, got)
		}
		if strings.Contains(body, "[DONE]") || strings.Contains(body, "message_stop") || strings.Contains(body, "response.completed") {
			t.Fatalf("truncated %s should not emit terminal event: %q", path, body)
		}
	}
	page, raw = readUsage(t, truncated, "", "")
	if page.Data.Total != len(wantPaths) {
		t.Fatalf("truncated stream usage total = %d, want %d: %s", page.Data.Total, len(wantPaths), raw)
	}
	for _, item := range page.Data.Items {
		if !strings.HasPrefix(item.RequestID, "client:mock-") {
			t.Fatalf("truncated stream request_id = %q", item.RequestID)
		}
	}
}

func TestUsageEndpointAuth(t *testing.T) {
	t.Parallel()
	s := New(Options{RequireKey: "sk-up"})
	defer s.Close()

	// 无凭证 / 错误凭证 → 401。
	for _, key := range []string{"", "wrong"} {
		resp := doJSON(t, http.MethodGet, s.URL()+"/api/v1/usage", key, "")
		raw := consume(t, resp)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("usage auth key=%q status = %d, want 401 (%s)", key, resp.StatusCode, raw)
		}
	}

	// 正确 Bearer → 200 空页（items 是 [] 而不是 null）。
	page, raw := readUsage(t, s, "sk-up", "")
	if page.Data.Total != 0 || page.Data.Page != 1 || page.Data.PageSize != 20 {
		t.Fatalf("empty usage page = %+v (%s)", page.Data, raw)
	}
	if !strings.Contains(raw, `"items":[]`) {
		t.Fatalf("empty items must encode as []: %s", raw)
	}

	// 创建一条 usage 后用 x-api-key 读取（鉴权与其它端点一致）。
	resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "sk-up", `{"model":"m1"}`)
	consume(t, resp)
	req, _ := http.NewRequest(http.MethodGet, s.URL()+"/api/v1/usage", nil)
	req.Header.Set("x-api-key", "sk-up")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("usage with x-api-key: %v", err)
	}
	raw = consume(t, res)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("usage with x-api-key status = %d (%s)", res.StatusCode, raw)
	}
	var out usageResponse
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out.Data.Total != 1 {
		t.Fatalf("usage with x-api-key = %s (err %v)", raw, err)
	}
}

// TestUsagePaginationAndValidation 覆盖分页默认值/边界与所有 400 参数。
func TestUsagePaginationAndValidation(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	defer s.Close()

	const calls = 25
	for i := 0; i < calls; i++ {
		resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", `{"model":"m-page"}`)
		consume(t, resp)
	}

	assertIDs := func(t *testing.T, page usageResponse, wantTotal, wantPage, wantSize int, wantIDs []int64) {
		t.Helper()
		if page.Data.Total != wantTotal || page.Data.Page != wantPage || page.Data.PageSize != wantSize {
			t.Fatalf("page meta = total:%d page:%d size:%d, want total:%d page:%d size:%d",
				page.Data.Total, page.Data.Page, page.Data.PageSize, wantTotal, wantPage, wantSize)
		}
		if len(page.Data.Items) != len(wantIDs) {
			t.Fatalf("items = %d, want %d", len(page.Data.Items), len(wantIDs))
		}
		for i, want := range wantIDs {
			if page.Data.Items[i].ID != want {
				t.Fatalf("item[%d].id = %d, want %d", i, page.Data.Items[i].ID, want)
			}
		}
	}

	page, _ := readUsage(t, s, "", "?page=1&page_size=10")
	assertIDs(t, page, 25, 1, 10, []int64{25, 24, 23, 22, 21, 20, 19, 18, 17, 16})
	page, _ = readUsage(t, s, "", "?page=2&page_size=10")
	assertIDs(t, page, 25, 2, 10, []int64{15, 14, 13, 12, 11, 10, 9, 8, 7, 6})
	page, _ = readUsage(t, s, "", "?page=3&page_size=10")
	assertIDs(t, page, 25, 3, 10, []int64{5, 4, 3, 2, 1})
	page, raw := readUsage(t, s, "", "?page=4&page_size=10")
	assertIDs(t, page, 25, 4, 10, nil)
	if !strings.Contains(raw, `"items":[]`) {
		t.Fatalf("out-of-range page must encode items as []: %s", raw)
	}

	// 默认 page=1、page_size=20。
	page, _ = readUsage(t, s, "", "")
	assertIDs(t, page, 25, 1, 20, []int64{25, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6})
	page, _ = readUsage(t, s, "", "?page=2")
	assertIDs(t, page, 25, 2, 20, []int64{5, 4, 3, 2, 1})
	// page_size=100 合法（上限）。
	page, _ = readUsage(t, s, "", "?page_size=100")
	assertIDs(t, page, 25, 1, 100, []int64{25, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1})

	// 显式排序参数合法。
	if page, _ = readUsage(t, s, "", "?sort_by=created_at&sort_order=desc&timezone=Asia/Shanghai"); page.Data.Total != 25 {
		t.Fatalf("explicit sort params total = %d, want 25", page.Data.Total)
	}

	invalid := []struct {
		name  string
		query string
	}{
		{"page zero", "?page=0"},
		{"page negative", "?page=-1"},
		{"page not number", "?page=abc"},
		{"page_size zero", "?page_size=0"},
		{"page_size too large", "?page_size=101"},
		{"page_size not number", "?page_size=1.5"},
		{"start_date bad format", "?start_date=2026/12/15"},
		{"start_date impossible", "?start_date=2026-02-30"},
		{"end_date bad", "?end_date=not-a-date"},
		{"start after end", "?start_date=2026-12-15&end_date=2026-12-14"},
		{"bad timezone", "?timezone=Not/AZone"},
		{"bad sort_by", "?sort_by=id"},
		{"bad sort_order", "?sort_order=asc"},
	}
	for _, tc := range invalid {
		resp := doJSON(t, http.MethodGet, s.URL()+"/api/v1/usage"+tc.query, "", "")
		raw := consume(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (%s)", tc.name, resp.StatusCode, raw)
		}
		if !json.Valid([]byte(raw)) {
			t.Fatalf("%s: 400 body is not JSON: %s", tc.name, raw)
		}
	}
}

// TestUsageModelAndDateFiltering 验证 model 精确匹配、start/end_date 按业务日过滤，
// 以及未命中时返回空页（total=0、items=[]）。
func TestUsageModelAndDateFiltering(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	defer s.Close()

	for _, model := range []string{"m1", "m1", "m2", "Other-Model"} {
		resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", fmt.Sprintf(`{"model":%q}`, model))
		consume(t, resp)
	}

	page, _ := readUsage(t, s, "", "?model=m1")
	if page.Data.Total != 2 || len(page.Data.Items) != 2 {
		t.Fatalf("model=m1 total/items = %d/%d, want 2/2", page.Data.Total, len(page.Data.Items))
	}
	for _, item := range page.Data.Items {
		if item.Model != "m1" {
			t.Fatalf("model=m1 returned item model %q", item.Model)
		}
	}
	page, _ = readUsage(t, s, "", "?model=m2")
	if page.Data.Total != 1 || page.Data.Items[0].Model != "m2" {
		t.Fatalf("model=m2 total = %d, items = %+v", page.Data.Total, page.Data.Items)
	}
	// 精确匹配（大小写敏感）。
	page, _ = readUsage(t, s, "", "?model=M1")
	if page.Data.Total != 0 || len(page.Data.Items) != 0 {
		t.Fatalf("model=M1 total = %d, want 0", page.Data.Total)
	}
	// 没有记录的模型 → 空页，items=[]。
	page, raw := readUsage(t, s, "", "?model=does-not-exist")
	if page.Data.Total != 0 || len(page.Data.Items) != 0 || !strings.Contains(raw, `"items":[]`) {
		t.Fatalf("missing model response = %s", raw)
	}

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load Asia/Shanghai: %v", err)
	}
	now := time.Now().In(loc)
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	tomorrow := now.AddDate(0, 0, 1).Format("2006-01-02")

	// 今天（默认 Asia/Shanghai）应包含全部 4 条。
	page, _ = readUsage(t, s, "", fmt.Sprintf("?start_date=%s&end_date=%s", today, today))
	if page.Data.Total != 4 {
		t.Fatalf("today filter total = %d, want 4", page.Data.Total)
	}
	// 只有 start 或只有 end 也生效。
	if page, _ = readUsage(t, s, "", "?start_date="+today); page.Data.Total != 4 {
		t.Fatalf("start-only filter total = %d, want 4", page.Data.Total)
	}
	if page, _ = readUsage(t, s, "", "?end_date="+today); page.Data.Total != 4 {
		t.Fatalf("end-only filter total = %d, want 4", page.Data.Total)
	}
	// 昨天 / 明天均无记录 → 空页。
	for _, day := range []string{yesterday, tomorrow} {
		page, raw = readUsage(t, s, "", fmt.Sprintf("?start_date=%s&end_date=%s", day, day))
		if page.Data.Total != 0 || len(page.Data.Items) != 0 || !strings.Contains(raw, `"items":[]`) {
			t.Fatalf("day %s should be empty: %s", day, raw)
		}
	}
	// model + 日期组合。
	page, _ = readUsage(t, s, "", fmt.Sprintf("?model=m1&start_date=%s&end_date=%s", today, today))
	if page.Data.Total != 2 {
		t.Fatalf("model+date total = %d, want 2", page.Data.Total)
	}
	// 显式 timezone=UTC 时按 UTC 自然日取日，今天（UTC）仍应包含当前记录。
	utcToday := time.Now().UTC().Format("2006-01-02")
	page, _ = readUsage(t, s, "", fmt.Sprintf("?timezone=UTC&start_date=%s&end_date=%s", utcToday, utcToday))
	if page.Data.Total != 4 {
		t.Fatalf("timezone=UTC today filter total = %d, want 4", page.Data.Total)
	}
}

// TestUsageAmountsAndTokensMatchResponses 验证 usage 行与客户端实际收到的 usage 一致，
// 且金额按固定单价用精确十进制计算（默认 / 自定义 Pricing / 仅部分 token 设置）。
func TestUsageAmountsAndTokensMatchResponses(t *testing.T) {
	t.Parallel()

	t.Run("defaults with explicit usage", func(t *testing.T) {
		prompt, completion, total := int64(10), int64(20), int64(30)
		s := New(Options{Usage: &domain.Usage{PromptTokens: &prompt, CompletionTokens: &completion, TotalTokens: &total}})
		defer s.Close()

		// chat 响应里的 usage 必须与账本一致。
		resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", `{"model":"deepseek-v4-pro"}`)
		var chat struct {
			Model string `json:"model"`
			Usage struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
				TotalTokens      int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(consume(t, resp)), &chat); err != nil {
			t.Fatalf("decode chat: %v", err)
		}
		if chat.Model != "deepseek-v4-pro" || chat.Usage.PromptTokens != 10 || chat.Usage.CompletionTokens != 20 || chat.Usage.TotalTokens != 30 {
			t.Fatalf("chat payload = %+v", chat)
		}

		// responses 响应 usage。
		resp = doJSON(t, http.MethodPost, s.URL()+"/v1/responses", "", `{"model":"gpt-x"}`)
		var rsp struct {
			Usage struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
				TotalTokens  int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(consume(t, resp)), &rsp); err != nil {
			t.Fatalf("decode responses: %v", err)
		}
		if rsp.Usage.InputTokens != 10 || rsp.Usage.OutputTokens != 20 || rsp.Usage.TotalTokens != 30 {
			t.Fatalf("responses usage = %+v", rsp.Usage)
		}

		// messages 响应 usage。
		resp = doJSON(t, http.MethodPost, s.URL()+"/v1/messages", "", `{"model":"claude-x"}`)
		var msg struct {
			Usage struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(consume(t, resp)), &msg); err != nil {
			t.Fatalf("decode messages: %v", err)
		}
		if msg.Usage.InputTokens != 10 || msg.Usage.OutputTokens != 20 {
			t.Fatalf("messages usage = %+v", msg.Usage)
		}

		// gemini 响应 usageMetadata。
		resp = doJSON(t, http.MethodPost, s.URL()+"/v1beta/models/gemini-2.5-pro:generateContent", "", `{"contents":[]}`)
		var gem struct {
			UsageMetadata struct {
				PromptTokenCount     int64 `json:"promptTokenCount"`
				CandidatesTokenCount int64 `json:"candidatesTokenCount"`
				TotalTokenCount      int64 `json:"totalTokenCount"`
			} `json:"usageMetadata"`
		}
		if err := json.Unmarshal([]byte(consume(t, resp)), &gem); err != nil {
			t.Fatalf("decode gemini: %v", err)
		}
		if gem.UsageMetadata.PromptTokenCount != 10 || gem.UsageMetadata.CandidatesTokenCount != 20 || gem.UsageMetadata.TotalTokenCount != 30 {
			t.Fatalf("gemini usage = %+v", gem.UsageMetadata)
		}

		page, raw := readUsage(t, s, "", "?page_size=100")
		if page.Data.Total != 4 {
			t.Fatalf("total = %d, want 4 (%s)", page.Data.Total, raw)
		}
		models := map[string]bool{}
		for _, item := range page.Data.Items {
			models[item.Model] = true
			if item.InputTokens != 10 || item.OutputTokens != 20 || item.TotalTokens != 30 {
				t.Fatalf("item %s tokens = %d/%d/%d, want 10/20/30", item.Model, item.InputTokens, item.OutputTokens, item.TotalTokens)
			}
			// 默认单价：input $1/M、output $2/M。
			if item.InputCost != "0.00001" || item.OutputCost != "0.00004" ||
				item.TotalCost != "0.00005" || item.ActualCost != "0.00005" ||
				item.RateMultiplier != "1" {
				t.Fatalf("item %s costs = in=%s out=%s total=%s actual=%s rate=%s", item.Model,
					item.InputCost, item.OutputCost, item.TotalCost, item.ActualCost, item.RateMultiplier)
			}
		}
		for _, model := range []string{"deepseek-v4-pro", "gpt-x", "claude-x", "gemini-2.5-pro"} {
			if !models[model] {
				t.Fatalf("usage missing model %q: %v", model, models)
			}
		}
	})

	t.Run("default usage tokens", func(t *testing.T) {
		s := New(Options{})
		defer s.Close()
		resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", `{"model":"m-default"}`)
		consume(t, resp)
		page, raw := readUsage(t, s, "", "")
		if page.Data.Total != 1 {
			t.Fatalf("total = %d, want 1 (%s)", page.Data.Total, raw)
		}
		item := page.Data.Items[0]
		if item.InputTokens != 3 || item.OutputTokens != 5 || item.TotalTokens != 8 {
			t.Fatalf("tokens = %d/%d/%d, want 3/5/8", item.InputTokens, item.OutputTokens, item.TotalTokens)
		}
		if item.InputCost != "0.000003" || item.OutputCost != "0.00001" ||
			item.TotalCost != "0.000013" || item.ActualCost != "0.000013" {
			t.Fatalf("default costs = in=%s out=%s total=%s actual=%s", item.InputCost, item.OutputCost, item.TotalCost, item.ActualCost)
		}
	})

	t.Run("custom pricing", func(t *testing.T) {
		prompt, completion := int64(3), int64(5)
		s := New(Options{
			Usage: &domain.Usage{PromptTokens: &prompt, CompletionTokens: &completion},
			Pricing: Pricing{
				InputPerMillion:  "3.00",
				OutputPerMillion: "0.50",
				RateMultiplier:   "2",
			},
		})
		defer s.Close()
		resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", `{"model":"m-priced"}`)
		consume(t, resp)
		page, raw := readUsage(t, s, "", "")
		if page.Data.Total != 1 {
			t.Fatalf("total = %d, want 1 (%s)", page.Data.Total, raw)
		}
		item := page.Data.Items[0]
		if item.InputTokens != 3 || item.OutputTokens != 5 || item.TotalTokens != 8 {
			t.Fatalf("tokens = %d/%d/%d, want 3/5/8", item.InputTokens, item.OutputTokens, item.TotalTokens)
		}
		// 3×$3/M = 0.000009；5×$0.5/M = 0.0000025；合计 0.0000115；×2 = 0.000023。
		if item.InputCost != "0.000009" || item.OutputCost != "0.0000025" ||
			item.TotalCost != "0.0000115" || item.ActualCost != "0.000023" || item.RateMultiplier != "2" {
			t.Fatalf("custom costs = in=%s out=%s total=%s actual=%s rate=%s", item.InputCost, item.OutputCost,
				item.TotalCost, item.ActualCost, item.RateMultiplier)
		}
	})

	t.Run("custom pricing cache components stay zero", func(t *testing.T) {
		s := New(Options{Pricing: Pricing{
			InputPerMillion:         "1.00",
			OutputPerMillion:        "2.00",
			CacheReadPerMillion:     "0.10",
			CacheCreationPerMillion: "1.25",
			RateMultiplier:          "1",
		}})
		defer s.Close()
		resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", `{"model":"m"}`)
		consume(t, resp)
		page, raw := readUsage(t, s, "", "")
		if page.Data.Total != 1 {
			t.Fatalf("total = %d, want 1 (%s)", page.Data.Total, raw)
		}
		item := page.Data.Items[0]
		if item.CacheReadTokens != 0 || item.CacheCreationTokens != 0 ||
			item.CacheReadCost != "0" || item.CacheCreationCost != "0" {
			t.Fatalf("cache fields = tokens %d/%d cost %s/%s, want 0", item.CacheReadTokens, item.CacheCreationTokens,
				item.CacheReadCost, item.CacheCreationCost)
		}
	})
}
