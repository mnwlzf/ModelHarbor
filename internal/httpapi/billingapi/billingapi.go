// Package billingapi 提供金额/价格/缓存三类报表与采集状态的管理端点
// （MH-SPEC-07 FR-BILL-013~034；MH-SPEC-10 §3.4；docs/plan-m2.md §4）。
//
// 端点（全部挂在 /api/v1/admin 前缀下，管理鉴权由外层 AdminAuth 负责）：
//   - GET  /consumption、/consumption/records            金额与消费（FR-BILL-013~020）
//   - GET  /pricing、/pricing/records、/pricing/series   价格核查（FR-BILL-021~028）
//   - GET  /cache、/cache/trend                          缓存与复用（FR-BILL-029~034）
//   - GET  /billing-sync                                采集状态（FR-BILL-012/018）
//   - GET/PUT /billing/schedule                          全局采集设置（FR-BILL-003）
//   - GET  /accounts/{id}/billing-scopes                作用域进度
//   - POST /accounts/{id}/billing-resume                恢复（只清 paused，FR-BILL-008）
//   - PUT  /accounts/{id}/billing-options               页大小 20/50/100（FR-BILL-011）
//
// 只读约束（FR-BILL-020）：全部报表/状态读取只查本地库，不调用上游、不写
// billing_reads、不修改账本或任务。写端点只做运维操作，不联网。
//
// 错误码：日期窗口非法 → 400 invalid_range；ID 非正整数 → 400 invalid_filter；
// 分页非法 → 400 invalid_pagination；limit 非法 → 400 invalid_limit；页大小非法
// → 400 invalid_page_size；账号不存在 → 404 account_not_found；存储错误 → 500
// storage_error（错误信封见 MH-SPEC-10 §1.2）。
package billingapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
)

const (
	// queryTimeout 限制单次报表查询，避免慢查询挂住管理面。
	queryTimeout = 10 * time.Second

	defaultPageSize   = persistence.ReportDefaultPageSize
	maxPageSize       = persistence.ReportMaxPageSize
	defaultTrendLimit = persistence.ReportDefaultTrendLimit
	maxTrendLimit     = persistence.ReportMaxTrendLimit
)

// Deps 是本域处理器的依赖；由 internal/app 显式注入，不使用全局变量。
type Deps struct {
	Store  *persistence.Store
	Clock  *bizclock.Clock
	Logger *slog.Logger
	// WorkersEnabled 对应 MODELHARBOR_DISABLE_WORKERS 取反；/billing-sync.enabled 使用。
	WorkersEnabled bool
	// ScheduleFallback is the startup configuration used before the first save.
	// Nil uses the service defaults.
	ScheduleFallback *domain.BillingSchedule
}

// Mount 在管理面子 mux 上注册全部报表/采集状态端点（路径写全，便于外层按前缀鉴权）。
func Mount(mux *http.ServeMux, d Deps) {
	h := &handlers{store: d.Store, logger: d.Logger, workersEnabled: d.WorkersEnabled}
	h.scheduleFallback = domain.DefaultBillingSchedule()
	if d.ScheduleFallback != nil {
		h.scheduleFallback = *d.ScheduleFallback
	}
	if d.Clock != nil {
		h.clock = d.Clock
	} else {
		// 未注入业务时区时退回 UTC，而不是 panic：展示口径可退化，服务不可挂。
		h.clock = bizclock.New(nil)
	}

	mux.HandleFunc("GET /api/v1/admin/consumption", h.handleConsumption)
	mux.HandleFunc("GET /api/v1/admin/profit", h.handleProfit)
	mux.HandleFunc("GET /api/v1/admin/profit/settings", h.handleProfitSettings)
	mux.HandleFunc("PUT /api/v1/admin/profit/settings", h.handlePutProfitSettings)
	mux.HandleFunc("GET /api/v1/admin/consumption/records", h.handleConsumptionRecords)
	mux.HandleFunc("GET /api/v1/admin/pricing", h.handlePricing)
	mux.HandleFunc("GET /api/v1/admin/pricing/records", h.handlePricingRecords)
	mux.HandleFunc("GET /api/v1/admin/pricing/series", h.handlePricingSeries)
	mux.HandleFunc("GET /api/v1/admin/cache", h.handleCache)
	mux.HandleFunc("GET /api/v1/admin/cache/trend", h.handleCacheTrend)
	mux.HandleFunc("GET /api/v1/admin/billing-sync", h.handleBillingSync)
	mux.HandleFunc("GET /api/v1/admin/billing/schedule", h.handleGetBillingSchedule)
	mux.HandleFunc("PUT /api/v1/admin/billing/schedule", h.handlePutBillingSchedule)
	mux.HandleFunc("GET /api/v1/admin/accounts/{id}/billing-scopes", h.handleBillingScopes)
	mux.HandleFunc("POST /api/v1/admin/accounts/{id}/billing-resume", h.handleBillingResume)
	mux.HandleFunc("PUT /api/v1/admin/accounts/{id}/billing-options", h.handleBillingOptions)
}

