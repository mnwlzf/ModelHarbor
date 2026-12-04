package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	protocolpkg "modelharbor/internal/protocol"
	"modelharbor/internal/requestauth"
	"modelharbor/internal/secure"
)

func proxyError(w http.ResponseWriter, protocol string, status int, code string) {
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
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": status, "status": name, "message": code}})
		return
	}
	if protocol == "messages" {
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": "api_error", "message": code}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"type": "gateway_error", "code": code, "message": code}})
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
	key, ok := downstreamCredential(r)
	if !ok {
		proxyError(w, protocol, 401, "invalid_api_key")
		return
	}
	policy, err := e.Store.AuthenticateDownstream(r.Context(), key)
	if err != nil {
		proxyError(w, protocol, 401, "invalid_api_key")
		return
	}
	if r.Method == "GET" && r.URL.Path == "/v1/models" {
		e.models(w, r, policy)
		return
	}
	if protocol == "" || r.Method != "POST" {
		proxyError(w, protocol, 404, "unsupported_endpoint")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8*1024*1024)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		proxyError(w, protocol, 413, "request_too_large")
		return
	}
	var payload map[string]json.RawMessage
	if jsonsafe.Unmarshal(raw, &payload) != nil || payload == nil {
		proxyError(w, protocol, 400, "invalid_json")
		return
	}
	var model string
	if isGemini {
		payload["model"], _ = json.Marshal(geminiModel)
		payload["stream"], _ = json.Marshal(geminiStream)
	}
	var stream bool
	if json.Unmarshal(payload["model"], &model) != nil || !domain.ValidModelName(model) {
		proxyError(w, protocol, 400, "invalid_model")
		return
	}
	if v, exists := payload["stream"]; exists && json.Unmarshal(v, &stream) != nil {
		proxyError(w, protocol, 400, "invalid_stream")
		return
	}
	// Server-side state must not be sent to an arbitrary different account.
	for _, name := range []string{"previous_response_id", "conversation", "file_id", "background"} {
		if value := payload[name]; value != nil && string(value) != "null" && string(value) != "false" {
			proxyError(w, protocol, 400, "stateful_feature_not_supported")
			return
		}
	}
	if hasStateReference(raw) {
		proxyError(w, protocol, 400, "stateful_feature_not_supported")
		return
	}
	if protocol == "responses" {
		// Responses IDs remain upstream-specific; first release is explicitly stateless.
		payload["store"] = json.RawMessage("false")
	}
	output := int64(0)
	found := false
	if isGemini {
		var cfg map[string]json.RawMessage
		if payload["generationConfig"] != nil {
			if json.Unmarshal(payload["generationConfig"], &cfg) != nil {
				proxyError(w, protocol, 400, "invalid_generation_config")
				return
			}
		}
		if cfg == nil {
			cfg = map[string]json.RawMessage{}
		}
		if n, ok := cfg["maxOutputTokens"]; ok {
			if json.Unmarshal(n, &output) != nil || output < 1 || output > 1000000 {
				proxyError(w, protocol, 400, "invalid_output_limit")
				return
			}
			found = true
		} else {
			output = 4096
			cfg["maxOutputTokens"] = json.RawMessage("4096")
			payload["generationConfig"], _ = json.Marshal(cfg)
			found = true
		}
	}
	for _, name := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		if value := payload[name]; value != nil {
			allowed := protocol == "chat" && (name == "max_tokens" || name == "max_completion_tokens") || protocol == "messages" && name == "max_tokens" || protocol == "responses" && name == "max_output_tokens"
			if !allowed || found {
				proxyError(w, protocol, 400, "invalid_output_limit_field")
				return
			}
			var n int64
			if json.Unmarshal(value, &n) != nil || n < 1 || n > 1000000 {
				proxyError(w, protocol, 400, "invalid_output_limit")
				return
			}
			if !found || n > output {
				output = n
			}
			found = true
		}
	}
	if !found {
		output = 4096
		if protocol == "messages" {
			proxyError(w, protocol, 400, "max_tokens_required")
			return
		}
		name := "max_tokens"
		if protocol == "responses" {
			name = "max_output_tokens"
		}
		payload[name] = json.RawMessage("4096")
	}
	if !textCostOnly(raw) {
		proxyError(w, protocol, 400, "non_token_feature_not_supported")
		return
	}
	if err := protocolpkg.ValidateRequest(protocol, payload); err != nil {
		proxyError(w, protocol, 400, "invalid_conversation")
		return
	}
	routes, err := e.Store.Routes(r.Context())
	if err != nil {
		proxyError(w, protocol, 503, "storage_unavailable")
		return
	}
	var route domain.Route
	for _, v := range routes {
		if v.Name == model && contains(policy.RouteIDs, v.ID) {
			route = v
			break
		}
	}
	if route.ID == 0 {
		proxyError(w, protocol, 403, "model_not_allowed")
		return
	}
	cfg := *route.Gateway
	if cfg.MaxAttempts < 1 || cfg.MaxAttempts > 10 || cfg.TimeoutSeconds < 1 || cfg.TimeoutSeconds > 1800 || !StrategyValid(cfg.Strategy) {
		proxyError(w, protocol, 503, "invalid_route_configuration")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	// Conservative local estimate, not a fabricated upstream token count.
	input := int64(len(raw))*2 + 4096
	decision, err := e.Plan(ctx, policy, route, cfg, protocol, input, output, nil)
	if err != nil {
		proxyError(w, protocol, 503, "routing_unavailable")
		return
	}
	id, err := secure.Token("req_")
	if err != nil {
		proxyError(w, protocol, 503, "request_id_unavailable")
		return
	}
	request := domain.ProxyRequest{ID: id, KeyID: policy.ID, KeyName: policy.Name, RouteID: route.ID, Model: model, Protocol: protocol, Stream: stream, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano), Usage: domain.Usage{Source: "unknown"}, KeySnapshot: policy, RouteSnapshot: cfg, Decision: decision}
	// Admit before opening any upstream connection, including requests with no candidates.
	if err = e.Admit(ctx, policy, request); err != nil {
		proxyError(w, protocol, 429, "key_limit_or_budget_exceeded")
		return
	}
	defer e.ReleaseKey(policy.ID)
	w.Header().Set("x-request-id", id)
	started := time.Now()
	settled, reserved, totalReserve := int64(0), int64(0), int64(0)
	unknown := false
	committed := false
	request.Status = "no_candidate"
	request.HTTPStatus = 503
	request.ErrorCode = "no_eligible_upstream"
	finish := func() {
		request.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		request.DurationMs = time.Since(started).Milliseconds()
		request.ReservedMicro = reserved
		if !unknown {
			n := settled
			request.CostMicro = &n
			request.CostSource = "configured_token_prices"
		} else {
			request.CostSource = "unknown"
		}
		cleanup, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		if err := e.Store.FinishProxyRequest(cleanup, request, reserved, settled); err != nil {
			// The prior durable reservation remains. Never release possibly consumed funds.
			if !committed {
				proxyError(w, protocol, 503, "request_log_finalize_failed")
				committed = true
			}
		}
	}
	defer finish()
	excluded := map[int64]bool{}
	client := e.Client
	if client == nil {
		client = NewHTTPClient()
	}
	for n := 0; n < cfg.MaxAttempts; n++ {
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
			break
		}
		policy = current
		refreshed, err := e.Store.Routes(ctx)
		if err != nil {
			request.ErrorCode = "routing_unavailable"
			break
		}
		live := map[int64]domain.Channel{}
		routeFound := false
		for _, v := range refreshed {
			if v.ID == route.ID {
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
		decision, err = e.Plan(ctx, policy, route, cfg, protocol, input, output, excluded)
		if err != nil {
			request.ErrorCode = "routing_unavailable"
			break
		}
		request.Decision = decision
		candidate := e.Select(decision, true)
		if candidate == nil {
			break
		}
		v := *candidate
		converted, conversionErr := protocolpkg.ConvertRequest(protocol, v.UpstreamProtocol, payload)
		if conversionErr != nil {
			request.Status = "rejected"
			request.HTTPStatus = 400
			request.ErrorCode = "protocol_conversion_unsupported"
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
			continue
		}
		site, account, token, secret, err := e.Store.TokenCredential(ctx, v.Channel.TokenID)
		if err != nil || !site.Enabled || !account.Enabled || !token.Enabled || secret == "" {
			e.Release(v)
			continue
		}
		base, endpointErr := platform.InferenceBase(site)
		if endpointErr != nil {
			e.Release(v)
			continue
		}
		attemptPayload := platform.ApplyParamOverride(converted, site.SiteOptions)
		reserve := int64(0)
		if v.ReserveMicro != nil {
			reserve = *v.ReserveMicro
		}
		if reserve > math.MaxInt64-totalReserve {
			e.Release(v)
			request.ErrorCode = "cost_overflow"
			break
		}
		nextReserve := totalReserve + reserve
		if policy.MaxRequestMicro != nil && nextReserve > *policy.MaxRequestMicro {
			e.Release(v)
			request.ErrorCode = "request_cost_limit"
			break
		}
		seq := request.AttemptCount + 1
		attempt := domain.ProxyAttempt{RequestID: id, Sequence: seq, SiteID: site.ID, AccountID: account.ID, TokenID: token.ID, ChannelID: v.Channel.ID, SiteName: site.Name, AccountName: account.Name, TokenName: token.Name, UpstreamModel: v.Channel.UpstreamModel, Protocol: protocol, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano), Usage: domain.Usage{Source: "unknown"}, Decision: decision}
		request.AttemptCount = seq
		attempt.UpstreamProtocol = v.UpstreamProtocol
		request.ReservedMicro = nextReserve
		if err = e.Store.RecordAttemptStart(ctx, request, attempt, nextReserve); err != nil {
			request.AttemptCount--
			e.Release(v)
			if errors.Is(err, persistence.ErrBudget) {
				request.ErrorCode = "key_limit_or_budget_exceeded"
			} else {
				request.ErrorCode = "attempt_log_unavailable"
			}
			break
		}
		totalReserve = nextReserve
		attemptPayload["model"], _ = json.Marshal(v.Channel.UpstreamModel)
		if v.UpstreamProtocol == "chat" && stream {
			attemptPayload["stream_options"] = json.RawMessage("{\"include_usage\":true}")
		}
		attemptStart := time.Now()
		priorUnknown := unknown
		unknown = true
		reserved += reserve
		request.Status = "outcome_unknown"
		request.ErrorCode = "upstream_execution_interrupted"
		result := func() RelayResult {
			defer e.Release(v)
			siteClient := platform.SiteClient(site, client)
			defer siteClient.CloseIdleConnections()
			return Relay(ctx, siteClient, w, strings.TrimRight(base, "/"), secret, protocol, model, attemptPayload, stream, v.UpstreamProtocol)
		}()
		committed = result.Committed
		attempt.Status = result.Status
		attempt.HTTPStatus = result.HTTPStatus
		attempt.Reason = result.Code
		attempt.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		attempt.DurationMs = time.Since(attemptStart).Milliseconds()
		attempt.TTFTMs = result.TTFTMs
		attempt.ResponseBytes = result.Bytes
		attempt.UpstreamRequestID = result.UpstreamID
		attempt.UpstreamClientRequestID = result.UpstreamClientID
		attempt.Usage = result.Usage
		attempt.CostMicro = ActualCost(v.Settings, result.Usage)
		attempt.CostSource = "unknown"
		// Explicit auth/rate rejections are known not to have generated tokens.
		if result.Retry {
			zero := int64(0)
			attempt.CostMicro = &zero
			attempt.CostSource = "explicit_rejection"
		}
		if attempt.CostMicro != nil {
			if *attempt.CostMicro > math.MaxInt64-settled {
				unknown = true
			} else {
				settled += *attempt.CostMicro
				reserved -= reserve
				unknown = priorUnknown
			}
			if !result.Retry {
				attempt.CostSource = "configured_token_prices"
			}
		} else {
			unknown = true
		}
		logctx, logcancel := context.WithTimeout(context.Background(), 5*time.Second)
		saveErr := e.Store.SaveAttempt(logctx, attempt)
		if result.Retry {
			scope := fmt.Sprintf("token:%d", token.ID)
			until := time.Now().Add(time.Minute)
			if result.HTTPStatus == 429 {
				scope = fmt.Sprintf("account:%d", account.ID)
				delay := result.RetryAfter
				if delay < time.Second {
					delay = 30 * time.Second
				}
				until = time.Now().Add(delay)
			}
			if err := e.Store.SetCooldown(logctx, scope, result.Code, until); err != nil {
				saveErr = err
			}
		} else if result.Status != "cancelled" && (result.Status == "outcome_unknown" || result.Status == "stream_interrupted" || result.HTTPStatus >= 500) {
			// Affect later logical requests, never replay this ambiguous attempt.
			if err := e.Store.SetCooldown(logctx, fmt.Sprintf("channel:%d", v.Channel.ID), "upstream_temporary_failure", time.Now().Add(15*time.Second)); err != nil {
				saveErr = err
			}
		}
		logcancel()
		request.Status = result.Status
		request.HTTPStatus = result.HTTPStatus
		request.ErrorCode = result.Code
		request.Usage = result.Usage
		if result.Status != "succeeded" {
			request.HTTPStatus = 502
		}
		if saveErr != nil {
			request.ErrorCode = "attempt_log_persist_failed"
			break
		}
		if result.Status == "succeeded" {
			request.ErrorCode = ""
			break
		}
		if !result.Retry || result.Committed {
			break
		}
	}
	if !committed {
		proxyError(w, protocol, request.HTTPStatus, request.ErrorCode)
		committed = true
	}
}

