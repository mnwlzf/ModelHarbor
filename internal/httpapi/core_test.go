// Package httpapi 的核心处理器与中间件测试：
// 健康检查、管理鉴权、请求 ID、panic 恢复、安全头、访问日志、404 与全局设置校验。
package httpapi

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/config"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

const testAdminToken = "test-admin-token-0123456789"

type testEnv struct {
	core   *Core
	store  *persistence.Store
	logger *slog.Logger
	logBuf *bytes.Buffer
	token  string
}

var shanghai = time.FixedZone("CST", 8*3600)

// newTestEnv 用临时数据目录打开真实 SQLite 存储，避免 mock 掉健康检查与设置读写。
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWith(t, false)
}

func newTestEnvWith(t *testing.T, disableWorkers bool) *testEnv {
	t.Helper()
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "modelharbor.db"))
	if err != nil {
		t.Fatalf("打开测试存储失败：%v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	vault, err := secure.Open(dir)
	if err != nil {
		t.Fatalf("打开测试主密钥失败：%v", err)
	}

	logBuf := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := config.Config{
		Address:        "127.0.0.1:18080",
		DataDir:        dir,
		AdminToken:     testAdminToken,
		BusinessZone:   "Asia/Shanghai",
		Location:       shanghai,
		LogLevel:       slog.LevelInfo,
		DisableWorkers: disableWorkers,
	}
	core := NewCore(cfg, store, vault, bizclock.New(shanghai), logger, testAdminToken, "test-version")
	return &testEnv{core: core, store: store, logger: logger, logBuf: logBuf, token: testAdminToken}
}

// root 复刻 cmd/harbormaster 的挂载方式：核心端点 + AdminAuth + 全站中间件。
func (e *testEnv) root() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", e.core.HealthHandler())
	adminMux := http.NewServeMux()
	e.core.Mount(adminMux)
	mux.Handle(adminPrefix, AdminAuth(e.token, adminMux))
	mux.HandleFunc("/", e.core.IndexHandler())
	return WithMiddleware(mux, e.logger)
}

type requestOptions struct {
	body    string
	headers map[string]string
	auth    bool
}

func (e *testEnv) do(t *testing.T, h http.Handler, method, target string, opt requestOptions) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if opt.body != "" {
		body = strings.NewReader(opt.body)
	}
	req := httptest.NewRequest(method, target, body)
	if opt.auth {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	for k, v := range opt.headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON：%v（原文 %q）", err, rec.Body.String())
	}
	return out
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	env := decode[httpx.ErrorEnvelope](t, rec)
	return env.Error.Code
}

// ----------------------------- /healthz -----------------------------

// MH-SPEC-10 §3.1：健康检查不要求鉴权，DB 正常时 200 {"status":"ok"}。
func TestHealthHandlerOK(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(t, env.root(), http.MethodGet, "/healthz", requestOptions{})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d，期望 200（body=%s）", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q，期望 application/json", ct)
	}
	payload := decode[map[string]string](t, rec)
	if payload["status"] != "ok" {
		t.Errorf("status = %q，期望 ok", payload["status"])
	}
	if rec.Header().Get(HeaderRequestID) == "" {
		t.Error("中间件未写入 x-request-id")
	}
}

// MH-SPEC-10 §5.1：DB 不可用时 503 database_unavailable。
func TestHealthHandlerDatabaseUnavailable(t *testing.T) {
	env := newTestEnv(t)
	if err := env.store.Close(); err != nil {
		t.Fatalf("关闭测试存储失败：%v", err)
	}
	rec := env.do(t, env.root(), http.MethodGet, "/healthz", requestOptions{})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /healthz = %d，期望 503（body=%s）", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != "database_unavailable" {
		t.Errorf("错误码 = %q，期望 database_unavailable", code)
	}
}

func TestHealthHandlerRejectsNonGET(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(t, env.root(), http.MethodPost, "/healthz", requestOptions{})
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz = %d，期望 405", rec.Code)
	}
}

// ----------------------------- 管理鉴权 -----------------------------

