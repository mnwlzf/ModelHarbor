package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
	protocolpkg "modelharbor/internal/protocol"
)

type RelayResult struct {
	Observed         observedReply
	DiagnosticCode   string
	Committed        bool
	Status           string
	Code             string
	HTTPStatus       int
	Retry            bool
	RetryAfter       time.Duration
	Bytes            int64
	TTFTMs           *int64
	UpstreamID       string
	UpstreamClientID string
	Usage            domain.Usage
	// NoCost is the relay's own proof that the upstream explicitly produced
	// nothing billable: it rejected the request before generating, it blocked
	// the prompt at content level, or its gateway refused the call for lack of
	// capacity (a 502/503 carrying a capacity hint). It is deliberately a
	// separate fact from Committed (which only says the downstream response was
	// already written): a streaming block is discovered after the 200 + SSE
	// headers went out, so "not committed" can no longer stand in for "nothing
	// was generated".
	NoCost bool
	// Rejection is the capability the upstream's own error body named when it
	// refused the request body (400/415/422). It is a hint, never a verdict: the
	// caller still has to check that the request actually asked for it, and the
	// upstream text itself is never forwarded or stored.
	Rejection string
}

// idleBody aborts a stalled read at the request deadline instead of a fixed 60s
// that used to cut off long reasoning responses before their route budget
// (TimeoutSeconds is 180–1800s) was exhausted.
type idleBody struct {
	io.ReadCloser
	timeout  time.Duration // <= 0 means the request context alone bounds the read
	timedOut atomic.Bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	if b.timeout <= 0 {
		return b.ReadCloser.Read(p)
	}
	timer := time.AfterFunc(b.timeout, func() {
		b.timedOut.Store(true)
		_ = b.ReadCloser.Close()
	})
	defer timer.Stop()
	n, err := b.ReadCloser.Read(p)
	if err != nil && b.timedOut.Load() {
		// Closing the body only yields "read on closed response body"; report the
		// route deadline so callers can classify the timeout precisely.
		return n, context.DeadlineExceeded
	}
	return n, err
}

// requestDeadline returns the time left for the configured route timeout. The
// transport already aborts header waits when that context is cancelled, so no
// additional fixed cap is needed or wanted.
func requestDeadline(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		return time.Until(deadline)
	}
	return 0
}

func NewHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// ResponseHeaderTimeout stays disabled: the per-request context deadline is
	// derived from the route timeout and bounds both headers and body reads.
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 20
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Relay never copies caller authentication/cookies or raw error bodies upstream/downstream.
// No retries after headers/content have been committed. Network outcome is unknown
// unless an explicit HTTP rejection below authorizes another attempt.
func Relay(ctx context.Context, client *http.Client, w http.ResponseWriter, base, key, protocol, publicModel string, payload map[string]json.RawMessage, stream bool, upstream ...string) (result RelayResult) {
	target := protocol
	if len(upstream) > 0 {
		target = upstream[0]
	}
	result = RelayResult{Status: "outcome_unknown", Code: "upstream_transport_unknown", Usage: domain.Usage{Source: "unknown"}}
	begin, phase := time.Now(), "prepare"
	ctx = diagnostics.Enrich(ctx, "client_protocol", protocol, "upstream_protocol", target)
	defer func() {
		level := slog.LevelDebug
		if result.Status != "succeeded" {
			level = slog.LevelWarn
		}
		diagnostics.Log(ctx, level, "gateway.relay_finished", "phase", phase, "status", result.Status, "error_code", result.Code, "diagnostic_code", result.DiagnosticCode, "upstream_http_status", result.HTTPStatus, "committed", result.Committed, "duration_ms", time.Since(begin).Milliseconds(), "response_bytes", result.Bytes, "upstream_request_ref", diagnostics.Ref(result.UpstreamID), "billing_ref", diagnostics.Ref(domain.Sub2APIBillingRequestID(result.UpstreamClientID)), "usage_source", result.Usage.Source)
	}()
	endpoint := map[string]string{"chat": "/v1/chat/completions", "messages": "/v1/messages", "responses": "/v1/responses"}[target]
	if target == "gemini" {
		var model string
		_ = json.Unmarshal(payload["model"], &model)
		endpoint = "/v1beta/models/" + url.PathEscape(model) + ":generateContent"
		if stream {
			endpoint = "/v1beta/models/" + url.PathEscape(model) + ":streamGenerateContent?alt=sse"
		}
		copyPayload := map[string]json.RawMessage{}
		for k, v := range payload {
			if k != "model" && k != "stream" {
				copyPayload[k] = v
			}
		}
		payload = copyPayload
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		result.Status = "invalid_request"
		result.Code = "invalid_request"
		return result
	}
	req, err := http.NewRequestWithContext(traceTransport(ctx), "POST", base+endpoint, bytes.NewReader(raw))
	if err != nil {
		return result
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	if target == "messages" {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	if target == "gemini" {
		req.Header.Del("Authorization")
		req.Header.Set("x-goog-api-key", key)
	}
	applyProtocolHeaders(ctx, target, req.Header)
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	start := time.Now()
	phase = "transport"
	diagnostics.Log(ctx, slog.LevelInfo, "gateway.upstream_started", "stream", stream, "request_bytes", len(raw), "endpoint_ref", diagnostics.Ref(base), "deadline_remaining_ms", deadlineRemaining(ctx))
	response, err := client.Do(req)
	if err != nil {
		diagnostics.Log(ctx, slog.LevelWarn, "gateway.upstream_transport_failed", "error_class", diagnostics.ErrorClass(err), "context_error", diagnostics.ErrorClass(ctx.Err()), "duration_ms", time.Since(start).Milliseconds())
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			result.Status = "cancelled"
			result.Code = "request_cancelled"
		case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
			// The route deadline elapsed while waiting for headers. The upstream
			// may already have executed the request, so the outcome stays unknown
			// but the timeout must not be reported as a generic transport error.
			result.Code = "request_deadline_exceeded"
		}
		return result
	}
	defer response.Body.Close()
	response.Body = &idleBody{ReadCloser: response.Body, timeout: requestDeadline(ctx)}
	result.HTTPStatus = response.StatusCode
	ttft := time.Since(start).Milliseconds()
	result.TTFTMs = &ttft
	readID := func(name string) string {
		values := response.Header.Values(name)
		if len(values) != 1 || !domain.ValidCorrelationID(values[0]) {
			return ""
		}
		return values[0]
	}
	result.UpstreamID = readID("X-Request-ID")
	result.UpstreamClientID = readID("X-Client-Request-ID")
	phase = "headers"
	diagnostics.Log(ctx, slog.LevelInfo, "gateway.upstream_headers", "upstream_http_status", response.StatusCode, "headers_ms", ttft, "stream", stream, "is_sse", strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream"), "upstream_request_ref", diagnostics.Ref(result.UpstreamID), "billing_ref", diagnostics.Ref(domain.Sub2APIBillingRequestID(result.UpstreamClientID)))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// The body is read only to attribute a body rejection to a capability;
		// it is never forwarded, stored or logged. The remainder is still drained
		// so the connection can be reused.
		rejection, _ := io.ReadAll(io.LimitReader(response.Body, 8*1024))
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64*1024))
		result.Status = "upstream_error"
		result.Code = "upstream_http_error"
		switch response.StatusCode {
		case 401, 403:
			result.Code = "upstream_auth_rejected"
			result.Retry = true
		case 429:
			result.Code = "upstream_rate_limited"
			result.Retry = true
		case 402:
			// 402 means this account is out of credit, not that the whole site is
			// broken. The rejection is retryable so the same request can fail over
			// to a sibling account on the same route; without that the request
			// stopped at the first empty wallet and the caller saw a 502 while
			// healthy accounts on the route were never tried. The cooldown written
			// by the caller is account-scoped (billing state belongs to the
			// credential, not to one key of it), and billing_required stays
			// classified as account-level, so no site-wide model_pool_gates entry
			// blocks healthy accounts on the same origin.
			result.Code = "billing_required"
			result.Retry = true
		case 400, 404, 422:
			result.Code = "upstream_request_rejected"
		case 502, 503:
			// A gateway in front of the model can refuse the call before any
			// worker picked it up ("Channel busy: waited 1500ms", "queue full").
			// That refusal provably executed nothing, so it is safe to replay on
			// another candidate. A 502/503 without such wording may have reached
			// the model, so it keeps the non-retryable upstream_http_error.
			if classifyCapacity(rejection) {
				result.Code = "upstream_capacity_limited"
				result.Retry = true
				result.NoCost = true
			}
		}
		result.Rejection = classifyRejection(rejection, response.StatusCode)
		if seconds, e := strconv.Atoi(response.Header.Get("Retry-After")); e == nil && seconds >= 0 {
			if seconds > 3600 {
				seconds = 3600
			}
			result.RetryAfter = time.Duration(seconds) * time.Second
		} else if t, e := http.ParseTime(response.Header.Get("Retry-After")); e == nil {
			result.RetryAfter = time.Until(t)
			if result.RetryAfter < 0 {
				result.RetryAfter = 0
			}
			if result.RetryAfter > time.Hour {
				result.RetryAfter = time.Hour
			}
		}
		return result
	}
	if stream {
		phase = "stream"
		// Native protocol streaming is forwarded as-is for every protocol,
		// including Gemini: converting it would drop thoughtSignature,
		// safetyRatings and groundingMetadata.
		if target != protocol {
			return relayConvertedStream(ctx, w, response, result, target, protocol, publicModel, start)
		}
		return relayStream(ctx, w, response, result, protocol, publicModel, clientChatIncludeUsage(ctx, payload), start)
	}
	phase = "read_body"
	body, err := io.ReadAll(io.LimitReader(response.Body, nonStreamBodyMaxBytes+1))
	if err != nil {
		diagnostics.Log(ctx, slog.LevelWarn, "gateway.upstream_body_failed", "error_class", diagnostics.ErrorClass(err), "received_bytes", len(body), "limit_exceeded", false)
		switch {
		case errors.Is(ctx.Err(), context.Canceled), errors.Is(err, context.Canceled):
			result.Status = "cancelled"
			result.Code = "request_cancelled"
		case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
			result.Code = "request_deadline_exceeded"
		default:
			result.Code = "upstream_body_incomplete"
		}
		return result
	}
	if int64(len(body)) > nonStreamBodyMaxBytes {
		diagnostics.Log(ctx, slog.LevelWarn, "gateway.upstream_body_failed", "error_class", "body_limit_exceeded", "received_bytes", len(body), "limit_exceeded", true)
		result.Code = "upstream_body_incomplete"
		return result
	}
	var object map[string]json.RawMessage
	phase = "validate_response"
	if jsonsafe.Unmarshal(body, &object) != nil || object == nil {
		result.Code = "upstream_invalid_json"
		return result
	}
	if _, bad := object["error"]; bad {
		result.Code = "upstream_error_envelope"
		return result
	}
	if target == "gemini" && geminiPromptBlocked(object) {
		// The provider refused the whole prompt and therefore produced no
		// candidate at all. That is a content decision on a healthy channel, not a
		// malformed upstream response: treating it as an invalid envelope answered
		// 502, cooled the channel for 15s and kept the reservation as an unknown
		// charge. It is reported as a client-visible content block instead, which
		// keeps the cost at zero and leaves the channel in rotation.
		result.Status = "rejected"
		result.Code = "content_blocked"
		result.NoCost = true
		result.DiagnosticCode = geminiPromptBlockDiagnostic(object)
		return result
	}
	validEnvelope := false
	var chatObj protocolpkg.Obj
	geminiNoAnswer := false
	switch target {
	case "chat":
		validEnvelope = jsonsafe.Unmarshal(body, &chatObj) == nil && protocolpkg.ValidChatResponse(chatObj)
	case "messages":
		var typ string
		var content []json.RawMessage
		_ = json.Unmarshal(object["type"], &typ)
		validEnvelope = typ == "message" && json.Unmarshal(object["content"], &content) == nil && content != nil
	case "responses":
		var obj string
		_ = json.Unmarshal(object["object"], &obj)
		validEnvelope = obj == "response"
	case "gemini":
		var candidates []map[string]json.RawMessage
		// A JSON `null` candidate decoded into a nil map and the response then
		// passed validation with no content at all. An explicit `"content": null`
		// is the same non-answer: it must not be released as a complete reply.
		validEnvelope = json.Unmarshal(object["candidates"], &candidates) == nil && len(candidates) > 0 && candidates[0] != nil &&
			(geminiContentPresent(candidates[0]) || geminiSafetyBlock(candidates[0]))
		geminiNoAnswer = validEnvelope && !geminiContentPresent(candidates[0])
	}
	if !validEnvelope {
		// Truncated tool arguments (usually a too-small max_tokens) are a
		// request-budget problem, not a malformed upstream response.
		if target == "chat" && chatObj != nil && protocolpkg.InvalidToolArguments(chatObj) {
			result.Code = "upstream_invalid_tool_arguments"
			return result
		}
		result.Code = "upstream_invalid_envelope"
		return result
	}
	if target == "responses" {
		var status string
		_ = json.Unmarshal(object["status"], &status)
		if status != "completed" && status != "incomplete" {
			result.Code = "upstream_response_failed"
			return result
		}
	}
	// Usage from an invalid envelope is not evidence that a request cost zero.
	result.Usage = ParseUsage(body, target, result.Usage)
	if target == "gemini" && geminiNoAnswer && result.Usage.Output == nil && result.Usage.Input != nil {
		// A safety-blocked candidate carries no content, so the provider omits
		// candidatesTokenCount. Output then stayed nil, ActualCost needs both
		// counts, and the reservation of a request that generated nothing was
		// kept as an unknown charge for good. Zero candidate tokens is exactly
		// what the provider reported by omission; the input count it did report
		// still prices the prompt.
		zero := int64(0)
		result.Usage.Output = &zero
	}
	if target == "responses" && protocol == "responses" {
		if err := observeResponse(ctx, object, true); err != nil {
			result.Code = "continuation_state_unavailable"
			return result
		}
	}
	if target != protocol {
		phase = "convert_response"
		converted, err := protocolpkg.ConvertResponse(target, protocol, publicModel, body)
		if err != nil {
			result.Code = "upstream_response_conversion_failed"
			result.DiagnosticCode = conversionErrorCode(err)
			return result
		}
		body = converted
		object = nil
		_ = jsonsafe.Unmarshal(body, &object)
	}
	if _, ok := object["model"]; ok {
		object["model"], _ = json.Marshal(publicModel)
	}
	if target == "gemini" && protocol == "gemini" {
		object["modelVersion"], _ = json.Marshal(publicModel)
	}
	body, _ = json.Marshal(object)
	phase = "write_response"
	w.Header().Set("Content-Type", "application/json")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
	w.WriteHeader(response.StatusCode)
	result.Committed = true
	n, err := w.Write(body)
	result.Bytes = int64(n)
	if err != nil || ctx.Err() != nil {
		result.Status = "cancelled"
		result.Code = "downstream_write_failed"
		return result
	}
	result.Status = "succeeded"
	result.Code = ""
	var canonical protocolpkg.Obj
	if json.Unmarshal(body, &canonical) == nil {
		if reply, e := protocolpkg.DecodeResponse(protocol, canonical); e == nil {
			result.Observed = replyEvidence(reply, false)
		}
	}
	return result
}

