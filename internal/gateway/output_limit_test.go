package gateway

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// C4: Gemini's REST API accepts both field spellings. The output-limit gate used
// to read only generationConfig.maxOutputTokens, so a `generation_config`
// (`max_output_tokens`) body reached the upstream unvalidated while the
// reservation was priced from the injected default.
func TestGeminiSnakeCaseGenerationConfigIsGated(t *testing.T) {
	var mu sync.Mutex
	var received string
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = string(raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}]}`)
	}, 1)
	useGeminiProtocol(t, e, route)
	contents := `"contents":[{"role":"user","parts":[{"text":"hi"}]}]`

	for _, limit := range []string{"0", "1000001"} {
		w := invoke(e, key, "/v1beta/models/public:generateContent", `{`+contents+`,"generation_config":{"max_output_tokens":`+limit+`}}`)
		require.EqualValues(t, http.StatusBadRequest, w.Code, "max_output_tokens=%s: %s", limit, w.Body.String())
		require.Contains(t, w.Body.String(), "invalid_output_limit", "max_output_tokens=%s: %s", limit, w.Body.String())
	}

	// An omitted limit is filled with the local estimate, in the spelling the
	// client used: a camelCase sibling would be a second value for one field.
	w := invoke(e, key, "/v1beta/models/public:generateContent", `{`+contents+`,"generation_config":{"temperature":0.2}}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%d %s", w.Code, w.Body.String())
	mu.Lock()
	body := received
	mu.Unlock()
	require.Contains(t, body, `"max_output_tokens":4096`, "default limit not injected: %s", body)
	require.NotContains(t, body, `"maxOutputTokens"`, "camelCase sibling was injected: %s", body)

	// Both spellings in one body cannot be priced: the upstream would pick one.
	w = invoke(e, key, "/v1beta/models/public:generateContent", `{`+contents+`,"generation_config":{"max_output_tokens":16},"generationConfig":{"maxOutputTokens":16}}`)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "%d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "invalid_generation_config", w.Body.String())
}

// The camelCase spelling keeps working, including the injected default.
func TestGeminiCamelCaseGenerationConfigStillGated(t *testing.T) {
	var mu sync.Mutex
	var received string
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = string(raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}]}`)
	}, 1)
	useGeminiProtocol(t, e, route)
	contents := `"contents":[{"role":"user","parts":[{"text":"hi"}]}]`
	w := invoke(e, key, "/v1beta/models/public:generateContent", `{`+contents+`,"generationConfig":{"maxOutputTokens":1000001}}`)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "%d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "invalid_output_limit", w.Body.String())

	w = invoke(e, key, "/v1beta/models/public:generateContent", `{`+contents+`,"generationConfig":{"maxOutputTokens":64}}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%d %s", w.Code, w.Body.String())
	mu.Lock()
	body := received
	mu.Unlock()
	require.True(t, strings.Contains(body, `"maxOutputTokens":64`), "client limit was rewritten: %s", body)
	require.NotContains(t, body, `"max_output_tokens"`, "snake_case sibling was injected: %s", body)
}
