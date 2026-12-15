// 会话托管、账号接入与凭证轮换端点（M4 Wave C）：
// MH-SPEC-02 FR-UP-009/011/012/021~025；docs/plan-m4.md §7。
//
// 约定：
//   - 管理 Access Token / Refresh Token 只以密文落库（accounts.credential / account_sessions.refresh），
//     响应与错误不出现明文（FR-UP-021）；
//   - 凭证轮换统一走 Store.RotateAccountCredential（CAS + 身份/代次规则），不直接写密文列；
//   - 会话续期/401 重试/退避由 managementauth.Manager 统一处理。
package upstreamapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

const (
	// maxSessionExpiryMs 是会话到期毫秒上限（9999-12-31T23:59:59Z），防异常输入撑爆存储。
	maxSessionExpiryMs int64 = 253402300799000
	// sessionOpTimeout 是会话更新/续期/凭证轮换单次请求的上限（platform 单请求 15s）。
	sessionOpTimeout = 30 * time.Second
	// connectSyncTimeout 是 connect 初始快照同步的上限；ManagementService 内部另有 90s 上限。
	connectSyncTimeout = 120 * time.Second
	// snapshotRefreshTimeout 是写回后尽力刷新快照的上限。
	snapshotRefreshTimeout = 60 * time.Second
)

const (
	// modelInitializationBackground 表示导入 Key 的目录刷新/首探由现有后台队列接管（GAP-M4-04）。
	modelInitializationBackground = "background_first_check"
	// modelInitializationSkipped 表示调用方要求跳过首次模型拉取（仅记录口径，见交付说明偏差）。
	modelInitializationSkipped = "skipped_first_check"
)

// ----------------------------- 会话验证 / 接入 -----------------------------

type verifyAccountRequest struct {
	AccessToken string `json:"accessToken"`
}

// verifyAccount 实现 FR-UP-009：用管理 Access Token 调上游 /auth/me 校验上游用户身份。
// 只返回 SessionProfile（不含凭证）；非 Sub2API → 400 sync_unsupported。
func (h *handler) verifyAccount(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	siteID, ok := h.pathID(w, r)
	if !ok {
		return
	}
	site, err := h.deps.Store.GetSite(r.Context(), siteID)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	var req verifyAccountRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	if site.Platform != domain.PlatformSub2API {
		h.fail(w, http.StatusBadRequest, domain.CodeSyncUnsupported, "管理会话校验仅适配 Sub2API")
		return
	}
	access := strings.TrimSpace(req.AccessToken)
	if !platform.ValidSessionSecret(access) {
		h.fail(w, http.StatusBadRequest, domain.CodeSessionVerificationFailed, "管理会话验证失败，请使用有效的 Sub2API 管理 Access Token")
		return
	}
	profile, err := platform.VerifySub2APISession(r.Context(), site, access)
	if err != nil {
		h.fail(w, http.StatusBadRequest, domain.CodeSessionVerificationFailed, "管理会话验证失败，请使用有效的 Sub2API 管理 Access Token")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, profile)
}

type connectAccountRequest struct {
	Name           string `json:"name"`
	AccessToken    string `json:"accessToken"`
	RefreshToken   string `json:"refreshToken"`
	TokenExpiresAt *int64 `json:"tokenExpiresAt"`
	SkipModelFetch bool   `json:"skipModelFetch"`
}

// connectAccountResponse 是 POST /sites/{id}/accounts/connect 的响应（与 T6 ConnectAccountResult 对齐）。
type connectAccountResponse struct {
	ID                  int64  `json:"id"`
	Initialized         bool   `json:"initialized"`
	SessionStatus       string `json:"sessionStatus,omitempty"`
	SessionMessage      string `json:"sessionMessage,omitempty"`
	Message             string `json:"message,omitempty"`
	ModelInitialization string `json:"modelInitialization,omitempty"`
	Warning             string `json:"warning,omitempty"`
}

