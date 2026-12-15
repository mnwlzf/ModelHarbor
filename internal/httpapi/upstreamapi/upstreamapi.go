// Package upstreamapi 提供上游接入的管理面 HTTP 接口：站点 / 账号 / 上游 Key /
// 模型目录 / 计费与并发设置 / 同步。全部挂在 `/api/v1/admin`，鉴权由外层 AdminAuth 负责
// （本包不校验管理员令牌）。
//
// 需求编号：MH-SPEC-02 §3.1–§3.5、MH-SPEC-10 §3.2；错误码见 MH-SPEC-10 §5。
package upstreamapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
	"modelharbor/internal/upstreamsync"
)

const (
	// prefix 是管理面前缀（MH-SPEC-10 §1.1）。
	prefix = "/api/v1/admin"

	// maxRequestBodyBytes 是管理面请求体上限。
	maxRequestBodyBytes = 1 << 20

	// maxNameRunes 是站点/账号/Key 名称长度上限。
	maxNameRunes = 200

	// maxCredentialBytes 是凭证长度上限，防止误贴大段内容。
	maxCredentialBytes = 8192
)

// 规格已登记但 domain 包未提供常量的错误码（docs/10 §5）。
const (
	codeInvalidSiteOptions   = "invalid_site_options"
	codeInvalidAccountToken  = "invalid_account_token"
	codeInvalidAccount       = "invalid_account"
	codeTokenInUse           = "token_in_use"
	codeAccountTokenDisabled = "account_token_disabled"
	// codeNotImplemented 未登记在 docs/10 §5，属 M0 差距（FR-UP-009 会话校验未实现）。
	codeNotImplemented = "not_implemented"
)

// Deps 是管理面处理器依赖；Adapter/Sync/Vault 在对应端点缺省时返回明确错误，
// 不伪造成功。
//
// M4 Wave C：Auth 与 Management 分别是管理会话托管与管理快照同步/计费核验服务
// （docs/plan-m4.md §6/§7）。两者应共享同一个 *managementauth.Manager 实例，
// 以保证会话续期与快照同步的每账号互斥（app.Build 已按此接线）；缺省时 Mount 会
// 用同一 Store 构造默认实例，避免旧测试/嵌入场景直接 panic。
type Deps struct {
	Store      *persistence.Store
	Vault      *secure.Vault
	Clock      *bizclock.Clock
	Adapter    platform.Adapter
	Sync       *upstreamsync.Service
	Auth       *managementauth.Manager
	Management *upstreamsync.ManagementService
	Logger     *slog.Logger
}

