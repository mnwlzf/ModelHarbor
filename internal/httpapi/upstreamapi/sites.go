// 站点与账号管理端点：MH-SPEC-02 FR-UP-001~011、FR-UP-037；MH-SPEC-10 §3.2。
package upstreamapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/platform"
)

// ----------------------------- 站点 -----------------------------

func (h *handler) listSites(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	if h.deps.Store == nil {
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "存储未配置")
		return
	}
	sites, err := h.deps.Store.ListSites(r.Context())
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	// FR-UI-012：每行补站点级余额与今日消耗（上游管理快照口径；未知为 null）。
	items := h.siteListItems(r.Context(), sites)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sites": items, "total": len(items)})
}

type createSiteRequest struct {
	Name     string              `json:"name"`
	Platform string              `json:"platform"`
	BaseURL  string              `json:"baseUrl"`
	Enabled  *bool               `json:"enabled"`
	Options  *domain.SiteOptions `json:"options"`
}

// createSite 实现 FR-UP-001：名称唯一、平台枚举、根地址校验。
func (h *handler) createSite(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	if h.deps.Store == nil {
		h.fail(w, http.StatusInternalServerError, domain.CodeInternalError, "存储未配置")
		return
	}
	var req createSiteRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	name, err := normalizeName(req.Name, domain.CodeInvalidSite, "站点名称")
	if err != nil {
		h.validationError(w, err)
		return
	}
	platformName, err := normalizePlatform(req.Platform)
	if err != nil {
		h.validationError(w, err)
		return
	}
	baseURL, err := platform.ValidateSiteURL(req.BaseURL)
	if err != nil {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidURL, "站点地址非法")
		return
	}
	options := domain.SiteOptions{}
	if req.Options != nil {
		options = *req.Options
	}
	if err := validateSiteOptions(options); err != nil {
		h.validationError(w, err)
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	site, err := h.deps.Store.CreateSite(r.Context(), domain.Site{
		Name: name, Platform: platformName, BaseURL: baseURL, Enabled: enabled, Options: options,
	})
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	h.bump(r.Context())
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"site": site})
}

type siteUpdateRequest struct {
	// 只读字段：MH-SPEC-10 §7 要求 PUT 接受 GET 对象原样回传，这些字段忽略。
	ID        int64      `json:"id,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
	Accounts  int        `json:"accounts,omitempty"`
	// 站点级金额（GET /sites 的聚合字段）同样是只读，原样回传时忽略。
	Balance          *string `json:"balance,omitempty"`
	TodayCost        *string `json:"todayCost,omitempty"`
	SnapshotSyncedAt *string `json:"snapshotSyncedAt,omitempty"`

	Name     *string             `json:"name"`
	Platform *string             `json:"platform"`
	BaseURL  *string             `json:"baseUrl"`
	Enabled  *bool               `json:"enabled"`
	Options  *domain.SiteOptions `json:"options"`
}

func (h *handler) updateSite(w http.ResponseWriter, r *http.Request) { h.saveSite(w, r, true) }

func (h *handler) patchSite(w http.ResponseWriter, r *http.Request) { h.saveSite(w, r, false) }

// saveSite 实现 FR-UP-003（存在账号时根地址不可改）、FR-UP-004（启停）与平台不可变。
func (h *handler) saveSite(w http.ResponseWriter, r *http.Request, full bool) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	existing, err := h.deps.Store.GetSite(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	var req siteUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.Platform != nil {
		platformName, err := normalizePlatform(*req.Platform)
		if err != nil {
			h.validationError(w, err)
			return
		}
		if platformName != existing.Platform {
			h.fail(w, http.StatusBadRequest, domain.CodePlatformImmutable, "站点平台创建后不可修改")
			return
		}
	}

	name := existing.Name
	if req.Name != nil {
		name, err = normalizeName(*req.Name, domain.CodeInvalidSite, "站点名称")
		if err != nil {
			h.validationError(w, err)
			return
		}
	} else if full {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidSite, "站点名称不能为空")
		return
	}

	baseURL := existing.BaseURL
	if req.BaseURL != nil {
		normalized, err := platform.ValidateSiteURL(*req.BaseURL)
		if err != nil {
			h.fail(w, http.StatusBadRequest, domain.CodeInvalidURL, "站点地址非法")
			return
		}
		if normalized != existing.BaseURL {
			// FR-UP-003 / MH-SPEC-10 §5：避免已保存凭证被发往新来源。
			if existing.Accounts > 0 {
				h.fail(w, http.StatusConflict, domain.CodeSiteAddressBound, "站点已有账号，不能修改根地址")
				return
			}
			baseURL = normalized
		}
	} else if full {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidURL, "站点地址不能为空")
		return
	}

	options := existing.Options
	if req.Options != nil {
		options = *req.Options
		if err := validateSiteOptions(options); err != nil {
			h.validationError(w, err)
			return
		}
	}

	if err := h.deps.Store.UpdateSiteFields(r.Context(), id, name, baseURL, options); err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	if req.Enabled != nil {
		if err := h.deps.Store.SetSiteEnabled(r.Context(), id, *req.Enabled); err != nil {
			h.storeError(w, err, domain.CodeSiteNotFound)
			return
		}
	}
	h.bump(r.Context())
	updated, err := h.deps.Store.GetSite(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"site": updated})
}

func (h *handler) deleteSite(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if err := h.deps.Store.DeleteSite(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	h.bump(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// detectPlatform 实现 FR-UP-002：只读公开端点、不发送凭证。
func (h *handler) detectPlatform(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	var req struct {
		BaseURL string `json:"baseUrl"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	baseURL, err := platform.ValidateSiteURL(req.BaseURL)
	if err != nil {
		h.fail(w, http.StatusBadRequest, domain.CodeInvalidURL, "站点地址非法")
		return
	}
	if h.deps.Adapter == nil {
		h.fail(w, http.StatusServiceUnavailable, domain.CodeInternalError, "上游适配器未配置")
		return
	}
	if detector, ok := h.deps.Adapter.(platformDetector); ok {
		httpx.WriteJSON(w, http.StatusOK, detector.Detect(r.Context(), baseURL))
		return
	}
	if detectPlatformer, ok := h.deps.Adapter.(platformDetectPlatformer); ok {
		name, err := detectPlatformer.DetectPlatform(r.Context(), baseURL)
		if err != nil {
			httpx.WriteJSON(w, http.StatusOK, platform.DetectResult{
				Platform: "unknown",
				Reasons:  []string{"无法识别上游平台"},
			})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, platform.DetectResult{Platform: name})
		return
	}
	h.fail(w, http.StatusNotImplemented, codeNotImplemented, "当前适配器不支持平台探测")
}

