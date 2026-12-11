package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"modelharbor/internal/catalog"
	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	protocolpkg "modelharbor/internal/protocol"
	"modelharbor/internal/requestauth"
)

// defaultOutputEstimate prices an omitted output limit for local reservations.
// It is never injected into the upstream payload.
const defaultOutputEstimate = 4096

// billingCooldown bounds how long an account that answered 402 is skipped. The
// credit belongs to the account, so every key of it is skipped for the same
// window; it stays short because a top-up (or the management snapshot sync) can
// restore the balance at any time.
const billingCooldown = 15 * time.Minute

// capacityCooldown bounds how long a channel that answered a capacity refusal
// (502/503 naming a busy queue) is skipped before the next candidate gets the
// call. It is short because the condition is a queue depth, not a broken
// channel, and an upstream Retry-After always wins when it sends one.
const capacityCooldown = 5 * time.Second

// clientFacingError translates an internal attempt/request code into the stable
// code and readable message the downstream client receives. Internal codes stay
// unchanged in logs, request records and the admin UI; only the wire contract is
// translated, and only for codes whose literal value describes gateway-internal
// state the caller cannot act on.
func clientFacingError(code string) (string, string) {
	switch code {
	case "billing_required":
		// The upstream account this route borrowed is out of credit. Sending the
		// literal invited the caller to top up an account it does not own, so the
		// client gets a neutral gateway outcome instead.
		return "upstream_billing_unavailable", "上游账号余额不足，暂时无法完成请求，请稍后重试"
	case "content_blocked":
		return "content_blocked", "内容被上游安全策略拦截，未生成任何输出"
	case "capability_unsupported":
		// 所有候选渠道都用 400 拒绝了这类请求体：这是"没有渠道支持这个能力"，
		// 客户端要改的是请求本身，而不是重试网关。
		return "capability_unsupported", "当前没有支持工具调用或图片输入的渠道，请稍后重试"
	case "capability_temporarily_failed":
		// 该能力刚刚被上游拒绝、正处于冷却窗口内：渠道本身是好的，换请求形态
		// 或稍后重试即可，不要把它说成"没有渠道支持"。
		return "capability_temporarily_failed", "该能力刚刚被上游拒绝，网关已暂时熔断，请稍后重试或减少请求能力"
	case "image_capability_unsupported":
		// 所有候选渠道都因为图片输入被拒（或仍在 1 小时软熔断窗口内）。这是模型
		// 能力问题，不是网关故障：换模型或稍后重试才有意义。
		return "capability_unsupported", "该模型的当前渠道不支持图片输入，请稍后重试或更换模型"
	case "media_too_large":
		// 请求形状问题：图片太多或太大。客户端需要压缩或分批发送。
		return "media_too_large", "单次请求的图片过多或过大（上限 8 张、base64 合计 16 MiB），请压缩或分批发送"
	case "media_conversion_unsupported":
		// 我们转不了，不是模型不支持：必须与能力失败区分开。
		return "media_conversion_unsupported", "该协议组合暂不支持图片转换"
	case "upstream_capacity_limited":
		// 上游渠道自己说"排队已满/暂时不可用"，请求根本没执行。客户端能做
		// 的只有等一会儿再来，所以给出固定的中文说明和 503 + Retry-After。
		return "upstream_capacity_limited", "上游渠道繁忙，请稍后重试"
	}
	return code, code
}