// Mount 把上游接入相关端点注册到 mux。
func Mount(mux *http.ServeMux, d Deps) {
	h := &handler{deps: d}
	if h.deps.Logger == nil {
		h.deps.Logger = slog.Default()
	}
	// 默认构造：Auth 与 Management 共享同一实例，保证 Auto/手动同步串行。
	if h.deps.Auth == nil && h.deps.Store != nil {
		h.deps.Auth = managementauth.New(h.deps.Store, h.deps.Clock, h.deps.Logger)
	}
	if h.deps.Management == nil && h.deps.Store != nil {
		var discover func(context.Context, int64) ([]domain.TokenModel, error)
		if h.deps.Sync != nil {
			discover = h.deps.Sync.DiscoverToken
		}
		h.deps.Management = upstreamsync.NewManagementService(
			h.deps.Store, h.deps.Clock, h.deps.Auth, h.deps.Logger, nil, discover)
	}

	// 站点（FR-UP-001~005）
	mux.HandleFunc("GET "+prefix+"/sites", h.listSites)
	mux.HandleFunc("POST "+prefix+"/sites", h.createSite)
	mux.HandleFunc("POST "+prefix+"/sites/detect", h.detectPlatform)
	mux.HandleFunc("PUT "+prefix+"/sites/{id}", h.updateSite)
	mux.HandleFunc("PATCH "+prefix+"/sites/{id}", h.patchSite)
	mux.HandleFunc("DELETE "+prefix+"/sites/{id}", h.deleteSite)

	// 账号（FR-UP-009~012/021~025）
	mux.HandleFunc("GET "+prefix+"/sites/{id}/accounts", h.listAccounts)
	mux.HandleFunc("POST "+prefix+"/sites/{id}/accounts", h.createAccount)
	mux.HandleFunc("POST "+prefix+"/sites/{id}/accounts/verify", h.verifyAccount)
	mux.HandleFunc("POST "+prefix+"/sites/{id}/accounts/connect", h.connectAccount)
	mux.HandleFunc("GET "+prefix+"/accounts/{id}", h.getAccount)
	mux.HandleFunc("PUT "+prefix+"/accounts/{id}", h.updateAccount)
	mux.HandleFunc("PATCH "+prefix+"/accounts/{id}", h.patchAccount)
	mux.HandleFunc("DELETE "+prefix+"/accounts/{id}", h.deleteAccount)
	mux.HandleFunc("GET "+prefix+"/accounts/{id}/session", h.getAccountSession)
	mux.HandleFunc("PUT "+prefix+"/accounts/{id}/session", h.putAccountSession)
	mux.HandleFunc("POST "+prefix+"/accounts/{id}/session/refresh", h.refreshAccountSession)
	mux.HandleFunc("GET "+prefix+"/accounts/{id}/management", h.getAccountManagement)
	mux.HandleFunc("PUT "+prefix+"/accounts/{id}/management", h.putAccountManagement)
	mux.HandleFunc("PUT "+prefix+"/accounts/{id}/credential", h.putAccountCredential)

	// 上游 Key（FR-UP-026/027/042）
	mux.HandleFunc("GET "+prefix+"/accounts/{id}/tokens", h.listTokens)
	mux.HandleFunc("POST "+prefix+"/accounts/{id}/tokens", h.createToken)
	mux.HandleFunc("GET "+prefix+"/accounts/{id}/key-groups", h.accountKeyGroups)
	mux.HandleFunc("POST "+prefix+"/accounts/{id}/keys/bulk", h.bulkCreateKeys)
	mux.HandleFunc("GET "+prefix+"/tokens/{id}", h.getToken)
	mux.HandleFunc("PUT "+prefix+"/tokens/{id}", h.updateToken)
	mux.HandleFunc("PATCH "+prefix+"/tokens/{id}", h.patchToken)
	mux.HandleFunc("DELETE "+prefix+"/tokens/{id}", h.deleteToken)
	mux.HandleFunc("GET "+prefix+"/tokens/{id}/secret", h.tokenSecret)

	// 模型目录与探测目标（FR-UP-028/029/030）
	mux.HandleFunc("GET "+prefix+"/tokens/{id}/models", h.listTokenModels)
	mux.HandleFunc("POST "+prefix+"/tokens/{id}/models", h.refreshTokenModels)
	mux.HandleFunc("PATCH "+prefix+"/tokens/{id}/models", h.patchTokenModels)
	mux.HandleFunc("GET "+prefix+"/tokens/{id}/probe-targets", h.probeTargets)

	// 计费与并发（FR-UP-031/032）
	mux.HandleFunc("GET "+prefix+"/tokens/{id}/gateway", h.getTokenGateway)
	mux.HandleFunc("PUT "+prefix+"/tokens/{id}/gateway", h.putTokenGateway)
	mux.HandleFunc("POST "+prefix+"/tokens/{id}/inspect-billing", h.inspectTokenBilling)

	// 手动同步（FR-UP-020）
	mux.HandleFunc("POST "+prefix+"/accounts/{id}/sync", h.syncAccount)
	mux.HandleFunc("POST "+prefix+"/sites/{id}/sync", h.syncSite)
	mux.HandleFunc("POST "+prefix+"/sync", h.syncAll)
	mux.HandleFunc("GET "+prefix+"/sync-jobs", h.syncJobs)
}

type handler struct {
	deps Deps
}

// ----------------------------- 公共辅助 -----------------------------

func (h *handler) noStore(w http.ResponseWriter) { httpx.NoStore(w) }

func (h *handler) logger() *slog.Logger {
	if h.deps.Logger != nil {
		return h.deps.Logger
	}
	return slog.Default()
}

func (h *handler) now() time.Time {
	if h.deps.Clock != nil {
		return h.deps.Clock.Now()
	}
	return time.Now().UTC()
}

// readJSON 严格解码管理面请求体（未知字段 → 400 invalid_json，MH-SPEC-10 §7）。
func (h *handler) readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := httpx.Decode(w, r, dst, maxRequestBodyBytes); err != nil {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidJSON, "请求体非法")
		return false
	}
	return true
}

func (h *handler) pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidID, "路径 ID 非法")
		return 0, false
	}
	return id, true
}

func (h *handler) fail(w http.ResponseWriter, status int, code, message string) {
	httpx.WriteError(w, status, code, message)
}

// validationError 把 domain.ValidationError 写成 400；其它错误按存储错误处理。
func (h *handler) validationError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	if errors.As(err, &validation) {
		h.fail(w, http.StatusBadRequest, validation.Code, validation.Message)
		return
	}
	h.storeError(w, err, domain.CodeNotFound)
}

