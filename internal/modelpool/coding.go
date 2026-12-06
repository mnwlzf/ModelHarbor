package modelpool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

const probeMarker = "harbor-ok"

// Basic availability requires actual visible text, not merely a 200 envelope
// or reported usage. Thinking may accompany that text without being converted.
func basicReplyUsable(body []byte, p string) bool {
	var o map[string]any
	if json.Unmarshal(body, &o) != nil {
		return false
	}
	obj := func(v any) map[string]any { x, _ := v.(map[string]any); return x }
	list := func(v any) []any { x, _ := v.([]any); return x }
	nonblank := func(v any) bool { s, _ := v.(string); return strings.TrimSpace(s) != "" }
	text := func(parts any) bool {
		for _, v := range list(parts) {
			b := obj(v)
			if (b["type"] == "text" || b["type"] == "output_text") && nonblank(b["text"]) {
				return true
			}
		}
		return false
	}
	switch p {
	case "chat":
		for _, v := range list(o["choices"]) {
			c := obj(v)
			m := obj(c["message"])
			if c["finish_reason"] != "length" && m["refusal"] == nil && (nonblank(m["content"]) || text(m["content"])) {
				return true
			}
		}
	case "messages":
		return o["stop_reason"] != "max_tokens" && text(o["content"])
	case "responses":
		if o["status"] != "completed" {
			return false
		}
		for _, v := range list(o["output"]) {
			m := obj(v)
			if m["type"] == "message" && text(m["content"]) {
				return true
			}
		}
	case "gemini":
		for _, v := range list(o["candidates"]) {
			c := obj(v)
			if c["finishReason"] == "MAX_TOKENS" {
				continue
			}
			for _, v := range list(obj(c["content"])["parts"]) {
				b := obj(v)
				if b["thought"] != true && nonblank(b["text"]) {
					return true
				}
			}
		}
	}
	return false
}

// Probe output exists only in bounded memory. The only persisted tool payload
// is one fixed probe argument, never a user's conversation.
type probeResponse struct {
	header   http.Header
	body     bytes.Buffer
	overflow bool
}

func (r *probeResponse) Header() http.Header { return r.header }
func (r *probeResponse) WriteHeader(int)     {}
func (r *probeResponse) Flush()              {}
func (r *probeResponse) Write(p []byte) (int, error) {
	if r.body.Len()+len(p) > 2*1024*1024 {
		r.overflow = true
		return 0, fmt.Errorf("probe response too large")
	}
	return r.body.Write(p)
}

func codingPayload(w persistence.PoolWork, turn *persistence.ProbeToolTurn) (map[string]json.RawMessage, error) {
	r := protocolpkg.Request{Model: w.Model, Max: probeOutputTokens(w.Model), Stream: w.Feature == "streaming" || w.Feature == "streaming_tools" || w.Feature == "streaming_reasoning", Messages: []protocolpkg.Message{{Role: "user", Text: "Reply exactly " + probeMarker + "."}}}
	if w.Feature == "reasoning" || w.Feature == "streaming_reasoning" {
		r.Messages[0].Text = "Determine whether 19 * 23 equals 437. End your answer with harbor-ok."
	}
	if w.Feature != "streaming" && w.Feature != "basic" && w.Feature != "reasoning" && w.Feature != "streaming_reasoning" {
		r.Messages[0].Text = "Call modelharbor_echo with value harbor-ok. After the tool result, reply with its value only."
		r.Tools = []protocolpkg.Obj{{"name": "modelharbor_echo", "description": "Echo a fixed test value", "parameters": protocolpkg.Obj{"type": "object", "properties": protocolpkg.Obj{"value": protocolpkg.Obj{"type": "string", "enum": []string{probeMarker}}}, "required": []string{"value"}, "additionalProperties": false}}}
		if turn == nil {
			r.ToolChoice = protocolpkg.Obj{"type": "function", "function": protocolpkg.Obj{"name": "modelharbor_echo"}}
		} else {
			r.Messages = append(r.Messages, protocolpkg.Message{Role: "assistant", Reasoning: turn.Reasoning, Calls: []protocolpkg.ToolCall{{ID: turn.ID, Name: turn.Name, Arguments: turn.Arguments}}}, protocolpkg.Message{Role: "tool", ToolID: turn.ID, Text: probeMarker})
		}
	}
	if w.Feature == "reasoning_tools_start" || w.Feature == "reasoning_tools" {
		r.Messages[0].Text = "Think briefly about 19 * 23, then call modelharbor_echo with value harbor-ok. After its result, reply exactly harbor-ok."
	}
	o, err := protocolpkg.EncodeRequest(w.ClientProtocol, r)
	if err != nil {
		return nil, err
	}
	// Gemini paths carry model and streaming outside the encoded body.
	o["model"], o["stream"] = w.Model, r.Stream
	if w.ClientProtocol == "chat" && needsMaxCompletionTokens(w.Model) {
		delete(o, "max_tokens")
		o["max_completion_tokens"] = r.Max
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	var out map[string]json.RawMessage
	err = json.Unmarshal(raw, &out)
	return out, err
}

func parseProbeReply(body []byte, p string, stream bool) (protocolpkg.Response, error) {
	if !stream {
		var o protocolpkg.Obj
		if err := json.Unmarshal(body, &o); err != nil {
			return protocolpkg.Response{}, err
		}
		return protocolpkg.DecodeResponse(p, o)
	}
	machine := protocolpkg.NewStream(p, p, "probe")
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	event := ""
	data := []string{}
	flush := func() error {
		if len(data) == 0 {
			return nil
		}
		_, err := machine.Push(strings.Join(data, "\n"), event)
		event = ""
		data = nil
		return err
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flush(); err != nil {
				return machine.Response, err
			}
		} else if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		return machine.Response, err
	}
	if err := flush(); err != nil {
		return machine.Response, err
	}
	_, err := machine.End()
	return machine.Response, err
}