// geminiSafetyBlock reports a candidate the upstream refused to generate for
// safety reasons. Such a candidate carries no `content` at all, which is a
// normal response: treating it as an invalid envelope answered 502 and cooled
// the channel down for a safety block the provider had handled correctly.
func geminiSafetyBlock(candidate map[string]json.RawMessage) bool {
	var reason string
	_ = json.Unmarshal(candidate["finishReason"], &reason)
	switch reason {
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return true
	}
	return false
}

// geminiContentPresent reports whether a candidate actually carries a content
// object. A JSON `null` decodes into a non-nil RawMessage, so the previous
// `content != nil` test released `"content": null` as a finished answer.
func geminiContentPresent(candidate map[string]json.RawMessage) bool {
	raw := candidate["content"]
	return raw != nil && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// geminiPromptBlocked reports a response the provider refused at prompt level:
// it carries a promptFeedback.blockReason and no candidate at all (absent or an
// empty list). A response that does carry candidates is validated as usual.
func geminiPromptBlocked(object map[string]json.RawMessage) bool {
	var feedback map[string]json.RawMessage
	if json.Unmarshal(object["promptFeedback"], &feedback) != nil || feedback == nil {
		return false
	}
	var reason string
	if json.Unmarshal(feedback["blockReason"], &reason) != nil || reason == "" {
		return false
	}
	if raw := object["candidates"]; raw != nil && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		var candidates []json.RawMessage
		if json.Unmarshal(raw, &candidates) != nil || len(candidates) > 0 {
			return false
		}
	}
	return true
}

