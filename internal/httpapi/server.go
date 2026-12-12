package httpapi

import (
	"bytes"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/catalog"
	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/jsonsafe"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/qqbot"
	"modelharbor/internal/requestauth"
	"modelharbor/internal/routing"
	"modelharbor/internal/secure"
	"modelharbor/web"
)

type Server struct {
	Auth      *managementauth.Manager
	Gateway   *gateway.Engine
	Store     *persistence.Store
	TokenHash string
	Logger    *slog.Logger
	QQBot     *qqbot.Client
	syncing   sync.Map

	// catalog is the shared routing snapshot. Admin reads and the gateway hold the
	// same holder, so one Bump invalidates both, and the gateway never re-reads the
	// token settings, model switches and protocol evidence on a request path.
	catalogMu sync.Mutex
	catalog   *catalog.Holder
}

// catalogHolder returns the process-wide snapshot holder, creating it on first
// use. A Server without a store has no catalog to hold.
func (s *Server) catalogHolder() *catalog.Holder {
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()
	if s.catalog == nil && s.Store != nil {
		s.catalog = catalog.NewHolder(s.Store)
	}
	return s.catalog
}

func (s *Server) Handler() http.Handler {
	if s.Logger == nil {
		s.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if s.Auth == nil {
		s.Auth = managementauth.New(s.Store)
	}
	if s.Gateway == nil {
		s.Gateway = gateway.New(s.Store)
	}
	if s.Gateway.Logger == nil {
		s.Gateway.Logger = s.Logger
	}
	// Hand the gateway the same holder the admin endpoints read, so a write
	// invalidated once is invalid for both views of the catalog.
	if holder := s.catalogHolder(); holder != nil {
		s.Gateway.Catalog = holder
	}
	// 观测事件落库（契约 §3）：注册只绑定 Sink 并启动后台批量写入，本身不阻塞、
	// 不返回错误。队列满时事件被丢弃并计入 observability.Dropped()，由 /summary
	// 的 droppedEvents 暴露；存储故障只记在 Sink 的失败计数里，不影响业务与测试。
	if s.Store != nil {
		registerObservabilitySink(s.Store)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Store.DB.PingContext(r.Context()); err != nil {
			problem(w, 503, "database_unavailable", "数据库暂不可用")
			return
		}
		write(w, 200, map[string]string{"status": "ok"})
	})
	admin := http.NewServeMux()
	admin.HandleFunc("GET /status", s.status)
	// 全局策略与后台任务：前者是本进程唯一「改了影响全站」的开关，后者只读展示循环状态。
	admin.HandleFunc("GET /settings/gateway", s.gatewaySettings)
	admin.HandleFunc("PUT /settings/gateway", s.gatewaySettings)
	admin.HandleFunc("GET /scheduler", s.schedulerStatus)
	admin.HandleFunc("GET /qqbot", s.qqBotStatus)
	admin.HandleFunc("POST /qqbot/discover", s.discoverQQBot)
	admin.HandleFunc("GET /sites", s.sites)
	admin.HandleFunc("POST /sites", s.createSite)
	admin.HandleFunc("POST /sites/detect", s.detectSite)
	admin.HandleFunc("PATCH /sites/{id}", s.toggleSite)
	admin.HandleFunc("DELETE /sites/{id}", s.deleteSite)
	admin.HandleFunc("GET /sites/{id}/accounts", s.accounts)
	admin.HandleFunc("POST /sites/{id}/accounts", s.createAccount)
	admin.HandleFunc("POST /sites/{id}/accounts/verify", s.verifySessionAccount)
	admin.HandleFunc("POST /sites/{id}/accounts/connect", s.connectSessionAccount)
	admin.HandleFunc("GET /accounts/{id}/session", s.accountSession)
	admin.HandleFunc("PUT /accounts/{id}/session", s.patchAccountSession)
	admin.HandleFunc("POST /accounts/{id}/session/refresh", s.refreshAccountSession)
	admin.HandleFunc("DELETE /accounts/{id}", s.deleteAccount)
	admin.HandleFunc("PATCH /accounts/{id}", s.toggleAccount)
	admin.HandleFunc("PUT /accounts/{id}", s.editAccount)
	admin.HandleFunc("PUT /sites/{id}", s.editSite)
	admin.HandleFunc("GET /accounts/{id}/management", s.managementState)
	admin.HandleFunc("PUT /accounts/{id}/management", s.managementState)
	admin.HandleFunc("POST /accounts/{id}/sync", s.syncManagement)
	admin.HandleFunc("POST /sites/{id}/sync", s.syncSite)
	admin.HandleFunc("POST /sync", s.syncAll)
	admin.HandleFunc("GET /accounts/{id}/tokens", s.accountTokens)
	admin.HandleFunc("POST /accounts/{id}/tokens", s.createAccountToken)
	admin.HandleFunc("GET /accounts/{id}/key-groups", s.accountKeyGroups)
	admin.HandleFunc("POST /accounts/{id}/keys/bulk", s.createAccountKeysByGroup)
	admin.HandleFunc("PATCH /tokens/{id}", s.toggleAccountToken)
	admin.HandleFunc("GET /tokens/{id}/secret", s.tokenSecret)
	admin.HandleFunc("PUT /tokens/{id}", s.editAccountToken)
	admin.HandleFunc("DELETE /tokens/{id}", s.deleteAccountToken)
	admin.HandleFunc("GET /tokens/{id}/models", s.storedModels)
	admin.HandleFunc("POST /tokens/{id}/models", s.models)
	admin.HandleFunc("PATCH /tokens/{id}/models", s.toggleModels)
	admin.HandleFunc("GET /tokens/{id}/probe-targets", s.probeTargets)
	admin.HandleFunc("GET /tokens/{id}/model-pool", s.modelPool)
	admin.HandleFunc("POST /tokens/{id}/probe-reset", s.resetTokenProbes)
	admin.HandleFunc("PUT /tokens/{id}/model-pool", s.modelPool)
	admin.HandleFunc("GET /routes", s.routes)
	admin.HandleFunc("GET /model-pools", s.modelPoolOverview)
	// Catalog reads for the key editor: the whole model/source matrix and the flat
	// source tree. Both replace per-model and per-key request fan-out.
	admin.HandleFunc("GET /model-catalog", s.modelCatalog)
	admin.HandleFunc("GET /key-sources", s.keySources)
	admin.HandleFunc("POST /routes", s.createRoute)
	admin.HandleFunc("PUT /routes/{id}", s.updateRoute)
	admin.HandleFunc("PATCH /routes/{id}", s.changeRouteState)
	admin.HandleFunc("DELETE /routes/{id}", s.deleteRoute)
	admin.HandleFunc("POST /routes/{id}/preview", s.preview)
	admin.HandleFunc("GET /sync-jobs", s.jobs)
	admin.HandleFunc("GET /billing-sync", s.billingStatus)
	admin.HandleFunc("GET /consumption", s.consumption)
	admin.HandleFunc("GET /consumption/records", s.consumptionRecords)
	admin.HandleFunc("GET /pricing", s.pricing)
	admin.HandleFunc("GET /pricing/records", s.pricingRecords)
	admin.HandleFunc("GET /pricing/series", s.pricingSeries)
	admin.HandleFunc("GET /cache", s.cacheReport)
	admin.HandleFunc("GET /accounts/{id}/billing-scopes", s.billingScopes)
	admin.HandleFunc("POST /accounts/{id}/billing-resume", s.resumeBilling)
	admin.HandleFunc("PUT /accounts/{id}/billing-options", s.billingOptions)
	admin.HandleFunc("PUT /accounts/{id}/credential", s.managementCredential)
	admin.HandleFunc("GET /downstream-keys", s.downstreamKeys)
	admin.HandleFunc("POST /downstream-keys", s.createDownstreamKey)
	admin.HandleFunc("POST /downstream-keys/preview", s.previewDownstreamKey)
	admin.HandleFunc("PUT /downstream-keys/{id}", s.updateDownstreamKey)
	admin.HandleFunc("GET /downstream-keys/{id}/secret", s.downstreamKeySecret)
	admin.HandleFunc("POST /downstream-keys/{id}/rotate", s.rotateDownstreamKey)
	admin.HandleFunc("PATCH /downstream-keys/{id}", s.downstreamState)
	admin.HandleFunc("DELETE /downstream-keys/{id}", s.deleteDownstreamKey)
	admin.HandleFunc("GET /tokens/{id}/gateway", s.tokenGateway)
	admin.HandleFunc("PUT /tokens/{id}/gateway", s.tokenGateway)
	admin.HandleFunc("POST /tokens/{id}/inspect-billing", s.inspectBilling)
	admin.HandleFunc("GET /routes/{id}/gateway", s.routeGateway)
	admin.HandleFunc("PUT /routes/{id}/gateway", s.routeGateway)
	admin.HandleFunc("POST /routes/{id}/gateway-preview", s.gatewayPreview)
	admin.HandleFunc("GET /routes/{id}/health", s.routeHealth)
	admin.HandleFunc("POST /routes/{id}/cooldown-reset", s.resetRouteCooldown)
	admin.HandleFunc("GET /requests", s.proxyRequests)
	// The literal segment wins over {id}: a request ID can never be "summary".
	admin.HandleFunc("GET /requests/summary", s.proxyRequestSummary)
	admin.HandleFunc("GET /requests/{id}", s.proxyDetail)
	admin.HandleFunc("GET /probe-flow/overview", s.probeFlowOverview)
	admin.HandleFunc("GET /probe-flow/matrix", s.probeFlowMatrix)
	admin.HandleFunc("GET /probe-flow/timeline", s.probeFlowTimeline)
	admin.HandleFunc("GET /probe-flow/events/{id}", s.probeFlowEvent)
	admin.HandleFunc("GET /probe-flow/export", s.probeFlowExport)
	// 观测读接口（契约 docs/probe-observability.md §4）。只增不改：/probe-flow/*
	// 保持原样，两套视图互不替代。
	admin.HandleFunc("GET /observability/summary", s.observabilitySummary)
	admin.HandleFunc("GET /observability/events", s.observabilityEvents)
	admin.HandleFunc("GET /observability/channels", s.observabilityChannels)
	admin.HandleFunc("GET /observability/channels/{tokenId}/{protocol}/timeline", s.observabilityTimeline)
	admin.HandleFunc("GET /observability/budget", s.observabilityBudget)
	admin.HandleFunc("POST /observability/budget/reset", s.observabilityBudgetReset)
	admin.HandleFunc("GET /observability/requests/{requestId}/trace", s.observabilityTrace)
	adminHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		admin.ServeHTTP(w, r)
		if out, ok := w.(*diagnosticWriter); ok {
			out.route = r.Pattern
		}
	})
	mux.Handle("/api/v1/admin/", http.StripPrefix("/api/v1/admin", s.auth(adminHandler)))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { problem(w, 404, "not_found", "接口不存在") })
	mux.Handle("/v1/", s.Gateway)
	mux.Handle("/v1beta/", s.Gateway)
	mux.Handle("/", spa())
	return s.accessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		defer func() {
			if recover() != nil {
				// Stack frames diagnose the code path; the panic value itself may
				// contain caller/provider content and is deliberately omitted.
				s.Logger.Error("http.request_panic", "request_id", w.Header().Get("x-request-id"), "stack", string(debug.Stack()))
				if out, ok := w.(*diagnosticWriter); ok && out.status != 0 {
					out.code = "internal_error"
					return
				}
				problem(w, 500, "internal_error", "内部请求异常")
			}
		}()
		mux.ServeHTTP(w, r)
	}))
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token, valid := requestauth.Credential(r, false, false)
		if !valid || subtle.ConstantTimeCompare([]byte(secure.Hash(token)), []byte(s.TokenHash)) != 1 {
			problem(w, 401, "unauthorized", "管理员令牌无效或已失效")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	write(w, 200, map[string]any{
		"name": "ModelHarbor", "version": "0.1.0-dev", "database": s.storageState(r),
		"capabilities": platform.Capabilities(),
		// The console renders every timestamp in this zone and derives "today"
		// from it, so the server's configured zone must not be guessed client
		// side. offsetMinutes is the current offset (a DST zone changes it).
		"timeZone": map[string]any{
			"name":          bizclock.Name(),
			"offsetMinutes": bizclock.OffsetMinutes(now),
			"today":         bizclock.DayKey(now),
		},
	})
}

