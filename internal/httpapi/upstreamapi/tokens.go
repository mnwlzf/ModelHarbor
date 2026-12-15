// 上游 Key、模型目录、探测目标与计费设置端点：
// MH-SPEC-02 FR-UP-026~033、FR-UP-037；MH-SPEC-10 §3.2；docs/plan-m4.md §7。
package upstreamapi

import (
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/upstreamsync"
)

// ----------------------------- 上游 Key -----------------------------

// listTokens 返回账号下本地 Key，并从本地管理快照富化只读上游字段（不联网、不输出密钥）。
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
	state, hasState := h.accountSnapshot(r.Context(), accountID)
	tokens = enrichTokens(tokens, state, hasState)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tokens": tokens, "total": len(tokens)})
}

// getToken 返回单个本地 Key（含快照富化只读字段；e2e 回显 PUT 依赖它原样返回对象）。
func (h *handler) getToken(w http.ResponseWriter, r *http.Request) {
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
	state, hasState := h.accountSnapshot(r.Context(), token.AccountID)
	enriched := enrichTokens([]domain.UpstreamToken{token}, state, hasState)
	httpx.WriteJSON(w, http.StatusOK, enriched[0])
}

type createTokenRequest struct {
	Name       string `json:"name"`
	Credential string `json:"credential"`
	Enabled    *bool  `json:"enabled"`
	IsDefault  *bool  `json:"isDefault"`
}

// createToken 实现 FR-UP-026：上游 Key 名同账号唯一，密钥 AES-GCM 加密存储。
// 这是"本地贴密钥"入口：credential 为空 → 400 invalid_account_token（上游创建走 /keys/bulk）。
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

// tokenUpdateRequest 同时接受可写字段与 GET 对象回显的只读富化字段（MH-SPEC-10 §7）。
type tokenUpdateRequest struct {
	// 只读回显字段（忽略）。
	ID               int64      `json:"id,omitempty"`
	AccountID        int64      `json:"accountId,omitempty"`
	AccountName      string     `json:"accountName,omitempty"`
	SiteID           int64      `json:"siteId,omitempty"`
	SiteName         string     `json:"siteName,omitempty"`
	Platform         string     `json:"platform,omitempty"`
	CreatedAt        *time.Time `json:"createdAt,omitempty"`
	IsDefault        *bool      `json:"isDefault,omitempty"`
	UpstreamID       int64      `json:"upstreamId,omitempty"`
	UpstreamStatus   string     `json:"upstreamStatus,omitempty"`
	UpstreamExpires  string     `json:"upstreamExpiresAt,omitempty"`
	QuotaUsed        *float64   `json:"quotaUsed,omitempty"`
	GroupID          *int64     `json:"groupId,omitempty"`
	GroupName        string     `json:"groupName,omitempty"`
	GroupRate        *float64   `json:"groupRate,omitempty"`
	UpstreamSyncedAt string     `json:"upstreamSyncedAt,omitempty"`

	// 可写字段。
	Name       *string  `json:"name"`
	Credential *string  `json:"credential"`
	Enabled    *bool    `json:"enabled"`
	Quota      *float64 `json:"quota"`
	ExpiresAt  *string  `json:"expiresAt"`
}

func (h *handler) updateToken(w http.ResponseWriter, r *http.Request) { h.saveToken(w, r) }

func (h *handler) patchToken(w http.ResponseWriter, r *http.Request) { h.saveToken(w, r) }

// tokenLocalError 映射上游写回成功后的本地更新错误。
func (h *handler) tokenLocalError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.fail(w, http.StatusBadRequest, validation.Code, validation.Message)
	case errors.Is(err, persistence.ErrDuplicate):
		h.fail(w, http.StatusConflict, domain.CodeDuplicateRecord, "同账号下 Key 名称重复")
	case errors.Is(err, persistence.ErrNotFound):
		h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "账号 Key 不存在")
	default:
		h.storeError(w, err, domain.CodeTokenNotFound)
	}
}

