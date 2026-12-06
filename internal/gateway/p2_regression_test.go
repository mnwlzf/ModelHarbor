package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// P2: the route timeout must bound the wait for response headers. A fixed
// transport cap is not involved; the request context carries the route budget.
func TestRelayRouteDeadlineBoundsSlowHeaders(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"late","model":"actual","choices":[{"message":{"role":"assistant","content":"late"}}]}`)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	recorder := httptest.NewRecorder()
	payload := map[string]json.RawMessage{"model": json.RawMessage(`"public"`)}
	started := time.Now()
	result := Relay(ctx, server.Client(), recorder, server.URL, "key", "chat", "public", payload, false, "chat")
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		require.LessOrEqual(t, elapsed, 2*time.Second, "header wait ignored the route deadline: %s", elapsed)
	}
	require.EqualValues(t, "request_deadline_exceeded", result.Code, "status=%s code=%s", result.Status, result.Code)
	require.False(t, result.Committed, "timeout before headers must not commit a response")
}

// P2: a stalled SSE body is bounded by the route deadline and is reported as a
// deadline, not as an upstream framing failure.
func TestRelayRouteDeadlineBoundsStalledStreamBody(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"id\":\"up\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	recorder := httptest.NewRecorder()
	payload := map[string]json.RawMessage{"model": json.RawMessage(`"public"`), "stream": json.RawMessage(`true`)}
	started := time.Now()
	result := Relay(ctx, server.Client(), recorder, server.URL, "key", "chat", "public", payload, true, "chat")
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		require.LessOrEqual(t, elapsed, 2*time.Second, "stalled body ignored the route deadline: %s", elapsed)
	}
	require.EqualValues(t, "request_deadline_exceeded", result.Code, "status=%s code=%s body=%s", result.Status, result.Code, recorder.Body.String())
	require.True(t, strings.Contains(recorder.Body.String(), `"request_deadline_exceeded"`), "client was not told the stream timed out: %s", recorder.Body.String())
}

// P2: a non-streaming body that stalls mid-payload is bounded by the route
// deadline and reported as a deadline instead of an incomplete upstream body.
func TestRelayRouteDeadlineBoundsStalledNonStreamBody(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"partial"`)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	recorder := httptest.NewRecorder()
	payload := map[string]json.RawMessage{"model": json.RawMessage(`"public"`)}
	started := time.Now()
	result := Relay(ctx, server.Client(), recorder, server.URL, "key", "chat", "public", payload, false, "chat")
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		require.LessOrEqual(t, elapsed, 2*time.Second, "stalled body ignored the route deadline: %s", elapsed)
	}
	require.EqualValues(t, "request_deadline_exceeded", result.Code, "status=%s code=%s", result.Status, result.Code)
	require.False(t, result.Committed, "a stalled body must not be committed")
}

// P1-9: 402 is this account's billing state, not a site-wide outage. Keeping a
// distinct code lets the probe classifier scope the failure to the account, and
// the attempt is retryable so the request can fail over to a sibling account.
func TestRelay402IsAccountBillingRequired(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":"no credit"}`)
	}))
	defer server.Close()
	recorder := httptest.NewRecorder()
	payload := map[string]json.RawMessage{"model": json.RawMessage(`"public"`)}
	result := Relay(context.Background(), server.Client(), recorder, server.URL, "key", "chat", "public", payload, false, "chat")
	require.EqualValues(t, "billing_required", result.Code, "status=%s code=%s", result.Status, result.Code)
	require.EqualValues(t, http.StatusPaymentRequired, result.HTTPStatus, "status=%s code=%s", result.Status, result.Code)
	require.True(t, result.Retry, "402 did not authorize a failover to a funded account")
	require.False(t, result.Committed, "402 must not commit a downstream response")
}

// A 402 from the upstream is this site's account credit state, not the client's
// payment problem. Forwarding it verbatim invited the client to top up an
// account it does not own, so it is reported as a gateway failure.
func TestUpstreamBillingRequiredMapsToBadGateway(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":"no credit"}`)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, http.StatusBadGateway, w.Code, "%d %s", w.Code, w.Body.String())
	// The internal record still keeps the real upstream status: only the client
	// facing mapping changes.
	d := lastDetail(t, e)
	require.EqualValues(t, http.StatusPaymentRequired, d.Attempts[0].HTTPStatus, "%+v", d.Attempts)
}

// P2: a Messages cache_creation_input_tokens count must be folded into the
// target protocol usage at the terminal frame. It must never surface as an
// error after the converted body was already delivered.
func TestConvertedStreamCacheWriteFoldsBeforeTerminalFrame(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"actual\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0,\"cache_read_input_tokens\":8,\"cache_creation_input_tokens\":4}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"OK\"}}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}, 1)
	cfg, err := e.Store.RouteGatewaySettings(context.Background(), route)
	require.NoError(t, err)
	cfg.AllowConversion = true
	for i := range cfg.Channels {
		cfg.Channels[i].Protocol = "messages"
		cfg.Channels[i].Protocols = []string{"messages"}
	}
	require.NoError(t, e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg))

	body := `{"model":"public","stream":true,"messages":[{"role":"user","content":"hello"}]}`
	w := invoke(e, key, "/v1/chat/completions", body)
	require.EqualValues(t, http.StatusOK, w.Code, "%d %s", w.Code, w.Body.String())
	wire := w.Body.String()
	require.False(t, strings.Contains(wire, "event: error"), "cache write surfaced as a late stream error: %s", wire)
	require.False(t, strings.Contains(wire, "conversion_failed"), "cache write surfaced as a late stream error: %s", wire)
	require.False(t, strings.Contains(wire, "cache_usage_unrepresentable"), "cache write surfaced as a late stream error: %s", wire)
	require.True(t, strings.Contains(wire, `"prompt_tokens":22`), "cache creation was not folded into chat usage: %s", wire)
	if got := strings.Count(wire, `"content":"OK"`); got != 1 {
		require.EqualValues(t, 1, got, "converted content delivered %d times: %s", got, wire)
	}
	require.False(t, strings.Contains(wire, `"usage":{}`), "converted stream emitted empty usage: %s", wire)
	d := lastDetail(t, e)
	require.EqualValues(t, "succeeded", d.Request.Status, "request status=%s attempts=%d", d.Request.Status, len(d.Attempts))
	require.EqualValues(t, 1, len(d.Attempts), "request status=%s attempts=%d", d.Request.Status, len(d.Attempts))
	require.NotNil(t, d.Attempts[0].Usage.CacheWrite, "native cache write lost from billing usage: %+v", d.Attempts[0].Usage)
	require.EqualValues(t, 4, *d.Attempts[0].Usage.CacheWrite, "native cache write lost from billing usage: %+v", d.Attempts[0].Usage)
}
