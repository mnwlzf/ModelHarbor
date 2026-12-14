// 站点与账号管理端点：MH-SPEC-02 FR-UP-001~011、FR-UP-037；MH-SPEC-10 §3.2。
package upstreamapi

import (
	"net/http"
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
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sites": sites, "total": len(sites)})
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
	if _, err := h.deps.Store.GetSite(r.Context(), siteID); err != nil {
		h.storeError(w, err, domain.CodeSiteNotFound)
		return
	}
	accounts, err := h.deps.Store.ListAccounts(r.Context(), siteID)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"accounts": accounts, "total": len(accounts)})
}

type createAccountRequest struct {
	Name       string `json:"name"`
	Credential string `json:"credential"`
	Enabled    *bool  `json:"enabled"`
}

// createAccount 实现 FR-UP-009 的本地建档部分：名称同站点唯一、管理凭证加密存储。
// M0 不做会话校验（verify 返回 501），凭证可为空。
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

// verifyAccount 是 FR-UP-009 的会话校验入口；M0 未实现上游身份校验，明确拒绝而不是伪造成功。
func (h *handler) verifyAccount(w http.ResponseWriter, r *http.Request) {
	h.noStore(w)
	if _, ok := h.pathID(w, r); !ok {
		return
	}
	h.fail(w, http.StatusNotImplemented, codeNotImplemented,
		"管理会话校验未实现（M0），请直接保存账号；见 docs/11 差距登记")
}

type accountUpdateRequest struct {
	// 只读字段：允许 GET 对象原样回传（MH-SPEC-10 §7），忽略即可。
	ID        int64      `json:"id,omitempty"`
	SiteID    int64      `json:"siteId,omitempty"`
	SiteName  string     `json:"siteName,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`

	Name       *string `json:"name"`
	Credential *string `json:"credential"`
	Enabled    *bool   `json:"enabled"`
}

func (h *handler) updateAccount(w http.ResponseWriter, r *http.Request) { h.saveAccount(w, r, true) }

func (h *handler) patchAccount(w http.ResponseWriter, r *http.Request) { h.saveAccount(w, r, false) }

func (h *handler) saveAccount(w http.ResponseWriter, r *http.Request, full bool) {
	h.noStore(w)
	id, ok := h.pathID(w, r)
	if !ok {
		return
	}
	existing, err := h.deps.Store.GetAccount(r.Context(), id)
	if err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	var req accountUpdateRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	name := existing.Name
	if req.Name != nil {
		name, err = normalizeName(*req.Name, codeInvalidAccount, "账号名称")
		if err != nil {
			h.validationError(w, err)
			return
		}
	} else if full {
		h.fail(w, http.StatusBadRequest, codeInvalidAccount, "账号名称不能为空")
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
			h.fail(w, http.StatusBadRequest, domain.CodeInvalidCredential, "管理凭证不能为空")
			return
		}
		if cipher, ok = h.encryptCredential(w, plain); !ok {
			return
		}
	}

	if err := h.deps.Store.UpdateAccount(r.Context(), id, name, cipher); err != nil {
		h.storeError(w, err, domain.CodeAccountNotFound)
		return
	}
	if req.Enabled != nil {
		if err := h.deps.Store.SetAccountEnabled(r.Context(), id, *req.Enabled); err != nil {
			h.storeError(w, err, domain.CodeAccountNotFound)
			return
		}
	}
	h.bump(r.Context())
	updated, err := h.deps.Store.GetAccount(r.Context(), id)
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