// tokenNameTaken 报告同账号下是否已有另一个 Key 使用该名称（本地重名预检，避免上游已改名后本地失败）。
func (h *handler) tokenNameTaken(w http.ResponseWriter, r *http.Request, accountID, tokenID int64, name string) bool {
	tokens, err := h.deps.Store.ListTokens(r.Context(), accountID)
	if err != nil {
		return false
	}
	for _, token := range tokens {
		if token.ID != tokenID && token.Name == name {
			h.fail(w, http.StatusConflict, domain.CodeDuplicateRecord, "同账号下 Key 名称重复")
			return true
		}
	}
	return false
}

// saveToken 实现 PUT/PATCH /tokens/{id}（FR-UP-026/027/033；docs/plan-m4.md §7）：
//
//   - 只对"与当前值不同"的字段执行写回：回显 PUT/GUI 保存未改值不触发任何上游写；
//   - 已绑定（upstreamId>0 且 Sub2API 且有管理凭证）：先 VerifySub2APIKeyIdentity 再
//     UpdateSub2APIKey（只带变更字段：Name/Status/Quota/ExpiresAt）；成功后本地改名/启停，
//     并尽力刷新快照（失败不回滚，upstreamSynced 仍为 true）；
//   - 未绑定：改名/启停/密钥仅本地；quota/expiresAt 变更 → 409 upstream_sync_required；
//     已绑定 Key 改 credential → 400 invalid_token_edit；
//   - 仅改名且上游会话不可用（停用/需重认证/退避）→ 本地生效并 upstreamSynced=false。
func (h *handler) saveToken(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	existing, err := h.deps.Store.GetToken(ctx, id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	var req tokenUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}

	// 名称（可写）。
	name := existing.Name
	nameChanged := false
	if req.Name != nil {
		normalized, nameErr := normalizeName(*req.Name, domain.CodeInvalidTokenName, "上游 Key 名称")
		if nameErr != nil {
			h.validationError(w, nameErr)
			return
		}
		if normalized != existing.Name {
			name = normalized
			nameChanged = true
		}
	}

	// 启停（可写）。
	enabled := existing.Enabled
	enabledChanged := false
	if req.Enabled != nil && *req.Enabled != existing.Enabled {
		enabled = *req.Enabled
		enabledChanged = true
	}

	// 调用密钥（可写；仅未绑定 Key 允许）。
	credPlain := ""
	credProvided := false
	if req.Credential != nil {
		plain, credErr := normalizeCredential(*req.Credential)
		if credErr != nil {
			h.validationError(w, credErr)
			return
		}
		if plain == "" {
			h.fail(w, http.StatusBadRequest, codeInvalidAccountToken, "上游 Key 密钥不能为空")
			return
		}
		credPlain = plain
		credProvided = true
	}

	// 配额与到期（只存在于上游）。
	if req.Quota != nil && (math.IsNaN(*req.Quota) || math.IsInf(*req.Quota, 0) || *req.Quota < 0 || *req.Quota > 1e9) {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidTokenEdit, "quota 必须为 0–1000000000 的有限数值")
		return
	}
	var expiresAt *string
	if req.ExpiresAt != nil {
		value := strings.TrimSpace(*req.ExpiresAt)
		if value != "" {
			if _, parseErr := time.Parse(time.RFC3339, value); parseErr != nil {
				h.fail(w, http.StatusBadRequest, domain.CodeInvalidExpiry, "到期时间需为 RFC3339，留空表示不限")
				return
			}
		}
		expiresAt = &value
	}

	// 归属、绑定与快照（只读本地）。
	site, account, err := h.deps.Store.TokenOwner(ctx, id)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "账号 Key 不存在")
			return
		}
		h.logger().Error("upstreamapi.token_owner_failed", "errorCode", domain.CodeStorageError)
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "账号 Key 读取失败")
		return
	}
	upstreamID, err := h.deps.Store.TokenUpstreamID(ctx, id)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "账号 Key 不存在")
			return
		}
		h.logger().Error("upstreamapi.token_binding_failed", "errorCode", domain.CodeStorageError)
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "账号 Key 读取失败")
		return
	}
	bound := upstreamID > 0
	writable := bound && site.Platform == domain.PlatformSub2API && account.HasManagementCredential

	// 已绑定 Key 的密钥属于上游身份，不能只在本地改。
	if credProvided && bound {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidTokenEdit, "已绑定上游的 Key 不能本地修改密钥；请在上游管理中处理")
		return
	}

	state, hasState := h.accountSnapshot(ctx, account.ID)
	var snapshotKey *domain.ManagementKey
	if hasState && state.Snapshot != nil {
		snapshotKey = matchSnapshotKey(state.Snapshot, existing)
	}
	// 只把与当前值不同的字段视为变更（quota/expiresAt 以快照为当前值基准）。
	quotaChanged := req.Quota != nil && !(snapshotKey != nil && snapshotKey.Quota != nil && *snapshotKey.Quota == *req.Quota)
	expiresChanged := expiresAt != nil && !(snapshotKey != nil && expiryEqual(*expiresAt, snapshotKey.ExpiresAt))

	// 配额/到期只能写上游：不可写时拒绝，不静默丢弃。
	if (quotaChanged || expiresChanged) && !writable {
		h.fail(w, http.StatusConflict, domain.CodeUpstreamSyncRequired,
			"额度与到期时间只能同步到上游；该 Key 未绑定上游或未配置管理凭证，未做任何修改")
		return
	}

	// 未绑定（或上游不可写）：仅本地改名/启停/换密钥。
	if !writable {
		cipher := existing.Credential
		if credProvided {
			sealed, ok := h.encryptCredential(w, credPlain)
			if !ok {
				return
			}
			cipher = sealed
		}
		if credProvided || nameChanged {
			if err := h.deps.Store.UpdateToken(ctx, id, name, cipher); err != nil {
				h.tokenLocalError(w, err)
				return
			}
		}
		if enabledChanged {
			if err := h.deps.Store.SetTokenEnabled(ctx, id, enabled); err != nil {
				h.tokenLocalError(w, err)
				return
			}
		}
		h.bump(ctx)
		updated, err := h.deps.Store.GetToken(ctx, id)
		if err != nil {
			h.storeError(w, err, domain.CodeTokenNotFound)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"token": updated, "upstreamSynced": false})
		return
	}

	// 已绑定且可写上游：构造只含变更字段的补丁。
	// Store.UpdateTokenName 上限 180 字节：提前校验，避免上游已改名而本地失败。
	if nameChanged && len(name) > 180 {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidTokenName, "Key 名称不能超过 180 字节")
		return
	}
	if nameChanged && h.tokenNameTaken(w, r, account.ID, id, name) {
		return
	}
	var patch platform.KeyPatch
	if nameChanged {
		patch.Name = &name
	}
	if enabledChanged {
		status := "inactive"
		if enabled {
			status = "active"
		}
		patch.Status = &status
	}
	if quotaChanged {
		patch.Quota = req.Quota
	}
	if expiresChanged {
		patch.ExpiresAt = expiresAt
	}
	patchEmpty := patch.Name == nil && patch.Status == nil && patch.Quota == nil && patch.ExpiresAt == nil
	nameOnly := patch.Name != nil && patch.Status == nil && patch.Quota == nil && patch.ExpiresAt == nil

	synced := true
	if !patchEmpty {
		pushErr := h.pushTokenChange(ctx, id, account.ID, upstreamID, patch)
		if pushErr != nil {
			// 仅改名且上游会话不可用：本地名称是权威展示，允许本地生效并标记 upstreamSynced=false。
			if !(nameOnly && localRenameAllowed(pushErr)) {
				h.tokenWriteError(w, pushErr)
				return
			}
			synced = false
		}
	}
	// 上游已成功（或仅改名本地兜底）：同步本地列（quota/expiresAt 无本地列）。
	if nameChanged {
		if err := h.deps.Store.UpdateTokenName(ctx, id, name); err != nil {
			h.tokenLocalError(w, err)
			return
		}
	}
	if enabledChanged {
		if err := h.deps.Store.SetTokenEnabled(ctx, id, enabled); err != nil {
			h.tokenLocalError(w, err)
			return
		}
	}
	// 写回成功后尽力刷新快照（失败不回滚上游已生效的写入；GAP-M4-08）。
	if !patchEmpty && synced {
		h.refreshAccountSnapshot(ctx, account.ID)
	}
	h.bump(ctx)
	updated, err := h.deps.Store.GetToken(ctx, id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"token": updated, "upstreamSynced": synced})
}

