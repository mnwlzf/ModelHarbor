// 上游 Key、模型目录、探测目标与计费设置端点：
// MH-SPEC-02 FR-UP-026~031、FR-UP-037；MH-SPEC-10 §3.2。
package upstreamapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/upstreamsync"
)

// ----------------------------- 上游 Key -----------------------------

func (h *handler) listTokens(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	accountID, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetAccount(r.Context(), accountID); err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	tokens, err := h.deps.Store.ListTokens(r.Context(), accountID)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tokens": tokens, "total": len(tokens)})
}

type createTokenRequest struct {
	Name       string `json:"name"`
	Credential string `json:"credential"`
	Enabled    *bool  `json:"enabled"`
	IsDefault  *bool  `json:"isDefault"`
}

// createToken 实现 FR-UP-026：上游 Key 名同账号唯一，密钥 AES-GCM 加密存储。
func (h *handler) createToken(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	accountID, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetAccount(r.Context(), accountID); err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	var req createTokenRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	name, err := normalizeName(req.Name, codeInvalidAccountToken, "上游 Key 名称")
	if err != nil {
		h.validationError(w, err)
		return
	}
	plain, err := normalizeCredential(req.Credential)
	if err != nil {
		h.validationError(w, err)
		return
	}
	if plain == "" {
		h.fail(w, http.StatusBadRequest, codeInvalidAccountToken, "上游 Key 密钥不能为空")
		return
	}
	cipher, ok := h.encryptCredential(w, plain)
	if !ok {
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	isDefault := false
	if req.IsDefault != nil {
		isDefault = *req.IsDefault
	}
	token, err := h.deps.Store.CreateToken(r.Context(), domain.UpstreamToken{
		AccountID: accountID, Name: name, Credential: cipher, Enabled: enabled, IsDefault: isDefault,
	})
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	h.bump(r.Context())
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"token": token})
}

type tokenUpdateRequest struct {
	// 只读字段：允许 GET 对象原样回传（MH-SPEC-10 §7），忽略即可。
	ID          int64      `json:"id,omitempty"`
	AccountID   int64      `json:"accountId,omitempty"`
	AccountName string     `json:"accountName,omitempty"`
	SiteID      int64      `json:"siteId,omitempty"`
	SiteName    string     `json:"siteName,omitempty"`
	Platform    string     `json:"platform,omitempty"`
	CreatedAt   *time.Time `json:"createdAt,omitempty"`
	IsDefault   *bool      `json:"isDefault,omitempty"` // 只读回传；M0 不支持改默认标记

	Name       *string `json:"name"`
	Credential *string `json:"credential"`
	Enabled    *bool   `json:"enabled"`
}

func (h *handler) updateToken(w http.ResponseWriter, r *http.Request) { h.saveToken(w, r, true) }

func (h *handler) patchToken(w http.ResponseWriter, r *http.Request) { h.saveToken(w, r, false) }

func (h *handler) saveToken(w http.ResponseWriter, r *http.Request, full bool) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	existing, err := h.deps.Store.GetToken(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	var req tokenUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	name := existing.Name
	if req.Name != nil {
		name, err = normalizeName(*req.Name, codeInvalidAccountToken, "上游 Key 名称")
		if err != nil {
			h.validationError(w, err)
			return
		}
	} else if full {
		h.fail(w, http.StatusBadRequest, codeInvalidAccountToken, "上游 Key 名称不能为空")
		return
	}
	cipher := existing.Credential
	if req.Credential != nil {
		plain, err := normalizeCredential(*req.Credential)
		if err != nil {
			h.validationError(w, err)
			return
		}
		if plain == "" {
			h.fail(w, http.StatusBadRequest, codeInvalidAccountToken, "上游 Key 密钥不能为空")
			return
		}
		if cipher, ok = h.encryptCredential(w, plain); !ok {
			return
		}
	}
	if err := h.deps.Store.UpdateToken(r.Context(), id, name, cipher); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	if req.Enabled != nil {
		if err := h.deps.Store.SetTokenEnabled(r.Context(), id, *req.Enabled); err != nil {
			h.storeError(w, err, domain.CodeTokenNotFound)
			return
		}
	}
	h.bump(r.Context())
	updated, err := h.deps.Store.GetToken(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"token": updated})
}