// MH-SPEC-10 §1.1 / NFR-SEC-005：只接受 Bearer；失败 401 且不缓存。
func TestAdminAuth(t *testing.T) {
	env := newTestEnv(t)
	h := env.root()

	cases := []struct {
		name   string
		header string
		want   int
	}{
		{"无令牌", "", http.StatusUnauthorized},
		{"错误方案", "Basic " + testAdminToken, http.StatusUnauthorized},
		{"错误令牌", "Bearer wrong-token", http.StatusUnauthorized},
		{"缺少凭据", "Bearer ", http.StatusUnauthorized},
		{"正确令牌", "Bearer " + testAdminToken, http.StatusOK},
		{"方案大小写不敏感", "bearer " + testAdminToken, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{}
			if tc.header != "" {
				headers["Authorization"] = tc.header
			}
			rec := env.do(t, h, http.MethodGet, "/api/v1/admin/status", requestOptions{headers: headers})
			if rec.Code != tc.want {
				t.Fatalf("status = %d，期望 %d（body=%s）", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusUnauthorized {
				if code := errorCode(t, rec); code != "unauthorized" {
					t.Errorf("错误码 = %q，期望 unauthorized", code)
				}
				if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
					t.Errorf("Cache-Control = %q，期望 no-store", cc)
				}
			}
		})
	}
}

func TestAdminAuthSetsAdminContext(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !IsAdmin(r) {
			t.Error("AdminAuth 未把 admin=true 放入 context")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+testAdminToken)
	rec := httptest.NewRecorder()
	AdminAuth(testAdminToken, next).ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d，期望 204", rec.Code)
	}
}

// ----------------------------- 状态端点 -----------------------------