// geminiPromptBlockDiagnostic keeps the provider's own verdict in the logs
// without forwarding it to the client.
func geminiPromptBlockDiagnostic(object map[string]json.RawMessage) string {
	var feedback map[string]json.RawMessage
	_ = json.Unmarshal(object["promptFeedback"], &feedback)
	var reason string
	_ = json.Unmarshal(feedback["blockReason"], &reason)
	reason = strings.ToLower(strings.TrimSpace(reason))
	if reason == "" {
		return "gemini_prompt_blocked"
	}
	return "gemini_prompt_blocked_" + reason
}

func conversionErrorCode(err error) string {
	if err == nil {
		return "upstream_response_conversion_failed"
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "reasoning"), strings.Contains(message, "refusal"), strings.Contains(message, "thoughtsignature"), strings.Contains(message, "thought signature"):
		return "upstream_response_conversion_unsupported_reasoning"
	case strings.Contains(message, "invalid function arguments"), strings.Contains(message, "invalid streamed function arguments"):
		return "upstream_response_conversion_invalid_tool_arguments"
	case strings.Contains(message, "cache creation usage"):
		return "upstream_response_conversion_cache_usage_unrepresentable"
	case strings.Contains(message, "finish reason"), strings.Contains(message, "not completed"), strings.Contains(message, "blocked"):
		return "upstream_response_conversion_terminal_state_unsupported"
	case strings.Contains(message, "unsupported"), strings.Contains(message, "cannot be translated"), strings.Contains(message, "requires exactly one"):
		return "upstream_response_conversion_unsupported_semantics"
	default:
		return "upstream_response_conversion_invalid_response"
	}
}

// streamByteBudget is the per-stream forwarding budget. It stays a variable so
// the truncation path can be exercised without a 512 MiB payload; production
// uses the framing ceiling declared in sse.go.
var streamByteBudget = int64(streamMaxBytes)

// streamErrorEvent renders the in-band error event each protocol already uses
// once a stream can no longer be completed. Every terminal condition shares this
// renderer: a second, ad-hoc shape would be unparseable by clients that only
// understand the documented one.
func streamErrorEvent(protocol, code, message string) string {
	raw, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": message}})
	wire := "data: " + string(raw) + "\n\n"
	if protocol == "messages" {
		body, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": message}})
		return "event: error\ndata: " + string(body) + "\n\n"
	}
	if protocol == "responses" {
		body, _ := json.Marshal(map[string]any{"type": "error", "code": code, "message": message})
		return "event: error\ndata: " + string(body) + "\n\n"
	}
	return wire
}