// deleteToken 实现 FR-UP-027/037 删除闸门：
//   - 仍被路由渠道引用 → 409 token_in_use（先检查，不触发任何上游写）；
//   - 已绑定（Sub2API 且有管理凭证）：写前校验身份后删除上游 Key；上游 404/409（ErrKeyGone）
//     视为已删除；其它错误不删本地，返回映射后的错误；
//   - 未绑定（或上游不可写）：直接删本地；
//   - 成功后删本地并 bump；保持 204。
func (h *handler) deleteToken(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if _, err := h.deps.Store.GetToken(ctx, id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	routed, err := h.deps.Store.TokenRouted(ctx, id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	if routed {
		h.fail(w, http.StatusConflict, codeTokenInUse, "上游 Key 仍被路由引用")
		return
	}
	site, account, err := h.deps.Store.TokenOwner(ctx, id)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "账号 Key 不存在")
			return
		}
		h.logger().Error("upstreamapi.token_owner_failed", "errorCode", domain.CodeStorageError)
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "账号 Key 读取失败")
		return
	}
	upstreamID, err := h.deps.Store.TokenUpstreamID(ctx, id)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			h.fail(w, http.StatusNotFound, domain.CodeTokenNotFound, "账号 Key 不存在")
			return
		}
		h.logger().Error("upstreamapi.token_binding_failed", "errorCode", domain.CodeStorageError)
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "账号 Key 读取失败")
		return
	}
	writable := upstreamID > 0 && site.Platform == domain.PlatformSub2API && account.HasManagementCredential
	if writable {
		delErr := h.pushTokenDelete(ctx, id, account.ID, upstreamID)
		if delErr != nil && !errors.Is(delErr, platform.ErrKeyGone) {
			// 上游没删掉（或身份校验失败）：不删本地，让操作员修复后重试。
			h.tokenWriteError(w, delErr)
			return
		}
	}
	if err := h.deps.Store.DeleteToken(ctx, id); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	h.bump(ctx)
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

