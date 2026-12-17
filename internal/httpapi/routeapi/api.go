// Package routeapi 提供管理面的路由、网关设置、健康、模型池与探测视图端点。
//
// 需求编号：
//   - MH-SPEC-04 FR-POOL-003/004（路由自动维护与删除不复活）、018（发现额度）、022（决策留痕）、
//     034/035（探测记录与只读页面）
//   - MH-SPEC-05 FR-RT-002/003/006/010/011/018/023（渠道可调项、路由设置、版本快照、预演、
//     策略校验、全冷却兜底、冷却作用域）
//   - MH-SPEC-10 §3.2–§3.3（端点全表）与 §5.1（错误码）
package routeapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/modelpool"
	"modelharbor/internal/persistence"
	"modelharbor/internal/routing"
)

// Deps 是 routeapi 的全部依赖；缺失的可选依赖会降级而不是报错。
type Deps struct {
	Store   *persistence.Store
	Clock   *bizclock.Clock
	Planner *routing.Planner
	Worker  *modelpool.Worker
	// First 是独立首探队列（FR-POOL-038）；未注入时 probe-reset 只重建 pending 证据行。
	First   *modelpool.FirstWorker
	Logger  *slog.Logger
	// Decisions 读取本地探测决策（FR-POOL-022/034），由 *persistence.Store 实现。
	// 未注入时 timeline 只返回探测事件、overview/timeline 的 decisionsAvailable=false，
	// 不返回伪造的决策行；注入后 timeline 按 at 合并事件与决策。
	Decisions DecisionReader
}

// DecisionReader 读取本地探测决策；持久层 *persistence.Store 满足该接口（app 装配注入）。
type DecisionReader interface {
	ListProbeDecisions(ctx context.Context, since time.Time, limit int) ([]domain.ProbeDecision, error)
}

// ProbeDecision 是 domain.ProbeDecision 的别名（保留旧引用可用；定义在 internal/domain）。
type ProbeDecision = domain.ProbeDecision

// 编译期确认持久层满足决策读取接口（app.Build 以 Decisions: store 装配）。
var _ DecisionReader = (*persistence.Store)(nil)

func (d Deps) logger() *slog.Logger {
	if d.Logger != nil {
		return d.Logger
	}
	return slog.Default()
}

func (d Deps) now() time.Time {
	if d.Clock != nil {
		return d.Clock.Now()
	}
	return time.Now().UTC()
}

