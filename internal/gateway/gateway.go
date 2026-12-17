package gateway

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/catalog"
	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/protocol"
	"modelharbor/internal/requestauth"
	"modelharbor/internal/routing"
	"modelharbor/internal/secure"
)

// Deps 是网关的全部依赖；全部由 main 注入，本包不自行构造存储/适配器。
type Deps struct {
	Store   *persistence.Store
	Vault   *secure.Vault
	Clock   *bizclock.Clock
	Config  config.Config
	Logger  *slog.Logger
	Adapter platform.Adapter
	Planner routing.Engine
	Catalog *catalog.Catalog
}

// Gateway 是网关面处理器（MH-SPEC-10 §4）。
//
// 主链路：鉴权 → 解析 → Key 限额 → 规划 → 预占 → 尝试循环 → SSE 中继 → 结算 → 落库
// （MH-SPEC-05 §3）。并发/RPM 计数与冷却是进程内状态 + gateway_cooldowns 表。
type Gateway struct {
	store   *persistence.Store
	vault   *secure.Vault
	clock   *bizclock.Clock
	cfg     config.Config
	log     *slog.Logger
	adapter platform.Adapter
	planner routing.Engine
	catalog *catalog.Catalog

	capacity  *Capacity
	cooldowns *Cooldowns
}

// New 构造网关。
func New(deps Deps) *Gateway {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	clock := deps.Clock
	if clock == nil {
		clock = bizclock.New(time.UTC)
	}
	return &Gateway{
		store:     deps.Store,
		vault:     deps.Vault,
		clock:     clock,
		cfg:       deps.Config,
		log:       logger,
		adapter:   deps.Adapter,
		planner:   deps.Planner,
		catalog:   deps.Catalog,
		capacity:  NewCapacity(),
		cooldowns: NewCooldowns(deps.Store, clock, logger),
	}
}

// Capacity 暴露容量计数器（测试与诊断用）。
func (g *Gateway) Capacity() *Capacity { return g.capacity }

// Cooldowns 暴露冷却管理器（测试与诊断用）。
func (g *Gateway) Cooldowns() *Cooldowns { return g.cooldowns }

// Mount 注册网关端点（MH-SPEC-06 §2 / MH-SPEC-10 §4）。
//
// Go 1.22 mux 不支持冒号通配，Gemini 的 `{model}:generateContent` 用 `/v1beta/`
// 前缀处理器自行解析 path。
func (g *Gateway) Mount(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/chat/completions", g.handleProxy)
	mux.HandleFunc("POST /v1/messages", g.handleProxy)
	mux.HandleFunc("POST /v1/responses", g.handleProxy)
	mux.HandleFunc("POST /v1/messages/count_tokens", g.handleCountTokens)
	mux.HandleFunc("POST /v1beta/", g.handleGemini)
	mux.HandleFunc("GET /v1/models", g.handleModels)
	mux.HandleFunc("GET /v1beta/models", g.handleGeminiModels)
}

// geminiTarget 是 Gemini 路径解析结果（模型在路径上，流式看路径后缀）。
type geminiTarget struct {
	model  string
	stream bool
}

// handleProxy 处理 chat / messages / responses 三个固定路径。
func (g *Gateway) handleProxy(w http.ResponseWriter, r *http.Request) {
	kind := protocol.KindForPath(r.URL.Path)
	if kind == "" {
		g.writeProtocolError(w, protocol.KindChat, http.StatusNotFound, domain.ReasonUnsupportedEndpoint, "未实现的网关端点")
		return
	}
	g.serve(w, r, kind, nil)
}

// handleGemini 处理 POST /v1beta/models/{model}:generateContent[:streamGenerateContent]。
func (g *Gateway) handleGemini(w http.ResponseWriter, r *http.Request) {
	target, ok := parseGeminiTarget(r.URL.Path)
	if !ok {
		g.writeProtocolError(w, protocol.KindGemini, http.StatusNotFound, domain.ReasonUnsupportedEndpoint, "未实现的 Gemini 端点")
		return
	}
	g.serve(w, r, protocol.KindGemini, target)
}