func relayStream(ctx context.Context, w http.ResponseWriter, response *http.Response, result RelayResult, protocol, publicModel string, includeUsage bool, start time.Time) RelayResult {
	result.Status = "stream_interrupted"
	result.Code = "upstream_stream_incomplete"
	result.TTFTMs = nil
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		result.Code = "upstream_not_sse"
		return result
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(response.StatusCode)
	result.Committed = true
	controller := http.NewResponseController(w)
	// A LimitedReader exposes the exact budget consumption. Counting line bytes
	// with len(line)+1 undercounted every CRLF line, so a stream cut off at the
	// budget could still look complete (and was reported as succeeded). The reader
	// is given one spare byte: a stream whose length is exactly the budget is
	// legal, and `N == 0` must mean "went past it", not "ended on it".
	limitedReader := &io.LimitedReader{R: response.Body, N: streamByteBudget + 1}
	scanner := newSSEScanner(limitedReader)
	terminal, streamError, recognized := false, false, false
	contentBlocked := false
	frames := 0
	postTerminal := 0
	chatRoleSent := false
	limited := false
	stage := "read"
	failure := "missing_terminal"
	event := []string{}
	var received int64
	// Feature parsing is observational: unsupported extensions must not change
	// native forwarding. Bound its retained content independently from the wire.
	observer := protocolpkg.NewStream(protocol, protocol, publicModel)
	observationOK := true
	defer func() {
		level := slog.LevelDebug
		if result.Status != "succeeded" {
			level = slog.LevelWarn
		} else {
			failure = ""
		}
		diagnostics.Log(ctx, level, "gateway.stream_finished", "converted", false, "frames", frames, "received_bytes", received, "terminal", terminal, "recognized", recognized, "stream_error", streamError, "read_error", diagnostics.ErrorClass(scanner.Err()), "stage", stage, "failure_reason", failure, "response_bytes", result.Bytes)
	}()
	sendEvent := func() error {
		if len(event) == 0 {
			return nil
		}
		// Consume the pending lines before anything can fail. Every event is then
		// forwarded at most once: a parse or write error must not leave the same
		// buffer behind for the post-loop flush to send again, and a frame already
		// flushed at its blank line must not be re-flushed after the loop.
		lines := event
		event = nil
		dataLines := []string{}
		eventType := ""
		for _, line := range lines {
			if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
			if strings.HasPrefix(line, "event:") {
				eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			}
		}
		data := strings.Join(dataLines, "\n")
		if observationOK && len(dataLines) > 0 {
			if _, err := observer.Push(data, eventType); err != nil {
				observationOK = false
			}
			observedBytes := len(observer.Response.Text) + len(observer.Response.Reasoning)
			for _, call := range observer.Response.Calls {
				observedBytes += len(call.Arguments) + len(call.ID) + len(call.Name)
			}
			if observedBytes > 65536 || len(observer.Response.Calls) > 64 {
				observationOK = false
				observer.Response = protocolpkg.Response{}
			}
		}
		stage = "parse_event"
		if len(dataLines) > 0 {
			frames++
		}
		if len(dataLines) > 0 && data != "[DONE]" {
			raw := []byte(data)
			var obj map[string]json.RawMessage
			if json.Unmarshal(raw, &obj) != nil || obj == nil {
				failure = "invalid_event_json"
				return errors.New("invalid stream event")
			}
			var typ string
			_ = json.Unmarshal(obj["type"], &typ)
			if eventType != "" && typ == "" {
				typ = eventType
			}
			// A prompt-level block is the provider's content decision, not a broken
			// channel: the frame carries promptFeedback.blockReason and no candidate
			// at all. It used to be an "unrecognized" frame, so the stream ended as
			// upstream_stream_incomplete and the caller got 502 + a 15s channel
			// cooldown + an unreleased reservation for a request the provider had
			// answered correctly. `recognized` guards the odd case of a block frame
			// after real content: that is not a zero-output block, so it keeps the
			// existing incomplete-stream handling.
			if protocol == "gemini" && !recognized && geminiPromptBlocked(obj) {
				contentBlocked = true
				terminal = true
				// Zero cost is proven here, before the wire write, because it is a
				// fact about the upstream and not about the downstream write.
				result.NoCost = true
				result.DiagnosticCode = geminiPromptBlockDiagnostic(obj)
			}
			if protocol == "chat" && obj["choices"] != nil {
				recognized = true
			}
			if protocol == "messages" && typ == "message_start" {
				recognized = true
			}
			if protocol == "responses" && (typ == "response.created" || typ == "response.completed" || typ == "response.incomplete") {
				recognized = true
			}
			if protocol == "gemini" && obj["candidates"] != nil {
				recognized = true
				// Gemini has no [DONE]; a finishReason ends the content stream but
				// usageMetadata usually arrives in a trailing frame, so the reader
				// keeps going until EOF instead of breaking on the finish.
				var candidates []map[string]json.RawMessage
				if json.Unmarshal(obj["candidates"], &candidates) == nil {
					for _, candidate := range candidates {
						var reason string
						_ = json.Unmarshal(candidate["finishReason"], &reason)
						// FINISH_REASON_UNSPECIFIED means the model has not finished;
						// treating it as terminal dropped the rest of the answer.
						if reason != "" && reason != "FINISH_REASON_UNSPECIFIED" {
							terminal = true
						}
					}
				}
			}
			// Usage only ever appears in a few events; a byte scan is far cheaper
			// than re-parsing the event body for every chunk.
			if bytes.Contains(raw, sseUsageKey) || bytes.Contains(raw, sseGeminiUsageKey) {
				result.Usage = parseUsageObject(obj, protocol, result.Usage)
			}
			if protocol == "responses" && obj["response"] != nil {
				if _, ok := ctx.Value(responseObserverKey{}).(responseObserver); ok {
					var nested map[string]json.RawMessage
					if json.Unmarshal(obj["response"], &nested) != nil {
						failure = "invalid_stateful_response"
						return fmt.Errorf("invalid stateful response")
					}
					if err := observeResponse(ctx, nested, typ == "response.completed" || typ == "response.incomplete"); err != nil {
						failure = "continuation_state_unavailable"
						return err
					}
					obj["response"], _ = json.Marshal(nested)
					raw, _ := json.Marshal(obj)
					lines = []string{}
					if eventType != "" {
						lines = append(lines, "event: "+eventType)
					}
					lines = append(lines, "data: "+string(raw))
				}
			}
			if typ == "error" || typ == "response.failed" || obj["error"] != nil {
				streamError = true
			}
			if protocol == "messages" && typ == "message_stop" || protocol == "responses" && (typ == "response.completed" || typ == "response.incomplete") {
				terminal = true
			}
			rewrittenModel := false
			if _, ok := obj["model"]; ok {
				obj["model"], _ = json.Marshal(publicModel)
				rewrittenModel = true
			}
			for _, name := range []string{"message", "response"} {
				if obj[name] != nil {
					var nested map[string]json.RawMessage
					if json.Unmarshal(obj[name], &nested) == nil && nested["model"] != nil {
						nested["model"], _ = json.Marshal(publicModel)
						obj[name], _ = json.Marshal(nested)
						rewrittenModel = true
					}
				}
			}
			// Gemini names the upstream model in every streamed chunk; the
			// non-streaming path already rewrites modelVersion, and leaking the
			// upstream name here exposed the routed backend to the caller.
			if protocol == "gemini" {
				if value, ok := obj["modelVersion"]; ok && !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
					obj["modelVersion"], _ = json.Marshal(publicModel)
					rewrittenModel = true
				}
			}
			if rewrittenModel {
				rewritten, _ := json.Marshal(obj)
				lines = []string{}
				if eventType != "" {
					lines = append(lines, "event: "+eventType)
				}
				lines = append(lines, "data: "+string(rewritten))
			}
		}
		if protocol == "chat" && data == "[DONE]" {
			terminal = true
		}
		if streamError {
			failure = "upstream_error_event"
			return errors.New("upstream stream error")
		}
		if result.TTFTMs == nil && len(dataLines) > 0 {
			ms := time.Since(start).Milliseconds()
			result.TTFTMs = &ms
			diagnostics.Log(ctx, slog.LevelInfo, "gateway.stream_first_event", "ttft_ms", ms)
		}
		if protocol == "chat" && len(dataLines) > 0 {
			lines = normalizeChatEventLines(lines, &chatRoleSent, includeUsage)
		}
		wire := strings.Join(lines, "\n") + "\n\n"
		_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
		stage = "write_event"
		n, err := io.WriteString(w, wire)
		result.Bytes += int64(n)
		if err == nil {
			err = controller.Flush()
		}
		if err != nil {
			failure = "downstream_write_failed"
			diagnostics.Log(ctx, slog.LevelWarn, "gateway.stream_write_failed", "error_class", diagnostics.ErrorClass(err))
		} else {
			stage = "read"
		}
		return err
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := sendEvent(); err != nil {
				streamError = true
				break
			}
			if contentBlocked {
				// A prompt-level block ends the stream: nothing but (at most) usage
				// can follow it, and continuing would delay the in-band error while
				// appending frames after it.
				break
			}
			if terminal {
				if protocol != "gemini" {
					break
				}
				// Gemini's terminal frame is followed by usageMetadata; a bounded
				// number of trailing frames keeps a chatty upstream from hanging
				// the read while still capturing the usage frame.
				postTerminal++
				if postTerminal > 8 {
					break
				}
			}
		} else {
			event = append(event, line)
		}
		if ctx.Err() != nil {
			break
		}
	}
	// Inspect the read error before handing the trailing partial event to the
	// client: a truncated frame must not look like a valid final event. The same
	// applies to a stream cut off at the byte budget, and to any event already
	// flushed at its blank line (its buffer was consumed by sendEvent, so nothing
	// is left to send twice).
	scanErr := scanner.Err()
	received = streamByteBudget + 1 - limitedReader.N
	if limitedReader.N == 0 {
		// The spare byte was consumed too, so the reader stopped without proving
		// the upstream finished. Treat it as truncation even when a terminal frame
		// happened to arrive before the cut.
		failure = "stream_size_limit"
		limited = true
	}
	if scanErr == nil && !limited && len(event) > 0 && ctx.Err() == nil {
		if err := sendEvent(); err != nil {
			streamError = true
		}
	}
	if contentBlocked && !streamError && scanErr == nil && !limited && ctx.Err() == nil {
		// The HTTP status line (200) and the provider's own frame are already on
		// the wire, so a 400 is impossible: the block can only be reported in-band,
		// with the readable Chinese message the non-streaming path already uses.
		// Status "rejected" keeps the attempt out of the failure/cooldown
		// classification (it is a content decision on a healthy channel) and
		// NoCost releases the reservation without charging for output that never
		// existed.
		result.Status = "rejected"
		result.Code = "content_blocked"
		failure = "content_blocked"
		_, message := clientFacingError(result.Code)
		_, _ = io.WriteString(w, streamErrorEvent(protocol, result.Code, message))
		_ = controller.Flush()
		return result
	}
	if terminal && recognized && !streamError && scanErr == nil && !limited && ctx.Err() == nil {
		result.Status = "succeeded"
		result.Code = ""
		if observationOK {
			if _, err := observer.End(); err == nil {
				result.Observed = replyEvidence(observer.Response, true)
			}
		}
		return result
	}
	if scanErr != nil {
		result.Code = streamFailureCode(scanErr, result.Code)
		if isTransportLimit(scanErr) {
			failure = "sse_transport_limit"
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		result.Status = "cancelled"
		result.Code = "request_cancelled"
	} else {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(scanErr, context.DeadlineExceeded) {
			// The route deadline, not an upstream framing problem, ended the
			// stream. Converted streams already use the same code.
			result.Code = "request_deadline_exceeded"
		}
		// Emit only a sanitized protocol error; never disclose upstream error text.
		code := result.Code
		if code == "" {
			code = "upstream_stream_incomplete"
		}
		_, _ = io.WriteString(w, streamErrorEvent(protocol, code, "Upstream stream ended unexpectedly"))
		_ = controller.Flush()
	}
	return result
}