type handlers struct {
	store            *persistence.Store
	clock            *bizclock.Clock
	logger           *slog.Logger
	workersEnabled   bool
	scheduleFallback domain.BillingSchedule
}

// ----------------------------- 只读报表端点 -----------------------------

// handleConsumption 返回金额与消费报表（FR-BILL-013~019）。
func (h *handlers) handleConsumption(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	f, err := parseReportFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	report, err := h.store.ConsumptionReport(ctx, f, h.clock.Now(), h.clock.Location)
	if err != nil {
		h.writeReportError(w, r, "management.consumption_failed", err)
		return
	}
	h.writeJSON(w, report)
}

// handleConsumptionRecords 返回账单明细（分页，docs/plan-m2.md §4.2）。
func (h *handlers) handleConsumptionRecords(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	f, err := parseReportFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	page, pageSize, err := parsePagination(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	items, err := h.store.ConsumptionRecords(ctx, f, h.clock.Now(), h.clock.Location, page, pageSize)
	if err != nil {
		h.writeReportError(w, r, "management.consumption_records_failed", err)
		return
	}
	h.writeJSON(w, items)
}

// handlePricing 返回价格核查报表（FR-BILL-021~028）。
func (h *handlers) handlePricing(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	f, err := parseReportFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	report, err := h.store.PricingReport(ctx, f, h.clock.Now(), h.clock.Location)
	if err != nil {
		h.writeReportError(w, r, "management.pricing_failed", err)
		return
	}
	h.writeJSON(w, report)
}

// handlePricingRecords 返回逐行单价明细（分页，docs/plan-m2.md §4.3）。
func (h *handlers) handlePricingRecords(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	f, err := parseReportFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	page, pageSize, err := parsePagination(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	items, err := h.store.PricingRecords(ctx, f, h.clock.Now(), h.clock.Location, page, pageSize)
	if err != nil {
		h.writeReportError(w, r, "management.pricing_records_failed", err)
		return
	}
	h.writeJSON(w, items)
}

// handlePricingSeries 返回某模型的按日/按档位单价；model 必填（FR-BILL-027）。
func (h *handlers) handlePricingSeries(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	f, err := parseReportFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	if strings.TrimSpace(f.Model) == "" {
		// 跨模型的折线会把互不相干的单价画在一起：model 必填。
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "价格趋势必须指定 model")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	series, err := h.store.PricingSeries(ctx, f, h.clock.Now(), h.clock.Location)
	if err != nil {
		h.writeReportError(w, r, "management.pricing_series_failed", err)
		return
	}
	h.writeJSON(w, series)
}

// handleCache 返回缓存与复用报表（FR-BILL-029~034）。
func (h *handlers) handleCache(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	f, err := parseReportFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	report, err := h.store.CacheReport(ctx, f, h.clock.Now(), h.clock.Location)
	if err != nil {
		h.writeReportError(w, r, "management.cache_report_failed", err)
		return
	}
	h.writeJSON(w, report)
}

// handleCacheTrend 返回窗口内最近 limit 天的缓存趋势（limit 1–100，默认 31）。
func (h *handlers) handleCacheTrend(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	f, err := parseReportFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	limit, err := parseLimit(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	trend, err := h.store.CacheTrend(ctx, f, h.clock.Now(), h.clock.Location, limit)
	if err != nil {
		h.writeReportError(w, r, "management.cache_trend_failed", err)
		return
	}
	h.writeJSON(w, trend)
}

// ----------------------------- 采集状态端点 -----------------------------

// handleBillingSync 返回采集是否启用、新鲜度与全部作用域进度（FR-BILL-012/018）。
func (h *handlers) handleBillingSync(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	sync, err := h.store.BillingSync(ctx, h.clock.Now(), h.clock.Location, h.workersEnabled)
	if err != nil {
		h.writeReportError(w, r, "management.billing_sync_failed", err)
		return
	}
	h.writeJSON(w, sync)
}

// handleBillingScopes 返回指定账号的采集作用域与页大小；账号不存在 → 404。
func (h *handlers) handleBillingScopes(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	id, ok := parseAccountID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	scopes, err := h.store.BillingAccountScopes(ctx, id, h.clock.Now(), h.clock.Location)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
			return
		}
		h.writeReportError(w, r, "management.billing_scopes_failed", err)
		return
	}
	h.writeJSON(w, scopes)
}

// handleBillingResume 只清 account:<id> 的 paused，保留 cooldown 与小时预算
// （FR-BILL-008）；账号不存在 → 404 account_not_found。
func (h *handlers) handleBillingResume(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	id, ok := parseAccountID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	if err := h.store.BillingAccountExists(ctx, id); err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
			return
		}
		h.writeReportError(w, r, "management.billing_resume_failed", err)
		return
	}
	if err := h.store.ResumeAccountBilling(ctx, id); err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
			return
		}
		h.writeReportError(w, r, "management.billing_resume_failed", err)
		return
	}
	h.writeJSON(w, domain.BillingResumeResult{AccountID: id, Resumed: true, Paused: false})
}