func proxyError(w http.ResponseWriter, protocol string, status int, code string) {
	if marked, ok := w.(interface{ SetDiagnosticCode(string) }); ok {
		marked.SetDiagnosticCode(code)
	}
	code, message := clientFacingError(code)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if protocol == "gemini" {
		name := "INTERNAL"
		switch status {
		case 400:
			name = "INVALID_ARGUMENT"
		case 401:
			name = "UNAUTHENTICATED"
		case 403:
			name = "PERMISSION_DENIED"
		case 404:
			name = "NOT_FOUND"
		case 429:
			name = "RESOURCE_EXHAUSTED"
		case 503:
			name = "UNAVAILABLE"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": status, "status": name, "message": message}})
		return
	}
	if protocol == "messages" {
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": "api_error", "message": message}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"type": "gateway_error", "code": code, "message": message}})
}
func downstreamCredential(r *http.Request) (string, bool) {
	return requestauth.Credential(r, true, strings.HasPrefix(r.URL.Path, "/v1beta/"))
}
func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	protocol := map[string]string{"/v1/chat/completions": "chat", "/v1/messages": "messages", "/v1/responses": "responses"}[r.URL.Path]
	geminiModel, geminiStream, isGemini := protocolpkg.GeminiPath(r.URL.Path)
	if isGemini {
		protocol = "gemini"
	}
	requestCtx, id, idErr := diagnostics.EnsureRequest(r.Context())
	if idErr != nil {
		proxyError(w, protocol, 503, "request_id_unavailable")
		return
	}
	w.Header().Set("x-request-id", id)
	r = r.WithContext(diagnostics.WithLogger(requestCtx, e.Logger, "request_id", id))
	diagnostics.Log(r.Context(), slog.LevelInfo, "gateway.request_received", "protocol", protocol, "content_length", r.ContentLength)
	keyID := int64(0)
	reject := func(status int, code string) {
		if e.Logger != nil {
			e.Logger.Warn("gateway.request_rejected", "request_id", id, "key_id", keyID, "protocol", protocol, "http_status", status, "error_code", code)
		}
		proxyError(w, protocol, status, code)
	}
	key, ok := downstreamCredential(r)
	if !ok {
		reject(401, "invalid_api_key")
		return
	}
	policy, err := e.Store.AuthenticateDownstream(r.Context(), key)
	if err != nil {
		reject(401, "invalid_api_key")
		return
	}
	keyID = policy.ID
	r = r.WithContext(diagnostics.Enrich(r.Context(), "key_id", keyID))
	if r.Method == "GET" && r.URL.Path == "/v1/models" {
		e.models(w, r, policy)
		return
	}
	// Gemini SDKs list models through /v1beta/models before calling
	// generateContent; without this route a Gemini client cannot start.
	if r.Method == "GET" && r.URL.Path == "/v1beta/models" {
		e.geminiModels(w, r, policy)
		return
	}
	if protocol == "" || r.Method != "POST" {
		reject(404, "unsupported_endpoint")
		return
	}
	// Agent sessions send large prompt histories; the reference implementation
	// allows 32 MiB for text endpoints, which this matches.
	r.Body = http.MaxBytesReader(w, r.Body, 32*1024*1024)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		reject(413, "request_too_large")
		return
	}
	var payload map[string]json.RawMessage
	if jsonsafe.Unmarshal(raw, &payload) != nil || payload == nil {
		reject(400, "invalid_json")
		return
	}
	var model string
	if isGemini {
		payload["model"], _ = json.Marshal(geminiModel)
		payload["stream"], _ = json.Marshal(geminiStream)
	}
	var stream bool
	if json.Unmarshal(payload["model"], &model) != nil || !domain.ValidModelName(model) {
		reject(400, "invalid_model")
		return
	}
	if v, exists := payload["stream"]; exists && json.Unmarshal(v, &stream) != nil {
		reject(400, "invalid_stream")
		return
	}
	// Server-side state must not be sent to an arbitrary different account.
	var binding *persistence.ResponseBinding
	if value := payload["previous_response_id"]; value != nil && string(value) != "null" {
		var previous string
		if protocol != "responses" || json.Unmarshal(value, &previous) != nil || !strings.HasPrefix(previous, "resp_mh_") || !domain.ValidCorrelationID(previous) {
			reject(400, "continuation_state_unavailable")
			return
		}
		v, err := e.Store.ResponseBinding(r.Context(), previous, policy.ID, time.Now())
		if err != nil {
			reject(400, "continuation_state_unavailable")
			return
		}
		binding = &v
		diagnostics.Log(r.Context(), slog.LevelInfo, "gateway.continuation_resolved", "state_ref", diagnostics.Ref(previous), "route_id", v.RouteID, "channel_id", v.ChannelID, "token_id", v.TokenID, "context_bound", v.InputBound)
		payload["previous_response_id"], _ = json.Marshal(v.UpstreamID)
	}
	for _, name := range []string{"conversation", "file_id", "background"} {
		if value := payload[name]; value != nil && string(value) != "null" && string(value) != "false" {
			reject(400, "stateful_feature_not_supported")
			return
		}
	}
	stateCheck := map[string]json.RawMessage{}
	for k, v := range payload {
		if k != "previous_response_id" {
			stateCheck[k] = v
		}
	}
	stateRaw, _ := json.Marshal(stateCheck)
	if hasStateReference(stateRaw) {
		reject(400, "stateful_feature_not_supported")
		return
	}
	if protocol == "responses" {
		if val := payload["store"]; val != nil && string(val) != "null" {
			var enabled bool
			if json.Unmarshal(val, &enabled) != nil {
				reject(400, "invalid_store")
				return
			}
		}
		// Stateless remains the default. Persistence requires a route opt-in and
		// later turns must resolve a Key-scoped platform response ID.
		if binding == nil {
			if val := payload["store"]; val == nil || string(val) == "null" {
				payload["store"] = json.RawMessage("false")
			}
		} else {
			payload["store"] = json.RawMessage("true")
		}
	} else if val := payload["store"]; val != nil && string(val) != "null" {
		// `store` outside Responses asks the provider to keep the conversation;
		// this gateway cannot isolate or later address that state.
		var enabled bool
		if json.Unmarshal(val, &enabled) != nil {
			reject(400, "invalid_store")
			return
		}
		if enabled {
			reject(400, "stateful_feature_not_supported")
			return
		}
	}
	output := int64(0)
	found := false
	if isGemini {
		// Gemini's REST API accepts both spellings of every field. Reading only
		// generationConfig.maxOutputTokens let a `generation_config`
		// (`max_output_tokens`) body bypass the output-limit gate entirely while
		// still reaching the upstream, so the reservation was priced from the
		// injected default while the real answer could be a million tokens.
		configKey, limitKey := "generationConfig", "maxOutputTokens"
		if payload["generation_config"] != nil {
			if payload["generationConfig"] != nil {
				// Two output configurations in one body: the upstream would pick
				// one of them, so neither can be priced.
				reject(400, "invalid_generation_config")
				return
			}
			configKey, limitKey = "generation_config", "max_output_tokens"
		}
		var cfg map[string]json.RawMessage
		if raw := payload[configKey]; raw != nil && string(raw) != "null" {
			if json.Unmarshal(raw, &cfg) != nil {
				reject(400, "invalid_generation_config")
				return
			}
		}
		if cfg == nil {
			cfg = map[string]json.RawMessage{}
		}
		if n, ok := cfg[limitKey]; ok && string(n) != "null" {
			if json.Unmarshal(n, &output) != nil || output < 1 || output > 1000000 {
				reject(400, "invalid_output_limit")
				return
			}
			found = true
		} else {
			output = defaultOutputEstimate
			cfg[limitKey] = json.RawMessage(strconv.FormatInt(defaultOutputEstimate, 10))
			payload[configKey], _ = json.Marshal(cfg)
			found = true
		}
	}
	for _, name := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		// An explicit null means "unspecified"; it must not be rejected as invalid.
		if value := payload[name]; value != nil && string(value) != "null" {
			allowed := protocol == "chat" && (name == "max_tokens" || name == "max_completion_tokens") || protocol == "messages" && name == "max_tokens" || protocol == "responses" && name == "max_output_tokens"
			if !allowed || found {
				reject(400, "invalid_output_limit_field")
				return
			}
			var n int64
			if json.Unmarshal(value, &n) != nil || n < 1 || n > 1000000 {
				reject(400, "invalid_output_limit")
				return
			}
			if !found || n > output {
				output = n
			}
			found = true
		}
	}
	if !found {
		// Chat and Responses accept an omitted output limit and apply the model's
		// own default. Injecting max_tokens=4096 also broke reasoning models that
		// reject max_tokens in favour of max_completion_tokens. messages still
		// requires an explicit bound.
		if protocol == "messages" {
			reject(400, "max_tokens_required")
			return
		}
		// Local reservation estimate only; the upstream payload stays untouched.
		output = defaultOutputEstimate
	}
	if protocol == "chat" && !stream {
		if raw := payload["stream_options"]; raw != nil && string(raw) != "null" {
			reject(400, "invalid_stream_options")
			return
		}
	}
	if protocol == "chat" && chatRejectsRestrictedToolChoice(payload) {
		reject(400, "invalid_tool_choice")
		return
	}
	// Inline images are forwarded as a model capability (see
	// requestFeaturesAllowed), but how much of them one request carries is the
	// caller's responsibility: a body inside the 32 MiB wire cap can still make an
	// upstream decode dozens of full-resolution images. Bounding the count and the
	// base64 volume keeps that answer a client-visible 400, and keeps an oversized
	// image from ever being attributed to the model in the capability evidence.
	if images, size := inlineImageUsage(protocol, gjson.ParseBytes(raw)); images > maxRequestImages || size > maxImageBase64Bytes {
		reject(400, "media_too_large")
		return
	}
	if !requestFeaturesAllowed(raw, policy) {
		reject(400, "non_token_feature_not_supported")
		return
	}
	var prepared *protocolpkg.PreparedRequest
	var prepareErr error
	if binding != nil {
		prepared, prepareErr = protocolpkg.PrepareContinuation(payload, binding.ToolIDs)
	} else {
		prepared, prepareErr = protocolpkg.PrepareRequest(protocol, payload)
	}
	if prepareErr != nil {
		reject(400, "invalid_conversation")
		return
	}
	diagnostics.Log(r.Context(), slog.LevelDebug, "gateway.request_validated", "model", model, "protocol", protocol, "requirements", prepared.Requirements)
	routes, err := e.Store.Routes(r.Context())
	if err != nil {
		reject(503, "storage_unavailable")
		return
	}
	var route domain.Route
	for _, v := range routes {
		if v.Name == model {
			route = v
			break
		}
	}
	// An unknown model is a client address error, while a model that exists but
	// is disabled or not granted to this key is a permission outcome.
	if route.ID == 0 {
		reject(404, "model_not_found")
		return
	}
	if !policy.RouteAllowed(route) {
		reject(403, "model_not_allowed")
		return
	}
	if !route.Enabled {
		reject(403, "model_disabled")
		return
	}
	cfg := *route.Gateway
	var storeState bool
	_ = json.Unmarshal(payload["store"], &storeState)
	if protocol == "responses" && (storeState || binding != nil) {
		if !cfg.AllowContinuation {
			reject(400, "continuation_not_enabled")
			return
		}
		prepared.Continuation = true
		if binding != nil && binding.RouteID != route.ID {
			reject(400, "continuation_state_unavailable")
			return
		}
	}
	if prepared.Continuation && !cfg.AllowContinuation {
		reject(400, "continuation_not_enabled")
		return
	}
	if cfg.MaxAttempts < 1 || cfg.MaxAttempts > 10 || cfg.TimeoutSeconds < 1 || cfg.TimeoutSeconds > 1800 || !StrategyValid(cfg.Strategy) {
		reject(503, "invalid_route_configuration")
		return
	}
	if cfg.MaxContextTokens < 1 || cfg.MaxContextTokens > 20000000 {
		cfg.MaxContextTokens = 20000000
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	ctx = withProtocolHeaders(ctx, protocol, r.Header)
	ctx = diagnostics.Enrich(ctx, "route_id", route.ID, "route_version", route.Version)
	// Conservative local estimate, not a fabricated upstream token count.
	input := int64(len(raw))*2 + 4096
	if binding != nil {
		input += binding.InputBound
	}
	if prepared.Continuation && input+output > cfg.MaxContextTokens {
		reject(400, "continuation_context_limit")
		return
	}
	// The first plan is produced inside the attempt loop: computing it twice only
	// doubled the per-candidate queries and the first result was discarded.
	request := domain.ProxyRequest{ID: id, KeyID: policy.ID, KeyName: policy.Name, RouteID: route.ID, Model: model, Protocol: protocol, Stream: stream, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano), Usage: domain.Usage{Source: "unknown"}, KeySnapshot: policy, RouteSnapshot: cfg}
	// Admit before opening any upstream connection, including requests with no candidates.
	if err = e.Admit(ctx, policy, request); err != nil {
		reject(429, "key_limit_or_budget_exceeded")
		return
	}
	defer e.ReleaseKey(policy.ID)
	// The durable row was admitted as "running", which is what the RPM window
	// counts while planning. Only after admission do we pre-seed the failure
	// outcome for a request that never reaches an upstream; such a finished
	// request is then excluded from RPM because it has no attempt.
	request.Status = "no_candidate"
	request.HTTPStatus = 503
	request.ErrorCode = "no_eligible_upstream"
	w.Header().Set("x-request-id", id)
	// TODO(integration): 由 lead 在合并时接 X-MH-Degraded —— 读 W1 的
	// Decision.Degraded，在全挂兜底成功时设置 X-MH-Degraded: 1。本分支不引用
	// 尚未存在的字段。
	started := time.Now()
	settled, reserved, totalReserve := int64(0), int64(0), int64(0)
	unknown := false
	explicitOnly := true
	committed := false
	finish := func() {
		request.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		request.DurationMs = time.Since(started).Milliseconds()
		request.ReservedMicro = reserved
		if !unknown {
			n := settled
			request.CostMicro = &n
			request.CostSource = "configured_token_prices"
			if explicitOnly && request.AttemptCount > 0 {
				request.CostSource = "explicit_rejection"
			}
		} else {
			request.CostSource = "unknown"
		}
		cleanup, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		finalizeErr := e.Store.FinishProxyRequest(cleanup, request, reserved, settled)
		if err := finalizeErr; err != nil {
			if e.Logger != nil {
				e.Logger.Error("gateway.request_log_finalize_failed", "request_id", id, "route_id", route.ID, "status", request.Status, "error_class", diagnostics.ErrorClass(err))
			}
			// The prior durable reservation remains. Never release possibly consumed funds.
			if !committed {
				reject(503, "request_log_finalize_failed")
				committed = true
			}
		} else if e.Logger != nil {
			e.Logger.Info("gateway.request_finished", "request_id", id, "route_id", route.ID, "route_version", route.Version, "key_id", request.KeyID, "model", request.Model, "protocol", request.Protocol, "status", request.Status, "error_code", request.ErrorCode, "http_status", request.HTTPStatus, "attempts", request.AttemptCount, "duration_ms", request.DurationMs, "cost_source", request.CostSource, "cost_micro", request.CostMicro, "reserved_micro", request.ReservedMicro, "usage_source", request.Usage.Source, "input_tokens", request.Usage.Input, "output_tokens", request.Usage.Output)
		}
		diagnostics.Log(ctx, slog.LevelDebug, "gateway.reservation_finalized", "persisted", finalizeErr == nil, "status", request.Status, "settled_micro", settled, "remaining_reserved_micro", reserved, "outcome_unknown", unknown)
	}
	defer finish()
	excluded := map[int64]bool{}
	maxAttempts := cfg.MaxAttempts
	if prepared.Continuation {
		maxAttempts = 1
	}
	// Only attempts that actually reach the upstream consume the attempt budget;
	// local pre-check rejections (capacity race, stale candidate) are bounded
	// separately so a busy account cannot exhaust the retry budget without ever
	// contacting upstream.
	sent, localRetries := 0, 0
	maxLocal := maxAttempts * 3
	// guard releases an acquired candidate even if a panic unwinds the loop.
	var guard *domain.GatewayCandidate
	defer func() {
		if guard != nil {
			e.Release(*guard)
		}
	}()
	release := func(c domain.GatewayCandidate) {
		e.Release(c)
		guard = nil
	}
	// W4：请求内降级。activePrepared 一旦被替换成"剥离可降级参数"的版本，degraded
	// 就置位并不再复位，所以一个请求最多是"原请求 + 一次降级重试"——不递归、不无限
	// 重试。droppedParams 同时用于响应头和 degrade.retry 事件。
	activePrepared := prepared
	degraded := false
	droppedParams := []string{}
	degradedNonStream := false
	var pendingDegrade *degradeRetryRecord
	// retryChannel 锁住"同渠道重试"的目标渠道：Select 会推进轮转，不锁就未必还
	// 选回刚才那个渠道。
	retryChannel := int64(0)
	// capabilityUnsupported 记下"被所有渠道拒绝的不可降级能力"（B 表），循环出口
	// 用它给出明确的 400。
	capabilityUnsupported := ""
	// attemptRetryAfter 保存最后一次尝试里上游给出的 Retry-After，让最终失败时
	// 告诉客户端的等待窗口与网关自己遵守的一致。
	attemptRetryAfter := time.Duration(0)
	for sent < maxAttempts {
		if localRetries >= maxLocal {
			request.ErrorCode = "candidate_retry_exhausted"
			break
		}
		if ctx.Err() != nil {
			request.Status = "cancelled"
			request.ErrorCode = "request_cancelled"
			if !errors.Is(ctx.Err(), context.Canceled) {
				request.Status = "outcome_unknown"
				request.ErrorCode = "request_deadline_exceeded"
			}
			break
		}
		// Re-read enables and Key authorization before each failover.
		current, authErr := e.Store.AuthenticateDownstream(ctx, key)
		if authErr != nil {
			request.Status = "rejected"
			request.HTTPStatus = 403
			request.ErrorCode = "key_disabled_during_request"
			if e.Logger != nil {
				e.Logger.Warn("gateway.failover_blocked", "request_id", id, "route_id", route.ID, "reason", request.ErrorCode)
			}
			break
		}
		policy = current
		refreshed, err := e.Store.Routes(ctx)
		if err != nil {
			request.ErrorCode = "routing_unavailable"
			if e.Logger != nil {
				e.Logger.Error("gateway.failover_route_read_failed", "request_id", id, "route_id", route.ID, "error_class", diagnostics.ErrorClass(err))
			}
			break
		}
		live := map[int64]domain.Channel{}
		routeFound := false
		for _, v := range refreshed {
			if v.ID == route.ID {
				if prepared.Continuation && (v.Gateway == nil || !v.Gateway.AllowContinuation) {
					request.ErrorCode = "continuation_not_enabled"
					break
				}
				routeFound = true
				route.Enabled = v.Enabled
				for _, c := range v.Channels {
					live[c.ID] = c
				}
				break
			}
		}
		if !routeFound {
			route.Enabled = false
		}
		if request.ErrorCode == "continuation_not_enabled" {
			break
		}
		// Pin model mappings, priority, pricing and strategy to the admission
		// snapshot. Immediate safety disables/removals can only narrow this pool;
		// newly added channels never join an already admitted request.
		for i := range route.Channels {
			c := &route.Channels[i]
			current, exists := live[c.ID]
			if !exists {
				c.Disabled = true
				continue
			}
			c.Disabled = c.Disabled || current.Disabled
			c.SiteEnabled = current.SiteEnabled
			c.AccountEnabled = current.AccountEnabled
			c.TokenEnabled = current.TokenEnabled
			c.HasKey = current.HasKey
			c.ModelDisabled = current.ModelDisabled
		}
		decision, planErr := e.Plan(ctx, policy, route, cfg, protocol, input, output, excluded, activePrepared)
		if planErr != nil {
			request.ErrorCode = "routing_unavailable"
			if e.Logger != nil {
				e.Logger.Error("gateway.failover_plan_failed", "request_id", id, "route_id", route.ID, "error_class", diagnostics.ErrorClass(planErr))
			}
			break
		}
		if binding != nil {
			pinResponseDecision(&decision, *binding)
		}
		request.Decision = decision
		// 全挂兜底：所有候选都在冷却里时 Plan 仍会给出一个候选，这里把"这是降级
		// 结果"显式告诉客户端，便于排查（也避免被当成正常选路）。
		if decision.Degraded {
			w.Header().Set("X-MH-Degraded", "1")
		}
		if sent == 0 && e.Logger != nil {
			e.Logger.Info("gateway.request_admitted", "request_id", id, "route_id", route.ID, "route_version", route.Version, "key_id", policy.ID, "model", model, "protocol", protocol, "stream", stream, "continuation", prepared.Continuation, "strategy", decision.Strategy, "candidate_count", len(decision.Candidates), "eligible_count", eligibleCount(decision.Candidates))
		}
		if e.Logger != nil {
			e.Logger.Debug("gateway.route_decision", "request_id", id, "route_id", route.ID, "route_version", route.Version, "strategy", decision.Strategy, "candidates", candidateDiagnostics(decision.Candidates))
		}
		candidate := e.Select(decision, true)
		if retryChannel != 0 {
			// A 表要求"同一渠道重试一次"：降级后的请求优先回到刚才那个渠道。
			// 它若已不可用（例如被别的请求冷却了），就正常换渠道。
			if pinned := pinnedCandidate(decision, retryChannel); pinned != nil {
				candidate = pinned
			}
			retryChannel = 0
		}
		if candidate == nil {
			if request.AttemptCount == 0 {
				budgetReason := ""
				for _, c := range decision.Candidates {
					if c.Reason == "protocol_conversion_unsupported" {
						request.Status = "rejected"
						request.HTTPStatus = 400
						request.ErrorCode = "protocol_conversion_unsupported"
						break
					}
					if c.Reason == "media_conversion_unsupported" {
						// 我们转不了这类图片（例如目标协议只收 base64），与"模型不支持
						// 图片"是两件事，必须给出不同的错误码。
						request.Status = "rejected"
						request.HTTPStatus = 400
						request.ErrorCode = "media_conversion_unsupported"
						break
					}
					if c.Reason == "request_capability_unverified" {
						request.ErrorCode = "request_capability_unverified"
					}
					if c.Reason == "request_capability_failed" && request.ErrorCode == "no_eligible_upstream" && activePrepared.Requirements.Multimodal && !activePrepared.Requirements.WebSearch {
						// 图片是本次请求唯一要求的软能力，而这条链路上的图片能力刚被
						// 判定失败（1h 软熔断）。这是模型能力问题：客户端换模型或稍后
						// 重试才有意义，不是"网关没有可用上游"。
						request.ErrorCode = "image_capability_unsupported"
						request.Status = "rejected"
						request.HTTPStatus = 400
					}
					if c.Reason == "evidence_failed" && request.ErrorCode == "no_eligible_upstream" {
						// 能力刚刚失败、仍在冷却窗口内：这是客户端可见的 400，
						// 不是"网关没有可用上游"。
						request.ErrorCode = "capability_temporarily_failed"
						request.Status = "rejected"
						request.HTTPStatus = 400
					}
					if c.Reason == "budget_exceeded" || c.Reason == "request_cost_limit" {
						budgetReason = c.Reason
					}
				}
				// Every candidate was filtered by a quota rather than by an outage, so
				// report the quota: "no eligible upstream" told the client to retry
				// against a service that was healthy.
				if budgetReason != "" && request.ErrorCode == "no_eligible_upstream" {
					request.ErrorCode = budgetReason
				}
			}
			if e.Logger != nil {
				e.Logger.Warn("gateway.no_eligible_candidate", "request_id", id, "route_id", route.ID, "route_version", route.Version, "attempt", request.AttemptCount, "strategy", decision.Strategy, "candidates", candidateDiagnostics(decision.Candidates))
			}
			// Keep the status consistent with the reported code: an unverified
			// capability is a client-visible 400, not a generic outage.
			request.HTTPStatus = downstreamStatus(request.ErrorCode, request.HTTPStatus)
			break
		}
		v := *candidate
		diagnostics.Log(ctx, slog.LevelInfo, "gateway.candidate_selected", "attempt", request.AttemptCount+1, "site_id", v.Channel.SiteID, "account_id", v.Channel.AccountID, "token_id", v.Channel.TokenID, "channel_id", v.Channel.ID, "upstream_protocol", v.UpstreamProtocol, "conversion", v.Conversion, "pinned", v.Pinned, "priority", v.Channel.Priority, "reserve_micro", v.ReserveMicro)
		if prepared.Continuation {
			snapshot, snapshotErr := e.Store.ProtocolSnapshot(ctx, v.Channel.TokenID)
			if snapshotErr != nil {
				request.ErrorCode = "continuation_state_unavailable"
				break
			}
			if binding != nil && snapshot != binding.Snapshot {
				request.ErrorCode = "continuation_state_unavailable"
				break
			}
		}
		converted, conversionErr := activePrepared.Body(v.UpstreamProtocol)
		if conversionErr != nil {
			request.Status = "rejected"
			request.HTTPStatus = 400
			request.ErrorCode = "protocol_conversion_unsupported"
			if e.Logger != nil {
				e.Logger.Warn("gateway.request_conversion_failed", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "client_protocol", protocol, "upstream_protocol", v.UpstreamProtocol, "error_class", "unsupported_request_semantics")
			}
			break
		}
		for _, c := range route.Channels {
			if c.TokenID == v.Channel.TokenID && c.UpstreamModel == v.Channel.UpstreamModel {
				excluded[c.ID] = true
			}
		}
		cap, err := e.Store.AccountConcurrencyLimit(ctx, v.Channel.AccountID)
		if err != nil {
			request.ErrorCode = "routing_unavailable"
			break
		}
		if !e.Acquire(v, cap) {
			if e.Logger != nil {
				e.Logger.Info("gateway.candidate_capacity_race", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "account_id", v.Channel.AccountID, "token_id", v.Channel.TokenID)
			}
			localRetries++
			continue
		}
		armed := v
		guard = &armed
		admittedEpoch, epochErr := e.Store.AccountEpoch(ctx, v.Channel.AccountID)
		currentTokenSettings, settingsErr := e.Store.TokenGatewaySettings(ctx, v.Channel.TokenID)
		if epochErr != nil || settingsErr != nil || !reflect.DeepEqual(currentTokenSettings, v.TokenSettings) {
			release(v)
			request.ErrorCode = "upstream_source_changed"
			localRetries++
			continue
		}
		capturedSnapshot, snapshotErr := e.Store.ProtocolSnapshot(ctx, v.Channel.TokenID)
		if snapshotErr != nil {
			release(v)
			request.ErrorCode = "routing_unavailable"
			break
		}
		if prepared.Continuation {
			if snapshotErr != nil || binding != nil && capturedSnapshot != binding.Snapshot {
				release(v)
				request.ErrorCode = "continuation_state_unavailable"
				break
			}
		}
		site, account, token, secret, err := e.Store.TokenCredential(ctx, v.Channel.TokenID)
		if err != nil || !site.Enabled || !account.Enabled || !token.Enabled || secret == "" {
			release(v)
			if e.Logger != nil {
				e.Logger.Warn("gateway.candidate_credential_unavailable", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "account_id", v.Channel.AccountID, "token_id", v.Channel.TokenID, "credential_read_failed", err != nil, "site_enabled", site.Enabled, "account_enabled", account.Enabled, "key_enabled", token.Enabled, "has_credential", secret != "")
			}
			localRetries++
			continue
		}
		if prepared.Continuation {
			freshSettings, settingsErr := e.Store.RouteGatewaySettings(ctx, route)
			if settingsErr != nil || !freshSettings.AllowContinuation {
				release(v)
				request.ErrorCode = "continuation_not_enabled"
				break
			}
			if freshSettings.MaxContextTokens > 0 && input+output > freshSettings.MaxContextTokens {
				release(v)
				request.ErrorCode = "continuation_context_limit"
				break
			}
		}
		// The pinned response id only exists on the host that produced it;
		// rotating to a sibling endpoint would turn every follow-up into a
		// "response not found" from the upstream.
		pinnedBase := prepared.Continuation && binding != nil && binding.BaseURL != ""
		var base string
		var endpointErr error
		if pinnedBase {
			base, endpointErr = continuationBase(site, binding.BaseURL)
		} else {
			base, endpointErr = platform.InferenceBase(site)
		}
		if endpointErr != nil {
			release(v)
			if pinnedBase {
				request.ErrorCode = "continuation_state_unavailable"
				if e.Logger != nil {
					e.Logger.Warn("gateway.continuation_endpoint_unavailable", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "reason", "pinned_endpoint_disabled")
				}
				break
			}
			if e.Logger != nil {
				e.Logger.Warn("gateway.candidate_endpoint_unavailable", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "reason", "invalid_inference_endpoint")
			}
			localRetries++
			continue
		}
		// The body about to be sent speaks the upstream protocol, so overrides
		// must use that protocol's parameter names and accepted subset. The
		// protocol is passed explicitly: guessing it from payload keys let a
		// forged Chat body select the Gemini path.
		attemptPayload := platform.ApplyParamOverrideFor(v.UpstreamProtocol, converted, site.SiteOptions)
		// 客户端要不要流式由它自己决定，upstreamStream 才是这次真正发给上游的形态：
		// stream 被上游拒绝后，降级重试改走非流式，响应再在本地包装成 SSE 返回。
		upstreamStream := stream && !degradedNonStream
		if degradedNonStream {
			attemptPayload["stream"] = json.RawMessage("false")
			delete(attemptPayload, "stream_options")
		}
		// Providers that only accept text/thinking/tool blocks reject replayed
		// server-tool blocks with 400, which would break the whole conversation.
		// Anthropic-native models keep them (their signature restores pages).
		if stripped, stripErr := protocolpkg.StripServerToolHistory(attemptPayload, v.UpstreamProtocol, v.Channel.UpstreamModel); stripErr != nil {
			release(v)
			request.Status = "rejected"
			request.HTTPStatus = 400
			request.ErrorCode = "invalid_conversation"
			break
		} else if stripped {
			diagnostics.Log(ctx, slog.LevelInfo, "gateway.server_tool_history_stripped", "attempt", request.AttemptCount+1, "channel_id", v.Channel.ID, "upstream_model", v.Channel.UpstreamModel, "upstream_protocol", v.UpstreamProtocol)
		}
		if v.UpstreamProtocol == "responses" && !prepared.Continuation {
			attemptPayload["store"] = json.RawMessage("false")
			delete(attemptPayload, "previous_response_id")
		}
		var responseSnapshot persistence.ProtocolSnapshot
		if prepared.Continuation {
			responseSnapshot, err = e.Store.ProtocolSnapshot(ctx, token.ID)
			if err != nil || responseSnapshot != capturedSnapshot || binding != nil && responseSnapshot != binding.Snapshot {
				release(v)
				request.ErrorCode = "continuation_state_unavailable"
				break
			}
			// Source parameters cannot turn persistence off or change pinned history.
			attemptPayload["store"] = json.RawMessage("true")
			if binding != nil {
				attemptPayload["previous_response_id"], _ = json.Marshal(binding.UpstreamID)
			} else {
				delete(attemptPayload, "previous_response_id")
			}
		}
		reserve := int64(0)
		if v.ReserveMicro != nil {
			reserve = *v.ReserveMicro
		}
		if reserve > math.MaxInt64-totalReserve {
			release(v)
			request.ErrorCode = "cost_overflow"
			break
		}
		nextReserve := totalReserve + reserve
		if policy.MaxRequestMicro != nil && nextReserve > *policy.MaxRequestMicro {
			release(v)
			// Skip this candidate instead of aborting: the ceiling is per request,
			// so a cheaper channel on the same route can still satisfy it.
			request.ErrorCode = "request_cost_limit"
			if e.Logger != nil {
				e.Logger.Info("gateway.candidate_over_request_ceiling", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "reserve_micro", reserve, "ceiling_micro", *policy.MaxRequestMicro)
			}
			continue
		}
		seq := request.AttemptCount + 1
		attempt := domain.ProxyAttempt{RequestID: id, Sequence: seq, SiteID: site.ID, AccountID: account.ID, TokenID: token.ID, ChannelID: v.Channel.ID, SiteName: site.Name, AccountName: account.Name, TokenName: token.Name, UpstreamModel: v.Channel.UpstreamModel, Protocol: protocol, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano), Usage: domain.Usage{Source: "unknown"}, Decision: decision}
		attempt.ManagementEpoch = admittedEpoch
		request.AttemptCount = seq
		attempt.UpstreamProtocol = v.UpstreamProtocol
		request.ReservedMicro = nextReserve
		if err = e.Store.RecordAttemptStart(ctx, request, attempt, nextReserve); err != nil {
			request.AttemptCount--
			release(v)
			switch {
			case errors.Is(err, persistence.ErrAttemptStale):
				// The candidate stopped being eligible between planning and the
				// durable record; try another one without spending an attempt.
				request.ErrorCode = "candidate_stale"
				localRetries++
				if e.Logger != nil {
					e.Logger.Info("gateway.candidate_stale", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "attempt", seq)
				}
				continue
			case errors.Is(err, persistence.ErrBudget):
				// The budget is a key-wide ceiling, but the candidate that ran out of
				// headroom is not necessarily the cheapest one: try the rest before
				// telling the client the key is exhausted.
				request.ErrorCode = "key_limit_or_budget_exceeded"
				localRetries++
				if e.Logger != nil {
					e.Logger.Info("gateway.candidate_over_budget", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "attempt", seq)
				}
				continue
			default:
				request.ErrorCode = "attempt_log_unavailable"
			}
			if e.Logger != nil {
				e.Logger.Error("gateway.attempt_admission_failed", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "attempt", seq, "error_code", request.ErrorCode, "error_class", diagnostics.ErrorClass(err))
			}
			break
		}
		sent++
		if e.Logger != nil {
			e.Logger.Info("gateway.attempt_started", "request_id", id, "route_id", route.ID, "route_version", route.Version, "attempt", seq, "channel_id", v.Channel.ID, "account_id", v.Channel.AccountID, "token_id", v.Channel.TokenID, "client_protocol", protocol, "upstream_protocol", v.UpstreamProtocol, "model", model, "upstream_model", v.Channel.UpstreamModel, "stream", stream, "reserved_micro", reserve)
		}
		totalReserve = nextReserve
		attemptPayload["model"], _ = json.Marshal(v.Channel.UpstreamModel)
		if v.UpstreamProtocol == "chat" && upstreamStream {
			attemptPayload["stream_options"] = json.RawMessage("{\"include_usage\":true}")
		}
		// 降级标记必须在上游开始写响应之前设置；失败尝试会在循环出口把它删掉，
		// 免得错误响应上挂着一个"已降级"的头。
		setDegradedParamsHeader(w, droppedParams)
		attemptStart := time.Now()
		priorUnknown := unknown
		unknown = true
		reserved += reserve
		request.Status = "outcome_unknown"
		request.ErrorCode = "upstream_execution_interrupted"
		// stream 被拒后的降级重试用非流式请求，响应先落到缓冲区：上游拒绝时一个
		// 字节都还没发给客户端，所以还能继续换渠道；成功时再在本地包装成 SSE。
		var buffered *bufferedResponse
		relayWriter := http.ResponseWriter(w)
		if degradedNonStream {
			buffered = newBufferedResponse()
			relayWriter = buffered
		}
		result := func() RelayResult {
			defer release(v)
			siteClient := e.SiteClientFor(site)
			relayCtx := diagnostics.Enrich(ctx, "attempt", seq, "site_id", site.ID, "account_id", account.ID, "token_id", token.ID, "channel_id", v.Channel.ID)
			relayCtx = context.WithValue(relayCtx, clientChatIncludeUsageKey{}, chatIncludeUsage(payload))
			if prepared.Continuation {
				observer, cleanup := e.responseObserver(persistence.ResponseBinding{KeyID: policy.ID, RouteID: route.ID, ChannelID: v.Channel.ID, TokenID: token.ID, Model: v.Channel.UpstreamModel, Snapshot: responseSnapshot, BaseURL: base, InputBound: input + output}, relayCtx)
				defer cleanup()
				relayCtx = context.WithValue(relayCtx, responseObserverKey{}, observer)
				if binding != nil {
					relayCtx = context.WithValue(relayCtx, responseParentKey{}, binding.ID)
				}
			}
			return Relay(relayCtx, siteClient, relayWriter, strings.TrimRight(base, "/"), secret, protocol, model, attemptPayload, upstreamStream, v.UpstreamProtocol)
		}()
		if buffered != nil {
			result = flushDegradedStream(ctx, w, buffered, protocol, model, result)
		}
		attempt.DurationMs = time.Since(attemptStart).Milliseconds()
		if e.Logger != nil {
			e.Logger.Info("gateway.attempt_finished", "request_id", id, "route_id", route.ID, "attempt", seq, "channel_id", v.Channel.ID, "account_id", v.Channel.AccountID, "token_id", v.Channel.TokenID, "status", result.Status, "error_code", result.Code, "diagnostic_code", result.DiagnosticCode, "upstream_http_status", result.HTTPStatus, "retry_authorized", result.Retry, "response_committed", result.Committed, "duration_ms", time.Since(attemptStart).Milliseconds(), "ttft_ms", result.TTFTMs, "response_bytes", result.Bytes, "usage_source", result.Usage.Source, "input_tokens", result.Usage.Input, "output_tokens", result.Usage.Output, "client_request_id_present", result.UpstreamClientID != "", "upstream_request_id_present", result.UpstreamID != "")
		}
		committed = result.Committed
		attempt.Status = result.Status
		attempt.HTTPStatus = result.HTTPStatus
		attempt.Reason = result.Code
		attempt.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		attempt.TTFTMs = result.TTFTMs
		attempt.ResponseBytes = result.Bytes
		attempt.UpstreamRequestID = result.UpstreamID
		attempt.UpstreamClientRequestID = result.UpstreamClientID
		attempt.Usage = result.Usage
		attempt.CostMicro = ActualCost(v.Settings, result.Usage)
		attempt.CostSource = "unknown"
		// A rejected request never generated tokens: release the reservation
		// instead of keeping it as an unknown charge that blocks the budget.
		if explicitNoCost(result) {
			zero := int64(0)
			attempt.CostMicro = &zero
			attempt.CostSource = "explicit_rejection"
		} else {
			explicitOnly = false
		}
		if attempt.CostMicro != nil {
			if *attempt.CostMicro > math.MaxInt64-settled {
				unknown = true
			} else {
				settled += *attempt.CostMicro
				reserved -= reserve
				unknown = priorUnknown
			}
			// An explicit zero-cost rejection keeps its own source; overwriting it
			// with "configured_token_prices" pushed 4xx attempts into billing
			// reconciliation and polluted the consumption page coverage.
			if !explicitNoCost(result) && !result.Retry {
				attempt.CostSource = "configured_token_prices"
			}
		} else {
			unknown = true
		}
		logctx, logcancel := context.WithTimeout(context.Background(), 5*time.Second)
		if explicitNoCost(result) && reserve > 0 {
			// Nothing was charged, so give the reservation back to the running
			// total as well; otherwise a retry would double-count it and could trip
			// the per-request limit or the budget. The in-memory total only shrinks
			// after the durable adjustment succeeded, so the two never diverge.
			if adjustErr := e.Store.AdjustRequestReserve(logctx, id, reserve); adjustErr != nil {
				if e.Logger != nil {
					e.Logger.Warn("gateway.reservation_release_failed", "request_id", id, "attempt", seq, "error_class", diagnostics.ErrorClass(adjustErr))
				}
			} else {
				totalReserve -= reserve
				if totalReserve < 0 {
					totalReserve = 0
				}
				request.ReservedMicro = totalReserve
			}
		}
		saveErr := e.Store.SaveAttempt(logctx, attempt)
		// Requested 必须来自 activePrepared：降级剥掉 web_search 之后，这份证据不
		// 能再声称"联网能力通过"。
		e.observeBusiness(ctx, persistence.BusinessObservation{TokenID: token.ID, KeyID: policy.ID, Model: v.Channel.UpstreamModel, Client: protocol, Upstream: v.UpstreamProtocol, Snapshot: capturedSnapshot, Requested: requestFeatures(activePrepared.Requirements, activePrepared.Continuation), Results: requestToolResults(protocol, payload)}, result, time.Since(attemptStart).Milliseconds())
		diagnostics.Log(ctx, slog.LevelInfo, "gateway.attempt_settled", "attempt", seq, "channel_id", v.Channel.ID, "cost_source", attempt.CostSource, "cost_micro", attempt.CostMicro, "remaining_reserved_micro", reserved, "outcome_unknown", unknown, "persisted", saveErr == nil, "cache_read_tokens", result.Usage.CacheRead, "cache_write_tokens", result.Usage.CacheWrite)
		if result.Retry {
			scope := fmt.Sprintf("token:%d", token.ID)
			until := time.Now().Add(time.Minute)
			switch {
			case result.HTTPStatus == 429:
				scope = fmt.Sprintf("account:%d", account.ID)
				delay := result.RetryAfter
				if delay < time.Second {
					delay = 30 * time.Second
				}
				until = time.Now().Add(delay)
			case result.Code == "billing_required":
				// An empty wallet belongs to the account, not to one of its keys:
				// a token-scoped cooldown would keep the next request on a sibling
				// key of the same account and get the same 402. The window is short
				// because the balance can be topped up at any time (and the
				// management snapshot remains the authority on it), while an
				// explicit Retry-After wins when the upstream sends one.
				scope = fmt.Sprintf("account:%d", account.ID)
				until = time.Now().Add(billingCooldown)
				if result.RetryAfter > 0 {
					until = time.Now().Add(result.RetryAfter)
				}
			case result.Code == "upstream_capacity_limited":
				// The queue that is full belongs to one channel, not to the
				// account or the key: cooling the channel keeps the retry from
				// walking straight back into the same busy queue while sibling
				// accounts stay available. Retry-After wins when it was sent.
				scope = fmt.Sprintf("channel:%d", v.Channel.ID)
				delay := result.RetryAfter
				if delay <= 0 {
					delay = capacityCooldown
				}
				until = time.Now().Add(delay)
			}
			if err := e.Store.SetCooldown(logctx, scope, result.Code, until); err != nil {
				saveErr = err
				if e.Logger != nil {
					e.Logger.Error("gateway.cooldown_persist_failed", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "scope_type", strings.SplitN(scope, ":", 2)[0], "error_class", diagnostics.ErrorClass(err))
				}
			} else if e.Logger != nil {
				e.Logger.Warn("gateway.cooldown_applied", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "scope_type", strings.SplitN(scope, ":", 2)[0], "reason", result.Code, "requested_until", until.UTC().Format(time.RFC3339Nano))
			}
		} else if result.Status != "cancelled" && (result.Status == "outcome_unknown" || result.Status == "stream_interrupted" || result.HTTPStatus >= 500) {
			// Affect later logical requests, never replay this ambiguous attempt.
			if err := e.Store.SetCooldown(logctx, fmt.Sprintf("channel:%d", v.Channel.ID), "upstream_temporary_failure", time.Now().Add(15*time.Second)); err != nil {
				saveErr = err
				if e.Logger != nil {
					e.Logger.Error("gateway.cooldown_persist_failed", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "scope_type", "channel", "error_class", diagnostics.ErrorClass(err))
				}
			} else if e.Logger != nil {
				e.Logger.Warn("gateway.cooldown_applied", "request_id", id, "route_id", route.ID, "channel_id", v.Channel.ID, "scope_type", "channel", "reason", "upstream_temporary_failure", "requested_until", time.Now().Add(15*time.Second).UTC().Format(time.RFC3339Nano))
			}
		}
		if saveErr == nil && result.Status != "succeeded" && e.Logger != nil {
			e.Logger.Warn("gateway.failover_decision", "request_id", id, "route_id", route.ID, "attempt", seq, "channel_id", v.Channel.ID, "retry_authorized", result.Retry, "response_committed", result.Committed, "action", func() string {
				if !result.Retry || result.Committed || prepared.Continuation || sent >= maxAttempts {
					return "stop"
				}
				return "continue"
			}(), "reason", result.Code)
		}
		logcancel()
		request.Status = result.Status
		request.HTTPStatus = result.HTTPStatus
		request.ErrorCode = result.Code
		request.Usage = result.Usage
		// The last attempt owns the final error code, so it also owns the wait
		// the client is told about. Earlier attempts must not leak theirs.
		attemptRetryAfter = result.RetryAfter
		if result.Status != "succeeded" {
			// Persist the same status the client receives, so logs, request
			// records and responses cannot disagree.
			request.HTTPStatus = downstreamStatus(result.Code, result.HTTPStatus)
		}
		if saveErr != nil {
			request.ErrorCode = "attempt_log_persist_failed"
			if e.Logger != nil {
				e.Logger.Error("gateway.attempt_persist_failed", "request_id", id, "route_id", route.ID, "attempt", seq, "channel_id", v.Channel.ID, "error_class", diagnostics.ErrorClass(saveErr))
			}
			break
		}
		// 上一次降级重试的结果回来了：无论成败都要留一条 degrade.retry，否则
		// "剥离了参数却没人知道结果"正是这套机制最需要审计的地方。
		if pendingDegrade != nil {
			emitDegradeRetry(ctx, persistence.BusinessObservation{TokenID: token.ID, KeyID: policy.ID, Model: v.Channel.UpstreamModel, Client: protocol, Upstream: v.UpstreamProtocol}, v.Channel.ID, *pendingDegrade, result.Status == "succeeded", result.Code, result.HTTPStatus)
			pendingDegrade = nil
		}
		if result.Status == "succeeded" {
			request.ErrorCode = ""
			break
		}
		// 降级重试也被这个渠道拒了，而且这次拒绝已经无法归因到被剥离的参数上：
		// 换一个上游仍可能接受降级后的请求（docs/probe-redesign.md §3.6 的
		// "失败 → 换下一个渠道"）。保留上游的原始错误码。
		if degraded && !result.Committed && isBodyRejection(result) && attributeBodyRejection(capsOfRequest(activePrepared.Requirements, found), result) == "" {
			if e.Logger != nil {
				e.Logger.Warn("gateway.degraded_retry_failed", "request_id", id, "route_id", route.ID, "attempt", seq, "channel_id", v.Channel.ID, "dropped", droppedParams, "upstream_http_status", result.HTTPStatus)
			}
			continue
		}
		// W4 能力归因：上游用 400/415/422 拒绝的是"这个请求体"，只有当请求确实
		// 要求了某个能力时才可归因。归因结果决定动作：
		//   A 表（可降级）→ 剥离该能力相关参数，同一渠道重试一次；
		//   B 表（不可降级）→ 不剥离（剥离等于答非所问），换下一个渠道。
		// 归因失败时保持原有语义：把上游的 4xx 原样还给客户端。
		if capability := attributeBodyRejection(capsOfRequest(activePrepared.Requirements, found), result); capability != "" {
			e.observeCapabilityBlock(ctx, persistence.BusinessObservation{TokenID: token.ID, KeyID: policy.ID, Model: v.Channel.UpstreamModel, Client: protocol, Upstream: v.UpstreamProtocol}, v.Channel.ID, capability, result)
			if isDegradableCapability(capability) && !degraded {
				next, degradeErr := degradeRequest(protocol, activePrepared, capability)
				if degradeErr == nil {
					degraded = true
					activePrepared = next.prepared
					droppedParams = next.dropped
					degradedNonStream = next.nonStream
					pendingDegrade = &degradeRetryRecord{dropped: next.dropped, capability: capability, trigger: result.Code, httpStatus: result.HTTPStatus}
					// 上游拒的是请求体而不是渠道，所以渠道不进冷却，而且必须回到
					// 候选池里——"同一渠道重试一次"依赖这一点。
					retryChannel = v.Channel.ID
					releaseSameChannel(excluded, route, v)
					if e.Logger != nil {
						e.Logger.Warn("gateway.degrade_retry_started", "request_id", id, "route_id", route.ID, "attempt", seq, "channel_id", v.Channel.ID, "capability", capability, "dropped", next.dropped, "stream_retry_non_stream", next.nonStream, "upstream_http_status", result.HTTPStatus)
					}
					continue
				}
				// 没有可剥离的参数（或剥离后请求不再合法）：这个渠道确实不支持
				// 这个能力，按不可降级处理。
				if e.Logger != nil {
					e.Logger.Warn("gateway.capability_not_degradable", "request_id", id, "route_id", route.ID, "approach", "no_degradable_parameter", "capability", capability, "error_class", diagnostics.ErrorClass(degradeErr))
				}
			}
			// B 表（以及已经降级过一次的 A 表）：不剥离，换下一个渠道。
			if !isDegradableCapability(capability) && capabilityUnsupported == "" {
				capabilityUnsupported = capability
			}
			if e.Logger != nil {
				e.Logger.Warn("gateway.capability_failover", "request_id", id, "route_id", route.ID, "attempt", seq, "channel_id", v.Channel.ID, "capability", capability, "upstream_http_status", result.HTTPStatus)
			}
			continue
		}
		// 协议不存在（端点 404/405）既不是渠道故障，也不是客户端错误：同一条渠道换
		// 一种协议仍可能成功。记下"该协议未提供"，把渠道放回候选池，让下一轮选路
		// 改用其它协议（原生或转换）继续这次请求。渠道不进冷却，也不进恢复探测
		// 梯队——不存在的端点没有"恢复"可言，30 天后由普通复审再发现一次即可。
		if !result.Committed && protocolEndpointAbsent(result) {
			if markErr := e.Store.MarkProtocolUnsupported(ctx, token.ID, v.Channel.UpstreamModel, v.UpstreamProtocol, time.Now()); markErr != nil && e.Logger != nil {
				e.Logger.Warn("gateway.protocol_support_write_failed", "request_id", id, "channel_id", v.Channel.ID, "upstream_protocol", v.UpstreamProtocol, "error_class", diagnostics.ErrorClass(markErr))
			}
			retryChannel = v.Channel.ID
			releaseSameChannel(excluded, route, v)
			if e.Logger != nil {
				e.Logger.Warn("gateway.protocol_failover", "request_id", id, "route_id", route.ID, "attempt", seq, "channel_id", v.Channel.ID, "upstream_protocol", v.UpstreamProtocol, "upstream_http_status", result.HTTPStatus)
			}
			continue
		}
		if !result.Retry || result.Committed {
			break
		}
	}
	if !committed {
		// 所有候选渠道都拒了这类请求体：这是"没有渠道支持这个能力"，不是上游
		// 故障，必须给客户端一个能照着改的 400。只在最后的结局确实是一次请求体
		// 拒绝时才这样映射——否则会把 5xx/超时/取消说成"不支持这个能力"。
		if capabilityUnsupported != "" {
			switch request.ErrorCode {
			case "upstream_request_rejected", "upstream_http_error", "no_eligible_upstream":
				request.Status = "rejected"
				request.ErrorCode = "capability_unsupported"
			}
		}
		// 降级参数头只属于成功响应：失败时把它摘掉，免得错误响应上挂着"已降级"。
		w.Header().Del(degradedParamsHeader)
		// The pre-seeded 503 is only a placeholder. Mapping must be unconditional:
		// gating it on an out-of-range status left budget and continuation codes
		// with a 503 even though downstreamStatus knows their real status.
		request.HTTPStatus = downstreamStatus(request.ErrorCode, request.HTTPStatus)
		// The header must be set before reject/proxyError writes the status line:
		// after that the client can no longer be told when to come back. A
		// throttled or capacity-blocked client gets the upstream's own window
		// when it named one, otherwise the same defaults the gateway just used.
		if delay, ok := downstreamRetryAfter(request.ErrorCode, request.HTTPStatus, attemptRetryAfter); ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(delay.Seconds()))))
		}
		reject(request.HTTPStatus, request.ErrorCode)
		committed = true
	}
}

