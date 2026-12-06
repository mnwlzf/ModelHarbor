package gateway

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// P1-8: every body below is a documented position that carries a payload the
// local estimator cannot price, and each one used to reach the upstream. The
// upstream handler fails the test, so a forwarded request cannot pass silently.
func TestScanRejectsDocumentedPayloadSmuggling(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unpriced payload reached upstream: %s", r.URL.Path)
	}, 1)
	webFetch := func(source string) string {
		return `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"document","source":` + source + `}}}]}]}`
	}
	for _, tc := range []struct{ name, path, body, code string }{
		{
			name: "chat-message-audio",
			path: "/v1/chat/completions",
			body: `{"model":"public","max_tokens":8,"messages":[{"role":"assistant","content":null,"audio":{"id":"audio_victim_123"}}]}`,
			code: "stateful_feature_not_supported",
		},
		{
			name: "messages-web-fetch-document",
			path: "/v1/messages",
			body: webFetch(`{"type":"base64","media_type":"application/pdf","data":"AAA"}`),
			code: "non_token_feature_not_supported",
		},
		{
			name: "messages-web-fetch-file-id",
			path: "/v1/messages",
			body: webFetch(`{"type":"file","file_id":"file-victim-1"}`),
			code: "stateful_feature_not_supported",
		},
		{
			name: "gemini-inline-data-snake-case",
			path: "/v1beta/models/public:generateContent",
			body: `{"contents":[{"role":"user","parts":[{"inline_data":{"mime_type":"image/png","data":"AAA"},"thoughtSignature":"c2ln"}]}]}`,
			code: "non_token_feature_not_supported",
		},
		{
			name: "gemini-response-modalities",
			path: "/v1beta/models/public:generateContent",
			body: `{"contents":[{"role":"user","parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`,
			code: "non_token_feature_not_supported",
		},
		{
			// The multi-part function response carries no media here, so the
			// conversation validator is the layer that refuses it.
			name: "gemini-function-response-parts",
			path: "/v1beta/models/public:generateContent",
			body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fetch","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"fetch","response":{"ok":true},"parts":[{"text":"extra"}]}}]}]}`,
			code: "invalid_conversation",
		},
		{
			name: "gemini-thought-signature-foreign-sibling",
			path: "/v1beta/models/public:generateContent",
			body: `{"contents":[{"role":"model","parts":[{"thoughtSignature":"c2ln","videoMetadata":{"fps":24}}]},{"role":"user","parts":[{"text":"continue"}]}]}`,
			code: "invalid_conversation",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := invoke(e, key, tc.path, tc.body)
			require.EqualValues(t, 400, w.Code, "%v", w.Body.String())
			require.Contains(t, w.Body.String(), tc.code, "%v", w.Body.String())
		})
	}
}

// The other half of the contract: the documented no-payload shapes stay
// token-priced. Plain text, an explicit null audio handle, and a tool schema
// that merely declares `document`/`audio` properties all reach the upstream.
func TestScanKeepsPlainTextAndNullAudio(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	for _, tc := range []struct{ name, body string }{
		{name: "chat-plain-text", body: `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`},
		{name: "chat-audio-null", body: `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi","audio":null}]}`},
		{name: "chat-tool-schema-document", body: `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"document":{"type":"string"},"audio":{"type":"string"}}}}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := invoke(e, key, "/v1/chat/completions", tc.body)
			require.EqualValues(t, 200, w.Code, "%v", w.Body.String())
		})
	}
}