func ParseUsage(raw []byte, protocol string, previous domain.Usage) domain.Usage {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return previous
	}
	return parseUsageObject(object, protocol, previous)
}

// usageCount reads one bounded non-negative token count.
func usageCount(object map[string]json.RawMessage, name string) *int64 {
	raw, ok := object[name]
	if !ok {
		return nil
	}
	var value int64
	if string(raw) == "null" || json.Unmarshal(raw, &value) != nil || value < 0 || value > 1000000000 {
		return nil
	}
	return &value
}

// cacheCreationTokens reads Anthropic cache-creation usage. The two TTL buckets
// are authoritative when present (a missing bucket counts as zero), so a later
// event carrying only the breakdown is not blocked by an earlier zero total.
// The flat total remains the fallback.
func cacheCreationTokens(usage map[string]json.RawMessage) *int64 {
	var details map[string]json.RawMessage
	if json.Unmarshal(usage["cache_creation"], &details) == nil && details != nil {
		a, b := usageCount(details, "ephemeral_5m_input_tokens"), usageCount(details, "ephemeral_1h_input_tokens")
		if a != nil || b != nil {
			total := int64(0)
			if a != nil {
				total += *a
			}
			if b != nil {
				total += *b
			}
			if total <= 1000000000 {
				return &total
			}
			return nil
		}
	}
	return usageCount(usage, "cache_creation_input_tokens")
}