// explicitNoCost reports attempts whose upstream explicitly produced nothing
// billable, so the reservation is released instead of lingering as an unknown
// charge against the key budget.
//
// "Explicit zero cost" and "not committed" used to be the same test here, which
// only held while every rejection happened before a single byte went downstream.
// A streaming content block breaks that assumption: the 200 + SSE headers are
// already committed when the block frame arrives, so Committed is true even
// though the provider generated nothing. NoCost therefore carries the proof the
// relay established at the frame it read, and Committed stays a pure fact about
// the wire. An attempt that is committed and has no such proof is never treated
// as free: bytes may have been delivered and billed.
func explicitNoCost(r RelayResult) bool {
	if r.NoCost {
		return true
	}
	if r.Committed {
		return false
	}
	switch r.Code {
	// A content block answers 200 with no candidate at all: the provider
	// generated nothing, so the reservation must be released like any other
	// explicit rejection instead of staying as an unknown charge.
	case "upstream_auth_rejected", "upstream_rate_limited", "upstream_request_rejected", "invalid_request", "content_blocked":
		return true
	}
	return r.HTTPStatus >= 400 && r.HTTPStatus < 500 && r.HTTPStatus != 408 && r.HTTPStatus != 499
}

// downstreamStatus keeps upstream semantics instead of collapsing every failure
// into 502, so clients can distinguish bad requests from throttling and outages.
func downstreamStatus(code string, upstream int) int {
	switch code {
	case "upstream_request_rejected", "invalid_request", "invalid_json", "invalid_model",
		"invalid_stream", "invalid_output_limit", "invalid_output_limit_field",
		"max_tokens_required", "invalid_conversation", "invalid_store",
		"stateful_feature_not_supported", "non_token_feature_not_supported",
		"protocol_conversion_unsupported", "continuation_state_unavailable",
		// An image the caller cannot convert is the caller's answer, exactly like
		// the generic conversion failure above; a request whose images exceed the
		// count/size budget is one too.
		"media_conversion_unsupported", "media_too_large",
		"continuation_not_enabled", "continuation_context_limit", "request_capability_unverified",
		// A capability every candidate refused is a client-visible 400: the caller
		// has to change the request (drop tools/images, or use another model).
		"capability_unsupported", "image_capability_unsupported",
		// A capability that failed minutes ago is a temporary client-visible 400
		// as well: waiting or shrinking the request fixes it.
		"capability_temporarily_failed",
		// A content block is the provider's decision about the prompt, so the
		// caller (not the channel) has to change the request.
		"content_blocked":
		return http.StatusBadRequest
	case "upstream_rate_limited", "key_rpm_limit", "key_concurrency_limit",
		"upstream_concurrency_full", "key_limit_or_budget_exceeded",
		// A budget or a per-request ceiling is a client quota, not an outage: the
		// planner's own reasons reached the client as 503 while the same condition
		// on the attempt path was already 429.
		"budget_exceeded", "request_cost_limit", "key_budget_exhausted":
		return http.StatusTooManyRequests
	case "upstream_auth_rejected", "upstream_http_error", "upstream_invalid_json",
		"upstream_invalid_envelope", "upstream_invalid_tool_arguments", "upstream_error_envelope",
		"upstream_response_failed", "upstream_body_incomplete", "upstream_not_sse",
		"upstream_stream_incomplete", "upstream_response_conversion_failed",
		// billing_required means this site's upstream account is out of credit. It
		// is internal billing state, so a 402 must not reach the client: that
		// invites it to top up an account it does not own.
		"billing_required":
		return http.StatusBadGateway
	case "no_eligible_upstream", "routing_unavailable", "storage_unavailable",
		"invalid_route_configuration", "attempt_log_unavailable", "request_log_finalize_failed",
		// A capacity refusal is an outage of the channel's queue, not a bad
		// gateway answer: 503 (with Retry-After) tells the client to come back.
		"upstream_capacity_limited":
		return http.StatusServiceUnavailable
	case "request_deadline_exceeded":
		// The route's own deadline expired. That is a gateway timeout, not a bad
		// upstream answer: a client retries a 504 differently from a 502.
		return http.StatusGatewayTimeout
	}
	if upstream >= 400 && upstream <= 599 {
		return upstream
	}
	return http.StatusBadGateway
}

