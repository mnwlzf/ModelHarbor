package gateway

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// sampleImageBase64 encodes a real 512x256 PNG. The gateway never decodes the
// payload, so the asset only has to be a truthful image: a fake string would
// make the test claim more than it checks.
func sampleImageBase64(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 512, 256))))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// imageRequest is one inline image request per dialect, so the gate is exercised
// through the same entry point a real client uses.
func imageRequest(protocol, data string) (path, body string) {
	switch protocol {
	case "chat":
		return "/v1/chat/completions", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + data + `"}}]}]}`
	case "messages":
		return "/v1/messages", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}]}]}`
	case "responses":
		return "/v1/responses", `{"model":"public","max_output_tokens":8,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"describe"},{"type":"input_image","image_url":"data:image/png;base64,` + data + `"}]}]}`
	case "gemini":
		return "/v1beta/models/public:generateContent", `{"contents":[{"role":"user","parts":[{"text":"describe"},{"inlineData":{"mimeType":"image/png","data":"` + data + `"}}]}]}`
	}
	return "", ""
}

// dialectReply answers in the dialect the gateway actually forwarded, so a
// successful attempt is a real round trip instead of a conversion failure.
func dialectReply(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(r.URL.Path, "generateContent"):
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":5}}`)
	case strings.HasSuffix(r.URL.Path, "/v1/messages"):
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"actual","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":5}}`)
	case strings.HasSuffix(r.URL.Path, "/v1/responses"):
		_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","model":"actual","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":20,"output_tokens":5}}`)
	default:
		success(w)
	}
}

// An inline image is forwarded to the upstream instead of being refused before
// routing. The upstream handler counts the calls, so a request that never left
// the gateway cannot pass by returning some other error.
func TestInlineImageIsNotRejectedAtTheGate(t *testing.T) {
	data := sampleImageBase64(t)
	for _, protocol := range []string{"chat", "messages", "responses", "gemini"} {
		t.Run(protocol, func(t *testing.T) {
			var calls atomic.Int32
			e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				dialectReply(w, r)
			}, 1)
			if protocol == "gemini" {
				useGeminiProtocol(t, e, route)
			}
			path, body := imageRequest(protocol, data)
			w := invoke(e, key, path, body)
			require.EqualValues(t, 1, calls.Load(), "inline image never reached the upstream: %v", w.Body.String())
			require.NotContains(t, w.Body.String(), "non_token_feature_not_supported")
			require.EqualValues(t, 200, w.Code, w.Body.String())
		})
	}
}

// State handles are not media: they address an upstream, tenant-scoped object
// this gateway cannot isolate, so they keep their own code and their own path.
func TestStatefulHandlesAreStillRejected(t *testing.T) {
	for _, tc := range []struct{ name, path, body string }{
		{name: "chat-file-id", path: "/v1/chat/completions",
			body: `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"file_id":"file-victim-1"}`},
		{name: "chat-audio-id", path: "/v1/chat/completions",
			body: `{"model":"public","max_tokens":8,"messages":[{"role":"assistant","content":null,"audio":{"id":"audio_victim_1"}}]}`},
		{name: "messages-document-file-id", path: "/v1/messages",
			body: `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"file-victim-2"}}]}]}`},
		{name: "responses-input-file-id", path: "/v1/responses",
			body: `{"model":"public","max_output_tokens":8,"input":[{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file-victim-3"}]}]}`},
		{name: "gemini-cached-content", path: "/v1beta/models/public:generateContent",
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"cachedContent":"cachedContents/victim"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("state handle reached upstream: %s", r.URL.Path)
			}, 1)
			w := invoke(e, key, tc.path, tc.body)
			require.EqualValues(t, 400, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), "stateful_feature_not_supported", w.Body.String())
		})
	}
}

// The count and the base64 volume are bounded per request. Both limits are the
// caller's answer, so they must not become a model-capability verdict: a request
// that is merely too big is never sent upstream at all.
func TestImageCountAndSizeLimits(t *testing.T) {
	data := sampleImageBase64(t)
	chatBody := func(blocks []string) string {
		return `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},` + strings.Join(blocks, ",") + `]}]}`
	}
	imageBlock := func(payload string) string {
		return `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + payload + `"}}`
	}
	nine := make([]string, 0, maxRequestImages+1)
	for i := 0; i <= maxRequestImages; i++ {
		nine = append(nine, imageBlock(data))
	}
	for _, tc := range []struct {
		name  string
		body  string
		code  string
		calls int32
	}{
		{name: "nine-chat-images", body: chatBody(nine), code: "media_too_large"},
		{
			// 17 MiB of base64 stays inside the 32 MiB wire cap, so only the
			// per-request image budget can refuse it.
			name: "seventeen-mib-single-image",
			body: chatBody([]string{imageBlock(strings.Repeat("A", 17<<20))}),
			code: "media_too_large",
		},
		{
			name:  "eight-small-images",
			body:  chatBody(nine[:maxRequestImages]),
			calls: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				success(w)
			}, 1)
			w := invoke(e, key, "/v1/chat/completions", tc.body)
			require.EqualValues(t, tc.calls, calls.Load(), w.Body.String())
			if tc.code != "" {
				require.EqualValues(t, 400, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), tc.code, w.Body.String())
				return
			}
			require.EqualValues(t, 200, w.Code, w.Body.String())
		})
	}
}

// The Gemini counter reads both protojson spellings and only counts a fileData
// reference as an image when its mime type says so.
func TestInlineImageUsageCountsGeminiParts(t *testing.T) {
	body := `{"contents":[{"role":"user","parts":[
		{"text":"hi"},
		{"inline_data":{"mime_type":"image/jpeg","data":"QUJD"}},
		{"fileData":{"mimeType":"image/png","fileUri":"https://x.test/a.png"}},
		{"fileData":{"mimeType":"application/pdf","fileUri":"https://x.test/a.pdf"}}
	]}]}`
	count, size := inlineImageUsage("gemini", gjson.Parse(body))
	require.Equal(t, 2, count)
	require.EqualValues(t, 4, size)
}