// parseUsageObject reuses an already decoded event so the streaming path does
// not parse the same bytes three times per chunk.
func parseUsageObject(object map[string]json.RawMessage, protocol string, previous domain.Usage) domain.Usage {
	if object == nil {
		return previous
	}
	if protocol == "gemini" {
		var u map[string]json.RawMessage
		if json.Unmarshal(object["usageMetadata"], &u) != nil {
			return previous
		}
		read := func(k string) *int64 {
			var n int64
			if u[k] == nil || string(u[k]) == "null" || json.Unmarshal(u[k], &n) != nil || n < 0 || n > 1000000000 {
				return nil
			}
			return &n
		}
		in, out, cached := read("promptTokenCount"), read("candidatesTokenCount"), read("cachedContentTokenCount")
		if in != nil {
			if cached != nil && *cached <= *in {
				v := *in - *cached
				in = &v
			}
			previous.Input = in
		}
		if cached != nil {
			previous.CacheRead = cached
		}
		thoughts := read("thoughtsTokenCount")
		if out != nil {
			if thoughts != nil {
				v := *out + *thoughts
				out = &v
			}
		} else {
			// A response can report only reasoning tokens for this candidate.
			// Ignoring them left Output nil and the attempt looked unmetered.
			out = thoughts
		}
		if out != nil {
			previous.Output = out
		}
		if in != nil || out != nil {
			previous.Source = "upstream_reported"
		}
		return previous
	}
	var typ string
	_ = json.Unmarshal(object["type"], &typ)
	if protocol == "messages" && object["message"] != nil {
		var m map[string]json.RawMessage
		if json.Unmarshal(object["message"], &m) == nil {
			object = m
		}
	}
	if protocol == "responses" && object["response"] != nil {
		var m map[string]json.RawMessage
		if json.Unmarshal(object["response"], &m) == nil {
			object = m
		}
	}
	var usage map[string]json.RawMessage
	if json.Unmarshal(object["usage"], &usage) != nil || usage == nil {
		return previous
	}
	read := func(name string) *int64 { return usageCount(usage, name) }
	in, out := read("input_tokens"), read("output_tokens")
	if protocol == "chat" {
		in, out = read("prompt_tokens"), read("completion_tokens")
	}
	if in != nil {
		previous.Input = in
	}
	if out != nil {
		previous.Output = out
	}
	if protocol == "messages" {
		if v := read("cache_read_input_tokens"); v != nil {
			previous.CacheRead = v
		}
		// Always parse the breakdown: an earlier event that reported only a
		// zero flat total used to block the detail event via `CacheWrite == nil`.
		if v := cacheCreationTokens(usage); v != nil {
			previous.CacheWrite = v
		}
	} else {
		detailsName := "input_tokens_details"
		if protocol == "chat" {
			detailsName = "prompt_tokens_details"
		}
		var details map[string]json.RawMessage
		if in != nil && json.Unmarshal(usage[detailsName], &details) == nil {
			var cached int64
			if details["cached_tokens"] != nil && string(details["cached_tokens"]) != "null" && json.Unmarshal(details["cached_tokens"], &cached) == nil && cached >= 0 && previous.Input != nil && cached <= *previous.Input {
				previous.CacheRead = &cached
				uncached := *previous.Input - cached
				previous.Input = &uncached
			}
		}
	}
	if in != nil || out != nil {
		previous.Source = "upstream_reported"
	}
	_ = typ
	return previous
}