// downstreamRetryAfter names the wait a failed request advertises through
// Retry-After. Only answers that ask the client to come back carry it: a 429
// keeps its 30s default (the upstream's own Retry-After wins when it sent one,
// because the gateway itself cooled the account for that long), and a capacity
// refusal advertises the window the busy channel was cooled for.
func downstreamRetryAfter(code string, status int, upstream time.Duration) (time.Duration, bool) {
	switch {
	case status == http.StatusTooManyRequests:
		if upstream > 0 {
			return upstream, true
		}
		return 30 * time.Second, true
	case code == "upstream_capacity_limited" && status == http.StatusServiceUnavailable:
		if upstream > 0 {
			return upstream, true
		}
		return capacityCooldown, true
	}
	return 0, false
}

func candidateDiagnostics(candidates []domain.GatewayCandidate) []map[string]any {
	items := make([]map[string]any, 0, len(candidates))
	for _, c := range candidates {
		items = append(items, map[string]any{"channel_id": c.Channel.ID, "account_id": c.Channel.AccountID, "token_id": c.Channel.TokenID, "priority": c.Channel.Priority, "upstream_protocol": c.UpstreamProtocol, "conversion": c.Conversion, "pinned": c.Pinned, "eligible": c.Eligible, "reason": c.Reason, "cooldown_until": c.CooldownUntil, "score": c.Score, "samples": c.Samples})
	}
	return items
}