// handleBillingOptions 更新账号采集页大小（20/50/100，FR-BILL-011）：
// 严格 JSON {pageSize}；非法值 → 400 invalid_page_size；账号不存在 → 404。
func (h *handlers) handleBillingOptions(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	id, ok := parseAccountID(w, r)
	if !ok {
		return
	}
	var in struct {
		PageSize int `json:"pageSize"`
	}
	if err := httpx.Decode(w, r, &in, 0); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "请求体非法："+err.Error())
		return
	}
	if !validBillingPageSize(in.PageSize) {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidPageSize, "请选择每页 20、50 或 100 条")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	if err := h.store.BillingAccountExists(ctx, id); err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
			return
		}
		h.writeReportError(w, r, "management.billing_options_failed", err)
		return
	}
	if err := h.store.SetBillingOptions(ctx, id, in.PageSize); err != nil {
		var invalid *domain.ValidationError
		if errors.As(err, &invalid) {
			httpx.WriteError(w, http.StatusBadRequest, invalid.Code, invalid.Message)
			return
		}
		if errors.Is(err, persistence.ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, domain.CodeAccountNotFound, "账号不存在")
			return
		}
		h.writeReportError(w, r, "management.billing_options_failed", err)
		return
	}
	h.writeJSON(w, domain.BillingOptionsResult{AccountID: id, PageSize: in.PageSize})
}

// ----------------------------- 参数解析 -----------------------------

// parseReportFilter 解析共用窗口与筛选条件（docs/plan-m2.md §4.1）。
// 日期窗口交给持久层按业务时区校验（→ 400 invalid_range）；ID 非正整数在此
// 直接拒绝（→ 400 invalid_filter）；model 大小写归并交给持久层。
func parseReportFilter(r *http.Request) (persistence.ReportFilter, error) {
	var f persistence.ReportFilter
	q := r.URL.Query()
	f.Start = strings.TrimSpace(q.Get("start"))
	f.End = strings.TrimSpace(q.Get("end"))
	f.Model = strings.TrimSpace(q.Get("model"))
	for _, item := range []struct {
		name   string
		target *int64
	}{
		{"siteId", &f.SiteID}, {"accountId", &f.AccountID}, {"tokenId", &f.TokenID}, {"keyId", &f.KeyID},
	} {
		raw := strings.TrimSpace(q.Get(item.name))
		if raw == "" {
			continue
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return f, domain.Invalid(domain.CodeInvalidFilter, "%s 必须是正整数", item.name)
		}
		*item.target = id
	}
	if len(f.Model) > 200 {
		return f, domain.Invalid(domain.CodeInvalidFilter, "model 过长")
	}
	return f, nil
}

