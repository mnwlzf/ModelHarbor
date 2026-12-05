package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

// P1-11: [DONE] is a transport marker. With no upstream finish reason the
// converter must refuse to report "stop" instead of inventing a clean ending.
func TestStreamWithoutFinishReasonIsRejected(t *testing.T) {
	s := NewStream("chat", "messages", "public")
	if _, err := s.Push(`{"choices":[{"index":0,"delta":{"content":"hi"}}]}`, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Push("[DONE]", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.End(); err == nil || !strings.Contains(err.Error(), "finish reason") {
		t.Fatalf("stream without a finish reason ended: %v", err)
	}
}

// P1-11: Responses has no content_filter status, so a filtered Chat answer must
// not be reported as completed.
func TestChatContentFilterStreamBecomesIncompleteResponse(t *testing.T) {
	s := NewStream("chat", "responses", "public")
	if _, err := s.Push(`{"choices":[{"index":0,"delta":{"content":"partial"}}]}`, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Push(`{"choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}]}`, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Push("[DONE]", ""); err != nil {
		t.Fatal(err)
	}
	out, err := s.End()
	if err != nil {
		t.Fatal(err)
	}
	wire := strings.Join(out, "")
	if !strings.Contains(wire, `"type":"response.incomplete"`) || !strings.Contains(wire, `"status":"incomplete"`) || strings.Contains(wire, `"type":"response.completed"`) {
		t.Fatalf("content_filter stream status: %s", wire)
	}
}

// P0-6: a Gemini tool entry cannot smuggle a provider-executed paid tool next to
// functionDeclarations.
func TestGeminiToolDeclarationMixingRejected(t *testing.T) {
	invalid := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}],"googleSearch":{}}]}`
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(invalid), &payload); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRequest("gemini", payload); err == nil {
		t.Fatal("functionDeclarations + googleSearch accepted")
	}
	valid := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}]}]}`
	payload = map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(valid), &payload); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRequest("gemini", payload); err != nil {
		t.Fatalf("plain declarations rejected: %v", err)
	}
}

// P2: a replayed reasoning part may carry only the opaque signature.
func TestGeminiSignatureOnlyPartAccepted(t *testing.T) {
	payload := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(`{"contents":[{"role":"model","parts":[{"thoughtSignature":"abc"}]},{"role":"user","parts":[{"text":"continue"}]}]}`), &payload); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRequest("gemini", payload); err != nil {
		t.Fatalf("signature-only reasoning rejected: %v", err)
	}
}

// P2: strict clients reject an empty usage object, so unknown usage is omitted.
func TestEmptyUsageIsOmitted(t *testing.T) {
	r := Response{ID: "r", Model: "public", Text: "hi", Finish: "stop"}
	chat, err := EncodeResponse("chat", r)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := chat["usage"]; ok {
		t.Fatalf("chat wrote empty usage: %v", chat["usage"])
	}
	gemini, err := EncodeResponse("gemini", r)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := gemini["usageMetadata"]; ok {
		t.Fatalf("gemini wrote empty usageMetadata: %v", gemini["usageMetadata"])
	}
	withUsage := Response{ID: "r", Model: "public", Text: "hi", Finish: "stop", Input: ip(2), Output: ip(3)}
	chat, err = EncodeResponse("chat", withUsage)
	if err != nil || chat["usage"] == nil {
		t.Fatalf("reported usage dropped: %v %v", chat["usage"], err)
	}
}

// P1-11: a tool without a description must not encode `"description": null`.
func TestNullToolDescriptionIsDropped(t *testing.T) {
	var payload map[string]json.RawMessage
	body := `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","description":null,"parameters":{"type":"object"}}}]}`
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"messages", "responses", "gemini"} {
		out, err := ConvertRequest("chat", target, payload)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), `"description":null`) {
			t.Fatalf("%s kept null description: %s", target, raw)
		}
	}
}
