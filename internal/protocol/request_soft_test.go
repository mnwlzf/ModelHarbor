package protocol

import (
	"encoding/json"
	"testing"
)

// softRequirements projects a native body exactly like prepareRequest does.
// Media bodies are projected here directly because the conversation validator
// is text-only and rejects non-text content parts before routing.
func softRequirements(t *testing.T, p, body string) Requirements {
	t.Helper()
	var o Obj
	if err := json.Unmarshal([]byte(body), &o); err != nil {
		t.Fatal(err)
	}
	r := Requirements{}
	detectSoftRequirements(p, o, &r)
	return r
}

func TestSoftRequirementsDetectOnlyProtocolOwnedFields(t *testing.T) {
	for _, tt := range []struct {
		name       string
		protocol   string
		body       string
		multimodal bool
		webSearch  bool
	}{
		{"chat text", "chat", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, false, false},
		{"chat user text naming media", "chat", `{"model":"m","messages":[{"role":"user","content":"please use image_url and web_search_options"}]}`, false, false},
		{"chat web_search_options", "chat", `{"model":"m","messages":[{"role":"user","content":"hi"}],"web_search_options":{}}`, false, true},
		{"chat hosted web_search tool", "chat", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`, false, true},
		{"chat schema property names are not media", "chat", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"image_url":{"type":"string"},"web_search_options":{"type":"object"}}}}}]}`, false, false},
		{"chat image part", "chat", `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"https://example.test/a.png"}}]}]}`, true, false},
		{"messages image block", "messages", `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"what"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA"}}]}]}`, true, false},
		{"messages document block", "messages", `{"model":"m","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AA"}}]}]}`, true, false},
		{"messages text only", "messages", `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`, false, false},
		{"messages hosted search tool", "messages", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`, false, true},
		{"responses input_image item", "responses", `{"model":"m","input":[{"type":"input_image","image_url":"https://example.test/a.png"}]}`, true, false},
		{"responses message input_file part", "responses", `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"read this"},{"type":"input_file","file_id":"f"}]}]}`, true, false},
		{"responses text only", "responses", `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`, false, false},
		{"responses hosted search preview tool", "responses", `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"tools":[{"type":"web_search_preview"}]}`, false, true},
		{"gemini inline data", "gemini", `{"contents":[{"role":"user","parts":[{"text":"what"},{"inlineData":{"mimeType":"image/png","data":"AA"}}]}]}`, true, false},
		{"gemini file data", "gemini", `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"application/pdf","fileUri":"gs://bucket/a.pdf"}}]}]}`, true, false},
		{"gemini text only", "gemini", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := softRequirements(t, tt.protocol, tt.body)
			if v.Multimodal != tt.multimodal || v.WebSearch != tt.webSearch {
				t.Fatalf("%s: multimodal=%v webSearch=%v, want multimodal=%v webSearch=%v", tt.body, v.Multimodal, v.WebSearch, tt.multimodal, tt.webSearch)
			}
		})
	}
}

func TestPreparedRequestCarriesSoftRequirements(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		webSearch  bool
	}{
		{"web_search_options", `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"web_search_options":{"search_context_size":"low"}}`, true},
		{"hosted tool", `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_preview"}]}`, true},
		{"plain text", `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tt.body), &payload); err != nil {
				t.Fatal(err)
			}
			r, err := PrepareRequest("chat", payload)
			if err != nil {
				t.Fatal(err)
			}
			if r.Requirements.WebSearch != tt.webSearch || r.Requirements.Multimodal {
				t.Fatalf("requirements %+v", r.Requirements)
			}
		})
	}
}