func eligibleCount(candidates []domain.GatewayCandidate) int {
	n := 0
	for _, candidate := range candidates {
		if candidate.Eligible {
			n++
		}
	}
	return n
}

// maxContentDepth bounds the descent through nested content envelopes. The
// deepest documented envelope is a Messages web_fetch_tool_result, whose media
// block sits two levels down (`content.content`); the cap keeps a hostile body
// from driving unbounded recursion.
const maxContentDepth = 4

// mediaPresent reports whether a documented field actually carries a value. An
// explicit null means "unset" in every dialect, so it is not a payload.
func mediaPresent(value gjson.Result) bool {
	return value.Exists() && value.Type != gjson.Null
}

// modalityMedia reports whether a declared output-modality list asks for a
// non-text asset. An absent or explicit-null field requests nothing, and a list
// naming only text is still priced per token: `["text"]`/`["TEXT"]` was refused
// as multimodal while `["TEXT","IMAGE"]` is the media request to refuse.
func modalityMedia(value gjson.Result) bool {
	if !value.Exists() || value.Type == gjson.Null {
		return false
	}
	if !value.IsArray() {
		return !strings.EqualFold(value.String(), "text")
	}
	for _, item := range value.Array() {
		if item.Type != gjson.String || !strings.EqualFold(item.String(), "text") {
			return true
		}
	}
	return false
}

