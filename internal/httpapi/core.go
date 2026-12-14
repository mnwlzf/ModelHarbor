// Package httpapi 提供管理面与网关面的 HTTP 入口。
//
// 本文件（core.go）只放与业务无关的核心：管理鉴权、请求 ID、panic 恢复、安全头、
// 访问日志、健康检查，以及状态 / 全局设置 / 后台任务三个管理端点。
// 各业务域的处理器放在 internal/httpapi/xxxapi 子包，由 cmd/harbormaster 显式挂载。
//
// 需求编号：MH-SPEC-09 NFR-SEC-005/010/012、NFR-OBS-001/005；
// MH-SPEC-10 §1.1（鉴权与错误信封）、§3.1（状态与设置）。
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// 服务标识与端点常量（MH-SPEC-10 §1.1）。
const (
	ServiceName     = "modelharbor"
	HeaderRequestID = "x-request-id"
	adminPrefix     = "/api/v1/admin/"
)

// Core 汇总核心处理器共享的依赖。各业务域处理器也接收同一份依赖，避免全局变量。
type Core struct {
	Config     config.Config
	Store      *persistence.Store
	Vault      *secure.Vault
	Clock      *bizclock.Clock
	Logger     *slog.Logger
	AdminToken string
	Version    string
	StartedAt  time.Time
}

// NewCore 构造核心处理器集合；AdminToken 只用于 AdminAuth，绝不写日志（NFR-SEC-003）。
func NewCore(cfg config.Config, store *persistence.Store, vault *secure.Vault, clock *bizclock.Clock, logger *slog.Logger, adminToken, version string) *Core {
	if clock == nil {
		clock = bizclock.New(cfg.Location)
	}
	return &Core{
		Config:     cfg,
		Store:      store,
		Vault:      vault,
		Clock:      clock,
		Logger:     logger,
		AdminToken: adminToken,
		Version:    version,
		StartedAt:  time.Now().UTC(),
	}
}

// Mount 在管理面子 mux 上注册核心端点。路径写全（/api/v1/admin/...），
// 便于 cmd/harbormaster 用 AdminAuth 包住整个子 mux 后挂到 /api/v1/admin/ 前缀。
func (c *Core) Mount(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/admin/status", c.handleStatus)
	mux.HandleFunc("GET /api/v1/admin/settings/gateway", c.handleGetGatewaySettings)
	mux.HandleFunc("PUT /api/v1/admin/settings/gateway", c.handlePutGatewaySettings)
	mux.HandleFunc("GET /api/v1/admin/scheduler", c.handleScheduler)
	// 未匹配的管理端点按 MH-SPEC-10 §1.1 返回 JSON not_found；已知路径的错误方法返回 405。
	mux.HandleFunc("/api/v1/admin/", c.handleAdminFallback)
}

// ----------------------------- /healthz -----------------------------

// HealthHandler 实现 MH-SPEC-10 §3.1：健康检查不要求鉴权；DB 不可用返回 503。
func (c *Core) HealthHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "不支持的请求方法")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if !c.databaseReady(ctx) {
			httpx.WriteError(w, http.StatusServiceUnavailable, domain.CodeDatabaseUnavailable, "数据库不可用")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// databaseReady 用 Ping 判定存储可用性；不接受"能打开连接就算健康"的降级判断。
func (c *Core) databaseReady(ctx context.Context) bool {
	if c.Store == nil {
		return false
	}
	return c.Store.Ping(ctx) == nil
}

// ----------------------------- /api/v1/admin/status -----------------------------

type statusCapabilities struct {
	Gateway bool `json:"gateway"`
	Workers bool `json:"workers"`
}

type statusResponse struct {
	Name         string             `json:"name"`
	Version      string             `json:"version"`
	Database     string             `json:"database"`
	Capabilities statusCapabilities `json:"capabilities"`
	TimeZone     string             `json:"timeZone"`
}

func (c *Core) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	database := "unavailable"
	if c.databaseReady(ctx) {
		database = "ready"
	}
	httpx.WriteJSON(w, http.StatusOK, statusResponse{
		Name:     ServiceName,
		Version:  c.Version,
		Database: database,
		Capabilities: statusCapabilities{
			Gateway: true,
			// NFR-OPS-001 MODELHARBOR_DISABLE_WORKERS 关闭 5 个后台循环；能力开关如实反映配置。
			Workers: !c.Config.DisableWorkers,
		},
		TimeZone: c.Config.BusinessZone,
	})
}