// MH-SPEC-10 §3.1：name/version/database/capabilities/timeZone。
func TestStatusEndpoint(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(t, env.root(), http.MethodGet, "/api/v1/admin/status", requestOptions{auth: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /status = %d，期望 200（body=%s）", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("管理面 Cache-Control = %q，期望 no-store", cc)
	}
	payload := decode[statusResponse](t, rec)
	if payload.Name != ServiceName {
		t.Errorf("name = %q，期望 %q", payload.Name, ServiceName)
	}
	if payload.Version != "test-version" {
		t.Errorf("version = %q", payload.Version)
	}
	if payload.Database != "ready" {
		t.Errorf("database = %q，期望 ready", payload.Database)
	}
	if !payload.Capabilities.Gateway {
		t.Error("capabilities.gateway 期望 true")
	}
	if !payload.Capabilities.Workers {
		t.Error("capabilities.workers 期望 true（未设置 DISABLE_WORKERS）")
	}
	if payload.TimeZone != "Asia/Shanghai" {
		t.Errorf("timeZone = %q，期望 Asia/Shanghai", payload.TimeZone)
	}
}

func TestStatusEndpointWorkersDisabled(t *testing.T) {
	env := newTestEnvWith(t, true)
	rec := env.do(t, env.root(), http.MethodGet, "/api/v1/admin/status", requestOptions{auth: true})
	payload := decode[statusResponse](t, rec)
	if payload.Capabilities.Workers {
		t.Error("DISABLE_WORKERS=true 时 capabilities.workers 应为 false")
	}
}

// ----------------------------- 全局设置 -----------------------------

// FR-UI-020 / MH-SPEC-10 §5.1：gatePolicy 与 capabilitySoftTtl 的校验与持久化。
func TestGatewaySettings(t *testing.T) {
	env := newTestEnv(t)
	h := env.root()

	get := func() domainSettings {
		rec := env.do(t, h, http.MethodGet, "/api/v1/admin/settings/gateway", requestOptions{auth: true})
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /settings/gateway = %d（body=%s）", rec.Code, rec.Body.String())
		}
		return decode[domainSettings](t, rec)
	}

	defaults := get()
	if defaults.GatePolicy != "balanced" || defaults.CapabilitySoftTTL != 3600 {
		t.Fatalf("默认全局设置 = %+v，期望 balanced/3600", defaults)
	}

	put := func(body string) *httptest.ResponseRecorder {
		return env.do(t, h, http.MethodPut, "/api/v1/admin/settings/gateway", requestOptions{auth: true, body: body})
	}

	invalid := []struct{ name, body, code string }{
		{"非法策略", `{"gatePolicy":"fastest"}`, "invalid_gate_policy"},
		{"TTL 过低", `{"capabilitySoftTtlSeconds":30}`, "invalid_soft_ttl"},
		{"TTL 过高", `{"capabilitySoftTtlSeconds":86401}`, "invalid_soft_ttl"},
		{"空请求体", `{}`, "invalid_json"},
		{"未知字段", `{"gatePolicy":"balanced","unknown":1}`, "invalid_json"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			rec := put(tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d，期望 400（body=%s）", rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != tc.code {
				t.Errorf("错误码 = %q，期望 %q", code, tc.code)
			}
		})
	}
	if got := get(); got.GatePolicy != "balanced" || got.CapabilitySoftTTL != 3600 {
		t.Fatalf("非法请求不应改变设置，实际 %+v", got)
	}

	valid := []struct{ name, body string }{
		{"下限 TTL", `{"gatePolicy":"","capabilitySoftTtlSeconds":60}`},
		{"严格策略", `{"gatePolicy":"strict"}`},
		{"上限 TTL", `{"capabilitySoftTtlSeconds":86400}`},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			rec := put(tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d，期望 200（body=%s）", rec.Code, rec.Body.String())
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("管理面写响应 Cache-Control = %q，期望 no-store", cc)
			}
		})
	}

	final := get()
	if final.GatePolicy != "strict" {
		t.Errorf("gatePolicy = %q，期望 strict", final.GatePolicy)
	}
	if final.CapabilitySoftTTL != 86400 {
		t.Errorf("capabilitySoftTtlSeconds = %d，期望 86400", final.CapabilitySoftTTL)
	}

	// 空 gatePolicy 恢复默认 balanced（MH-SPEC-08 FR-UI-020）。
	rec := put(`{"gatePolicy":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("空 gatePolicy status = %d，期望 200", rec.Code)
	}
	if got := get(); got.GatePolicy != "balanced" {
		t.Errorf("空 gatePolicy 后 = %q，期望 balanced", got.GatePolicy)
	}
}

// domainSettings 只复制测试需要的 JSON 字段，避免测试直接依赖 domain 的序列化细节。
type domainSettings struct {
	GatePolicy        string `json:"gatePolicy"`
	CapabilitySoftTTL int    `json:"capabilitySoftTtl"`
}

// MH-SPEC-10 §3.1 使用 capabilitySoftTtl，domain JSON tag 使用 capabilitySoftTtlSeconds：
// 两种输入都接受，但冲突值必须拒绝，避免静默取其中一个。
func TestGatewaySettingsSoftTTLAlias(t *testing.T) {
	env := newTestEnv(t)
	h := env.root()
	put := func(body string) *httptest.ResponseRecorder {
		return env.do(t, h, http.MethodPut, "/api/v1/admin/settings/gateway", requestOptions{auth: true, body: body})
	}

	rec := put(`{"capabilitySoftTtl":120}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("文档字段名写入 status = %d，期望 200（body=%s）", rec.Code, rec.Body.String())
	}
	getRec := env.do(t, h, http.MethodGet, "/api/v1/admin/settings/gateway", requestOptions{auth: true})
	if got := decode[domainSettings](t, getRec).CapabilitySoftTTL; got != 120 {
		t.Errorf("capabilitySoftTtl 写入后读回 %d，期望 120", got)
	}

	rec = put(`{"capabilitySoftTtl":120,"capabilitySoftTtlSeconds":60}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("两种字段名冲突 status = %d，期望 400", rec.Code)
	}
	if code := errorCode(t, rec); code != "invalid_json" {
		t.Errorf("冲突错误码 = %q，期望 invalid_json", code)
	}

	rec = put(`{"capabilitySoftTtl":30}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("别名下限校验 status = %d，期望 400", rec.Code)
	}
	if code := errorCode(t, rec); code != "invalid_soft_ttl" {
		t.Errorf("错误码 = %q，期望 invalid_soft_ttl", code)
	}
}

// ----------------------------- 后台任务 -----------------------------

