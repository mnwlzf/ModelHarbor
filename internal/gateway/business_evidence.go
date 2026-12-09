package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

type observedReply struct {
	Features  []string
	Calls     []string
	Reasoning bool
}

func replyEvidence(r protocolpkg.Response, stream bool) observedReply {
	v := observedReply{}
	if r.Finish == "length" {
		return v
	}
	// Capabilities are per-transport: a streamed reply proves streaming, not the
	// non-streaming path, and a bare tool call without any text does not prove
	// basic conversation.
	if r.Text != "" {
		if stream {
			v.Features = append(v.Features, "streaming")
		} else {
			v.Features = append(v.Features, "basic")
		}
	}
	if r.Reasoning != "" {
		v.Reasoning = true
		v.Features = append(v.Features, "reasoning")
		if stream {
			v.Features = append(v.Features, "streaming_reasoning")
		}
	}
	if len(r.Calls) > 0 && len(r.Calls) <= 64 {
		seen := map[string]bool{}
		for _, c := range r.Calls {
			if !domain.ValidCorrelationID(c.ID) || seen[c.ID] || c.Name == "" || !json.Valid([]byte(c.Arguments)) {
				return observedReply{}
			}
			seen[c.ID] = true
		}
		for _, c := range r.Calls {
			v.Calls = append(v.Calls, c.ID)
		}
		v.Features = append(v.Features, "tools")
		if stream {
			v.Features = append(v.Features, "streaming_tools")
		}
	}
	return v
}

