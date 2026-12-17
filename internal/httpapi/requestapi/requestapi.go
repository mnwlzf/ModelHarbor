// Package requestapi 提供请求日志与请求概览的管理端点（MH-SPEC-10 §3.4、
// MH-SPEC-05 FR-RT-032）。
//
// 端点（全部挂在 /api/v1/admin 前缀下，鉴权由外层 AdminAuth 负责）：
//   - GET /requests?page&pageSize&keyId&status&model&switched&from&to
//     返回 {"page","pageSize","total","items"}；pageSize 上限 100。
//   - GET /requests/summary（同筛选）返回 persistence.RequestSummary 的全部字段
//     外加 page / pageSize。
//   - GET /requests/{id} 返回请求记录（含请求详情快照与全部 attempts）。
//
// 查询条件非法一律 400：分页参数 → invalid_pagination，其余筛选 → invalid_filter；
// 时间参数按业务时区解析（NFR-COMPAT-001，httpx.QueryTime + bizclock.Location）。
package requestapi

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

// maxPageSize 是 /requests 的页大小上限（MH-SPEC-10 §1.3：超出 → 400 invalid_pagination）。
const maxPageSize = 100

// defaultPageSize 与 domain.RequestFilter 的默认口径一致。
const defaultPageSize = 20

// queryTimeout 限制单次列表/概览查询，避免慢查询挂住管理面。
const queryTimeout = 10 * time.Second

// Deps 是本域处理器的依赖；由 cmd 层显式注入，不使用全局变量。
type Deps struct {
	Store  *persistence.Store
	Clock  *bizclock.Clock
	Logger *slog.Logger
}

// Mount 在管理面子 mux 上注册请求日志端点（路径写全，便于外层按前缀鉴权）。
func Mount(mux *http.ServeMux, deps Deps) {
	h := &handlers{store: deps.Store, clock: deps.Clock, logger: deps.Logger}
	if h.clock == nil {
		// 未注入业务时区时退回 UTC，而不是 panic：展示口径可退化，服务不可挂。
		h.clock = bizclock.New(nil)
	}
	mux.HandleFunc("GET /api/v1/admin/requests", h.handleList)
	// 字面量模式优先于 {id} 通配，summary 不会被当成 ID（Go 1.22+ ServeMux）。
	mux.HandleFunc("GET /api/v1/admin/requests/summary", h.handleSummary)
	mux.HandleFunc("GET /api/v1/admin/requests/{id}", h.handleDetail)
}

type handlers struct {
	store  *persistence.Store
	clock  *bizclock.Clock
	logger *slog.Logger
}

// listResponse 是 GET /requests 的响应（MH-SPEC-10 §3.4）。
type listResponse struct {
	Page     int                    `json:"page"`
	PageSize int                    `json:"pageSize"`
	Total    int                    `json:"total"`
	Items    []domain.RequestRecord `json:"items"`
}

// summaryResponse 在 persistence.RequestSummary 之上补分页字段；
// 字段名沿用 MySQL/前端既有口径（byStatus/reasons/models/usageKnown/durationMs）。
type summaryResponse struct {
	Page     int `json:"page"`
	PageSize int `json:"pageSize"`
	persistence.RequestSummary
}

func (h *handlers) handleList(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	filter, err := h.parseFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	// 总数不带分页偏移，必须用同一筛选单独统计。
	total, err := h.store.CountRequests(ctx, filter)
	if err != nil {
		h.writeFailure(w, r, "management.requests_count_failed", err)
		return
	}
	items, err := h.store.ListRequests(ctx, filter)
	if err != nil {
		h.writeFailure(w, r, "management.requests_list_failed", err)
		return
	}
	if items == nil {
		items = []domain.RequestRecord{}
	}
	httpx.WriteJSON(w, http.StatusOK, listResponse{
		Page:     filter.Page,
		PageSize: filter.PageSize,
		Total:    total,
		Items:    items,
	})
}

