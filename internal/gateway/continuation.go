package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

type responseObserverKey struct{}
type responseParentKey struct{}
type responseObserver func(string, []string, bool) (string, error)

func pinResponseDecision(d *domain.GatewayDecision, b persistence.ResponseBinding) {
	for i := range d.Candidates {
		c := &d.Candidates[i]
		if c.Channel.ID != b.ChannelID || c.Channel.TokenID != b.TokenID || c.Channel.UpstreamModel != b.Model || c.UpstreamProtocol != "responses" {
			c.Eligible = false
			c.Reason = "continuation_source_mismatch"
		} else {
			c.Pinned = true
		}
	}
	d.RequiredCapabilities = append(d.RequiredCapabilities, "continuation")
}

// continuationBase pins a follow-up turn to the endpoint that created the
// upstream response. A site may rotate between several apiEndpoints, but an
// upstream response id only exists on the host that produced it, so re-deriving
// the base URL for the follow-up turn silently breaks every stateful call.
// An empty pinned value is a binding created before pinning existed; callers
// fall back to endpoint rotation for those rows instead of failing them.
func continuationBase(site domain.Site, pinned string) (string, error) {
	if pinned == "" {
		return "", fmt.Errorf("continuation endpoint is not pinned")
	}
	if len(site.APIEndpoints) == 0 {
		if pinned != site.BaseURL {
			return "", fmt.Errorf("continuation endpoint changed")
		}
		return pinned, nil
	}
	for _, endpoint := range site.APIEndpoints {
		if endpoint.Enabled && endpoint.URL == pinned {
			return pinned, nil
		}
	}
	return "", fmt.Errorf("continuation endpoint is no longer enabled")
}

func observeResponse(ctx context.Context, body map[string]json.RawMessage, final bool) error {
	hook, ok := ctx.Value(responseObserverKey{}).(responseObserver)
	if !ok {
		return nil
	}
	var id string
	if json.Unmarshal(body["id"], &id) != nil || id == "" {
		return fmt.Errorf("stateful response id missing")
	}
	tools := []string{}
	if final {
		var status string
		if json.Unmarshal(body["status"], &status) != nil || status != "completed" && status != "incomplete" {
			return fmt.Errorf("invalid stateful terminal status")
		}
		var output []struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
		}
		if json.Unmarshal(body["output"], &output) != nil {
			return fmt.Errorf("invalid stateful output")
		}
		if string(body["output"]) == "null" {
			return fmt.Errorf("invalid stateful output")
		}
		for _, item := range output {
			if item.Type == "function_call" {
				tools = append(tools, item.CallID)
			}
		}
	}
	local, err := hook(id, tools, final)
	if err != nil {
		return err
	}
	body["id"], _ = json.Marshal(local)
	if _, exists := body["previous_response_id"]; exists {
		parent, _ := ctx.Value(responseParentKey{}).(string)
		body["previous_response_id"] = json.RawMessage("null")
		if parent != "" {
			body["previous_response_id"], _ = json.Marshal(parent)
		}
	}
	return nil
}

func (e *Engine) responseObserver(binding persistence.ResponseBinding, trace context.Context) (responseObserver, func()) {
	local := ""
	upstream := ""
	ready := false
	hook := func(id string, tools []string, final bool) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if upstream != "" && upstream != id {
			diagnostics.Log(trace, slog.LevelWarn, "gateway.continuation_binding_failed", "reason", "upstream_state_changed")
			return "", persistence.ErrContinuation
		}
		binding.UpstreamID, binding.ToolIDs = id, tools
		if local == "" {
			binding.Pending = !final
			var err error
			local, err = e.Store.SaveResponseBinding(ctx, binding, time.Now())
			if err != nil {
				diagnostics.Log(trace, slog.LevelWarn, "gateway.continuation_binding_failed", "reason", "binding_save_rejected", "error_class", diagnostics.ErrorClass(err))
				return "", err
			}
			upstream = id
		} else if final {
			if err := e.Store.CompleteResponseBinding(ctx, local, binding, time.Now()); err != nil {
				diagnostics.Log(trace, slog.LevelWarn, "gateway.continuation_binding_failed", "reason", "binding_complete_rejected", "error_class", diagnostics.ErrorClass(err))
				return "", err
			}
		}
		ready = final
		diagnostics.Log(trace, slog.LevelInfo, "gateway.continuation_binding_saved", "state_ref", diagnostics.Ref(local), "ready", final, "tool_count", len(tools), "context_bound", binding.InputBound)
		return local, nil
	}
	cleanup := func() {
		if local != "" && !ready {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := e.Store.DeletePendingResponseBinding(ctx, local)
			diagnostics.Log(trace, slog.LevelWarn, "gateway.continuation_pending_cleanup", "state_ref", diagnostics.Ref(local), "persisted", err == nil, "error_class", diagnostics.ErrorClass(err))
		}
	}
	return hook, cleanup
}