// gatewaySettingsResponse 是网关计费设置的读取/写回响应：
// 既有 TokenGatewaySettings 字段 + 只读计算字段 windowRate/windowRateSource（FR-DK-023）。
// 全无证据时 windowRate=null、windowRateSource="unknown"（与 /key-sources 的 catalog 口径一致）。
type gatewaySettingsResponse struct {
	domain.TokenGatewaySettings
	WindowRateValue  *float64 `json:"windowRate"`       // nil → JSON null（未知不是 0）
	WindowRateSource string   `json:"windowRateSource"` // log / manual / snapshot / effective / unknown
}

// gatewaySettingsResponse 计算倍率窗口展示值（与路由/目录共用 domain.WindowRate 顺序）。
func newGatewaySettingsResponse(settings domain.TokenGatewaySettings, now time.Time) gatewaySettingsResponse {
	rate, source := settings.WindowRate(now)
	if source == "" {
		source = "unknown"
	}
	return gatewaySettingsResponse{
		TokenGatewaySettings: settings,
		WindowRateValue:      rate,
		WindowRateSource:     source,
	}
}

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
	httpx.WriteJSON(w, http.StatusOK, newGatewaySettingsResponse(settings, h.now()))
}

// gatewayUpdateRequest 是 PUT /tokens/{id}/gateway 的请求体：
// 只接受人工可写字段（billingMode/billingValidUntil/concurrency/rpmLimit/manualRate）；
// 快照/核验字段（billingSource/groupId/groupRate/effectiveRate/snapshotRate）与只读字段
// （logRate*/windowRate*/maxAccountInflight）在回显 PUT 时被接受但忽略——以当前设置为底保留。
type gatewayUpdateRequest struct {
	BillingMode       *string    `json:"billingMode"`
	BillingValidUntil *time.Time `json:"billingValidUntil"`
	Concurrency       *int       `json:"concurrency"`
	RPMLimit          *int       `json:"rpmLimit"`
	ManualRate        *float64   `json:"manualRate"`

	// 只读回显字段（忽略）。
	BillingSource      *string  `json:"billingSource"`
	GroupID            *string  `json:"groupId"`
	GroupRate          *float64 `json:"groupRate"`
	EffectiveRate      *float64 `json:"effectiveRate"`
	SnapshotRate       *float64 `json:"snapshotRate"`
	LogRate            *float64 `json:"logRate"`
	LogRateAt          *string  `json:"logRateAt"`
	LogRateMatchedAt   *string  `json:"logRateMatchedAt"`
	MaxAccountInflight *int     `json:"maxAccountInflight"`
	WindowRate         *float64 `json:"windowRate"`
	WindowRateSource   *string  `json:"windowRateSource"`
}

