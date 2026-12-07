package gateway

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// A provider-executed tool declaration is forwarded once the operator explicitly
// accepts per-use billing; it must not be rejected as an unsupported feature.
func TestServerToolDeclarationIsForwarded(t *testing.T) {
	t.Setenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS", "true")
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
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	mu.Lock()
	defer mu.Unlock()
	require.True(t, strings.Contains(received, `"web_search"`), "server tool not forwarded: %s", received)
}

// Without the explicit opt-in, a hosted tool would be executed and billed by the
// provider while the local estimator counts zero, so the request is refused.
func TestServerToolDeclarationRequiresExplicitOptIn(t *testing.T) {
	e, key, _, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Fatal("hosted tool reached upstream") }, 1)
	payload := `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":"search"}],"tools":[{"type":"web_search"}]}`
	w := invoke(e, key, "/v1/chat/completions", payload)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "non_token_feature_not_supported"), "status=%d body=%s", w.Code, w.Body.String())
	options := `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":"search"}],"web_search_options":{}}`
	if w := invoke(e, key, "/v1/chat/completions", options); w.Code != http.StatusBadRequest {
		require.EqualValues(t, http.StatusBadRequest, w.Code, "web_search_options accepted: %d %s", w.Code, w.Body.String())
	}
}

// Input media is forwarded verbatim on native passthrough: whether the upstream
// accepts the asset is the upstream's answer, and the cost is reconciled from
// its ledger afterwards.
func TestInputMediaIsForwarded(t *testing.T) {
	var mu sync.Mutex
	var received string
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = string(body)
		mu.Unlock()
		success(w)
	}, 1)
	payload := `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}]}`
	w := invoke(e, key, "/v1/chat/completions", payload)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	mu.Lock()
	defer mu.Unlock()
	require.True(t, strings.Contains(received, `"image_url"`), "media not forwarded: %s", received)
}

// A protocol conversion cannot carry media, so no candidate can serve the
// request: it is refused with a precise reason instead of forwarding a body
// that lost the image.
func TestInputMediaConversionIsRefused(t *testing.T) {
	e, key, _, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Fatal("media reached an upstream that cannot receive it") }, 1)
	payload := `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AAA"}}]}]}`
	w := invoke(e, key, "/v1beta/models/public:generateContent", payload)
	require.GreaterOrEqual(t, w.Code, http.StatusBadRequest, "status=%d body=%s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "protocol_conversion_unsupported") || strings.Contains(w.Body.String(), "no_eligible_upstream"), "status=%d body=%s", w.Code, w.Body.String())
}

// Output media still cannot be relayed: the response envelope validation only
// understands text and tool calls, so the request is refused before it is billed.
func TestOutputMediaStillRejected(t *testing.T) {
	e, key, _, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Fatal("output media reached upstream") }, 1)
	for _, tc := range []struct{ name, path, body string }{
		{"chat-modalities", "/v1/chat/completions", `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"draw"}],"modalities":["text","image"]}`},
		{"chat-audio", "/v1/chat/completions", `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"speak"}],"audio":{"voice":"alloy"}}`},
		{"gemini-response-modalities", "/v1beta/models/public:generateContent", `{"contents":[{"role":"user","parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := invoke(e, key, tc.path, tc.body)
			require.EqualValues(t, http.StatusBadRequest, w.Code, "status=%d body=%s", w.Code, w.Body.String())
			require.True(t, strings.Contains(w.Body.String(), "non_token_feature_not_supported"), "unexpected body: %s", w.Body.String())
		})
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
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	mu.Lock()
	defer mu.Unlock()
	require.False(t, strings.Contains(received, "server_tool_use"), "provider blocks leaked upstream: %s", received)
	require.False(t, strings.Contains(received, "web_search_tool_result"), "provider blocks leaked upstream: %s", received)
	require.True(t, strings.Contains(received, `"sunny"`), "conversation content lost: %s", received)
}