func (h *handlers) handleSummary(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	filter, err := h.parseFilter(r)
	if err != nil {
		writeParseError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	summary, err := h.store.SummarizeRequests(ctx, filter)
	if err != nil {
		h.writeFailure(w, r, "management.requests_summary_failed", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, summaryResponse{
		Page:           filter.Page,
		PageSize:       filter.PageSize,
		RequestSummary: summary,
	})
}

// handleDetail 返回请求详情快照 + 全部 attempts（FR-RT-032）。
// 复用列表项形状，前端可以只维护一个请求类型。
func (h *handlers) handleDetail(w http.ResponseWriter, r *http.Request) {
	if !h.storageReady(w) {
		return
	}
	id, err := httpx.PathID(r, "id")
	if err != nil {
		// MH-SPEC-10 §1.3：路径参数非法 → 400 invalid_id（不是 404）。
		httpx.WriteError(w, http.StatusBadRequest, domain.CodeInvalidID, "请求 ID 必须是正整数")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	record, err := h.store.GetRequest(ctx, id)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, domain.CodeRequestNotFound, "请求不存在")
			return
		}
		h.writeFailure(w, r, "management.request_detail_failed", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, record)
}

// parseFilter 解析并校验列表/概览共用的查询条件（MH-SPEC-10 §3.4）。
//
// 返回 *domain.ValidationError：分页非法 → invalid_pagination，其余 → invalid_filter。
// 不 clamp 越界值：规格要求"超出 → 400"，静默截断会让调用方以为拿到了全量。
func (h *handlers) parseFilter(r *http.Request) (domain.RequestFilter, error) {
	var f domain.RequestFilter
	query := r.URL.Query()

	page, err := httpx.QueryInt(r, "page", 1)
	if err != nil || page < 1 {
		return f, domain.Invalid(domain.CodeInvalidPagination, "page 必须是大于 0 的整数")
	}
	pageSize, err := httpx.QueryInt(r, "pageSize", defaultPageSize)
	if err != nil || pageSize < 1 || pageSize > maxPageSize {
		return f, domain.Invalid(domain.CodeInvalidPagination, "pageSize 必须在 1–%d 之间", maxPageSize)
	}
	f.Page, f.PageSize = page, pageSize

	if raw := strings.TrimSpace(query.Get("keyId")); raw != "" {
		keyID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || keyID <= 0 {
			return f, domain.Invalid(domain.CodeInvalidFilter, "keyId 必须是正整数")
		}
		f.KeyID = keyID
	}
	if raw := strings.TrimSpace(query.Get("status")); raw != "" {
		if !validRequestStatus(raw) {
			return f, domain.Invalid(domain.CodeInvalidFilter, "status 非法：%s", raw)
		}
		f.Status = raw
	}
	if raw := strings.TrimSpace(query.Get("model")); raw != "" {
		f.Model = raw
	}
	if raw := strings.ToLower(strings.TrimSpace(query.Get("platform"))); raw != "" {
		if !domain.IsModelPlatform(raw) {
			return f, domain.Invalid(domain.CodeInvalidFilter, "platform 非法：%s", raw)
		}
		f.Platform = raw
	}
	switched, err := httpx.QueryBool(r, "switched")
	if err != nil {
		return f, domain.Invalid(domain.CodeInvalidFilter, "switched 只能是 true/false/1/0")
	}
	f.Switched = switched

	from, err := httpx.QueryTime(r, "from", h.clock.Location)
	if err != nil {
		return f, domain.Invalid(domain.CodeInvalidFilter, "from 必须是 RFC3339 或 YYYY-MM-DD（业务时区）")
	}
	to, err := httpx.QueryTime(r, "to", h.clock.Location)
	if err != nil {
		return f, domain.Invalid(domain.CodeInvalidFilter, "to 必须是 RFC3339 或 YYYY-MM-DD（业务时区）")
	}
	// 存储用 UTC（NFR-COMPAT-001）：解析出的业务时区时间立刻转 UTC 再比较。
	if from != nil {
		utc := from.UTC()
		f.From = &utc
	}
	if to != nil {
		utc := to.UTC()
		f.To = &utc
	}
	if f.From != nil && f.To != nil && !f.From.Before(*f.To) {
		return f, domain.Invalid(domain.CodeInvalidFilter, "from 必须早于 to")
	}
	return f, nil
}

// validRequestStatus 限定 status 取值为 MH-SPEC-05 §6 的请求状态词。
func validRequestStatus(status string) bool {
	switch status {
	case domain.RequestRunning, domain.RequestSucceeded, domain.RequestFailed,
		domain.RequestUnknown, domain.RequestCancelled:
		return true
	default:
		return false
	}
}

// storageReady 在存储未初始化时统一 500，避免各处理器重复判空。
func (h *handlers) storageReady(w http.ResponseWriter) bool {
	if h.store == nil {
		httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "存储未初始化")
		return false
	}
	return true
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

// writeFailure 统一 500：只记录错误分类与 request_id，不记录查询条件与请求内容
// （NFR-SEC-010 日志脱敏）。
func (h *handlers) writeFailure(w http.ResponseWriter, r *http.Request, event string, err error) {
	if h.logger != nil {
		h.logger.Error(event,
			"request_id", httpx.RequestID(r),
			"error_class", observability.ErrorClass(err),
		)
	}
	httpx.WriteError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取请求日志失败")
}