// handleCountTokens 明确拒绝未实现的 count_tokens（FR-PROTO-039）：
// 返回 404 unsupported_endpoint，Anthropic 客户端会退回本地估算。
func (g *Gateway) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	g.writeProtocolError(w, protocol.KindMessages, http.StatusNotFound, domain.ReasonUnsupportedEndpoint, "count_tokens 未实现，客户端应退回本地估算")
}

func parseGeminiTarget(path string) (*geminiTarget, bool) {
	model, stream, ok := protocol.ParseGeminiPath(path)
	if !ok || strings.TrimSpace(model) == "" {
		return nil, false
	}
	return &geminiTarget{model: model, stream: stream}, true
}

// serve 是一次转发请求的完整编排（MH-SPEC-05 §3）。
func (g *Gateway) serve(w http.ResponseWriter, r *http.Request, kind protocol.Kind, target *geminiTarget) {
	ctx := r.Context()
	startedAt := g.clock.Now()
	requestID := httpx.RequestID(r)

	// 1 鉴权：失败按路径协议返回 401/403 信封（FR-PROTO-001）。
	key, err := requestauth.Authenticate(g.store, r)
	if err != nil {
		g.log.Info("gateway.authenticate_failed", "requestId", requestID, "errorCode", authErrorCode(err))
		g.writeAuthError(w, kind, err)
		return
	}

	// 2 读取请求体（32 MiB）+ 解析协议/模型/流式（FR-PROTO-005/006）。
	body, ok := g.readBody(w, r, kind)
	if !ok {
		return
	}
	meta, ok := g.parseRequest(w, kind, body, target)
	if !ok {
		return
	}
	// FR-POOL-036：下游输入的模型名先归一/映射为规范名，再查路由、授权与记账；
	// 渠道仍按自己的原始上游模型名发请求，响应公共模型名写回规范名。
	canonical, err := g.store.ResolveModelName(ctx, meta.model)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		g.log.Error("gateway.model_mapping_unavailable", "requestId", requestID, "protocol", string(kind), "error", err)
		g.writeProtocolError(w, kind, http.StatusServiceUnavailable, domain.ReasonRoutingUnavailable, messageFor(domain.ReasonRoutingUnavailable))
		return
	}
	meta.model = canonical

	// 3 分发 Key 级 RPM 与并发（FR-DK-024）；超限 429，不建请求记录（FR-RT-034）。
	if !g.capacity.AcquireKey(key.ID, key.MaxInflight) {
		g.writeProtocolError(w, kind, http.StatusTooManyRequests, domain.ReasonKeyLimitOrBudgetExceeded, "分发 Key 并发已满")
		return
	}
	defer g.capacity.ReleaseKey(key.ID)
	if !g.capacity.AllowRPM(key.ID, key.MaxRPM) {
		g.writeProtocolError(w, kind, http.StatusTooManyRequests, domain.ReasonKeyLimitOrBudgetExceeded, "分发 Key 每分钟请求数已超限")
		return
	}

	now := g.clock.Now()
	// 4 规划：硬过滤/证据/冷却/预占全部由 Planner 完成（FR-RT-012/015/018）。
	// M3：把真实请求体（转换可行性判定）、已尝试键与上游 Key 在途数交给规划器
	// （plan-m3 §4.1/§5.1、FR-PROTO-011/013、FR-RT-011/016）。
	plan, err := g.planner.Plan(ctx, routing.Input{
		Key:            key,
		KeyID:          key.ID,
		Model:          meta.model,
		ClientProtocol: string(kind),
		InputTokens:    protocol.EstimateInputTokens(kind, body),
		OutputTokens:   protocol.OutputLimit(kind, body),
		RequestBody:    meta.body,
		Attempted:      map[string]bool{},
		BusyTokens:     g.capacity.BusyTokens(),
		TokenInflight:  g.capacity.TokenLoads(),
		Now:            now,
	})
	if err != nil {
		if errors.Is(err, routing.ErrNoEligible) {
			// 路由不存在/无候选：no_eligible_upstream（FR-RT-015/FR-PROTO-026）。
			code := planErrorCode(plan)
			g.log.Info("gateway.no_eligible_candidate",
				"requestId", requestID, "model", meta.model, "protocol", string(kind), "errorCode", code)
			g.writeProtocolError(w, kind, http.StatusServiceUnavailable, code, messageFor(code))
			return
		}
		if ctx.Err() != nil {
			return
		}
		g.log.Error("gateway.plan_failed", "requestId", requestID, "model", meta.model, "protocol", string(kind), "error", err)
		g.writeProtocolError(w, kind, http.StatusServiceUnavailable, domain.ReasonRoutingUnavailable, messageFor(domain.ReasonRoutingUnavailable))
		return
	}
	if _, ok := nextCandidate(plan.Candidates, kind, nil); !ok {
		code := planErrorCode(plan)
		g.log.Info("gateway.no_eligible_candidate",
			"requestId", requestID, "model", meta.model, "protocol", string(kind), "errorCode", code)
		g.writeProtocolError(w, kind, http.StatusServiceUnavailable, code, messageFor(code))
		return
	}

	// 5 预占与请求落库：reserved_micro 取首选候选的估计值（FR-RT-033/034）。
	first, _ := nextCandidate(plan.Candidates, kind, nil)
	keySnapshot := key
	data := domain.RequestData{
		KeyName:     key.Name,
		KeySnapshot: &keySnapshot,
		Model:       meta.model,
		Protocol:    string(kind),
		Stream:      meta.stream,
		Decision: domain.Decision{
			RouteID:      plan.Route.ID,
			RouteVersion: plan.Settings.Version,
			CapturedAt:   now,
			Candidates:   plan.Candidates,
			Degraded:     plan.Degraded,
		},
	}
	requestDBID, err := g.createRequest(ctx, domain.RequestRecord{
		KeyID:         key.ID,
		RouteID:       plan.Route.ID,
		StartedAt:     startedAt,
		Status:        domain.RequestRunning,
		ReservedMicro: first.EstimatedMicro,
		Data:          data,
	})
	if err != nil {
		g.log.Error("gateway.request_create_failed", "requestId", requestID, "error", err)
		g.writeProtocolError(w, kind, http.StatusInternalServerError, domain.CodeStorageError, messageFor(domain.CodeStorageError))
		return
	}

	settings := plan.Settings
	if settings.MaxAttempts == 0 && settings.TimeoutSeconds == 0 && plan.Route.Settings.MaxAttempts > 0 {
		settings = plan.Route.Settings
	}
	settings = settings.Normalize()
	maxAttempts := settings.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if maxAttempts > 10 {
		maxAttempts = 10 // FR-RT-022：1–10
	}
	timeout := time.Duration(settings.TimeoutSeconds) * time.Second
	if timeout < 10*time.Second {
		timeout = 10 * time.Second
	}
	if timeout > 1800*time.Second {
		timeout = 1800 * time.Second
	}

	// 6 尝试循环：只在"明确未执行"（401/403/429/404/405/请求侧转换失败）时换候选
	// （FR-RT-021）；每个 (channel, upstreamProtocol) 最多尝试一次（FR-RT-016）。
	attempted := make(map[string]bool, len(plan.Candidates))
	var final *attemptResult
	for seq := 1; seq <= maxAttempts; seq++ {
		if ctx.Err() != nil {
			// 客户端断开：不重放（FR-RT-021）；预留保留（FR-RT-028）。
			final = &attemptResult{final: true, status: domain.RequestCancelled, settled: nil,
				errorCode: domain.ReasonRequestCancelled, httpStatus: statusClientClosed}
			break
		}
		cand, ok := nextCandidate(plan.Candidates, kind, attempted)
		if !ok {
			final = &attemptResult{final: true, status: domain.RequestFailed, settled: microPtr(0),
				errorCode: domain.ReasonCandidateRetryExhausted, httpStatus: http.StatusServiceUnavailable}
			break
		}
		attempted[candidateAttemptKey(cand, kind)] = true

		// 再次检查 Key 状态：请求期间被停用/吊销 → key_disabled_during_request。
		if fresh, err := g.store.GetKey(ctx, key.ID); err != nil || !keyUsable(fresh, g.clock.Now()) {
			final = &attemptResult{final: true, status: domain.RequestFailed, settled: microPtr(0),
				errorCode: domain.ReasonKeyDisabledDuringRequest, httpStatus: http.StatusForbidden}
			break
		}

		// 上游 Key 并发已满 → 记 upstream_concurrency_full 并换候选（FR-DK-024）。
		tokenSettings, err := g.store.GetTokenSettings(ctx, cand.TokenID)
		limit := 0
		if err == nil {
			limit = tokenSettings.Concurrency
		}
		if !g.capacity.AcquireToken(cand.TokenID, limit) {
			g.recordAttempt(ctx, requestDBID, seq, meta, cand, seq > 1, attemptFailed, domain.AttemptData{
				ErrorCode:  domain.ReasonConcurrencyFull,
				ErrorClass: classCapacity,
			})
			continue
		}
		res := g.runAttempt(ctx, w, r, requestDBID, seq, meta, cand, timeout)
		g.capacity.ReleaseToken(cand.TokenID)
		if res.final {
			final = res
			break
		}
	}
	if final == nil {
		final = &attemptResult{final: true, status: domain.RequestFailed, settled: microPtr(0),
			errorCode: domain.ReasonCandidateRetryExhausted, httpStatus: http.StatusServiceUnavailable}
	}

	// 7 结算与落库（FR-RT-032/035）；成功响应已在 runAttempt 内提交。
	g.finishRequest(ctx, requestDBID, startedAt, &data, final)
	if !final.wroteResponse {
		g.writeProtocolError(w, kind, final.httpStatus, final.errorCode, messageFor(final.errorCode))
	}
}