// storageState probes the storage the console depends on instead of asserting
// it: the overview shows "存储就绪" from this field, so a hard-coded "ready"
// reported a healthy database while every other admin read was failing. The
// probe never changes the status code — the endpoint answers 200 either way and
// only the field tells the page whether storage answered.
func (s *Server) storageState(r *http.Request) string {
	if s.Store == nil || s.Store.DB == nil {
		return "unavailable"
	}
	if err := s.Store.DB.PingContext(r.Context()); err != nil {
		return "unavailable"
	}
	return "ready"
}
func (s *Server) internal(w http.ResponseWriter, err error) {
	var sqliteError interface{ Code() int }
	if errors.As(err, &sqliteError) && (sqliteError.Code() == 2067 || sqliteError.Code() == 1555) {
		problem(w, 409, "duplicate_record", "同一归属下名称已存在，请使用其他名称")
		return
	}
	s.Logger.Error("storage.operation_failed", "request_id", w.Header().Get("x-request-id"), "error_class", diagnostics.ErrorClass(err))
	problem(w, 500, "storage_error", "操作未完成，请检查服务日志")
}
func (s *Server) sites(w http.ResponseWriter, r *http.Request) {
	v, e := s.Store.Sites(r.Context())
	if e != nil {
		s.internal(w, e)
		return
	}
	write(w, 200, v)
}
func (s *Server) createSite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		domain.SiteOptions
		Name     string `json:"name"`
		Platform string `json:"platform"`
		BaseURL  string `json:"baseUrl"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 300 {
		problem(w, 400, "invalid_site", "请填写有效的站点名称")
		return
	}
	if in.Platform != "sub2api" && in.Platform != "new-api" {
		problem(w, 400, "unsupported_platform", "首阶段只支持 Sub2API 和 New API")
		return
	}
	base, e := platform.NormalizeURL(in.BaseURL)
	if e != nil {
		problem(w, 400, "invalid_url", e.Error())
		return
	}
	options, e := platform.ValidateSiteOptions(in.SiteOptions)
	if e != nil {
		problem(w, 400, "invalid_site_options", e.Error())
		return
	}
	id, e := s.Store.CreateSite(r.Context(), domain.Site{SiteOptions: options, Name: in.Name, Platform: in.Platform, BaseURL: base, Enabled: true})
	if e != nil {
		s.internal(w, e)
		return
	}
	s.bumpCatalog()
	write(w, 201, map[string]int64{"id": id})
}
func parseID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, e := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if e != nil || id <= 0 {
		problem(w, 400, "invalid_id", "无效的记录编号")
		return 0, false
	}
	return id, true
}
func (s *Server) toggleSite(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		problem(w, 400, "invalid_status", "请提供启停状态")
		return
	}
	e := s.Store.ToggleSite(r.Context(), id, *in.Enabled)
	if errors.Is(e, sql.ErrNoRows) {
		problem(w, 404, "site_not_found", "站点不存在")
		return
	}
	if e != nil {
		s.internal(w, e)
		return
	}
	s.bumpCatalog()
	write(w, 200, map[string]bool{"ok": true})
}

func (s *Server) accounts(w http.ResponseWriter, r *http.Request) {
	siteID, ok := parseID(w, r)
	if !ok {
		return
	}
	sites, err := s.Store.Sites(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	found := false
	for _, site := range sites {
		if site.ID == siteID {
			found = true
			break
		}
	}
	if !found {
		problem(w, 404, "site_not_found", "站点不存在")
		return
	}
	items, err := s.Store.Accounts(r.Context(), siteID)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, items)
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	siteID, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name        string `json:"name"`
		AccessToken string `json:"accessToken"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.AccessToken = strings.TrimSpace(in.AccessToken)
	if in.Name == "" || len(in.Name) > 200 || len(in.AccessToken) > 8192 || strings.ContainsAny(in.AccessToken, "\r\n") {
		problem(w, 400, "invalid_account", "请填写有效的账号名称和管理凭证")
		return
	}
	sites, e := s.Store.Sites(r.Context())
	if e != nil {
		s.internal(w, e)
		return
	}
	var site domain.Site
	found := false
	for _, candidate := range sites {
		if candidate.ID == siteID {
			site, found = candidate, true
			break
		}
	}
	if !found {
		problem(w, 404, "site_not_found", "站点不存在")
		return
	}
	// A Sub2API account created with a management credential must not split one
	// upstream user across two local accounts: that would fork concurrency,
	// cooldowns and billing. An unreachable upstream still allows creating the
	// account, but a credential the upstream explicitly rejects must not be
	// stored, and the identity binding is written in the same transaction as the
	// account so two concurrent requests cannot both win.
	identity := int64(0)
	if site.Platform == "sub2api" && in.AccessToken != "" {
		profile, verifyErr := platform.VerifySub2APISession(r.Context(), site, in.AccessToken)
		switch {
		case verifyErr == nil:
			identity = profile.ID
		case errors.Is(verifyErr, platform.ErrManagementUnauthorized):
			problem(w, 400, "invalid_management_credential", "上游拒绝该管理凭证，请检查令牌后重试")
			return
		}
	}
	id, e := s.Store.CreateAccountWithIdentity(r.Context(), domain.Account{SiteID: siteID, Name: in.Name, Enabled: true}, in.AccessToken, identity)
	if errors.Is(e, persistence.ErrSessionAccountDuplicate) {
		problem(w, 409, "session_identity_bound", "该上游用户已在同站点绑定其它账号，请复用原账号或先解除绑定")
		return
	}
	if e != nil {
		s.internal(w, e)
		return
	}
	s.bumpCatalog()
	write(w, 201, map[string]int64{"id": id})
}