// ----------------------------- 账号 -----------------------------

func (h *handler) listAccounts(w http.ResponseWriter, r *http.Request) {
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
	accounts, err := h.deps.Store.ListAccounts(r.Context(), siteID)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	// MH-SPEC-10 §3.2：每个账号补自己快照的 balance/todayCost/costSyncedAt；未知三项全为 null。
	items := h.accountListItems(r.Context(), site, accounts)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"accounts": items, "total": len(items)})
}

type createAccountRequest struct {
	Name       string `json:"name"`
	Credential string `json:"credential"`
	Enabled    *bool  `json:"enabled"`
}

// createAccount 实现 FR-UP-009 的本地建档部分：名称同站点唯一、管理凭证加密存储。
// M4 起会话接入走 POST /sites/{id}/accounts/connect；此端点保持"本地建档"语义
// （credential 可空，兼容旧测试与手工录入），凭证轮换不在这里做。
func (h *handler) createAccount(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	siteID, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if _, err := h.deps.Store.GetSite(r.Context(), siteID); err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	var req createAccountRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	name, err := normalizeName(req.Name, codeInvalidAccount, "账号名称")
	if err != nil {
		h.validationError(w, err)
		return
	}
	plain, err := normalizeCredential(req.Credential)
	if err != nil {
		h.validationError(w, err)
		return
	}
	cipher := ""
	if plain != "" {
		if cipher, ok = h.encryptCredential(w, plain); !ok {
			return
		}
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	account, err := h.deps.Store.CreateAccount(r.Context(), domain.Account{
		SiteID: siteID, Name: name, Credential: cipher, Enabled: enabled,
	})
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	h.bump(r.Context())
	// domain.Account 的 Credential 带 json:"-"，响应不会泄漏凭证（FR-UP-021）。
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"account": account})
}

// getAccount 返回单个账号（含 managementEpoch/hasManagementCredential/siteName 等只读字段）。
// 响应形状与创建/更新一致：`{"account": {...}}`；账号不存在 → 404 account_not_found。
func (h *handler) getAccount(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	account, err := h.deps.Store.GetAccount(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"account": account})
}

type accountUpdateRequest struct {
	// 只读字段：允许 GET 对象原样回传（MH-SPEC-10 §7），忽略即可。
	ID                      int64      `json:"id,omitempty"`
	SiteID                  int64      `json:"siteId,omitempty"`
	SiteName                string     `json:"siteName,omitempty"`
	CreatedAt               *time.Time `json:"createdAt,omitempty"`
	ManagementEpoch         int64      `json:"managementEpoch,omitempty"`
	HasManagementCredential bool       `json:"hasManagementCredential,omitempty"`
	Accounts                int        `json:"accounts,omitempty"`
	// 账号级金额（GET /sites/{id}/accounts 的只读富化字段）同样是只读，原样回传时忽略。
	Balance      *string `json:"balance,omitempty"`
	TodayCost    *string `json:"todayCost,omitempty"`
	CostSyncedAt *string `json:"costSyncedAt,omitempty"`

	Name           *string `json:"name"`
	Credential     *string `json:"credential"`
	AccessToken    *string `json:"accessToken"`
	RefreshToken   *string `json:"refreshToken"`
	TokenExpiresAt *int64  `json:"tokenExpiresAt"`
	Enabled        *bool   `json:"enabled"`
}