func (w *Worker) codingProbe(ctx context.Context, job persistence.PoolWork, base, key string, client *http.Client, now time.Time) error {
	var turn *persistence.ProbeToolTurn
	if job.Feature == "tool_roundtrip" || job.Feature == "reasoning_tools" {
		// The follow-up carries a tool-call id that only exists on the host which
		// produced it, and platform.InferenceBase rotates apiEndpoints. Send the
		// continuation back to the recorded host instead of letting rotation pick
		// a sibling endpoint, which rejects the unknown id and rebuilds the chain
		// on every visit.
		pinned, err := w.Store.ProbeToolTurnBase(ctx, job, now)
		if err != nil {
			return err
		}
		if pinned != "" && pinned != base {
			base = pinned
			snapshot, snapErr := w.Store.ProtocolSnapshotForBase(ctx, job.TokenID, base)
			if snapErr != nil {
				return snapErr
			}
			job.ProtocolSnapshot = snapshot
		}
		v, err := w.Store.ProbeToolTurn(ctx, job, now)
		if err != nil {
			return w.Store.CommitCodingProbe(ctx, job, "retry", "probe_tool_context_expired", nil, now)
		}
		turn = &v
	}
	payload, err := codingPayload(job, turn)
	if err != nil {
		return err
	}
	capture := &probeResponse{header: make(http.Header)}
	stream := job.Feature == "streaming" || job.Feature == "streaming_tools" || job.Feature == "streaming_reasoning"
	prepared, err := protocolpkg.PrepareRequest(job.ClientProtocol, payload)
	if err != nil {
		return err
	}
	upstreamPayload, err := prepared.Body(job.Protocol)
	if err != nil {
		return w.Store.CommitCodingProbe(ctx, job, "failed", "protocol_conversion_unsupported", nil, now)
	}
	started := time.Now()
	result := gateway.Relay(ctx, client, capture, base, key, job.ClientProtocol, job.Model, upstreamPayload, stream, job.Protocol)
	status, code := "retry", result.Code
	// A hard rejection or an oversized reply proves this key/model/capability is
	// unusable; leaving it as `retry` kept the old validity and the gateway kept
	// treating the capability as verified.
	if result.HTTPStatus == 400 || result.HTTPStatus == 401 || result.HTTPStatus == 403 || result.HTTPStatus == 404 || result.HTTPStatus == 422 || capture.overflow {
		status = "failed"
	}
	var nextTurn *persistence.ProbeToolTurn
	if result.Status == "succeeded" && !capture.overflow {
		reply, parseErr := parseProbeReply(capture.body.Bytes(), job.ClientProtocol, stream)
		status, code = "failed", "probe_feature_not_observed"
		if parseErr == nil && reply.Finish != "length" {
			if job.Feature == "tools" || job.Feature == "streaming_tools" || job.Feature == "reasoning_tools_start" {
				if len(reply.Calls) == 1 {
					c := reply.Calls[0]
					var args map[string]any
					if domain.ValidCorrelationID(c.ID) && c.Name == "modelharbor_echo" && json.Unmarshal([]byte(c.Arguments), &args) == nil && len(args) == 1 && args["value"] == probeMarker && len(reply.Reasoning) <= 8192 && (job.Feature != "reasoning_tools_start" || len(reply.Reasoning) > 0) {
						status, code = "passed", ""
						if job.Feature == "tools" || job.Feature == "reasoning_tools_start" {
							nextTurn = &persistence.ProbeToolTurn{ID: c.ID, Name: c.Name, Arguments: `{"value":"harbor-ok"}`, Reasoning: reply.Reasoning}
						}
					}
				}
			} else if len(reply.Calls) == 0 && strings.Contains(reply.Text, probeMarker) && ((job.Feature != "reasoning" && job.Feature != "streaming_reasoning" && job.Feature != "reasoning_tools") || reply.Reasoning != "") {
				status, code = "passed", ""
			}
		}
	}
	observation := domain.ProtocolProbeObservation{PoolObservation: domain.PoolObservation{HTTPStatus: result.HTTPStatus, DurationMs: time.Since(started).Milliseconds(), UpstreamRequestID: result.UpstreamID, UpstreamClientRequestID: result.UpstreamClientID}, Usage: result.Usage}
	err = w.Store.CommitCodingProbe(ctx, job, status, code, nextTurn, now, observation)
	if err == persistence.ErrRouteConflict || err == persistence.ErrModelDisabled {
		diagnostics.Log(ctx, slog.LevelWarn, "model_pool.work_discarded", "reason", "capability_source_changed")
		return nil
	}
	diagnostics.Log(ctx, slog.LevelInfo, "model_pool.capability_probe_completed", "status", status, "http_status", result.HTTPStatus, "error_code", code, "diagnostic_code", result.DiagnosticCode, "persisted", err == nil, "duration_ms", observation.DurationMs, "input_tokens", result.Usage.Input, "output_tokens", result.Usage.Output)
	if err == nil && status != "passed" {
		return w.Store.PoolWorkFailedStatus(ctx, job, code, result.HTTPStatus, now, result.RetryAfter)
	}
	return err
}
