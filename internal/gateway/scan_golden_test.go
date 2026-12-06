package gateway

import (
	"encoding/json"
	"testing"

	"modelharbor/internal/domain"
)

// scanGoldenCase pins the two request scanners to observable behaviour instead
// of to their implementation. The table was recorded from the recursive
// keyword scanners before the gjson rewrite and is the contract the rewrite had
// to preserve; it stays useful afterwards as a regression net for the
// false-positive cases that motivated the refactor.
type scanGoldenCase struct {
	name string
	body string
	// tokenOnly is the textCostOnly verdict: true means the request can be
	// priced from token counts alone.
	tokenOnly bool
	// stateful is the hasStateReference verdict: true means the body addresses
	// upstream server-side state this gateway cannot isolate.
	stateful bool
}

func scanGoldenCases() []scanGoldenCase {
	return []scanGoldenCase{
		// ---- plain text requests are priced from tokens alone -------------
		{name: "chat/plain-string", body: `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, tokenOnly: true},
		{name: "chat/text-parts", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`, tokenOnly: true},
		{name: "chat/tools-function", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"file_id":{"type":"string"},"image":{"type":"string"}}}}}]}`, tokenOnly: true},
		// Deliberate difference from the legacy scanner, which rejected any
		// `tools` value that was not an array: a null declaration list carries
		// nothing to price, and clients that serialize absent tools as null are
		// otherwise refused a text-only request.
		{name: "chat/tools-null", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":null}`, tokenOnly: true},
		{name: "chat/tools-empty-array", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[]}`, tokenOnly: true},
		{name: "chat/tool-call-arguments-file-id", body: `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"file_id\":\"file-1\"}"}}]},{"role":"tool","tool_call_id":"c1","content":"ok"}]}`, tokenOnly: true},
		{name: "messages/plain", body: `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, tokenOnly: true},
		{name: "messages/cache-control", body: `{"model":"m","max_tokens":16,"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"hi"}]}`, tokenOnly: true},
		{name: "responses/plain-string", body: `{"model":"m","input":"hi"}`, tokenOnly: true},
		{name: "responses/input-message", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`, tokenOnly: true},
		{name: "responses/input-text-array", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"store":false}`, tokenOnly: true},
		{name: "gemini/plain", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":64}}`, tokenOnly: true},
		{name: "gemini/system-instruction", body: `{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, tokenOnly: true},
		{name: "gemini/tools-function-declarations", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object","properties":{"file_id":{"type":"string"}}}}]}]}`, tokenOnly: true},
		{name: "responses/tools-function-schema-file-id", body: `{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{"file_id":{"type":"string"}}}}]}`, tokenOnly: true},

		// ---- historical false positives: tool payloads are caller data ----
		// Claude Code tool schemas and tool arguments mention file_id, image,
		// prompt and container; none of them is a media payload or a state handle.
		{name: "messages/tool-use-input-file-id", body: `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_id":"file-abc","image":"img.png","prompt":"read it"}}]}]}`, tokenOnly: true},
		{name: "messages/tool-use-stateful-keys", body: `{"model":"m","max_tokens":32,"tools":[{"name":"WebFetch","input_schema":{"type":"object"}}],"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"WebFetch","input":{"prompt":"p","container":"c","file_id":"f"}}]}]}`, tokenOnly: true},
		{name: "gemini/function-call-stateful-args", body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"WebFetch","args":{"prompt":"p","container":"c","file_id":"f"}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"WebFetch","response":{"prompt":"p2"}}}]}]}`, tokenOnly: true},
		{name: "responses/function-call-output", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"c1","output":"{\"file_id\":\"f\"}"}]}`, tokenOnly: true},
		// Thinking blocks carry signatures and encrypted payloads; they are text.
		{name: "messages/thought-signature", body: `{"model":"m","max_tokens":16,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"text","text":"ok"}]}]}`, tokenOnly: true},
		{name: "messages/encrypted-content", body: `{"model":"m","max_tokens":16,"messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"xyz","encrypted_content":"abc"}]}]}`, tokenOnly: true},
		// An explicit null must not be read as a present feature (nor panic).
		{name: "gemini/generation-config-null", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":null}`, tokenOnly: true},
		// Nor is an explicit null a hosted-search request, and a text-only output
		// modality list is still priced per token: both used to be refused as a
		// non-token feature.
		{name: "chat/web-search-options-null", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"web_search_options":null}`, tokenOnly: true},
		{name: "chat/modalities-text", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"modalities":["text"]}`, tokenOnly: true},
		{name: "gemini/response-modalities-text", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"responseModalities":["TEXT"]}}`, tokenOnly: true},
		{name: "gemini/response-modalities-text-snake-case", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generation_config":{"response_modalities":["TEXT"]}}`, tokenOnly: true},

		// ---- media payloads are not token-priced --------------------------
		{name: "chat/image-url-part", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}]}`},
		{name: "chat/modalities-audio", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"modalities":["audio"]}`},
		{name: "chat/audio-key", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"audio":{"voice":"alloy"}}`},
		{name: "messages/image-block-source-file-id", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","file_id":"f"}}]}]}`, stateful: true},
		{name: "messages/tool-result-image", body: `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAA"}}]}]}]}`},
		{name: "messages/tool-result-file-id", body: `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"file","file_id":"f"}}]}]}]}`, stateful: true},
		{name: "responses/input-image", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"https://x/y.png"}]}]}`},
		{name: "responses/function-call-output-media", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"https://x/y.png"}]}]}`},
		{name: "responses/function-call-output-file-id", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"input_file","file_id":"file-1"}]}]}`, stateful: true},
		{name: "gemini/inline-data", body: `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AAA"}}]}]}`},
		{name: "gemini/file-data", body: `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"application/pdf","fileUri":"gs://b/x"}}]}]}`},
		{name: "gemini/cached-content", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"cachedContent":"cachedContents/abc"}`, stateful: true},
		// Fixed behaviour, no longer a recorded gap: generationConfig.
		// responseModalities is a documented Gemini position, so asking for image
		// output is not priced from tokens alone. The scanner reads the position
		// instead of the `modalities` keyword.
		{name: "gemini/response-modalities-image", body: `{"contents":[{"role":"user","parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`},

		// ---- P1-8: documented positions the first whitelist missed --------
		// Chat returns a generated audio asset as messages[].audio. Its id names an
		// upstream, tenant-scoped audio object, so it is both a media payload and a
		// state handle. An explicit null is "unset", not a payload.
		{name: "chat/message-audio", body: `{"model":"m","messages":[{"role":"assistant","content":null,"audio":{"id":"audio_victim_123"}}]}`, stateful: true},
		{name: "chat/message-audio-null", body: `{"model":"m","messages":[{"role":"user","content":"hi","audio":null}]}`, tokenOnly: true},
		{name: "chat/audio-null", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"audio":null}`, tokenOnly: true},
		// A tool schema that merely declares a `document`/`audio`/`video` property is
		// still a declaration: the scan reads content positions, not keywords.
		{name: "chat/tools-function-document-audio-properties", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"document":{"type":"string"},"audio":{"type":"string"},"video":{"type":"string"}}}}}]}`, tokenOnly: true},
		{name: "gemini/tools-declarations-document-properties", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object","properties":{"document":{"type":"string"},"audio":{"type":"string"}}}}]}]}`, tokenOnly: true},
		// A Messages web_fetch_tool_result nests the fetched asset two levels down
		// (`content.content`); `document`, `video` and `input_video` are the
		// protocols' own block types for it.
		{name: "messages/web-fetch-tool-result-document", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAA"}}}}]}]}`},
		{name: "messages/web-fetch-tool-result-file-id", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"document","source":{"type":"file","file_id":"file-victim-1"}}}}]}]}`, stateful: true},
		{name: "messages/web-fetch-tool-result-video", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"video","source":{"type":"base64","media_type":"video/mp4","data":"AAA"}}}}]}]}`},
		// A fetched page that comes back as text is still token-priced.
		{name: "messages/web-fetch-tool-result-text", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"text","text":"page body"}}}]}]}`, tokenOnly: true},
		{name: "messages/document-block", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AA"}}]}]}`},
		{name: "responses/input-video", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_video","video_url":"https://x.test/v.mp4"}]}]}`},
		// Gemini is protobuf-backed: protojson accepts the proto field name
		// (snake_case) beside the camelCase spelling, so both are read.
		{name: "gemini/cached-content-snake-case", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"cached_content":"cachedContents/abc"}`, stateful: true},
		{name: "gemini/inline-data-snake-case", body: `{"contents":[{"role":"user","parts":[{"inline_data":{"mime_type":"image/png","data":"AAA"},"thoughtSignature":"c2ln"}]}]}`},
		{name: "gemini/file-data-snake-case", body: `{"contents":[{"role":"user","parts":[{"file_data":{"mime_type":"application/pdf","file_uri":"gs://b/x"},"text":"hi"}]}]}`},
		// A Gemini functionResponse may carry its own parts; the media scan follows
		// them instead of stopping at the block.
		{name: "gemini/function-response-parts", body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fetch","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"fetch","response":{"ok":true},"parts":[{"inlineData":{"mimeType":"image/png","data":"AAA"}}]}}]}]}`},
		{name: "gemini/system-instruction-inline-data", body: `{"systemInstruction":{"parts":[{"text":"sys"},{"inlineData":{"mimeType":"image/png","data":"AAA"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "gemini/system-instruction-snake-case", body: `{"system_instruction":{"parts":[{"inline_data":{"mime_type":"image/png","data":"AAA"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		{name: "gemini/response-modalities-snake-case", body: `{"contents":[{"role":"user","parts":[{"text":"draw"}]}],"generation_config":{"response_modalities":["IMAGE"]}}`},
		// Thinking stays text: a thought part with an opaque signature carries no
		// media and no upstream handle.
		{name: "gemini/thought-signature-text", body: `{"contents":[{"role":"model","parts":[{"text":"hmm","thought":true,"thoughtSignature":"c2ln"}]}]}`, tokenOnly: true},

		// ---- provider-executed tools are billed per use -------------------
		{name: "chat/tools-web-search", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`},
		{name: "gemini/tools-google-search-only", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"google_search":{}}]}`},
		{name: "gemini/tools-code-execution", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"codeExecution":{}}]}`},
		// Mixing declarations with a hosted tool hid the paid tool behind them.
		{name: "gemini/tools-declarations-plus-google-search", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}],"google_search":{}}]}`},

		// ---- server-side state handles ------------------------------------
		{name: "chat/file-id-top", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"file_id":"file-1"}`, stateful: true},
		// A Chat file part names its upstream object one level down, under `file`;
		// reading only the block's own `file_id` let that handle through.
		{name: "chat/file-part-file-id", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file-1"}}]}]}`, stateful: true},
		{name: "responses/input-file", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file-1"}]}]}`, stateful: true},
		{name: "responses/item-reference", body: `{"model":"m","input":[{"type":"item_reference","id":"msg_1"}]}`, tokenOnly: true, stateful: true},
		{name: "responses/container", body: `{"model":"m","input":"hi","container":"cntr_1"}`, tokenOnly: true, stateful: true},
		{name: "responses/mcp-servers", body: `{"model":"m","input":"hi","mcp_servers":[{"type":"url","url":"https://x"}]}`, tokenOnly: true, stateful: true},
		{name: "responses/prompt-object", body: `{"model":"m","input":"hi","prompt":{"id":"pmpt_1","version":"3"}}`, tokenOnly: true, stateful: true},
		{name: "responses/previous-response-id", body: `{"model":"m","input":"hi","previous_response_id":"resp_1"}`, tokenOnly: true, stateful: true},
		// `store` is validated by its own branch in ServeHTTP, not by the scanner:
		// a boolean here must not be mistaken for a foreign handle.
		{name: "responses/store-true", body: `{"model":"m","input":"hi","store":true}`, tokenOnly: true},
		{name: "responses/store-false", body: `{"model":"m","input":"hi","store":false}`, tokenOnly: true},

		// ---- degenerate bodies --------------------------------------------
		{name: "empty-object", body: `{}`, tokenOnly: true},
		// Unparseable input keeps the conservative verdicts of the old scanners.
		{name: "invalid-json", body: `not json`, stateful: true},
	}
}

func TestScanGoldenTextCostOnly(t *testing.T) {
	for _, c := range scanGoldenCases() {
		t.Run(c.name, func(t *testing.T) {
			if got := textCostOnly([]byte(c.body), domain.KeyPolicy{}); got != c.tokenOnly {
				t.Fatalf("textCostOnly = %v, want %v\nbody: %s", got, c.tokenOnly, c.body)
			}
		})
	}
}

func TestScanGoldenStateReference(t *testing.T) {
	for _, c := range scanGoldenCases() {
		t.Run(c.name, func(t *testing.T) {
			if got := hasStateReference([]byte(c.body)); got != c.stateful {
				t.Fatalf("hasStateReference = %v, want %v\nbody: %s", got, c.stateful, c.body)
			}
		})
	}
}

// The scanners read paths, not byte offsets, so re-encoding a body (different
// key order, indentation, number formatting) must not change either verdict.
func TestScanGoldenFormattingIndependent(t *testing.T) {
	for _, c := range scanGoldenCases() {
		if !json.Valid([]byte(c.body)) {
			continue
		}
		var value any
		if err := json.Unmarshal([]byte(c.body), &value); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for _, encode := range []func(any) ([]byte, error){
			json.Marshal,
			func(v any) ([]byte, error) { return json.MarshalIndent(v, "", "    ") },
		} {
			reencoded, err := encode(value)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if got := textCostOnly(reencoded, domain.KeyPolicy{}); got != c.tokenOnly {
				t.Fatalf("%s: textCostOnly = %v after re-encoding, want %v", c.name, got, c.tokenOnly)
			}
			if got := hasStateReference(reencoded); got != c.stateful {
				t.Fatalf("%s: hasStateReference = %v after re-encoding, want %v", c.name, got, c.stateful)
			}
		}
	}
}