// storeError 把仓储错误映射为稳定的管理面错误码（MH-SPEC-10 §5）。
func (h *handler) storeError(w http.ResponseWriter, err error, notFoundCode string) {
	switch {
	case errors.Is(err, persistence.ErrNotFound):
		h.fail(w, http.StatusNotFound, notFoundCode, "记录不存在")
	case errors.Is(err, persistence.ErrDuplicate):
		h.fail(w, http.StatusConflict, domain.CodeDuplicateRecord, "同归属下名称重复")
	case errors.Is(err, persistence.ErrVersionConflict):
		h.fail(w, http.StatusConflict, domain.CodeVersionConflict, "版本冲突")
	default:
		h.logger().Error("upstreamapi.storage_error", "errorCode", "storage_error")
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "存储操作失败")
	}
}

// bump 递增目录版本（NFR-PERF-003 写操作即失效）。目录读取有 TTL 兜底，
// 因此 bump 失败只记录，不把已成功的写操作回滚。
func (h *handler) bump(ctx context.Context) {
	if h.deps.Store == nil {
		return
	}
	if _, err := h.deps.Store.BumpCatalog(ctx); err != nil {
		h.logger().Error("upstreamapi.catalog_bump_failed", "errorCode", "storage_error")
	}
}

// normalizeName 校验并清理名称（站点/账号/Key 共用）。
func normalizeName(raw, code, label string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", domain.Invalid(code, "%s不能为空", label)
	}
	if len([]rune(name)) > maxNameRunes {
		return "", domain.Invalid(code, "%s不能超过 %d 个字符", label, maxNameRunes)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", domain.Invalid(code, "%s包含非法字符", label)
		}
	}
	return name, nil
}

// normalizeCredential 校验凭证：去空白、限长、禁止控制字符；返回空串表示未提供。
func normalizeCredential(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", nil
	}
	if len(value) > maxCredentialBytes {
		return "", domain.Invalid(domain.CodeInvalidCredential, "凭证长度超过上限")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return "", domain.Invalid(domain.CodeInvalidCredential, "凭证包含非法字符")
		}
	}
	return value, nil
}

func (h *handler) encryptCredential(w http.ResponseWriter, plain string) (string, bool) {
	if h.deps.Vault == nil {
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "凭证加密未配置")
		return "", false
	}
	cipher, err := h.deps.Vault.Encrypt(plain)
	if err != nil {
		h.logger().Error("upstreamapi.encrypt_failed", "errorCode", "internal_error")
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "凭证加密失败")
		return "", false
	}
	return cipher, true
}

// normalizePlatform 校验平台枚举（FR-UP-001：只允许 sub2api / new-api）。
func normalizePlatform(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case domain.PlatformSub2API:
		return domain.PlatformSub2API, nil
	case domain.PlatformNewAPI:
		return domain.PlatformNewAPI, nil
	default:
		return "", domain.Invalid(domain.CodeInvalidSite, "平台只支持 sub2api 或 new-api")
	}
}

// validateSiteOptions 校验站点高级配置（FR-UP-007：自定义头禁止鉴权类头）。
func validateSiteOptions(options domain.SiteOptions) error {
	for name, value := range options.CustomHeaders {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return domain.Invalid(codeInvalidSiteOptions, "自定义请求头名称不能为空")
		}
		if platform.IsAuthHeader(trimmed) {
			return domain.Invalid(codeInvalidSiteOptions, "自定义请求头不能覆盖鉴权头 %q", trimmed)
		}
		if strings.ContainsAny(trimmed, " \t\r\n:") || strings.ContainsAny(value, "\r\n") {
			return domain.Invalid(codeInvalidSiteOptions, "自定义请求头 %q 非法", trimmed)
		}
	}
	return nil
}

// auth 返回管理会话协调器；Mount 已注入默认实例，这里兜底避免 nil panic。
func (h *handler) auth() *managementauth.Manager {
	if h.deps.Auth == nil && h.deps.Store != nil {
		h.deps.Auth = managementauth.New(h.deps.Store, h.deps.Clock, h.logger())
	}
	return h.deps.Auth
}

// management 返回管理快照同步服务；Mount 已注入默认实例。
func (h *handler) management() *upstreamsync.ManagementService {
	if h.deps.Management == nil && h.deps.Store != nil {
		var discover func(context.Context, int64) ([]domain.TokenModel, error)
		if h.deps.Sync != nil {
			discover = h.deps.Sync.DiscoverToken
		}
		h.deps.Management = upstreamsync.NewManagementService(
			h.deps.Store, h.deps.Clock, h.auth(), h.logger(), nil, discover)
	}
	return h.deps.Management
}

// platformDetector 是 platform.Sub2API 的可选探测能力（Adapter 契约不包含探测）。
type platformDetector interface {
	Detect(ctx context.Context, baseURL string) platform.DetectResult
}

type platformDetectPlatformer interface {
	DetectPlatform(ctx context.Context, baseURL string) (string, error)
}