// chatIncludeUsage reports whether the client asked for per-chunk usage.
func chatIncludeUsage(payload map[string]json.RawMessage) bool {
	raw, ok := payload["stream_options"]
	if !ok || len(raw) == 0 {
		return false
	}
	var options struct {
		IncludeUsage bool `json:"include_usage"`
	}
	return json.Unmarshal(raw, &options) == nil && options.IncludeUsage
}

// normalizeChatEventLines rewrites native Chat Completions chunks into the
// shape strict OpenAI clients expect. Upstream relays in this deployment can
// emit a role only on the final chunk, an empty-string finish_reason on
// intermediate chunks and provider-private delta fields; passing those through
// makes an SDK stop at the first chunk or reject the event entirely.
func normalizeChatEventLines(lines []string, roleSent *bool, includeUsage bool) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if !strings.HasPrefix(line, "data:") {
			out = append(out, line)
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			out = append(out, line)
			continue
		}
		var event map[string]any
		if json.Unmarshal([]byte(payload), &event) != nil {
			out = append(out, line)
			continue
		}
		choices, _ := event["choices"].([]any)
		final := false
		for _, rawChoice := range choices {
			choice, ok := rawChoice.(map[string]any)
			if !ok {
				continue
			}
			if finish, ok := choice["finish_reason"].(string); ok {
				if finish == "" {
					choice["finish_reason"] = nil
				} else {
					final = true
				}
			} else if choice["finish_reason"] != nil {
				final = true
			}
			delta, ok := choice["delta"].(map[string]any)
			if !ok {
				continue
			}
			delete(delta, "extra_fields")
			if raw, exists := delta["function_call"]; exists {
				if call, ok := raw.(map[string]any); !ok || (chatString(call["name"]) == "" && chatString(call["arguments"]) == "") {
					delete(delta, "function_call")
				}
			}
			if calls, ok := delta["tool_calls"].([]any); ok && len(calls) == 0 {
				delete(delta, "tool_calls")
			}
			if !*roleSent {
				if _, exists := delta["role"]; exists {
					*roleSent = true
				} else {
					delta["role"] = "assistant"
					*roleSent = true
				}
			}
		}
		if !includeUsage {
			// The upstream forces include_usage for billing and leaves the
			// null-valued field on every chunk. A client that did not ask for it
			// must not see the field before the terminal chunk.
			if !final {
				delete(event, "usage")
			}
			if len(choices) == 0 {
				continue
			}
		}
		encoded, err := json.Marshal(event)
		if err != nil {
			out = append(out, line)
			continue
		}
		out = append(out, "data: "+string(encoded))
	}
	return out
}

func chatString(value any) string {
	s, _ := value.(string)
	return s
}

type clientChatIncludeUsageKey struct{}

// clientChatIncludeUsage distinguishes the caller's stream_options from the one
// this gateway injects for upstream billing. Relay sees the attempted payload,
// which may already contain include_usage=true; the caller's intent is carried
// on the context by the handler.
func clientChatIncludeUsage(ctx context.Context, payload map[string]json.RawMessage) bool {
	if value, ok := ctx.Value(clientChatIncludeUsageKey{}).(bool); ok {
		return value
	}
	return chatIncludeUsage(payload)
}
