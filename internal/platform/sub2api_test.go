package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"modelharbor/internal/domain"
)

// FR-UP-001 / NFR-SEC-006：站点根地址只允许 HTTP(S)、无内嵌凭证/查询/片段。
func TestValidateSiteURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "https", raw: "https://api.example.com", want: "https://api.example.com"},
		{name: "trailing slash trimmed", raw: "https://api.example.com/", want: "https://api.example.com"},
		{name: "sub path kept", raw: "https://api.example.com/sub/", want: "https://api.example.com/sub"},
		{name: "http", raw: "http://127.0.0.1:18080", want: "http://127.0.0.1:18080"},
		{name: "empty", raw: "   ", wantErr: true},
		{name: "ftp", raw: "ftp://api.example.com", wantErr: true},
		{name: "userinfo", raw: "https://user:pass@api.example.com", wantErr: true},
		{name: "query", raw: "https://api.example.com/?a=1", wantErr: true},
		{name: "fragment", raw: "https://api.example.com/#x", wantErr: true},
		{name: "no host", raw: "https://", wantErr: true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateSiteURL(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

// FR-UP-028：OpenAI 兼容目录解析 + Bearer 注入。
func TestListModelsOpenAI(t *testing.T) {
	t.Parallel()
	var gotAuth, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		writeJSON(t, w, map[string]any{
			"object": "list",
			"data": []map[string]string{
				{"id": "model-b"}, {"id": " model-a "}, {"id": "model-b"}, {"id": ""},
			},
		})
	}))
	defer srv.Close()

	adapter := New()
	names, err := adapter.ListModels(context.Background(), domain.Site{BaseURL: srv.URL}, "sk-test")
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if gotAuth != "Bearer sk-test" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if gotUA != "modelharbor" {
		t.Fatalf("user agent = %q", gotUA)
	}
	if len(names) != 2 || names[0] != "model-b" || names[1] != "model-a" {
		t.Fatalf("names = %#v", names)
	}
}

// FR-UP-028：OpenAI 端点 404 时回退 Anthropic 原生目录。
func TestListModelsAnthropicFallback(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" && r.URL.Query().Get("limit") == "1000" {
			writeJSON(t, w, map[string]any{
				"data": []map[string]string{{"id": "claude-sonnet"}},
			})
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	names, err := New().ListModels(context.Background(), domain.Site{BaseURL: srv.URL}, "sk")
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(names) != 1 || names[0] != "claude-sonnet" {
		t.Fatalf("names = %#v", names)
	}
}

// FR-UP-028：前两级目录都 404 时回退 Gemini 原生目录（去掉 models/ 前缀）。
func TestListModelsGeminiFallback(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1beta/models" {
			if r.URL.Query().Get("pageSize") != "1000" {
				t.Errorf("pageSize = %q", r.URL.Query().Get("pageSize"))
			}
			writeJSON(t, w, map[string]any{
				"models": []map[string]string{
					{"name": "models/gemini-2.5-pro"},
					{"name": "gemini-2.5-flash"},
				},
			})
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	names, err := New().ListModels(context.Background(), domain.Site{BaseURL: srv.URL}, "sk")
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(names) != 2 || names[0] != "gemini-2.5-pro" || names[1] != "gemini-2.5-flash" {
		t.Fatalf("names = %#v", names)
	}
}

// FR-UP-028：5xx 不回退，返回分类错误（upstream 500）。
func TestListModelsServerErrorNoFallback(t *testing.T) {
	t.Parallel()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	_, err := New().ListModels(context.Background(), domain.Site{BaseURL: srv.URL}, "sk")
	if err == nil {
		t.Fatal("want error")
	}
	if calls != 1 {
		t.Fatalf("want 1 call, got %d", calls)
	}
	var upstream *UpstreamError
	if !errors.As(err, &upstream) || upstream.Status != http.StatusInternalServerError {
		t.Fatalf("want upstream 500, got %v", err)
	}
	if !strings.Contains(err.Error(), "upstream 500") {
		t.Fatalf("error text = %q", err.Error())
	}
}

// NFR-SEC-006 / FR-UP-007：拒绝把凭证发给非法根地址。
func TestListModelsRejectsInvalidSiteURL(t *testing.T) {
	t.Parallel()
	_, err := New().ListModels(context.Background(), domain.Site{BaseURL: "https://u:p@example.com"}, "sk")
	if err == nil {
		t.Fatal("want error")
	}
}