// requestToolResults extracts the tool-result IDs of the current turn without
// re-decoding the whole request through the strict protocol decoder. Real
// traffic often carries thinking, signatures, continuation or cache markers that
// the decoder deliberately rejects; those requests must still be able to deposit
// passive tool-roundtrip evidence. Only IDs already issued on this chain can
// match, so collecting the latest tool-result turn is enough.
func requestToolResults(p string, payload map[string]json.RawMessage) []string {
	out := []string{}
	appendID := func(id string) {
		if id != "" && domain.ValidCorrelationID(id) {
			out = append(out, id)
		}
	}
	switch p {
	case "chat":
		var body struct {
			Messages []struct {
				Role       string `json:"role"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		if json.Unmarshal(payload["messages"], &body.Messages) != nil {
			return nil
		}
		for i := len(body.Messages) - 1; i >= 0; i-- {
			m := body.Messages[i]
			if m.Role == "assistant" {
				break
			}
			if m.Role == "tool" {
				appendID(m.ToolCallID)
			}
		}
	case "messages":
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if json.Unmarshal(payload["messages"], &body.Messages) != nil {
			return nil
		}
		for i := len(body.Messages) - 1; i >= 0; i-- {
			m := body.Messages[i]
			if m.Role == "assistant" {
				break
			}
			if m.Role != "user" {
				continue
			}
			var blocks []struct {
				Type      string `json:"type"`
				ToolUseID string `json:"tool_use_id"`
			}
			if json.Unmarshal(m.Content, &blocks) != nil {
				// Plain-text user turn: this is a fresh prompt, not a tool reply.
				break
			}
			found := false
			for _, b := range blocks {
				if b.Type == "tool_result" {
					appendID(b.ToolUseID)
					found = true
				}
			}
			if !found {
				// A user message without a tool result is a fresh prompt; older
				// results belong to a previous round-trip and must not be reused.
				break
			}
		}
	case "responses":
		var items []struct {
			Type   string `json:"type"`
			Role   string `json:"role"`
			CallID string `json:"call_id"`
		}
		if json.Unmarshal(payload["input"], &items) != nil {
			return nil
		}
		for i := len(items) - 1; i >= 0; i-- {
			item := items[i]
			// A Responses assistant turn is a `function_call` (or `reasoning`) item,
			// usually without any `message`. Stopping only at an assistant message
			// walked past it and reported the previous round's outputs as this
			// round's tool results.
			if item.Type == "function_call" || item.Type == "reasoning" || item.Type == "message" && item.Role == "assistant" {
				break
			}
			if item.Type == "function_call_output" {
				appendID(item.CallID)
			}
		}
	case "gemini":
		var body struct {
			Contents []struct {
				Role  string `json:"role"`
				Parts []struct {
					FunctionResponse struct {
						ID   string `json:"id"`
						Name string `json:"name"`
					} `json:"functionResponse"`
				} `json:"parts"`
			} `json:"contents"`
		}
		if json.Unmarshal(payload["contents"], &body.Contents) != nil {
			return nil
		}
		for i := len(body.Contents) - 1; i >= 0; i-- {
			item := body.Contents[i]
			if item.Role == "model" {
				break
			}
			for _, part := range item.Parts {
				appendID(part.FunctionResponse.ID)
			}
		}
	}
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

// capabilityRejectionCode keeps the failed soft-capability evidence readable:
// the upstream refused this request body, which is not a transient condition.
func capabilityRejectionCode(result RelayResult) string {
	if result.Code == "" {
		return "upstream_request_rejected"
	}
	return result.Code
}

// isBodyRejection reports a request the upstream refused because of the body it
// received. Only those can be attributed to a soft capability: a 404 means the
// path or model is wrong, and a 401/403/429/5xx says nothing about the requested
// feature. Treating every 4xx as a capability verdict used to mark a chain
// unusable for a day after one unrelated rejection.
func isBodyRejection(result RelayResult) bool {
	if result.Committed {
		return false
	}
	switch result.Code {
	case "upstream_request_rejected":
		return result.HTTPStatus == 400 || result.HTTPStatus == 422
	case "upstream_http_error":
		return result.HTTPStatus == 415
	}
	return false
}

// protocolEndpointAbsent reports an upstream that does not serve this protocol at
// all (404/405 on the endpoint). It is a discovery verdict, not a channel failure:
// the request itself is safe to repeat on another protocol because the upstream
// rejected it before doing any work.
func protocolEndpointAbsent(result RelayResult) bool {
	if result.Committed {
		return false
	}
	return result.HTTPStatus == 404 || result.HTTPStatus == 405
}

func (e *Engine) observeBusiness(ctx context.Context, v persistence.BusinessObservation, result RelayResult, durationMs int64) {
	observation := domain.ProtocolProbeObservation{PoolObservation: domain.PoolObservation{HTTPStatus: result.HTTPStatus, DurationMs: durationMs, UpstreamRequestID: result.UpstreamID, UpstreamClientRequestID: result.UpstreamClientID}, Usage: result.Usage}
	obsctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	now := time.Now()
	// Soft capabilities (image/file input, provider-hosted search) are proven or
	// refuted by real traffic only, because the prober stays text-only. A request
	// that completed proves them; an explicit body rejection (400/415/422) is
	// attributable to what the request asked for, unlike a timeout or a 5xx.
	//
	// 这里是"能力软熔断"的执行点：SaveRequestCapabilityObservation 按
	// persistence.SoftCapabilityWindow 落库，protocol_plan.go 的
	// request_capability_failed 据此把这条链路的这个能力维度踢出轮转。渠道本身
	// 不冷却——能力失败不是渠道故障。W4 的 capability.block 事件（1 小时窗口、
	// 2 次佐证）由 handler 在归因处写，和这里共用同一套归因判据 isBodyRejection。
	if soft := softRequestFeatures(v.Requested); len(soft) > 0 {
		status, code := "", ""
		refutesPassed := false
		switch {
		case result.Status == "succeeded":
			status = "passed"
		case isBodyRejection(result):
			status, code = "failed", capabilityRejectionCode(result)
			// A 400/422 only says the upstream refused the body, not which field
			// caused it, so it must not erase a live pass on this chain: that
			// verdict had no self-healing path and blocked every tenant for a day.
			// 415 names the requested representation itself and always refutes.
			// The pass is re-read inside the store's write transaction, because
			// reading it here raced with a concurrent success. The store also keeps
			// an ambiguous rejection non-blocking (`retry`) until a second one
			// corroborates it, so `status` below is the request's verdict while the
			// persisted one may still be undecided.
			refutesPassed = result.Code == "upstream_http_error" && result.HTTPStatus == 415
		}
		if status != "" {
			v.Observation = observation
			applied, err := e.Store.SaveRequestCapabilityObservation(obsctx, v, soft, status, code, refutesPassed, now)
			diagnostics.Log(ctx, slog.LevelDebug, "gateway.request_capability_observed", "status", status, "features", applied, "suppressed", len(soft)-len(applied), "upstream_http_status", result.HTTPStatus, "persisted", err == nil, "error_class", diagnostics.ErrorClass(err))
		}
	}
	if result.Status != "succeeded" || len(result.Observed.Features) == 0 {
		return
	}
	v.Features, v.Calls, v.Reasoning = result.Observed.Features, result.Observed.Calls, result.Observed.Reasoning
	v.Observation = observation
	err := e.Store.SaveBusinessObservation(obsctx, v, now)
	diagnostics.Log(ctx, slog.LevelDebug, "gateway.capability_observed", "persisted", err == nil, "features", v.Features, "tool_calls", len(v.Calls), "tool_results", len(v.Results), "error_class", diagnostics.ErrorClass(err))
}