func (s *Server) toggleAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		problem(w, 400, "invalid_status", "请提供启停状态")
		return
	}
	e := s.Store.ToggleAccount(r.Context(), id, *in.Enabled)
	if errors.Is(e, sql.ErrNoRows) {
		problem(w, 404, "account_not_found", "账号不存在")
		return
	}
	if e != nil {
		s.internal(w, e)
		return
	}
	s.bumpCatalog()
	write(w, 200, map[string]bool{"ok": true})
}

func (s *Server) accountTokens(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	items, e := s.Store.AccountTokens(r.Context(), id)
	if errors.Is(e, sql.ErrNoRows) {
		problem(w, 404, "account_not_found", "账号不存在")
		return
	}
	if e != nil {
		s.internal(w, e)
		return
	}
	s.enrichAccountTokens(r.Context(), id, items)
	write(w, 200, items)
}

func (s *Server) createAccountToken(w http.ResponseWriter, r *http.Request) {
	accountID, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Name      string `json:"name"`
		APIKey    string `json:"apiKey"`
		IsDefault bool   `json:"isDefault"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.APIKey = strings.TrimSpace(in.APIKey)
	if in.Name == "" || len(in.Name) > 200 || in.APIKey == "" || len(in.APIKey) > 8192 || strings.ContainsAny(in.APIKey, "\r\n") {
		problem(w, 400, "invalid_account_token", "请填写 Key 名称和有效调用密钥")
		return
	}
	id, e := s.Store.CreateAccountToken(r.Context(), accountID, in.Name, in.APIKey, in.IsDefault)
	if errors.Is(e, sql.ErrNoRows) {
		problem(w, 404, "account_not_found", "账号不存在")
		return
	}
	if e != nil {
		s.internal(w, e)
		return
	}
	// New keys are probed automatically unless their site opted out, so a freshly
	// added account discovers and validates models without a manual step.
	if probeErr := s.Store.EnableKeyProbing(r.Context(), id); probeErr != nil {
		s.Logger.With("request_id", diagnostics.RequestID(r.Context())).Warn("admin.key_probe_enable_failed", "token_id", id, "error_class", diagnostics.ErrorClass(probeErr))
	}
	s.bumpCatalog()
	write(w, 201, map[string]int64{"id": id})
}

func (s *Server) toggleAccountToken(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		problem(w, 400, "invalid_status", "请提供启停状态")
		return
	}
	// Enable/disable is a local scheduling switch only; the upstream key is
	// intentionally left untouched so a local pause never changes provider state.
	if e := s.Store.ToggleAccountToken(r.Context(), id, *in.Enabled); e != nil {
		if errors.Is(e, sql.ErrNoRows) {
			problem(w, 404, "account_token_not_found", "账号 Key 不存在")
			return
		}
		s.internal(w, e)
		return
	}
	s.bumpCatalog()
	write(w, 200, map[string]any{"ok": true, "localOnly": true})
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		EnableNew bool `json:"enableNew"`
	}
	// Empty bodies remain compatible with the original discovery endpoint.
	if !decodeOptional(w, r, &in, true) {
		return
	}
	site, account, token, key, e := s.Store.TokenCredential(r.Context(), id)
	if errors.Is(e, sql.ErrNoRows) {
		problem(w, 404, "account_token_not_found", "账号 Key 不存在")
		return
	}
	if e != nil {
		s.internal(w, e)
		return
	}
	if !site.Enabled || !account.Enabled || !token.Enabled || key == "" {
		problem(w, 409, "account_token_disabled", "站点、账号或 Key 已停用或未配置密钥")
		return
	}
	site.SiteOptions, e = s.Store.SiteOptions(r.Context(), site.ID)
	if e != nil {
		s.internal(w, e)
		return
	}
	items, e := platform.ModelsForSite(r.Context(), site, key)
	if e != nil {
		problem(w, 502, "upstream_models_failed", e.Error())
		return
	}
	entries, e := s.Store.RefreshTokenModels(r.Context(), id, items, in.EnableNew)
	if e != nil {
		// Invalid discovery must never partially replace the persisted catalog.
		if len(items) > domain.MaxTokenModels {
			problem(w, 502, "upstream_models_failed", "上游模型数量超过限制")
			return
		}
		for _, name := range items {
			if !domain.ValidModelName(name) {
				problem(w, 502, "upstream_models_failed", "上游模型名称无效")
				return
			}
		}
		s.internal(w, e)
		return
	}
	s.bumpCatalog()
	writeModelCatalog(w, entries)
}

func writeModelCatalog(w http.ResponseWriter, entries []domain.TokenModel) {
	names := []string{}
	for _, entry := range entries {
		if entry.Enabled && entry.Available {
			names = append(names, entry.Name)
		}
	}
	write(w, 200, map[string]any{"models": names, "entries": entries})
}
func (s *Server) modelError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "account_token_not_found", "账号 Key 不存在")
		return
	}
	s.internal(w, err)
}
func (s *Server) storedModels(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	items, err := s.Store.TokenModels(r.Context(), id)
	if err != nil {
		s.modelError(w, err)
		return
	}
	writeModelCatalog(w, items)
}
func (s *Server) toggleModels(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in struct {
		Models  []string `json:"models"`
		Enabled *bool    `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	seen := map[string]bool{}
	if in.Enabled == nil || len(in.Models) == 0 || len(in.Models) > domain.MaxTokenModels {
		problem(w, 400, "invalid_models", "请提供 1–1000 个模型和启停状态")
		return
	}
	for _, name := range in.Models {
		if !domain.ValidModelName(name) || seen[name] {
			problem(w, 400, "invalid_models", "模型名称无效或重复")
			return
		}
		seen[name] = true
	}
	err := s.Store.SetTokenModelsEnabled(r.Context(), id, in.Models, *in.Enabled)
	if errors.Is(err, persistence.ErrInvalidModels) {
		problem(w, 400, "invalid_models", "不能启用尚未记录的模型")
		return
	}
	if err != nil {
		s.modelError(w, err)
		return
	}
	s.bumpCatalog()
	items, err := s.Store.TokenModels(r.Context(), id)
	if err != nil {
		s.modelError(w, err)
		return
	}
	writeModelCatalog(w, items)
}
func (s *Server) probeTargets(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	items, err := s.Store.ProbeTargetModels(r.Context(), id)
	if err != nil {
		s.modelError(w, err)
		return
	}
	write(w, 200, map[string]any{"models": items})
}
func (s *Server) routes(w http.ResponseWriter, r *http.Request) {
	v, e := s.Store.Routes(r.Context())
	if e != nil {
		s.internal(w, e)
		return
	}
	// Only models that some key still carries are meaningful here. A route whose
	// model is still held but whose candidates are all retired must stay visible:
	// it is exactly what the operator has to inspect, disable or fix, and hiding it
	// left the "调度与分发" drawer in a dead end.
	reachable, err := s.Store.ReachableModels(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	visible := make([]domain.Route, 0, len(v))
	for _, route := range v {
		if !reachable[route.Name] {
			continue
		}
		visible = append(visible, route)
	}
	write(w, 200, visible)
}

var modelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,199}$`)

func (s *Server) createRoute(w http.ResponseWriter, r *http.Request) {
	problem(w, 405, "automatic_routes_only", "Routes are generated automatically from upstream model discovery and probes")
}
func fmtChannel(id int64, model string) string { return strconv.FormatInt(id, 10) + ":" + model }
func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	routes, e := s.Store.Routes(r.Context())
	if e != nil {
		s.internal(w, e)
		return
	}
	for _, route := range routes {
		if route.ID == id {
			write(w, 200, routing.Explain(route))
			return
		}
	}
	problem(w, 404, "route_not_found", "路由不存在")
}
func (s *Server) jobs(w http.ResponseWriter, r *http.Request) {
	items, e := s.Store.SyncJobs(r.Context())
	if e != nil {
		s.internal(w, e)
		return
	}
	write(w, 200, items)
}

func decode(w http.ResponseWriter, r *http.Request, target any) bool {
	return decodeOptional(w, r, target, false)
}
func decodeOptional(w http.ResponseWriter, r *http.Request, target any, empty bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		problem(w, 400, "invalid_json", "请求内容无效或超出大小限制")
		return false
	}
	if empty && len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	if jsonsafe.DecodeStrict(raw, target) != nil {
		problem(w, 400, "invalid_json", "请求内容无效或字段重复")
		return false
	}
	return true
}
func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, status int, code, message string) {
	if out, ok := w.(*diagnosticWriter); ok {
		out.code = code
	}
	write(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func spa() http.Handler {
	root, _ := fs.Sub(web.Files, "dist")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" || name == "." {
			name = "index.html"
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
			name = "index.html"
			data, err = fs.ReadFile(root, name)
		}
		if err != nil {
			http.Error(w, "Frontend assets not built. Run npm ci && npm run build in web, then rebuild Go.", 503)
			return
		}
		if t := mime.TypeByExtension(path.Ext(name)); t != "" {
			w.Header().Set("Content-Type", t)
		}
		if name == "index.html" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(data)
	})
}