// NFR-OBS-005：返回 5 个任务的静态状态；M0 不伪造运行数据，用 available=false 说明。
func TestSchedulerEndpoint(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(t, env.root(), http.MethodGet, "/api/v1/admin/scheduler", requestOptions{auth: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /scheduler = %d（body=%s）", rec.Code, rec.Body.String())
	}
	payload := decode[schedulerResponse](t, rec)
	if len(payload.Tasks) != 5 {
		t.Fatalf("任务数 = %d，期望 5", len(payload.Tasks))
	}
	if !payload.WorkersEnabled {
		t.Error("workersEnabled 期望 true")
	}
	want := []string{"probe", "first", "management", "billing", "observability"}
	for i, task := range payload.Tasks {
		if task.Name != want[i] {
			t.Errorf("第 %d 个任务 = %q，期望 %q", i, task.Name, want[i])
		}
		if task.State != "idle" {
			t.Errorf("%s.state = %q，期望 idle", task.Name, task.State)
		}
		if task.Available {
			t.Errorf("%s.available = true，M0 不应声称有运行时数据", task.Name)
		}
		if task.Runs != 0 || task.LastRunAt != nil || task.NextRunAt != nil {
			t.Errorf("%s 伪造了运行数据：%+v", task.Name, task)
		}
	}
	if !strings.Contains(payload.Note, "available") {
		t.Errorf("顶层 note 应说明 available 字段语义，实际 %q", payload.Note)
	}
}

// ----------------------------- 中间件 -----------------------------

// FR-RT-031：x-request-id 由服务端生成，忽略调用方同名头。
func TestRequestIDIgnoresCallerHeader(t *testing.T) {
	var seen string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = httpx.RequestID(r)
		_, _ = io.WriteString(w, "ok")
	}))
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set(HeaderRequestID, "caller-supplied")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	id := rec.Header().Get(HeaderRequestID)
	if id == "" || id == "caller-supplied" {
		t.Fatalf("x-request-id = %q，期望服务端生成的新 ID", id)
	}
	if len(id) != 32 {
		t.Errorf("x-request-id 长度 = %d，期望 32（16 字节 hex）", len(id))
	}
	if seen != id {
		t.Errorf("context request_id = %q，与响应头 %q 不一致", seen, id)
	}
	if _, err := hex.DecodeString(id); err != nil {
		t.Errorf("x-request-id 不是合法 hex：%v", err)
	}
}

// NFR-SEC-012：panic 记 http.request_panic 只带本地栈，返回 500 internal_error，
// 日志与响应都不含查询串或 panic 原文中的敏感数据。
func TestRecover(t *testing.T) {
	logBuf := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logBuf, nil))
	h := RequestID(Recover(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom sk-secret-value")
	})))

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?api_key=leak-this", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic 后 status = %d，期望 500", rec.Code)
	}
	if code := errorCode(t, rec); code != "internal_error" {
		t.Errorf("错误码 = %q，期望 internal_error", code)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("响应泄露了 panic 内容：%s", rec.Body.String())
	}

	logs := logBuf.String()
	if !strings.Contains(logs, "http.request_panic") {
		t.Fatalf("日志缺少 http.request_panic：%s", logs)
	}
	if !strings.Contains(logs, "stack") {
		t.Errorf("日志缺少 stack 字段：%s", logs)
	}
	if strings.Contains(logs, "leak-this") || strings.Contains(logs, "api_key") {
		t.Errorf("日志泄露了查询串：%s", logs)
	}
	if strings.Contains(logs, "sk-secret-value") {
		t.Errorf("日志泄露了 panic 原文：%s", logs)
	}
	if !strings.Contains(logs, rec.Header().Get(HeaderRequestID)) {
		t.Errorf("日志缺少 request_id：%s", logs)
	}
}

// NFR-SEC-005：管理面带 no-store；其它路径只加 nosniff。
func TestSecurityHeaders(t *testing.T) {
	h := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	adminReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/status", nil)
	adminRec := httptest.NewRecorder()
	h.ServeHTTP(adminRec, adminReq)
	if got := adminRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("管理面 Cache-Control = %q，期望 no-store", got)
	}
	if got := adminRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q，期望 nosniff", got)
	}

	publicReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	publicRec := httptest.NewRecorder()
	h.ServeHTTP(publicRec, publicReq)
	if got := publicRec.Header().Get("Cache-Control"); got != "" {
		t.Errorf("非管理路径 Cache-Control = %q，期望为空", got)
	}
	if got := publicRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q，期望 nosniff", got)
	}
}