// ----------------------------- /api/v1/admin/settings/gateway -----------------------------

// gatewaySettingsInput 用指针区分"未提供"与"显式置为默认值"。
// MH-SPEC-10 §3.1 的文档字段名是 capabilitySoftTtl，而 domain.GatewaySettings 的 JSON tag
// 是 capabilitySoftTtlSeconds；两种写法都接受，避免字段名不一致时把合法请求判成 400。
type gatewaySettingsInput struct {
	GatePolicy             *string `json:"gatePolicy"`
	CapabilitySoftTTL      *int    `json:"capabilitySoftTtlSeconds"`
	CapabilitySoftTTLShort *int    `json:"capabilitySoftTtl"`
}

const (
	gatePolicyStrict   = "strict"
	gatePolicyBalanced = "balanced"
	softTTLMinSeconds  = 60
	softTTLMaxSeconds  = 86400
)

func (c *Core) handleGetGatewaySettings(w http.ResponseWriter, r *http.Request) {
	if c.Store == nil {
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "存储未初始化")
		return
	}
	settings, err := c.Store.GetGatewaySettings(r.Context())
	if err != nil {
		if c.Logger != nil {
			c.Logger.Error("management.settings_read_failed", "error_class", observability.ErrorClass(err))
		}
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取全局设置失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, settings)
}

// FR-UI-020 全局设置可写项只有 gatePolicy 与 capabilitySoftTtl；非法值必须明确拒绝。
func (c *Core) handlePutGatewaySettings(w http.ResponseWriter, r *http.Request) {
	if c.Store == nil {
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "存储未初始化")
		return
	}
	var in gatewaySettingsInput
	if err := httpx.Decode(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "请求体非法："+err.Error())
		return
	}
	if in.GatePolicy == nil && in.CapabilitySoftTTL == nil && in.CapabilitySoftTTLShort == nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "没有可更新的字段")
		return
	}
	softTTL := in.CapabilitySoftTTL
	if softTTL == nil {
		softTTL = in.CapabilitySoftTTLShort
	} else if in.CapabilitySoftTTLShort != nil && *in.CapabilitySoftTTLShort != *softTTL {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidJSON,
			"capabilitySoftTtl 与 capabilitySoftTtlSeconds 不能给出不同值")
		return
	}

	current, err := c.Store.GetGatewaySettings(r.Context())
	if err != nil {
		if c.Logger != nil {
			c.Logger.Error("management.settings_read_failed", "error_class", observability.ErrorClass(err))
		}
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取全局设置失败")
		return
	}

	if in.GatePolicy != nil {
		policy := strings.TrimSpace(*in.GatePolicy)
		switch policy {
		case "", gatePolicyBalanced:
			// 空值恢复默认 balanced（MH-SPEC-08 FR-UI-020）。
			current.GatePolicy = gatePolicyBalanced
		case gatePolicyStrict:
			current.GatePolicy = gatePolicyStrict
		default:
			httpx.WriteError(w, http.StatusBadRequest, "invalid_gate_policy", "gatePolicy 只能是 balanced 或 strict")
			return
		}
	}
	if softTTL != nil {
		ttl := *softTTL
		if ttl < softTTLMinSeconds || ttl > softTTLMaxSeconds {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_soft_ttl", "capabilitySoftTtl 必须在 60–86400 秒之间")
			return
		}
		current.CapabilitySoftTTL = ttl
	}

	if err := c.Store.PutGatewaySettings(r.Context(), current); err != nil {
		if c.Logger != nil {
			c.Logger.Error("management.settings_write_failed", "error_class", observability.ErrorClass(err))
		}
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "保存全局设置失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, current)
}