func (h *handler) updateAccount(w http.ResponseWriter, r *http.Request) { h.saveAccount(w, r, true) }

func (h *handler) patchAccount(w http.ResponseWriter, r *http.Request) { h.saveAccount(w, r, false) }

// saveAccount 实现 PUT/PATCH /accounts/{id}（FR-UP-010/011/012/024；docs/plan-m4.md §7）：
//
//   - 仅改名/启停：UpdateAccountDetails + SetAccountEnabled（不丢 enabled）；
//   - 带 credential/accessToken（或 refreshToken/tokenExpiresAt）：走凭证轮换路径
//     （验证新 access 身份 → Store.RotateAccountCredential，CAS + 代次/身份规则）；
//   - 响应保留 `{account, refreshToken?}`：旧测试只断言 account 与不泄漏凭证。
func (h *handler) saveAccount(w http.ResponseWriter, r *http.Request, full bool) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	existing, err := h.deps.Store.GetAccount(ctx, id)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	var req accountUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}

	// 名称（本地显示名）。
	name := existing.Name
	nameProvided := req.Name != nil
	if nameProvided {
		normalized, nameErr := normalizeName(*req.Name, codeInvalidAccount, "账号名称")
		if nameErr != nil {
			h.validationError(w, nameErr)
			return
		}
		name = normalized
	} else if full {
		h.fail(w, http.StatusBadRequest, codeInvalidAccount, "账号名称不能为空")
		return
	}

	// 凭证整套更新 / 轮换路径。
	credProvided := req.Credential != nil
	accessProvided := req.AccessToken != nil
	refreshProvided := req.RefreshToken != nil
	expiresProvided := req.TokenExpiresAt != nil
	if credProvided || accessProvided || refreshProvided || expiresProvided {
		accessRaw := ""
		if accessProvided {
			accessRaw = strings.TrimSpace(*req.AccessToken)
		}
		if credProvided {
			cred := strings.TrimSpace(*req.Credential)
			if cred == "" {
				h.fail(w, http.StatusBadRequest, domain.CodeInvalidCredential, "管理凭证不能为空")
				return
			}
			if accessProvided {
				if accessRaw == "" {
					h.fail(w, http.StatusBadRequest, domain.CodeInvalidCredential, "管理 Access Token 不能为空")
					return
				}
				if accessRaw != cred {
					h.fail(w, http.StatusBadRequest, domain.CodeInvalidCredential, "credential 与 accessToken 不一致")
					return
				}
			}
			accessRaw = cred
		}
		if strings.TrimSpace(accessRaw) == "" {
			// 无法验证归属的分支要求新 access 非空；仅补 Refresh 请走会话端点。
			h.fail(w, http.StatusBadRequest, domain.CodeInvalidCredential, "更新凭证需同时提供 Access Token；仅补录 Refresh Token 请使用会话端点")
			return
		}
		in, parseErr := parseCredentialTokenInput(accessRaw, req.RefreshToken, req.TokenExpiresAt, true)
		if parseErr != nil {
			h.validationError(w, parseErr)
			return
		}
		if nameProvided {
			in.Name = name
		}
		opCtx, cancel := context.WithTimeout(ctx, sessionOpTimeout)
		defer cancel()
		outcome, rotErr := h.rotateCredential(opCtx, id, in)
		if rotErr != nil {
			h.credentialError(w, rotErr)
			return
		}
		// 启停与凭证可在同一请求中提交：轮换成功后再应用 enabled（不丢启停）。
		if req.Enabled != nil && *req.Enabled != existing.Enabled {
			if err := h.deps.Store.SetAccountEnabled(ctx, id, *req.Enabled); err != nil {
				h.storeError(w, err, domain.CodeAccountNotFound)
				return
			}
		}
		h.bump(ctx)
		updated, getErr := h.deps.Store.GetAccount(ctx, id)
		if getErr != nil {
			h.storeError(w, getErr, domain.CodeAccountNotFound)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"account": updated, "refreshToken": outcome.RefreshToken})
		return
	}

	// 仅改名 / 启停：本地写（改名只改本地显示，不影响上游；FR-UP-010）。
	if err := h.deps.Store.UpdateAccountDetails(ctx, id, name); err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	if req.Enabled != nil {
		if err := h.deps.Store.SetAccountEnabled(ctx, id, *req.Enabled); err != nil {
			h.storeError(w, err, domain.CodeAccountNotFound)
			return
		}
	}
	h.bump(ctx)
	updated, err := h.deps.Store.GetAccount(ctx, id)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"account": updated})
}

func (h *handler) deleteAccount(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	if err := h.deps.Store.DeleteAccount(r.Context(), id); err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	h.bump(r.Context())
	w.WriteHeader(http.StatusNoContent)
}