// contentChildren returns the child envelopes of one content block. Each key is
// a documented protocol field, not a keyword: Messages and Responses wrap nested
// blocks in `content` and `output`, Gemini wraps them in `parts`, and a Gemini
// functionResponse carries its own `parts` one level below the block.
func contentChildren(block gjson.Result) []gjson.Result {
	children := make([]gjson.Result, 0, 4)
	for _, key := range []string{"content", "output", "parts"} {
		children = append(children, block.Get(key).Array()...)
	}
	for _, key := range []string{"functionResponse", "function_response"} {
		if response := block.Get(key); response.IsObject() {
			children = append(children, response.Get("parts").Array()...)
		}
	}
	return children
}

// walkContent visits one content block and the envelopes documented inside it,
// and reports whether any of them satisfies match. Like the callers it serves
// this is a path walk over protocol-owned positions, not a keyword search, so a
// tool schema that merely declares `document` or `audio` is never visited.
func walkContent(block gjson.Result, depth int, match func(gjson.Result) bool) bool {
	if match(block) {
		return true
	}
	if depth >= maxContentDepth {
		return false
	}
	for _, child := range contentChildren(block) {
		if walkContent(child, depth+1, match) {
			return true
		}
	}
	return false
}

// requestFeaturesAllowed reports whether a request only asks for features this
// gateway can carry end to end.
//
// Input media is no longer judged here. Images, documents and inline audio are
// forwarded verbatim on native passthrough, and whether the upstream accepts
// them is the upstream's answer; cost is reconciled from the upstream ledger,
// so "cannot be priced locally" is not a reason to refuse a request.
//
// Two request shapes are still refused:
//   - output media: asking for image or audio output cannot be relayed, because
//     the response envelope validation only understands text and tool calls;
//   - provider-executed tools: they are billed per use upstream, so they keep
//     the explicit operator opt-in.
func requestFeaturesAllowed(raw []byte, policy domain.KeyPolicy) bool {
	if !gjson.ValidBytes(raw) {
		return false
	}
	body := gjson.ParseBytes(raw)
	if !body.IsObject() {
		return true
	}
	paidTools := paidServerToolsUsable(policy)
	// Hosted search is billed per query upstream, so it needs the same explicit
	// operator opt-in as a provider-executed tool. An explicit null is "unset":
	// `"web_search_options": null` is what a client serializes for "no hosted
	// search", and rejecting it refused an otherwise plain text request.
	if mediaPresent(body.Get("web_search_options")) && !paidTools {
		return false
	}
	// Output media. Chat asks through `modalities` or the top-level audio block,
	// Gemini through generationConfig.responseModalities; a list naming only text
	// is ordinary text output.
	if modalityMedia(body.Get("modalities")) || mediaPresent(body.Get("audio")) {
		return false
	}
	for _, key := range []string{"generationConfig", "generation_config"} {
		for _, modalities := range []string{"responseModalities", "response_modalities"} {
			if modalityMedia(body.Get(key).Get(modalities)) {
				return false
			}
		}
	}
	// Tool declarations are read for their own keys only; their schemas are
	// never walked, so a property named `file_id` stays a declaration. An
	// explicit null carries no declaration at all, while a non-array value is
	// still refused as a malformed declaration list.
	tools := body.Get("tools")
	if tools.Exists() && tools.Type != gjson.Null && !tools.IsArray() {
		return false
	}
	for _, tool := range tools.Array() {
		var declaration map[string]any
		if json.Unmarshal([]byte(tool.Raw), &declaration) != nil {
			return false
		}
		// Gemini declares either client functions or a hosted tool. Allowing
		// both in one entry hid the paid tool behind the function declarations.
		if declaration["functionDeclarations"] != nil {
			if len(protocolpkg.GeminiPaidToolKeys(declaration)) > 0 || len(declaration) != 1 {
				return false
			}
			continue
		}
		if len(protocolpkg.GeminiPaidToolKeys(declaration)) > 0 {
			if !paidTools {
				return false
			}
			continue
		}
		typ, _ := declaration["type"].(string)
		// Provider-executed tools (web search, read url, ...) are billed per use
		// by the provider, so they require an explicit operator opt-in.
		if protocolpkg.IsServerToolType(typ) {
			if !paidTools {
				return false
			}
			continue
		}
		if typ != "function" && typ != "custom" {
			if !(declaration["name"] != nil && declaration["input_schema"] != nil && declaration["type"] == nil) {
				return false
			}
		}
	}
	return true
}