// ----------------------------- /api/v1/admin/scheduler -----------------------------

// schedulerTaskNames 是 5 个后台循环的固定顺序（NFR-OBS-005、MH-SPEC-08 §4）。
var schedulerTaskNames = []string{"probe", "first", "management", "billing", "observability"}

type schedulerTask struct {
	Name           string     `json:"name"`
	State          string     `json:"state"`
	Available      bool       `json:"available"`
	Runs           int64      `json:"runs"`
	LastRunAt      *time.Time `json:"lastRunAt"`
	LastDurationMS int64      `json:"lastDurationMs"`
	LastError      string     `json:"lastError"`
	NextRunAt      *time.Time `json:"nextRunAt"`
	Note           string     `json:"note"`
}

type schedulerResponse struct {
	Tasks          []schedulerTask `json:"tasks"`
	WorkersEnabled bool            `json:"workersEnabled"`
	Note           string          `json:"note"`
}

// NFR-OBS-005 M0 只返回静态任务清单：不伪造 runs/lastRunAt，用 available=false 明说
// "没有运行时数据"，避免管理台把 0 次执行当成故障（MH-SPEC-08 §4 的同一提醒）。
func (c *Core) handleScheduler(w http.ResponseWriter, r *http.Request) {
	tasks := make([]schedulerTask, 0, len(schedulerTaskNames))
	for _, name := range schedulerTaskNames {
		tasks = append(tasks, schedulerTask{
			Name:      name,
			State:     "idle",
			Available: false,
			Runs:      0,
			LastError: "",
			Note:      "M0 未接入运行时指标，runs=0 不代表故障",
		})
	}
	httpx.WriteJSON(w, http.StatusOK, schedulerResponse{
		Tasks:          tasks,
		WorkersEnabled: !c.Config.DisableWorkers,
		Note:           "M0 仅返回静态任务清单；available=false 表示执行状态不可用，未伪造运行数据",
	})
}

// handleAdminFallback 统一管理面未匹配路径：未知端点 404 not_found，
// 已知端点但方法不对 405 method_not_allowed（MH-SPEC-10 §1.2）。
func (c *Core) handleAdminFallback(w http.ResponseWriter, r *http.Request) {
	methods, known := adminPathMethods[strings.TrimPrefix(r.URL.Path, adminPrefix)]
	if known {
		w.Header().Set("Allow", methods)
		httpx.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "不支持的请求方法")
		return
	}
	httpx.WriteError(w, http.StatusNotFound, domain.CodeNotFound, "接口不存在")
}

var adminPathMethods = map[string]string{
	"status":           "GET",
	"settings/gateway": "GET, PUT",
	"scheduler":        "GET",
}

// ----------------------------- 静态占位与 404 -----------------------------