func textCostOnly(raw []byte) bool {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			if t, ok := x["type"].(string); ok {
				switch t {
				case "image", "image_url", "input_image", "audio", "input_audio", "file", "input_file", "computer", "web_search", "web_search_preview", "file_search", "code_interpreter":
					return false
				}
			}
			for k, v := range x {
				if k == "file_id" || k == "image_url" || k == "audio" || k == "video" || k == "modalities" {
					return false
				}
				if k == "inlineData" || k == "fileData" || k == "cachedContent" || k == "thoughtSignature" {
					return false
				}
				if k == "tools" {
					tools, ok := v.([]any)
					if !ok {
						return false
					}
					for _, t := range tools {
						obj, ok := t.(map[string]any)
						if !ok {
							return false
						}
						if typ, _ := obj["type"].(string); typ != "function" && typ != "custom" {
							if obj["functionDeclarations"] == nil && !(obj["name"] != nil && obj["input_schema"] != nil && obj["type"] == nil) {
								return false
							}
						}
					}
				}
				if !walk(v) {
					return false
				}
			}
		case []any:
			for _, item := range x {
				if !walk(item) {
					return false
				}
			}
		}
		return true
	}
	return walk(value)
}
func (e *Engine) models(w http.ResponseWriter, r *http.Request, p domain.KeyPolicy) {
	routes, err := e.Store.Routes(r.Context())
	if err != nil {
		proxyError(w, "", 503, "storage_unavailable")
		return
	}
	data := []map[string]any{}
	for _, route := range routes {
		if !route.Enabled || !contains(p.RouteIDs, route.ID) {
			continue
		}
		cfg := *route.Gateway
		seen := false
		for _, protocol := range []string{"chat", "messages", "responses", "gemini"} {
			d, err := e.Plan(r.Context(), p, route, cfg, protocol, 1, 1, nil)
			if err != nil {
				continue
			}
			for _, v := range d.Candidates {
				if v.Eligible || v.Reason == "upstream_auth_rejected" || v.Reason == "upstream_rate_limited" || v.Reason == "upstream_concurrency_full" || v.Reason == "upstream_temporary_failure" {
					seen = true
				}
			}
		}
		if seen {
			data = append(data, map[string]any{"id": route.Name, "object": "model", "owned_by": "modelharbor"})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

func hasStateReference(raw []byte) bool {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return true
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for k, item := range x {
				if k == "file_id" || k == "item_reference" || k == "previous_response_id" || k == "conversation_id" || k == "encrypted_content" {
					if item != nil {
						return true
					}
				}
				if k == "type" && item == "item_reference" {
					return true
				}
				if walk(item) {
					return true
				}
			}
		case []any:
			for _, item := range x {
				if walk(item) {
					return true
				}
			}
		}
		return false
	}
	return walk(value)
}
