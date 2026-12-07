package protocol

import (
	"encoding/json"
	"errors"
	"testing"
)

// validateBody runs the shared conversation validator, the entry point both the
// gateway and the converter use, over one body.
func validateBody(t *testing.T, p, body string) error {
	t.Helper()
	payload := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("bad test body: %v\nbody: %s", err, body)
	}
	return ValidateRequest(p, payload)
}

// Documented input-media blocks are accepted and forwarded verbatim on native
// passthrough. The gateway no longer refuses a request because it cannot price
// the asset locally; the upstream decides whether it accepts it.
func TestInputMediaBlocksAreAccepted(t *testing.T) {
	for _, tc := range []struct{ name, protocol, body string }{
		{"chat/image-url", "chat", `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}]}`},
		{"chat/input-image", "chat", `{"model":"m","messages":[{"role":"user","content":[{"type":"input_image","image_url":"https://x/y.png"}]}]}`},
		{"chat/input-audio", "chat", `{"model":"m","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAA","format":"wav"}}]}]}`},
		{"chat/input-file", "chat", `{"model":"m","messages":[{"role":"user","content":[{"type":"input_file","filename":"a.pdf","file_data":"AAA"}]}]}`},
		{"messages/image", "messages", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAA"}}]}]}`},
		{"messages/document", "messages", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAA"}}]}]}`},
		{"messages/tool-result-image", "messages", `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAA"}}]}]}]}`},
		{"responses/content-input-image", "responses", `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"},{"type":"input_image","image_url":"https://x/y.png"}]}]}`},
		{"responses/item-input-image", "responses", `{"model":"m","input":[{"type":"input_image","image_url":"https://x/y.png"}]}`},
		{"responses/item-input-video", "responses", `{"model":"m","input":[{"type":"input_video","video_url":"https://x/v.mp4"}]}`},
		{"responses/tool-output-media", "responses", `{"model":"m","input":[{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"https://x/y.png"}]}]}`},
		{"gemini/inline-data", "gemini", `{"contents":[{"role":"user","parts":[{"text":"hi"},{"inlineData":{"mimeType":"image/png","data":"AAA"}}]}]}`},
		{"gemini/file-data-snake-case", "gemini", `{"contents":[{"role":"user","parts":[{"file_data":{"mime_type":"application/pdf","file_uri":"gs://b/x"}}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateBody(t, tc.protocol, tc.body); err != nil {
				t.Fatalf("input media must validate: %v\nbody: %s", err, tc.body)
			}
		})
	}
}

// A media block still has to be a documented shape. An unknown block type, a
// media block without its payload, or a part that mixes media with another
// payload stays refused, because the gateway cannot tell what the upstream would
// make of it.
func TestMalformedMediaBlocksStayRefused(t *testing.T) {
	for _, tc := range []struct{ name, protocol, body string }{
		{"chat/unknown-block", "chat", `{"model":"m","messages":[{"role":"user","content":[{"type":"image","image":{"url":"x"}}]}]}`},
		{"chat/image-without-payload", "chat", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url"}]}]}`},
		{"chat/empty-image-url", "chat", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":""}]}]}`},
		{"messages/image-without-source", "messages", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image"}]}]}`},
		{"responses/unknown-item", "responses", `{"model":"m","input":[{"type":"input_photo","url":"https://x/y.png"}]}`},
		{"gemini/media-beside-text", "gemini", `{"contents":[{"role":"user","parts":[{"text":"hi","inlineData":{"mimeType":"image/png","data":"AAA"}}]}]}`},
		{"gemini/media-beside-signature", "gemini", `{"contents":[{"role":"user","parts":[{"thoughtSignature":"c2ln","inlineData":{"mimeType":"image/png","data":"AAA"}}]}]}`},
		{"gemini/inline-data-without-mime", "gemini", `{"contents":[{"role":"user","parts":[{"inlineData":{"data":"AAA"}}]}]}`},
		{"gemini/file-data-without-uri", "gemini", `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"application/pdf"}}]}]}`},
		{"gemini/system-instruction-media", "gemini", `{"systemInstruction":{"parts":[{"inlineData":{"mimeType":"image/png","data":"AAA"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateBody(t, tc.protocol, tc.body); err == nil {
				t.Fatalf("malformed media must stay refused: %s", tc.body)
			}
		})
	}
}

// A conversion carries inline images (see image_convert_test.go), but the media
// types with no neutral form still fail loudly instead of forwarding a body that
// lost the asset. The error carries ErrMediaConversionUnsupported, because this
// is the adapter's limit and not a statement about the model.
func TestMediaConversionFailsLoudly(t *testing.T) {
	for _, tc := range []struct{ name, from, to, body string }{
		{"messages-document-to-chat", "messages", "chat", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAA"}}]}]}`},
		{"gemini-file-data-to-chat", "gemini", "chat", `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/png","fileUri":"gs://b/x.png"}}]}]}`},
		{"chat-input-file-to-gemini", "chat", "gemini", `{"model":"m","messages":[{"role":"user","content":[{"type":"input_file","filename":"a.pdf","file_data":"AAA"}]}]}`},
		{"chat-input-audio-to-gemini", "chat", "gemini", `{"model":"m","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAA","format":"wav"}}]}]}`},
		{"gemini-remote-image-to-chat", "gemini", "chat", `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/png","fileUri":"https://x/y.png"}}]}]}`},
		{"chat-remote-image-to-gemini", "chat", "gemini", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/y.png"}}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]json.RawMessage{}
			if err := json.Unmarshal([]byte(tc.body), &payload); err != nil {
				t.Fatalf("bad test body: %v", err)
			}
			if _, err := ConvertRequest(tc.from, tc.to, payload); !errors.Is(err, ErrMediaConversionUnsupported) {
				t.Fatalf("conversion must refuse this media as a conversion limit (%v), got %v: %s", ErrMediaConversionUnsupported, err, tc.body)
			}
		})
	}
}
