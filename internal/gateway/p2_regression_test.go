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
		t.Fatalf("header wait ignored the route deadline: %s", elapsed)
	}
	if result.Code != "request_deadline_exceeded" {
		t.Fatalf("status=%s code=%s", result.Status, result.Code)
	}
	if result.Committed {
		t.Fatal("timeout before headers must not commit a response")
	}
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
		t.Fatalf("stalled body ignored the route deadline: %s", elapsed)
	}
	if result.Code != "request_deadline_exceeded" {
		t.Fatalf("status=%s code=%s body=%s", result.Status, result.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `"request_deadline_exceeded"`) {
		t.Fatalf("client was not told the stream timed out: %s", recorder.Body.String())
	}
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
		t.Fatalf("stalled body ignored the route deadline: %s", elapsed)
	}
	if result.Code != "request_deadline_exceeded" {
		t.Fatalf("status=%s code=%s", result.Status, result.Code)
	}
	if result.Committed {
		t.Fatal("a stalled body must not be committed")
	}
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
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowConversion = true
	for i := range cfg.Channels {
		cfg.Channels[i].Protocol = "messages"
		cfg.Channels[i].Protocols = []string{"messages"}
	}
	if err := e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg); err != nil {
		t.Fatal(err)
	}

	body := `{"model":"public","stream":true,"messages":[{"role":"user","content":"hello"}]}`
	w := invoke(e, key, "/v1/chat/completions", body)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	wire := w.Body.String()
	if strings.Contains(wire, "event: error") || strings.Contains(wire, "conversion_failed") || strings.Contains(wire, "cache_usage_unrepresentable") {
		t.Fatalf("cache write surfaced as a late stream error: %s", wire)
	}
	if !strings.Contains(wire, `"prompt_tokens":22`) {
		t.Fatalf("cache creation was not folded into chat usage: %s", wire)
	}
	if got := strings.Count(wire, `"content":"OK"`); got != 1 {
		t.Fatalf("converted content delivered %d times: %s", got, wire)
	}
	if strings.Contains(wire, `"usage":{}`) {
		t.Fatalf("converted stream emitted empty usage: %s", wire)
	}
	d := lastDetail(t, e)
	if d.Request.Status != "succeeded" || len(d.Attempts) != 1 {
		t.Fatalf("request status=%s attempts=%d", d.Request.Status, len(d.Attempts))
	}
	if d.Attempts[0].Usage.CacheWrite == nil || *d.Attempts[0].Usage.CacheWrite != 4 {
		t.Fatalf("native cache write lost from billing usage: %+v", d.Attempts[0].Usage)
	}
}