// connectAccount 实现 FR-UP-009/013/021：验证 → 建会话式账号（加密）→ 初始管理快照同步。
// 快照同步失败不回滚账号：返回 201 与稳定 warning 码（management_sync_failed 等），由操作员稍后重试。
func (h *handler) connectAccount(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	siteID, ok := h.pathID(w, r)
	if !ok {
		return
	}
	site, err := h.deps.Store.GetSite(r.Context(), siteID)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	var req connectAccountRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	if site.Platform != domain.PlatformSub2API {
		h.fail(w, http.StatusBadRequest, domain.CodeSyncUnsupported, "会话接入仅适配 Sub2API")
		return
	}
	access := strings.TrimSpace(req.AccessToken)
	refresh := strings.TrimSpace(req.RefreshToken)
	if !platform.ValidSessionSecret(access) ||
		(refresh != "" && !platform.ValidSessionSecret(refresh)) ||
		(req.TokenExpiresAt != nil && (*req.TokenExpiresAt <= 0 || *req.TokenExpiresAt > maxSessionExpiryMs)) {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidSessionAccount, "名称、会话凭证或毫秒过期时间无效")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name != "" {
		normalized, nameErr := normalizeName(name, domain.CodeInvalidSessionAccount, "账号名称")
		if nameErr != nil {
			h.validationError(w, nameErr)
			return
		}
		name = normalized
	}

	ctx, cancel := context.WithTimeout(r.Context(), connectSyncTimeout)
	defer cancel()

	profile, err := platform.VerifySub2APISession(ctx, site, access)
	if err != nil {
		h.fail(w, http.StatusBadRequest, domain.CodeSessionVerificationFailed, "管理会话验证失败，未创建账号")
		return
	}
	if profile.Status != domain.ManagementStatusActive {
		h.fail(w, http.StatusBadRequest, domain.CodeSessionAccountDisabled, "上游用户已停用，未创建本地账号")
		return
	}
	if name == "" {
		candidate, nameErr := normalizeName(profile.Username, domain.CodeInvalidSessionAccount, "账号名称")
		if nameErr != nil {
			candidate = "账号 #" + strconv.FormatInt(profile.ID, 10)
		}
		name = candidate
	}

	userID := profile.ID
	accountID, err := h.deps.Store.CreateSessionAccount(ctx, siteID, name, access, refresh, req.TokenExpiresAt, &userID, h.now())
	if err != nil {
		switch {
		case errors.Is(err, persistence.ErrSessionAccountDuplicate):
			h.fail(w, http.StatusConflict, domain.CodeDuplicateSessionAccount, "同站点已存在此上游用户或凭证，请使用原账号")
		case errors.Is(err, persistence.ErrDuplicate):
			h.fail(w, http.StatusConflict, domain.CodeDuplicateRecord, "同站点下账号名称重复")
		case errors.Is(err, persistence.ErrNotFound):
			h.fail(w, http.StatusNotFound, domain.CodeSiteNotFound, "站点不存在")
		case errors.Is(err, persistence.ErrManagementIdentity):
			h.fail(w, http.StatusBadRequest, domain.CodeInvalidSessionAccount, "会话账号凭证非法")
		default:
			h.logger().Error("upstreamapi.connect_failed", "errorCode", domain.CodeStorageError)
			h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "账号创建失败")
		}
		return
	}

	resp := connectAccountResponse{ID: accountID}
	if mgmt := h.management(); mgmt != nil {
		result, syncErr := mgmt.SyncAccount(ctx, accountID, true)
		if syncErr != nil || !result.OK {
			code := syncFailureCode(syncErr)
			if code == "" {
				code = result.Error
			}
			if code == "" {
				code = domain.CodeManagementSyncFailed
			}
			resp.Warning = code
		} else {
			resp.Initialized = true
			if req.SkipModelFetch {
				resp.ModelInitialization = modelInitializationSkipped
			} else {
				resp.ModelInitialization = modelInitializationBackground
			}
		}
	}
	if state, stateErr := h.deps.Store.AccountSession(ctx, accountID); stateErr == nil {
		resp.SessionStatus = state.Status
		resp.SessionMessage = state.StatusMessage
		resp.Message = state.StatusMessage
	}
	h.bump(r.Context())
	httpx.WriteJSON(w, http.StatusCreated, resp)
}

// ----------------------------- 会话查询 / 更新 / 续期 -----------------------------

func (h *handler) getAccountSession(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	state, err := h.deps.Store.AccountSession(r.Context(), id)
	if err != nil {
		h.sessionReadError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, state)
}

type sessionUpdateRequest struct {
	RefreshToken      *string `json:"refreshToken"`
	TokenExpiresAt    *int64  `json:"tokenExpiresAt"`
	ClearRefreshToken bool    `json:"clearRefreshToken"`
}

// putAccountSession 实现 FR-UP-023：补录/更新 Refresh Token 与到期时间；验证当前 access 归属。
func (h *handler) putAccountSession(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	var req sessionUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	auth := h.auth()
	if auth == nil {
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "会话服务未配置")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sessionOpTimeout)
	defer cancel()
	if err := auth.PatchSession(ctx, id, req.RefreshToken, req.TokenExpiresAt, req.ClearRefreshToken); err != nil {
		h.sessionError(w, err)
		return
	}
	state, err := h.deps.Store.AccountSession(ctx, id)
	if err != nil {
		h.sessionReadError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, state)
}

// refreshAccountSession 实现 FR-UP-023：手动触发一次托管续期（忽略"未到期"，仍受 recovery/退避约束）。
func (h *handler) refreshAccountSession(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	auth := h.auth()
	if auth == nil {
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "会话服务未配置")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sessionOpTimeout)
	defer cancel()
	if err := auth.Refresh(ctx, id); err != nil {
		h.sessionError(w, err)
		return
	}
	state, err := h.deps.Store.AccountSession(ctx, id)
	if err != nil {
		h.sessionReadError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, state)
}