// nextCandidate 取下一个"可执行且未尝试"的候选。
//
// M3（plan-m3 §5.2 / FR-RT-013）：原生优先由规划器排序保证，网关按候选顺序取第一个
// eligible/all_cooling_fallback 且 (channel, upstreamProtocol) 未尝试的候选，
// **不再跳过 converted**。同一渠道可有多条协议路径（原生 + 转换），已尝试键用
// domain.CandidateKey 区分（FR-RT-016）。
func nextCandidate(candidates []domain.Candidate, kind protocol.Kind, attempted map[string]bool) (domain.Candidate, bool) {
	for _, cand := range candidates {
		if cand.Reason != domain.ReasonEligible && cand.Reason != domain.ReasonAllCoolingFallback {
			continue // FR-RT-015/018：eligible 与全冷却兜底才可执行
		}
		if attempted[candidateAttemptKey(cand, kind)] {
			continue // FR-RT-016：同一 (channel, upstreamProtocol) 链路不重复尝试
		}
		if cand.ClientProtocol != "" && cand.ClientProtocol != string(kind) {
			continue
		}
		return cand, true
	}
	return domain.Candidate{}, false
}

// candidateAttemptKey 是网关尝试循环使用的链路键（FR-RT-016 / FR-POOL-032）。
// 候选未标 upstreamProtocol 时按客户端协议（原生路径）处理，与 recordAttempt 回填一致。
func candidateAttemptKey(cand domain.Candidate, kind protocol.Kind) string {
	return domain.CandidateKey(cand.ChannelID, string(upstreamProtocolOf(cand, kind)))
}

// planErrorCode 把"无候选"翻译成稳定错误码（plan-m3 §5.8 / FR-PROTO-014/026）：
// 候选原因含 media_conversion_unsupported → 媒介码；含 protocol_conversion_unsupported /
// evidence_failed → 协议转换码；其余（含 cost_* 门槛）→ no_eligible_upstream。
func planErrorCode(plan routing.Plan) string {
	var hasMedia, hasProtocol bool
	for _, cand := range plan.Candidates {
		switch cand.Reason {
		case domain.ReasonMediaConversionUnsupported:
			hasMedia = true
		case domain.ReasonProtocolUnsupported, domain.ReasonEvidenceFailed:
			hasProtocol = true
		}
	}
	if hasMedia {
		return domain.ReasonMediaConversionUnsupported
	}
	if hasProtocol {
		return domain.ReasonProtocolUnsupported
	}
	return domain.ReasonNoEligibleUpstream
}

func keyUsable(p domain.KeyPolicy, now time.Time) bool {
	ok, _ := p.KeyStateProblem(now)
	return ok
}

func microPtr(v int64) *int64 { return &v }
