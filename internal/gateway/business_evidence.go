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

func requestToolResults(p string, payload map[string]json.RawMessage) []string {
	raw, _ := json.Marshal(payload)
	var o protocolpkg.Obj
	if json.Unmarshal(raw, &o) != nil {
		return nil
	}
	r, err := protocolpkg.DecodeRequest(p, o)
	if err != nil {
		return nil
	}
	out := []string{}
	for i := len(r.Messages) - 1; i >= 0; i-- {
		m := r.Messages[i]
		if m.Role == "assistant" {
			break
		}
		if m.Role == "tool" && m.ToolID != "" {
			out = append(out, m.ToolID)
		}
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

func (e *Engine) observeBusiness(ctx context.Context, v persistence.BusinessObservation, result RelayResult, durationMs int64) {
	observation := domain.ProtocolProbeObservation{PoolObservation: domain.PoolObservation{HTTPStatus: result.HTTPStatus, DurationMs: durationMs, UpstreamRequestID: result.UpstreamID, UpstreamClientRequestID: result.UpstreamClientID}, Usage: result.Usage}
	obsctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	now := time.Now()
	// Soft capabilities (image/file input, provider-hosted search) are proven or
	// refuted by real traffic only, because the prober stays text-only. A request
	// that completed proves them; an explicit body rejection (400/415/422) is
	// attributable to what the request asked for, unlike a timeout or a 5xx.
	if soft := softRequestFeatures(v.Requested); len(soft) > 0 {
		status, code := "", ""
		switch {
		case result.Status == "succeeded":
			status = "passed"
		case result.HTTPStatus == 400 || result.HTTPStatus == 415 || result.HTTPStatus == 422:
			status, code = "failed", capabilityRejectionCode(result)
		}
		if status != "" {
			v.Observation = observation
			err := e.Store.SaveRequestCapabilityObservation(obsctx, v, soft, status, code, now)
			diagnostics.Log(ctx, slog.LevelDebug, "gateway.request_capability_observed", "status", status, "features", soft, "upstream_http_status", result.HTTPStatus, "persisted", err == nil, "error_class", diagnostics.ErrorClass(err))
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