// paidServerToolsUsable reports whether this key may call a provider-executed,
// per-use billed tool. The switch alone is not enough: a key with a budget or a
// per-request ceiling would spend money the local estimate never counts, so the
// capability stays off for capped keys.
func paidServerToolsUsable(p domain.KeyPolicy) bool {
	if p.BudgetMicro != nil || p.MaxRequestMicro != nil {
		return false
	}
	return protocolpkg.PaidServerToolsAllowed()
}

// listingClients is the dialect set /v1/models advertises: a model is listed
// when any of the four client protocols can carry it.
var listingClients = []string{"chat", "messages", "responses", "gemini"}

func (e *Engine) models(w http.ResponseWriter, r *http.Request, p domain.KeyPolicy) {
	listed, err := e.visibleModels(r.Context(), p, listingClients)
	if err != nil {
		proxyError(w, "", 503, "storage_unavailable")
		return
	}
	data := make([]map[string]any, 0, len(listed))
	for _, m := range listed {
		data = append(data, map[string]any{"id": m.Name, "object": "model", "owned_by": "modelharbor"})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

type listedModel struct {
	Name string
	// Streaming is true when some reachable path passed streaming evidence; the
	// Gemini dialect derives supportedGenerationMethods from it.
	Streaming bool
}

// visibleModels lists the models this key can call through at least one of the
// given client protocols. /v1/models passes every dialect because a model only
// needs one usable path; /v1beta/models passes only "gemini", because a Gemini
// SDK reads that list as "what generateContent accepts" and must not be handed
// a chat-only model the gateway would reject with no_eligible_upstream.
//
// With a catalog holder wired the per-channel settings come from one in-memory
// snapshot, and the whole answer is memoised until the catalog version moves
// (see models_memo.go). Without a holder — or when its build fails — the store
// answers directly, which keeps this path working before the wiring exists.
func (e *Engine) visibleModels(ctx context.Context, p domain.KeyPolicy, clients []string) ([]listedModel, error) {
	if len(clients) == 0 {
		clients = listingClients
	}
	// One snapshot per listing: every channel must be judged against the same
	// generation of the catalog, and Current must never run per channel.
	facts := e.facts(ctx)
	memoKey := ""
	if facts != nil {
		if key, ok := visibleModelsMemoKey(e.catalogVersion(facts), clients, p); ok {
			if listed, hit := e.modelsMemo.get(key); hit {
				// The slice is shared with the memo: callers only read it.
				return listed, nil
			}
			memoKey = key
		}
	}
	listed, err := e.listVisibleModels(ctx, p, clients, facts)
	if err != nil {
		return nil, err
	}
	if memoKey != "" {
		e.modelsMemo.put(memoKey, listed, modelsMemoTTL)
	}
	return listed, nil
}

// listVisibleModels walks the routes in store order and keeps the ones with at
// least one statically eligible path. The route list is read once per listing,
// not per model or per channel.
func (e *Engine) listVisibleModels(ctx context.Context, p domain.KeyPolicy, clients []string, facts *catalog.Facts) ([]listedModel, error) {
	routes, err := e.Store.Routes(ctx)
	if err != nil {
		return nil, err
	}
	listed := []listedModel{}
	for _, route := range routes {
		if !route.Enabled || !p.RouteAllowed(route) {
			continue
		}
		// Visibility only needs one statically eligible protocol path. Running a
		// full Plan for every dialect multiplied the query count by 4×C.
		visibility := e.modelVisibility(ctx, p, route, *route.Gateway, clients, facts, false)
		if visibility.Visible {
			listed = append(listed, listedModel{Name: route.Name, Streaming: visibility.Streaming})
		}
	}
	return listed, nil
}

// geminiModels serves the Gemini SDK's list endpoint. It is the same catalog
// /v1/models exposes, narrowed to the models the Gemini dialect can actually
// reach, and shaped as ListModels. Pagination is bounded so a client can never
// ask the gateway to materialise an unbounded page.
func (e *Engine) geminiModels(w http.ResponseWriter, r *http.Request, p domain.KeyPolicy) {
	query := r.URL.Query()
	pageSize := 50
	if raw := query.Get("pageSize"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			proxyError(w, "gemini", 400, "invalid_page_size")
			return
		}
		pageSize = n
	}
	offset := 0
	if raw := query.Get("pageToken"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			proxyError(w, "gemini", 400, "invalid_page_token")
			return
		}
		offset = n
	}
	data, err := e.visibleModels(r.Context(), p, []string{"gemini"})
	if err != nil {
		proxyError(w, "gemini", 503, "storage_unavailable")
		return
	}
	if offset > len(data) {
		proxyError(w, "gemini", 400, "invalid_page_token")
		return
	}
	end := offset + pageSize
	next := ""
	if end < len(data) {
		next = strconv.Itoa(end)
	} else {
		end = len(data)
	}
	models := []map[string]any{}
	for _, item := range data[offset:end] {
		// A Gemini SDK calls streamGenerateContent when the method is advertised,
		// so promote it only where streaming evidence actually passed.
		methods := []string{"generateContent"}
		if item.Streaming {
			methods = append(methods, "streamGenerateContent")
		}
		models = append(models, map[string]any{"name": "models/" + item.Name, "displayName": item.Name, "supportedGenerationMethods": methods})
	}
	body := map[string]any{"models": models}
	if next != "" {
		body["nextPageToken"] = next
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// modelVisibilityResult is one route's static verdict for a key. Tokens is filled
// only when the caller asks for it: the listing path stops at the first usable
// channel and never needs the key identities behind the model.
type modelVisibilityResult struct {
	Visible   bool
	Streaming bool
	// Tokens lists the upstream keys that passed every static check and reached at
	// least one of the requested client dialects, de-duplicated and ascending.
	Tokens []int64
}

// modelVisibility answers "may this key call this model through one of these
// client protocols" without loading attempt history, cooldowns, concurrency or
// site options. It also reports whether any reachable path passed streaming
// evidence, which is what the Gemini dialect gates streamGenerateContent on.
//
// facts is the catalog snapshot of the surrounding listing, or nil to read the
// store directly; either way the settings of one channel are never re-resolved
// per client dialect.
func (e *Engine) modelVisibility(ctx context.Context, p domain.KeyPolicy, route domain.Route, cfg domain.RouteGatewaySettings, clients []string, facts *catalog.Facts, wantTokens bool) modelVisibilityResult {
	if !p.Enabled || p.Revoked || p.ExpiresAt != "" && !fresh(p.ExpiresAt) {
		return modelVisibilityResult{}
	}
	settings := map[int64]domain.ChannelGatewaySettings{}
	for _, v := range cfg.Channels {
		settings[v.ChannelID] = v
	}
	visible, streaming := false, false
	tokens := []int64{}
	seenToken := map[int64]bool{}
	for _, c := range route.Channels {
		if c.Disabled || !c.SiteEnabled || !c.AccountEnabled || !c.TokenEnabled || !c.HasKey || c.ModelDisabled {
			continue
		}
		if !p.AllowsSource(c.SiteID, c.AccountID, c.TokenID, c.SiteName, c.AccountName, c.TokenName) {
			continue
		}
		s, ok := settings[c.ID]
		if !ok {
			continue
		}
		ts, err := e.tokenSettings(ctx, facts, c.TokenID)
		if err != nil || ts.BillingMode != "balance" || !fresh(ts.ValidUntil) {
			continue
		}
		if p.MinRate != nil || p.MaxRate != nil {
			// Same basis as the planner (TokenGatewaySettings.WindowRate): the
			// listing must not advertise a model the request path would refuse.
			rate, _ := ts.WindowRate(time.Now())
			if rate == nil {
				continue
			}
			if p.MinRate != nil && *rate < *p.MinRate {
				continue
			}
			if p.MaxRate != nil && *rate > *p.MaxRate {
				continue
			}
		}
		model, err := e.modelSetting(ctx, facts, c.TokenID, c.UpstreamModel)
		if err != nil || !model.Enabled || !model.Available {
			continue
		}
		for _, client := range clients {
			upstream, _, err := e.candidateProtocolFrom(ctx, facts, c, s, client, cfg.AllowConversion, nil)
			if err != nil || upstream == "" {
				continue
			}
			visible = true
			if wantTokens && !seenToken[c.TokenID] {
				seenToken[c.TokenID] = true
				tokens = append(tokens, c.TokenID)
			}
			if streaming {
				continue
			}
			evidence, ok := e.protocolEvidence(ctx, facts, c.TokenID, c.UpstreamModel, client, upstream, "streaming")
			if ok && evidence.Status == "passed" {
				streaming = true
			}
		}
		if visible && streaming && !wantTokens {
			return modelVisibilityResult{Visible: true, Streaming: true}
		}
	}
	if wantTokens {
		sort.Slice(tokens, func(i, j int) bool { return tokens[i] < tokens[j] })
	}
	return modelVisibilityResult{Visible: visible, Streaming: streaming, Tokens: tokens}
}

// tokenSettings reads one upstream key's gateway settings from the snapshot when
// there is one, and from the store otherwise.
func (e *Engine) tokenSettings(ctx context.Context, facts *catalog.Facts, tokenID int64) (domain.TokenGatewaySettings, error) {
	if facts != nil {
		return facts.TokenSettings(ctx, tokenID)
	}
	return e.Store.TokenGatewaySettings(ctx, tokenID)
}

// modelSetting reads one (upstream key, upstream model) switch from the snapshot
// when there is one, and from the store otherwise.
func (e *Engine) modelSetting(ctx context.Context, facts *catalog.Facts, tokenID int64, name string) (domain.TokenModel, error) {
	if facts != nil {
		return facts.ModelSetting(ctx, tokenID, name)
	}
	return e.Store.ModelSetting(ctx, tokenID, name)
}

// protocolEvidence reports one capability proof plus whether the catalog holds a
// row for it at all. The snapshot's boolean means "the row exists", not "it
// passed", so the caller still judges the status; the store fallback reports the
// same thing (a read error is "no row"), which keeps both paths in step.
func (e *Engine) protocolEvidence(ctx context.Context, facts *catalog.Facts, tokenID int64, model, client, upstream, feature string) (domain.ProtocolEvidence, bool) {
	if facts != nil {
		return facts.Evidence(ctx, catalog.EvidenceKey{TokenID: tokenID, Model: model, Client: client, Upstream: upstream, Feature: feature})
	}
	evidence, err := e.Store.ProtocolEvidence(ctx, tokenID, model, client, upstream, feature)
	return evidence, err == nil
}

// hasStateReference reports whether a request addresses upstream server-side
// state this gateway cannot isolate.
//
// Like textCostOnly this is a path whitelist: only the documented positions are
// read. Tool arguments and tool results are caller data, so a Claude Code tool
// whose input happens to carry `prompt`, `container` or `file_id` is not a
// state reference, while a `file_id` in a declared content position still is.
func hasStateReference(raw []byte) bool {
	if !gjson.ValidBytes(raw) {
		return true
	}
	body := gjson.ParseBytes(raw)
	if !body.IsObject() {
		return false
	}
	present := func(value gjson.Result) bool {
		return value.Exists() && value.Type != gjson.Null
	}
	// Server-side resource handles: the upstream would resolve them against its
	// own tenant. An explicit null means "unspecified", so it is not a handle.
	// Gemini's cache handle is read in both protojson spellings, like the media
	// scanner does; a native passthrough would otherwise reuse a cached context
	// that belongs to the site's account.
	for _, key := range []string{"file_id", "item_reference", "previous_response_id", "conversation_id", "container", "mcp_servers", "prompt", "cachedContent", "cached_content"} {
		if present(body.Get(key)) {
			return true
		}
	}
	if body.Get("type").String() == "item_reference" {
		return true
	}
	// statePart judges one content block. `source.file_id` is where a Messages
	// image/document block names an upstream file, and `file.file_id` is the Chat
	// file part's handle; missing the latter left that file unresolved locally.
	statePart := func(part gjson.Result) bool {
		if part.Get("type").String() == "item_reference" {
			return true
		}
		return present(part.Get("file_id")) || present(part.Get("source").Get("file_id")) || present(part.Get("file").Get("file_id"))
	}
	// Chat returns a generated audio asset as messages[].audio; its id names an
	// upstream, tenant-scoped object, exactly like a file handle.
	for _, message := range body.Get("messages").Array() {
		if present(message.Get("audio")) {
			return true
		}
		for _, part := range message.Get("content").Array() {
			if walkContent(part, 0, statePart) {
				return true
			}
		}
	}
	// Tool results and function outputs are read for handles only, never for the
	// free-form payload they return to the model. The walk follows the same
	// documented envelopes as the media scan, so a handle inside a nested
	// web_fetch_tool_result is still a handle.
	for _, item := range body.Get("input").Array() {
		if walkContent(item, 0, statePart) {
			return true
		}
	}
	return false
}

// chatRejectsRestrictedToolChoice reports the documented thinking-mode limit:
// required/named tool_choice is not supported while thinking is explicitly
// enabled. Only explicit thinking is checked, so clients that rely on the
// provider default are not silently rejected.
func chatRejectsRestrictedToolChoice(payload map[string]json.RawMessage) bool {
	var thinking struct {
		Type string `json:"type"`
	}
	if raw := payload["thinking"]; raw != nil {
		if json.Unmarshal(raw, &thinking) != nil || thinking.Type != "enabled" {
			return false
		}
	} else {
		return false
	}
	raw := payload["tool_choice"]
	if raw == nil || string(raw) == "null" {
		return false
	}
	var choice any
	if json.Unmarshal(raw, &choice) != nil {
		return false
	}
	switch value := choice.(type) {
	case string:
		return value == "required"
	case map[string]any:
		return value["type"] == "function" && value["function"] != nil
	}
	return false
}