// sessionReadError 映射会话读取（AccountSession）的存储错误。
func (h *handler) sessionReadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, persistence.ErrNotFound):
		h.fail(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
	default:
		h.logger().Error("upstreamapi.session_read_failed", "errorCode", domain.CodeStorageError)
		h.fail(w, http.StatusInternalServerError, domain.CodeStorageError, "会话读取失败")
	}
}

// ----------------------------- 凭证轮换 -----------------------------

// credentialUpdateRequest 是 PUT /accounts/{id}/credential 的请求体（docs/plan-m4.md §7）。
type credentialUpdateRequest struct {
	AccessToken    string  `json:"accessToken"`
	RefreshToken   *string `json:"refreshToken"`
	TokenExpiresAt *int64  `json:"tokenExpiresAt"`
	Name           *string `json:"name"`
}

// credentialRotationInput 是内部归一后的轮换输入（已做形态校验与去空白）。
type credentialRotationInput struct {
	Name      string
	Access    string
	Refresh   string
	ExpiresAt *int64
}

// parseCredentialTokenInput 校验并归一管理凭证输入（FR-UP-024/025）：
//   - Access Token 必须非空且形态合法（ValidSessionSecret，不设最小长度）；
//   - Refresh Token 可选，非空时形态合法；
//   - 到期毫秒必须为正且不超过 9999-12-31。
func parseCredentialTokenInput(accessRaw string, refreshRaw *string, expiresAt *int64, accessRequired bool) (credentialRotationInput, error) {
	var in credentialRotationInput
	access := strings.TrimSpace(accessRaw)
	if access == "" {
		if accessRequired {
			return in, domain.Invalid(domain.CodeInvalidCredential, "管理 Access Token 不能为空")
		}
	} else {
		if !platform.ValidSessionSecret(access) {
			return in, domain.Invalid(domain.CodeInvalidCredential, "管理 Access Token 非法")
		}
		in.Access = access
	}
	if refreshRaw != nil {
		refresh := strings.TrimSpace(*refreshRaw)
		if refresh != "" {
			if !platform.ValidSessionSecret(refresh) {
				return in, domain.Invalid(domain.CodeInvalidCredential, "Refresh Token 非法")
			}
			in.Refresh = refresh
		}
	}
	if expiresAt != nil {
		if *expiresAt <= 0 || *expiresAt > maxSessionExpiryMs {
			return in, domain.Invalid(domain.CodeInvalidCredential, "会话到期时间非法")
		}
		in.ExpiresAt = expiresAt
	}
	return in, nil
}

// rotateCredential 执行一次管理凭证更新（FR-UP-011/012/024）：
//
//  1. 读取当前站点与明文 Access Token（CAS 基准）；账号不存在 → persistence.ErrNotFound；
//  2. 先验证新 Access Token：验证成功 → UserID=上游用户 ID；失败（无效/不可达）→ UserID=0（无法验证）；
//     非 Sub2API 不做上游身份校验（按无法验证处理）；
//  3. 调 Store.RotateAccountCredential 完成同用户续期/无法验证换绑（代次 +1、清快照/Refresh/上游编号/计费确认）；
//
// 全程不写明文到日志/响应。
func (h *handler) rotateCredential(ctx context.Context, accountID int64, in credentialRotationInput) (persistence.CredentialOutcome, error) {
	var outcome persistence.CredentialOutcome
	site, _, currentAccess, err := h.deps.Store.AccountConnection(ctx, accountID)
	if err != nil {
		return outcome, err
	}
	userID := int64(0)
	if site.Platform == domain.PlatformSub2API && in.Access != "" {
		if profile, verifyErr := platform.VerifySub2APISession(ctx, site, in.Access); verifyErr == nil {
			userID = profile.ID
		}
	}
	rotation := persistence.CredentialRotation{
		Name:      in.Name,
		Access:    in.Access,
		Refresh:   in.Refresh,
		ExpiresAt: in.ExpiresAt,
		UserID:    userID,
		OldAccess: currentAccess,
	}
	return h.deps.Store.RotateAccountCredential(ctx, accountID, rotation, h.now())
}

// putAccountCredential 实现 FR-UP-024：整套更新管理凭证并回报 Refresh Token 三态。
// 无法验证归属时：账号已有 Key → 409 account_has_keys；同时写 Refresh → 409 credential_set_unverified。
func (h *handler) putAccountCredential(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	var req credentialUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	in, err := parseCredentialTokenInput(req.AccessToken, req.RefreshToken, req.TokenExpiresAt, true)
	if err != nil {
		h.validationError(w, err)
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name != "" {
			normalized, nameErr := normalizeName(name, codeInvalidAccount, "账号名称")
			if nameErr != nil {
				h.validationError(w, nameErr)
				return
			}
			in.Name = normalized
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), sessionOpTimeout)
	defer cancel()
	outcome, err := h.rotateCredential(ctx, id, in)
	if err != nil {
		h.credentialError(w, err)
		return
	}
	h.bump(r.Context())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "refreshToken": outcome.RefreshToken})
}