// clockStartOfToday 返回业务日 00:00 的 UTC 时刻（NFR-COMPAT-001）。
func (d Deps) clockStartOfToday() time.Time {
	if d.Clock != nil {
		return d.Clock.StartOfToday()
	}
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

// Mount 把本域端点挂到管理面 mux 上（前缀 /api/v1/admin）。
func Mount(mux *http.ServeMux, d Deps) {
	// 路由与渠道（FR-RT-001~010）。
	mux.HandleFunc("GET /api/v1/admin/routes", d.handleListRoutes)
	mux.HandleFunc("POST /api/v1/admin/routes", d.handleCreateRouteNotAllowed)
	mux.HandleFunc("PUT /api/v1/admin/routes/{id}", d.handlePutRoute)
	mux.HandleFunc("PATCH /api/v1/admin/routes/{id}", d.handlePatchRoute)
	mux.HandleFunc("DELETE /api/v1/admin/routes/{id}", d.handleDeleteRoute)
	mux.HandleFunc("GET /api/v1/admin/routes/{id}/gateway", d.handleGetRouteGateway)
	mux.HandleFunc("PUT /api/v1/admin/routes/{id}/gateway", d.handlePutRoute)
	mux.HandleFunc("POST /api/v1/admin/routes/{id}/gateway-preview", d.handleGatewayPreview)
	mux.HandleFunc("POST /api/v1/admin/routes/{id}/preview", d.handleRoutePreview)
	mux.HandleFunc("GET /api/v1/admin/routes/{id}/health", d.handleRouteHealth)
	mux.HandleFunc("POST /api/v1/admin/routes/{id}/cooldown-reset", d.handleCooldownReset)

	// 模型池与探测配置（FR-POOL-001/003/018/022）。
	// 注意：GET /tokens/{id}/probe-targets 由 upstreamapi 注册（同一 ServeMux 上重复注册会 panic），
	// 本包只负责 model-pool 配置与 probe-reset。
	mux.HandleFunc("GET /api/v1/admin/model-pools", d.handleModelPools)
	// 模型名称映射（FR-POOL-036/037）：写入同步归并存量路由并递增目录版本。
	mux.HandleFunc("GET /api/v1/admin/model-mappings", d.handleListModelMappings)
	mux.HandleFunc("POST /api/v1/admin/model-mappings", d.handleCreateModelMapping)
	mux.HandleFunc("PUT /api/v1/admin/model-mappings/{id}", d.handleUpdateModelMapping)
	mux.HandleFunc("DELETE /api/v1/admin/model-mappings/{id}", d.handleDeleteModelMapping)
	mux.HandleFunc("GET /api/v1/admin/tokens/{id}/model-pool", d.handleGetTokenModelPool)
	mux.HandleFunc("PUT /api/v1/admin/tokens/{id}/model-pool", d.handlePutTokenModelPool)
	mux.HandleFunc("POST /api/v1/admin/tokens/{id}/probe-reset", d.handleProbeReset)

	// 探测流程视图（只读本地记录，不请求上游，FR-POOL-035）。
	mux.HandleFunc("GET /api/v1/admin/probe-flow/overview", d.handleProbeFlowOverview)
	mux.HandleFunc("GET /api/v1/admin/probe-flow/matrix", d.handleProbeFlowMatrix)
	mux.HandleFunc("GET /api/v1/admin/probe-flow/timeline", d.handleProbeFlowTimeline)
}

// ----------------------------- 小工具 -----------------------------

func writeError(w http.ResponseWriter, status int, code, message string) {
	httpx.WriteError(w, status, code, message)
}

func writeOK(w http.ResponseWriter, value any) {
	httpx.NoStore(w)
	httpx.WriteJSON(w, http.StatusOK, value)
}

// writeStoreError 把仓储错误映射为稳定错误码；返回 true 表示已经写过响应。
func writeStoreError(w http.ResponseWriter, err error, notFoundCode string) bool {
	switch {
	case errors.Is(err, persistence.ErrNotFound):
		writeError(w, http.StatusNotFound, notFoundCode, "记录不存在")
		return true
	case errors.Is(err, persistence.ErrVersionConflict):
		writeError(w, http.StatusConflict, domain.CodeVersionConflict, "版本冲突，请刷新后重试")
		return true
	}
	return false
}

func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := httpx.PathID(r, name)
	if err != nil {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidID, "路径参数非法")
		return 0, false
	}
	return id, true
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := httpx.Decode(w, r, dst, 0); err != nil {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidJSON, "请求体非法："+err.Error())
		return false
	}
	return true
}

// validateRouteSettings 校验 RouteGatewaySettings 的边界（FR-RT-003/022）。
func validateRouteSettings(settings domain.RouteGatewaySettings) error {
	if !domain.StrategyValid(settings.Strategy) {
		return domain.Invalid(domain.CodeInvalidGatewaySettings, "调度策略非法：%s", settings.Strategy)
	}
	if settings.MaxAttempts < 1 || settings.MaxAttempts > 10 {
		return domain.Invalid(domain.CodeInvalidGatewaySettings, "最大尝试次数必须在 1–10 之间")
	}
	if settings.TimeoutSeconds < 10 || settings.TimeoutSeconds > 1800 {
		return domain.Invalid(domain.CodeInvalidGatewaySettings, "全程超时必须在 10–1800 秒之间")
	}
	return nil
}

func writeValidationError(w http.ResponseWriter, err error) {
	var invalid *domain.ValidationError
	if errors.As(err, &invalid) {
		writeError(w, http.StatusBadRequest, invalid.Code, invalid.Message)
		return
	}
	writeError(w, http.StatusInternalServerError, domain.CodeInternalError, "内部错误")
}