// putTokenGateway 实现 FR-UP-031 的人工计费设置：
//   - 保留既有校验（billingMode 枚举、concurrency/rpmLimit/manualRate 非负）；
//   - 以当前设置为底，强制 billingSource=manual；保留快照/核验字段与瞬时 logRate*；
//   - 写回后返回与 GET 相同形状（含 windowRate/windowRateSource）。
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
	var req gatewayUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	current, err := h.deps.Store.GetTokenSettings(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	// 以当前设置为底：快照/核验字段不被手工表单清空；人工字段按请求覆盖（缺省即清空）。
	next := current
	next.BillingSource = domain.BillingSourceManual
	next.LogRate, next.LogRateAt, next.LogRateMatchedAt = nil, "", "" // 瞬时字段不落库
	if req.BillingMode != nil {
		next.BillingMode = strings.TrimSpace(*req.BillingMode)
	} else {
		next.BillingMode = ""
	}
	next.BillingValidUntil = nil
	if req.BillingValidUntil != nil {
		validUntil := *req.BillingValidUntil
		next.BillingValidUntil = &validUntil
	}
	next.Concurrency = 0
	if req.Concurrency != nil {
		next.Concurrency = *req.Concurrency
	}
	next.RPMLimit = 0
	if req.RPMLimit != nil {
		next.RPMLimit = *req.RPMLimit
	}
	next.ManualRate = nil
	if req.ManualRate != nil {
		rate := *req.ManualRate
		if math.IsNaN(rate) || math.IsInf(rate, 0) {
			h.fail(w, http.StatusBadRequest, domain.CodeInvalidGatewaySettings, "manualRate 必须为有限数值")
			return
		}
		next.ManualRate = &rate
	}
	if err := validateGatewaySettings(next); err != nil {
		h.validationError(w, err)
		return
	}
	if err := h.deps.Store.PutTokenSettings(r.Context(), id, next); err != nil {
		h.storeError(w, err, domain.CodeTokenNotFound)
		return
	}
	h.bump(r.Context())
	saved, err := h.deps.Store.GetTokenSettings(r.Context(), id)
	if err != nil {
		h.logger().Error("upstreamapi.gateway_reload_failed", "errorCode", domain.CodeStorageError)
		saved = next
	}
	httpx.WriteJSON(w, http.StatusOK, newGatewaySettingsResponse(saved, h.now()))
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