// parsePagination 解析 page/pageSize（默认 1/20，pageSize ≤100）；非法 → invalid_pagination。
// 不静默截断越界值：规格要求「超出 → 400」。
func parsePagination(r *http.Request) (page, pageSize int, err error) {
	page, pageSize = 1, defaultPageSize
	if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
		n, e := strconv.Atoi(raw)
		if e != nil || n < 1 || n > persistence.ReportMaxPage {
			return 0, 0, domain.Invalid(domain.CodeInvalidPagination, "page 必须是大于 0 的整数")
		}
		page = n
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("pageSize")); raw != "" {
		n, e := strconv.Atoi(raw)
		if e != nil || n < 1 || n > maxPageSize {
			return 0, 0, domain.Invalid(domain.CodeInvalidPagination, "pageSize 必须在 1–%d 之间", maxPageSize)
		}
		pageSize = n
	}
	return page, pageSize, nil
}

// parseLimit 解析缓存趋势天数（1–100，默认 31）；非法 → invalid_limit。
func parseLimit(r *http.Request) (int, error) {
	limit := defaultTrendLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxTrendLimit {
			return 0, domain.Invalid(domain.CodeInvalidLimit, "limit 必须在 1–%d 之间", maxTrendLimit)
		}
		limit = n
	}
	return limit, nil
}

// parseAccountID 解析路径里的账号 ID；非正整数 → 400 invalid_filter
// （docs/plan-m2.md §4.5 未单列 invalid_id，账号 ID 非法按筛选参数处理）。
func parseAccountID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "账号 ID 必须是正整数")
		return 0, false
	}
	return id, true
}

func validBillingPageSize(size int) bool {
	for _, allowed := range domain.BillingPageSizes {
		if size == allowed {
			return true
		}
	}
	return false
}

// ----------------------------- 响应与错误 -----------------------------

func (h *handlers) storageReady(w http.ResponseWriter) bool {
	if h.store == nil {
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "存储未初始化")
		return false
	}
	return true
}

func (h *handlers) writeJSON(w http.ResponseWriter, value any) {
	httpx.NoStore(w)
	httpx.WriteJSON(w, http.StatusOK, value)
}

// writeParseError 把参数校验错误映射为 400 + 稳定错误码。
func writeParseError(w http.ResponseWriter, err error) {
	var invalid *domain.ValidationError
	if errors.As(err, &invalid) {
		httpx.WriteError(w, http.StatusBadRequest, invalid.Code, invalid.Message)
		return
	}
	httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "查询参数非法")
}

// writeReportError 映射持久层报表错误：参数类 400，其余 500 storage_error。
func (h *handlers) writeReportError(w http.ResponseWriter, r *http.Request, event string, err error) {
	switch {
	case errors.Is(err, persistence.ErrReportInvalidRange):
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidRange,
			"日期范围无效：请选择业务今日前 30 天内的日期，跨度不超过 31 天且不晚于今日")
	case errors.Is(err, persistence.ErrReportInvalidFilter):
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "筛选条件无效")
	case errors.Is(err, persistence.ErrReportInvalidPagination):
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidPagination, "分页参数无效")
	case errors.Is(err, persistence.ErrReportInvalidLimit):
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidLimit, "limit 必须是 1–100 之间的整数")
	default:
		h.writeFailure(w, r, event, err)
	}
}

// writeFailure 统一 500：只记录错误分类与 request_id，不记录查询条件与请求内容
// （NFR-SEC-010 日志脱敏）。
func (h *handlers) writeFailure(w http.ResponseWriter, r *http.Request, event string, err error) {
	if h.logger != nil {
		h.logger.Error(event,
			"request_id", httpx.RequestID(r),
			"error_class", observability.ErrorClass(err),
		)
	}
	httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取计费报表失败")
}