// indexHTML 是 M0 的极简占位页：不内嵌前端资源，管理台在 M1 由 React 交付（FR-UI-001）。
const indexHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>ModelHarbor</title>
</head>
<body>
<h1>ModelHarbor</h1>
<p>管理控制台尚未构建；M0 阶段请直接使用 <code>/api/v1/admin/*</code> 管理 API 与 <code>/healthz</code> 健康检查。</p>
</body>
</html>
`

// IndexHandler 处理 "/" 占位页与未注册路径：
// 未注册的非 /api 路径返回 Go 原生纯文本 404，未匹配的 /api/* 返回 JSON not_found（MH-SPEC-10 §1.1）。
func (c *Core) IndexHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				httpx.WriteError(w, http.StatusNotFound, domain.CodeNotFound, "接口不存在")
				return
			}
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "不支持的请求方法")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.WriteString(w, indexHTML)
	}
}

// ----------------------------- 中间件 -----------------------------

type adminContextKey struct{}

func withAdmin(r *http.Request, ok bool) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), adminContextKey{}, ok))
}

// IsAdmin 读取 AdminAuth 写入的鉴权结果；管理处理器可直接依赖（挂载点已强制鉴权）。
func IsAdmin(r *http.Request) bool {
	ok, _ := r.Context().Value(adminContextKey{}).(bool)
	return ok
}

// AdminAuth 实现 MH-SPEC-10 §1.1：管理面只接受 `Authorization: Bearer <管理员令牌>`；
// 令牌比较用常量时间（NFR-SEC-001/003），失败一律 401 且不缓存（NFR-SEC-005）。
func AdminAuth(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, credential, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
		credential = strings.TrimSpace(credential)
		if !ok || !strings.EqualFold(scheme, "Bearer") || credential == "" ||
			token == "" || !secure.ConstantTimeEqual(credential, token) {
			httpx.WriteError(w, http.StatusUnauthorized, domain.CodeUnauthorized, "管理员令牌缺失或无效")
			return
		}
		next.ServeHTTP(w, withAdmin(r, true))
	})
}

// RequestID 为每个请求生成 16 字节随机 hex 的 x-request-id（FR-RT-031）：
// 总是忽略调用方传入的同名头，避免日志与请求详情被伪造 ID 污染。
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		w.Header().Set(HeaderRequestID, id)
		next.ServeHTTP(w, httpx.WithRequestID(r, id))
	})
}

func newRequestID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// ID 生成失败时不阻塞请求：退化为时间戳（FR-RT-031 允许"早期失败不保证有 ID"）。
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf[:])
}

// Recover 把 panic 转成 500 internal_error，只记录本地栈（NFR-SEC-012）：
// 事件 http.request_panic 带 request_id 与不含查询串的路径，绝不回传堆栈。
func Recover(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			// net/http 用 ErrAbortHandler 主动中止连接，必须继续向上抛。
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			if logger != nil {
				logger.Error(observability.EventHTTPRequestPanic,
					"request_id", httpx.RequestID(r),
					"method", r.Method,
					"path", observability.RedactPath(r.URL.Path),
					"panic", fmt.Sprintf("%T", rec),
					"stack", string(debug.Stack()),
				)
			}
			httpx.WriteError(w, http.StatusInternalServerError, domain.CodeInternalError, "服务内部错误")
		}()
		next.ServeHTTP(w, r)
	})
}

// SecurityHeaders 统一安全响应头：nosniff；管理面一律 no-store（NFR-SEC-005）。
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, adminPrefix) {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// statusWriter 记录响应状态与字节数，供访问日志使用；Unwrap 让 ResponseController
// 继续支持 Flush（SSE 中继依赖）。
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush 让包装后的 ResponseWriter 仍是 http.Flusher：SSE 中继按块 flush，
// 若这里漏掉，网关会拿到"不是 Flusher"的 writer 而无法实时下发。
func (w *statusWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// accessLog 输出事件 http.request：方法、脱敏路径、状态、耗时、字节、request_id。
// 不记录查询串、请求头、请求正文与客户端地址（NFR-SEC-010）。
func accessLog(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		if logger != nil {
			logger.Info(observability.EventHTTPRequest,
				"request_id", httpx.RequestID(r),
				"method", r.Method,
				"path", observability.RedactPath(r.URL.Path),
				"status", sw.status,
				"durationMs", observability.DurationMS(time.Since(start)),
				"bytes", sw.bytes,
			)
		}
	})
}

// WithMiddleware 按 RequestID → Recover → SecurityHeaders → 访问日志 组装全站中间件。
func WithMiddleware(next http.Handler, logger *slog.Logger) http.Handler {
	return RequestID(Recover(logger, SecurityHeaders(accessLog(logger, next))))
}
