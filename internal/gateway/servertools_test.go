package gateway

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// A provider-executed tool declaration must be forwarded, not rejected as a
// non-token feature.
func TestServerToolDeclarationIsForwarded(t *testing.T) {
	var mu sync.Mutex
	var received string
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = string(body)
		mu.Unlock()
		success(w)
	}, 1)
	payload := `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":"what is deepseek"}],` +
		`"tools":[{"type":"function","function":{"name":"clock","parameters":{"type":"object"}}},{"type":"web_search"}]}`
	w := invoke(e, key, "/v1/chat/completions", payload)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(received, `"web_search"`) {
		t.Fatalf("server tool not forwarded: %s", received)
	}
}

// Media input still requires a per-image billing model we do not have.
func TestMediaRequestStillRejected(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	payload := `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.test/a.png"}}]}]}`
	w := invoke(e, key, "/v1/chat/completions", payload)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "non_token_feature_not_supported") {
		t.Fatalf("unexpected body: %s", w.Body.String())
	}
}

// Non-Anthropic upstreams reject replayed provider blocks, so the gateway
// strips them before forwarding while keeping the rest of the conversation.
func TestServerToolHistoryStrippedForNonAnthropicUpstream(t *testing.T) {
	var mu sync.Mutex
	var received string
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
	}, 1)
	payload := `{"model":"public","max_tokens":32,"messages":[` +
		`{"role":"user","content":"weather"},` +
		`{"role":"assistant","content":[` +
		`{"type":"server_tool_use","id":"srvtoolu_ws_1","name":"web_search","input":{"query":"weather"}},` +
		`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_ws_1","content":[]},` +
		`{"type":"text","text":"sunny"}]},` +
		`{"role":"user","content":"thanks"}]}`
	w := invoke(e, key, "/v1/messages", payload)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(received, "server_tool_use") || strings.Contains(received, "web_search_tool_result") {
		t.Fatalf("provider blocks leaked upstream: %s", received)
	}
	if !strings.Contains(received, `"sunny"`) {
		t.Fatalf("conversation content lost: %s", received)
	}
}