// deleteToken 实现 FR-UP-037 删除闸门：仍被路由渠道引用时 409 token_in_use。
func (h *handler) deleteToken(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetToken(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	channels, err := h.deps.Store.CountChannelsForToken(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	if channels > 0 {
		h.fail(w, http.StatusConflict, codeTokenInUse, "上游 Key 仍被路由引用")
		return
	}
	if err := h.deps.Store.DeleteToken(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	h.bump(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// tokenSecret 实现 FR-UP-027 的管理员明文核对（响应不缓存）。
func (h *handler) tokenSecret(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	token, err := h.deps.Store.GetToken(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	if h.deps.Vault == nil {
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "凭证解密未配置")
		return
	}
	plain, err := h.deps.Vault.Decrypt(token.Credential)
	if err != nil || strings.TrimSpace(plain) == "" {
		h.fail(w, http.StatusConflict, domain.CodeSecretUnavailable, "未保存可用的密钥副本")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"secret": plain})
}

// ----------------------------- 模型目录 -----------------------------

func (h *handler) listTokenModels(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetToken(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	models, err := h.deps.Store.ListTokenModels(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"models": models, "total": len(models)})
}

// refreshTokenModels 实现 FR-UP-028 的"刷新上游目录"；失败保留旧目录并返回 502。
func (h *handler) refreshTokenModels(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetToken(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	if h.deps.Sync == nil {
		h.fail(w, http.StatusNotImplemented, codeNotImplemented, "目录同步未配置")
		return
	}
	models, err := h.deps.Sync.DiscoverToken(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, upstreamsync.ErrModelsUnavailable):
			h.fail(w, http.StatusBadGateway, domain.CodeUpstreamModelsFailed, "读取上游模型目录失败，已保留旧目录")
		case errors.Is(err, upstreamsync.ErrNoCredential):
			h.fail(w, http.StatusConflict, codeAccountTokenDisabled, "上游 Key 缺少凭证")
		case errors.Is(err, persistence.ErrNotFound):
			h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "记录不存在")
		default:
			h.logger().Error("upstreamapi.models_refresh_failed", "tokenId", id, "errorCode", "storage_error")
			h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "目录刷新失败")
		}
		return
	}
	h.logger().Info("upstreamapi.models_refreshed", "tokenId", id, "models", len(models))
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"models": models, "total": len(models)})
}

type patchModelsRequest struct {
	// Names 是 M2/管理台口径；Models 兼容 MH-SPEC-02 FR-UP-028 的请求示例。
	Names   []string `json:"names"`
	Models  []string `json:"models"`
	Enabled *bool    `json:"enabled"`
}

// patchTokenModels 实现 FR-UP-029 的批量启停；手动禁用不会被目录刷新覆盖。
func (h *handler) patchTokenModels(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetToken(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	var req patchModelsRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	names := make([]string, 0, len(req.Names)+len(req.Models))
	seen := map[string]struct{}{}
	for _, name := range append(append([]string{}, req.Names...), req.Models...) {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			h.fail(w, http.StatusBadRequest, domain.CodeInvalidModels, "模型名不能为空")
			return
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		names = append(names, trimmed)
	}
	if len(names) == 0 {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidModels, "模型列表不能为空")
		return
	}
	if req.Enabled == nil {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidModels, "缺少 enabled")
		return
	}
	if err := h.deps.Store.SetTokenModelsEnabled(r.Context(), id, names, *req.Enabled); err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			h.fail(w, http.StatusBadRequest, domain.CodeInvalidModels, "模型不存在或未在目录中")
			return
		}
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	h.bump(r.Context())
	models, err := h.deps.Store.ListTokenModels(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"models": models, "total": len(models)})
}

type probeTarget struct {
	Model     string   `json:"model"`
	Protocols []string `json:"protocols"`
}

// probeTargets 实现 FR-UP-030：只列出"已启用且仍被上游列出"的模型与探测协议。
func (h *handler) probeTargets(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetToken(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	models, err := h.deps.Store.ListTokenModels(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	pool, err := h.deps.Store.GetPoolState(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	config := pool.Config.Normalize()
	protocols := config.Protocols
	if len(protocols) == 0 {
		protocols = domain.DefaultModelPoolConfig().Protocols
	}
	targets := make([]probeTarget, 0, len(models))
	for _, model := range models {
		if !model.Enabled || !model.Available {
			continue
		}
		targets = append(targets, probeTarget{Model: model.Name, Protocols: append([]string{}, protocols...)})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"protocols": protocols,
		"targets":   targets,
		"total":     len(targets),
	})
}

// ----------------------------- 计费与并发 -----------------------------

func (h *handler) getTokenGateway(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetToken(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	settings, err := h.deps.Store.GetTokenSettings(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, settings)
}

// putTokenGateway 实现 FR-UP-031：billingMode 枚举、并发/RPM/倍率非负。
func (h *handler) putTokenGateway(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetToken(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	var settings domain.TokenGatewaySettings
	if !h.readJSON(w, r, &settings) {
		return
	}
	if err := validateGatewaySettings(settings); err != nil {
		h.validationError(w, err)
		return
	}
	if err := h.deps.Store.PutTokenSettings(r.Context(), id, settings); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	h.bump(r.Context())
	httpx.WriteJSON(w, http.StatusOK, settings)
}

func validateGatewaySettings(settings domain.TokenGatewaySettings) error {
	switch settings.BillingMode {
	case domain.BillingBalance, domain.BillingSubscription, domain.BillingUnknown:
	default:
		return domain.Invalid(domain.CodeInvalidGatewaySettings,
			"billingMode 只允许 balance/subscription/unknown")
	}
	if settings.Concurrency < 0 {
		return domain.Invalid(domain.CodeInvalidGatewaySettings, "concurrency 不能为负数")
	}
	if settings.RPMLimit < 0 {
		return domain.Invalid(domain.CodeInvalidGatewaySettings, "rpmLimit 不能为负数")
	}
	if settings.ManualRate != nil && *settings.ManualRate < 0 {
		return domain.Invalid(domain.CodeInvalidGatewaySettings, "manualRate 不能为负数")
	}
	return nil
}