// FR-PROTO-001/002/003：Forward 注入 Authorization/UA、应用自定义头、不跟随重定向。
func TestForwardHeadersAndNoRedirect(t *testing.T) {
	t.Parallel()
	var (
		gotAuth, gotUA, gotCustom, gotNegotiation string
		body                                      string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirected" {
			writeJSON(t, w, map[string]string{"ok": "redirected"})
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		gotCustom = r.Header.Get("X-Site-Tag")
		gotNegotiation = r.Header.Get("anthropic-version")
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Location", "/redirected")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()

	site := domain.Site{
		BaseURL: srv.URL,
		Options: domain.SiteOptions{CustomHeaders: map[string]string{"X-Site-Tag": "prod"}},
	}
	header := http.Header{}
	header.Set("anthropic-version", "2023-06-01")
	header.Set("X-Client-Secret", "should-not-leak-through-adapter")
	resp, err := New().Forward(context.Background(), site, "sk-upstream", Request{
		Path:   "/v1/messages",
		Header: header,
		Body:   []byte(`{"model":"m1"}`),
	})
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("want 302 (no redirect follow), got %d", resp.StatusCode)
	}
	if gotAuth != "Bearer sk-upstream" {
		t.Fatalf("auth = %q", gotAuth)
	}
	if gotUA != "modelharbor" {
		t.Fatalf("ua = %q", gotUA)
	}
	if gotCustom != "prod" {
		t.Fatalf("custom header = %q", gotCustom)
	}
	if gotNegotiation != "2023-06-01" {
		t.Fatalf("negotiation header = %q", gotNegotiation)
	}
	// 契约：Forward 只复制调用方传入的头；调用方不应传其它凭证，网关侧白名单负责。
	if !strings.Contains(body, "m1") {
		t.Fatalf("body = %q", body)
	}
}

// FR-PROTO-003 / T5 契约：Forward 允许 Path 携带查询串（Gemini 流式 alt=sse）。
func TestForwardPreservesQuery(t *testing.T) {
	t.Parallel()
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		writeJSON(t, w, map[string]string{"ok": "1"})
	}))
	defer srv.Close()

	site := domain.Site{BaseURL: srv.URL}
	resp, err := New().Forward(context.Background(), site, "sk",
		Request{Path: "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse"})
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	defer resp.Body.Close()
	if gotPath != "/v1beta/models/gemini-2.5-pro:streamGenerateContent" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "alt=sse" {
		t.Fatalf("query = %q", gotQuery)
	}
}

// NFR-SEC-007：站点自定义头不得覆盖鉴权头。
func TestForwardRejectsAuthCustomHeader(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("server should not be called when custom auth header is rejected")
	}))
	defer srv.Close()

	site := domain.Site{BaseURL: srv.URL, Options: domain.SiteOptions{
		CustomHeaders: map[string]string{"X-Api-Key": "attacker"},
	}}
	_, err := New().Forward(context.Background(), site, "sk-upstream", Request{Path: "/v1/chat/completions"})
	if err == nil {
		t.Fatal("want error for auth header override")
	}
}

func TestApplyCustomHeaders(t *testing.T) {
	t.Parallel()
	header := http.Header{}
	if err := ApplyCustomHeaders(header, map[string]string{"X-Trace": "1"}); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if header.Get("X-Trace") != "1" {
		t.Fatalf("header not applied: %v", header)
	}
	for _, bad := range []string{"Authorization", "proxy-authorization", "x-api-key", "api-key", "x-goog-api-key"} {
		if err := ApplyCustomHeaders(http.Header{}, map[string]string{bad: "v"}); err == nil {
			t.Fatalf("want rejection for %s", bad)
		}
	}
	if err := ApplyCustomHeaders(http.Header{}, map[string]string{"X-Bad": "a\r\nb"}); err == nil {
		t.Fatal("want rejection for CRLF value")
	}
}

// FR-UP-002：Sub2API 公开设置识别。
func TestDetectSub2API(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/settings/public" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("公开探测不得携带凭证")
		}
		writeJSON(t, w, map[string]any{
			"code": 0,
			"data": map[string]any{
				"site_name":            "Demo Relay",
				"registration_enabled": true,
			},
		})
	}))
	defer srv.Close()

	platformName, err := New().DetectPlatform(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("DetectPlatform: %v", err)
	}
	if platformName != domain.PlatformSub2API {
		t.Fatalf("platform = %q", platformName)
	}
}

// FR-UP-002：New API 状态端点识别。
func TestDetectNewAPI(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" && r.URL.Path != "/api/status/" {
			http.NotFound(w, r)
			return
		}
		writeJSON(t, w, map[string]any{
			"success": true,
			"data":    map[string]any{"system_name": "New API"},
		})
	}))
	defer srv.Close()

	platformName, err := New().DetectPlatform(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("DetectPlatform: %v", err)
	}
	if platformName != domain.PlatformNewAPI {
		t.Fatalf("platform = %q", platformName)
	}
}

// FR-UP-002：均不匹配 → unknown + 原因。
func TestDetectUnknown(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	result := New().Detect(context.Background(), srv.URL)
	if result.Platform != "unknown" {
		t.Fatalf("platform = %q", result.Platform)
	}
	if len(result.Reasons) == 0 {
		t.Fatal("want reasons")
	}
	if _, err := New().DetectPlatform(context.Background(), srv.URL); err == nil {
		t.Fatal("want error for unknown platform")
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("encode: %v", err)
	}
}