// NFR-OBS-001 / NFR-SEC-010：访问日志事件 http.request 含方法/脱敏路径/状态/耗时/字节/request_id。
func TestAccessLog(t *testing.T) {
	logBuf := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logBuf, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "hi")
	})
	h := WithMiddleware(mux, logger)

	req := httptest.NewRequest(http.MethodGet, "/v1/models?api_key=leak-this", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var entry map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		var candidate map[string]any
		if err := json.Unmarshal([]byte(line), &candidate); err != nil {
			t.Fatalf("访问日志不是合法 JSON：%v（%q）", err, line)
		}
		if candidate["msg"] == "http.request" {
			entry = candidate
		}
	}
	if entry == nil {
		t.Fatalf("未找到 http.request 访问日志：%s", logBuf.String())
	}
	for _, field := range []string{"request_id", "method", "path", "status", "durationMs", "bytes"} {
		if _, ok := entry[field]; !ok {
			t.Errorf("访问日志缺少字段 %s：%v", field, entry)
		}
	}
	if got := entry["path"]; got != "/v1/models" {
		t.Errorf("path = %v，期望脱敏后的 /v1/models", got)
	}
	if got := entry["method"]; got != "GET" {
		t.Errorf("method = %v", got)
	}
	if got := entry["status"]; got != float64(http.StatusCreated) {
		t.Errorf("status = %v，期望 201", got)
	}
	if got := entry["bytes"]; got != float64(2) {
		t.Errorf("bytes = %v，期望 2", got)
	}
	if strings.Contains(logBuf.String(), "leak-this") {
		t.Errorf("访问日志泄露查询串：%s", logBuf.String())
	}
}

// SSE 中继依赖 http.Flusher：中间件包装响应后类型断言必须仍然成立。
func TestWithMiddlewarePreservesFlusher(t *testing.T) {
	flushed := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("中间件包装后丢失 http.Flusher，SSE 无法实时下发")
			return
		}
		_, _ = io.WriteString(w, "data: ok\n\n")
		flusher.Flush()
		flushed = true
	})
	h := WithMiddleware(next, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))

	if !flushed {
		t.Fatal("处理器未拿到可 Flush 的 ResponseWriter")
	}
	if rec.Body.String() != "data: ok\n\n" {
		t.Errorf("流式正文 = %q", rec.Body.String())
	}
	if !rec.Flushed {
		t.Error("httptest recorder 未记录到 Flush")
	}
}

// ----------------------------- 前端入口与 404 -----------------------------

// MH-SPEC-10 §1.1 / MH-SPEC-08 §2.3：内嵌前端对 "/" 与客户端路由返回 SPA，
// 未注册 /v1 路径保持纯文本 404，未匹配 /api/* 返回 JSON not_found。
func TestIndexAndFallbacks(t *testing.T) {
	env := newTestEnv(t)
	h := env.root()

	rec := env.do(t, h, http.MethodGet, "/", requestOptions{})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d，期望 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q，期望 text/html", ct)
	}
	if !strings.Contains(rec.Body.String(), "ModelHarbor") {
		t.Errorf("前端入口缺少品牌名：%s", rec.Body.String())
	}

	// SPA 深链（直接刷新 /upstream）也必须拿到前端入口，而不是 404。
	rec = env.do(t, h, http.MethodGet, "/upstream", requestOptions{})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /upstream = %d，期望 200（SPA fallback）", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("SPA 路由 Content-Type = %q，期望 text/html", ct)
	}

	rec = env.do(t, h, http.MethodGet, "/v1/unknown", requestOptions{})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/unknown = %d，期望 404", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("未注册 /v1 路径 Content-Type = %q，期望 text/plain", ct)
	}

	rec = env.do(t, h, http.MethodGet, "/api/v1/unknown", requestOptions{})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/unknown = %d，期望 404", rec.Code)
	}
	if code := errorCode(t, rec); code != "not_found" {
		t.Errorf("错误码 = %q，期望 not_found", code)
	}
}

func TestAdminFallback(t *testing.T) {
	env := newTestEnv(t)
	h := env.root()

	rec := env.do(t, h, http.MethodGet, "/api/v1/admin/nope", requestOptions{auth: true})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知管理端点 = %d，期望 404", rec.Code)
	}
	if code := errorCode(t, rec); code != "not_found" {
		t.Errorf("错误码 = %q，期望 not_found", code)
	}

	rec = env.do(t, h, http.MethodPost, "/api/v1/admin/status", requestOptions{auth: true})
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /status = %d，期望 405", rec.Code)
	}
	if code := errorCode(t, rec); code != "method_not_allowed" {
		t.Errorf("错误码 = %q，期望 method_not_allowed", code)
	}
	if allow := rec.Header().Get("Allow"); allow != "GET" {
		t.Errorf("Allow = %q，期望 GET", allow)
	}
}
