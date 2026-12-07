package gateway

import (
	"encoding/json"
	"testing"

	"modelharbor/internal/domain"
)

// scanGoldenCase pins the two request scanners to observable behaviour instead
// of to their implementation. The table is the regression net for the
// false-positive cases (tool schemas and arguments that merely mention media or
// state handles) and for the positions that are still refused on purpose.
type scanGoldenCase struct {
	name string
	body string
	// allowed is the requestFeaturesAllowed verdict: true means the request only
	// asks for features the gateway can carry end to end. Input media is allowed;
	// output media and provider-executed tools without the opt-in are not.
	allowed bool
	// stateful is the hasStateReference verdict: true means the body addresses
	// upstream server-side state this gateway cannot isolate.
	stateful bool
}

func scanGoldenCases() []scanGoldenCase {
	return []scanGoldenCase{
		// ---- plain text requests -------------------------------------------
		{name: "chat/plain-string", body: `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, allowed: true},
		{name: "chat/text-parts", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`, allowed: true},
		{name: "chat/tools-function", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"file_id":{"type":"string"},"image":{"type":"string"}}}}}]}`, allowed: true},
		// Deliberate difference from the legacy scanner, which rejected any
		// `tools` value that was not an array: a null declaration list carries
		// nothing to price, and clients that serialize absent tools as null are
		// otherwise refused a text-only request.
		{name: "chat/tools-null", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":null}`, allowed: true},
		{name: "chat/tools-empty-array", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[]}`, allowed: true},
		{name: "chat/tool-call-arguments-file-id", body: `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"file_id\":\"file-1\"}"}}]},{"role":"tool","tool_call_id":"c1","content":"ok"}]}`, allowed: true},
		{name: "messages/plain", body: `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, allowed: true},
		{name: "messages/cache-control", body: `{"model":"m","max_tokens":16,"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"hi"}]}`, allowed: true},
		{name: "responses/plain-string", body: `{"model":"m","input":"hi"}`, allowed: true},
		{name: "responses/input-message", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`, allowed: true},
		{name: "responses/input-text-array", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"store":false}`, allowed: true},
		{name: "gemini/plain", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":64}}`, allowed: true},
		{name: "gemini/system-instruction", body: `{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, allowed: true},
		{name: "gemini/tools-function-declarations", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object","properties":{"file_id":{"type":"string"}}}}]}]}`, allowed: true},
		{name: "responses/tools-function-schema-file-id", body: `{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{"file_id":{"type":"string"}}}}]}`, allowed: true},

		// ---- historical false positives: tool payloads are caller data ------
		// Claude Code tool schemas and tool arguments mention file_id, image,
		// prompt and container; none of them is a media payload or a state handle.
		{name: "messages/tool-use-input-file-id", body: `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_id":"file-abc","image":"img.png","prompt":"read it"}}]}]}`, allowed: true},
		{name: "messages/tool-use-stateful-keys", body: `{"model":"m","max_tokens":32,"tools":[{"name":"WebFetch","input_schema":{"type":"object"}}],"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"WebFetch","input":{"prompt":"p","container":"c","file_id":"f"}}]}]}`, allowed: true},
		{name: "gemini/function-call-stateful-args", body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"WebFetch","args":{"prompt":"p","container":"c","file_id":"f"}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"WebFetch","response":{"prompt":"p2"}}}]}]}`, allowed: true},
		{name: "responses/function-call-output", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"c1","output":"{\"file_id\":\"f\"}"}]}`, allowed: true},
		// Thinking blocks carry signatures and encrypted payloads; they are text.
		{name: "messages/thought-signature", body: `{"model":"m","max_tokens":16,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"text","text":"ok"}]}]}`, allowed: true},
		{name: "messages/encrypted-content", body: `{"model":"m","max_tokens":16,"messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"xyz","encrypted_content":"abc"}]}]}`, allowed: true},
		// An explicit null must not be read as a present feature (nor panic).
		{name: "gemini/generation-config-null", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":null}`, allowed: true},
		// Nor is an explicit null a hosted-search request, and a text-only output
		// modality list is still ordinary text output.
		{name: "chat/web-search-options-null", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"web_search_options":null}`, allowed: true},
		{name: "chat/modalities-text", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"modalities":["text"]}`, allowed: true},
		{name: "gemini/response-modalities-text", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"responseModalities":["TEXT"]}}`, allowed: true},
		{name: "gemini/response-modalities-text-snake-case", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generation_config":{"response_modalities":["TEXT"]}}`, allowed: true},

		// ---- input media is forwarded; the upstream decides ---------------
		{name: "chat/image-url-part", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}]}`, allowed: true},
		{name: "messages/image-block-source-file-id", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","file_id":"f"}}]}]}`, allowed: true, stateful: true},
		{name: "messages/tool-result-image", body: `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAA"}}]}]}]}`, allowed: true},
		{name: "messages/tool-result-file-id", body: `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"file","file_id":"f"}}]}]}]}`, allowed: true, stateful: true},
		{name: "responses/input-image", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"https://x/y.png"}]}]}`, allowed: true},
		{name: "responses/function-call-output-media", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"https://x/y.png"}]}]}`, allowed: true},
		{name: "responses/function-call-output-file-id", body: `{"model":"m","input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"input_file","file_id":"file-1"}]}]}`, allowed: true, stateful: true},
		{name: "gemini/inline-data", body: `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AAA"}}]}]}`, allowed: true},
		{name: "gemini/file-data", body: `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"application/pdf","fileUri":"gs://b/x"}}]}]}`, allowed: true},
		{name: "gemini/cached-content", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"cachedContent":"cachedContents/abc"}`, allowed: true, stateful: true},
		// A Messages web_fetch_tool_result nests the fetched asset two levels down
		// (`content.content`); it is the upstream's own tool result, replayed as is.
		{name: "messages/web-fetch-tool-result-document", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAA"}}}}]}]}`, allowed: true},
		{name: "messages/web-fetch-tool-result-file-id", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"document","source":{"type":"file","file_id":"file-victim-1"}}}}]}]}`, allowed: true, stateful: true},
		{name: "messages/web-fetch-tool-result-video", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"video","source":{"type":"base64","media_type":"video/mp4","data":"AAA"}}}}]}]}`, allowed: true},
		{name: "messages/web-fetch-tool-result-text", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_result","url":"https://x.test/a","content":{"type":"text","text":"page body"}}}]}]}`, allowed: true},
		{name: "messages/document-block", body: `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AA"}}]}]}`, allowed: true},
		{name: "responses/input-video", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_video","video_url":"https://x.test/v.mp4"}]}]}`, allowed: true},
		// Gemini is protobuf-backed: protojson accepts the proto field name
		// (snake_case) beside the camelCase spelling, so both are read.
		{name: "gemini/cached-content-snake-case", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"cached_content":"cachedContents/abc"}`, allowed: true, stateful: true},
		{name: "gemini/inline-data-snake-case", body: `{"contents":[{"role":"user","parts":[{"inline_data":{"mime_type":"image/png","data":"AAA"},"thoughtSignature":"c2ln"}]}]}`, allowed: true},
		{name: "gemini/file-data-snake-case", body: `{"contents":[{"role":"user","parts":[{"file_data":{"mime_type":"application/pdf","file_uri":"gs://b/x"},"text":"hi"}]}]}`, allowed: true},
		// A Gemini functionResponse may carry its own parts; the conversation
		// validator, not this scanner, is what refuses that shape.
		{name: "gemini/function-response-parts", body: `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"fetch","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"fetch","response":{"ok":true},"parts":[{"inlineData":{"mimeType":"image/png","data":"AAA"}}]}}]}]}`, allowed: true},
		{name: "gemini/system-instruction-inline-data", body: `{"systemInstruction":{"parts":[{"text":"sys"},{"inlineData":{"mimeType":"image/png","data":"AAA"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, allowed: true},
		{name: "gemini/system-instruction-snake-case", body: `{"system_instruction":{"parts":[{"inline_data":{"mime_type":"image/png","data":"AAA"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, allowed: true},
		// Thinking stays text: a thought part with an opaque signature carries no
		// media and no upstream handle.
		{name: "gemini/thought-signature-text", body: `{"contents":[{"role":"model","parts":[{"text":"hmm","thought":true,"thoughtSignature":"c2ln"}]}]}`, allowed: true},

		// ---- output media cannot be relayed ---------------------------------
		// The response envelope validation only understands text and tool calls,
		// so asking for an image or audio asset would be billed upstream while the
		// client receives a gateway error.
		{name: "chat/modalities-audio", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"modalities":["audio"]}`},
		{name: "chat/audio-key", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"audio":{"voice":"alloy"}}`},
		{name: "gemini/response-modalities-image", body: `{"contents":[{"role":"user","parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`},
		{name: "gemini/response-modalities-snake-case", body: `{"contents":[{"role":"user","parts":[{"text":"draw"}]}],"generation_config":{"response_modalities":["IMAGE"]}}`},

		// ---- provider-executed tools are billed per use ---------------------
		{name: "chat/tools-web-search", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`},
		{name: "gemini/tools-google-search-only", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"google_search":{}}]}`},
		{name: "gemini/tools-code-execution", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"codeExecution":{}}]}`},
		// Mixing declarations with a hosted tool hid the paid tool behind them.
		{name: "gemini/tools-declarations-plus-google-search", body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}],"google_search":{}}]}`},

		// ---- server-side state handles ------------------------------------
		{name: "chat/file-id-top", body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"file_id":"file-1"}`, allowed: true, stateful: true},
		// A Chat file part names its upstream object one level down, under `file`;
		// reading only the block's own `file_id` let that handle through.
		{name: "chat/file-part-file-id", body: `{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file-1"}}]}]}`, allowed: true, stateful: true},
		{name: "responses/input-file", body: `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file-1"}]}]}`, allowed: true, stateful: true},
		{name: "responses/item-reference", body: `{"model":"m","input":[{"type":"item_reference","id":"msg_1"}]}`, allowed: true, stateful: true},
		{name: "responses/container", body: `{"model":"m","input":"hi","container":"cntr_1"}`, allowed: true, stateful: true},
		{name: "responses/mcp-servers", body: `{"model":"m","input":"hi","mcp_servers":[{"type":"url","url":"https://x"}]}`, allowed: true, stateful: true},
		{name: "responses/prompt-object", body: `{"model":"m","input":"hi","prompt":{"id":"pmpt_1","version":"3"}}`, allowed: true, stateful: true},
		{name: "responses/previous-response-id", body: `{"model":"m","input":"hi","previous_response_id":"resp_1"}`, allowed: true, stateful: true},
		// `store` is validated by its own branch in ServeHTTP, not by the scanner:
		// a boolean here must not be mistaken for a foreign handle.
		{name: "responses/store-true", body: `{"model":"m","input":"hi","store":true}`, allowed: true},
		{name: "responses/store-false", body: `{"model":"m","input":"hi","store":false}`, allowed: true},

		// ---- degenerate bodies --------------------------------------------
		{name: "empty-object", body: `{}`, allowed: true},
		// Unparseable input keeps the conservative verdicts of the old scanners.
		{name: "invalid-json", body: `not json`, stateful: true},
	}
}

func TestScanGoldenFeaturesAllowed(t *testing.T) {
	for _, c := range scanGoldenCases() {
		t.Run(c.name, func(t *testing.T) {
			if got := requestFeaturesAllowed([]byte(c.body), domain.KeyPolicy{}); got != c.allowed {
				t.Fatalf("requestFeaturesAllowed = %v, want %v\nbody: %s", got, c.allowed, c.body)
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
			if got := requestFeaturesAllowed(reencoded, domain.KeyPolicy{}); got != c.allowed {
				t.Fatalf("%s: requestFeaturesAllowed = %v after re-encoding, want %v", c.name, got, c.allowed)
			}
			if got := hasStateReference(reencoded); got != c.stateful {
				t.Fatalf("%s: hasStateReference = %v after re-encoding, want %v", c.name, got, c.stateful)
			}
		}
	}
}
