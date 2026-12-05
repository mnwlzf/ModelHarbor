package protocol

import (
	"encoding/json"
	"testing"
)

// Providers sign or encrypt their reasoning; replaying those carriers verbatim
// on the same protocol must be accepted. Cross-protocol conversion still refuses
// them because the payload cannot be translated.
func TestNativeOpaqueReasoningIsAcceptedButNotConverted(t *testing.T) {
	messages := map[string]json.RawMessage{
		"max_tokens": json.RawMessage(`16`),
		"messages": json.RawMessage(`[
			{"role":"user","content":"hi"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"step","signature":"sig-abc"},
				{"type":"redacted_thinking","data":"opaque"},
				{"type":"text","text":"done"}
			]}
		]`),
	}
	if err := ValidateRequest("messages", messages); err != nil {
		t.Fatalf("native signed thinking rejected: %v", err)
	}
	responses := map[string]json.RawMessage{
		"input": json.RawMessage(`[
			{"role":"user","content":"hi"},
			{"type":"reasoning","encrypted_content":"cipher","summary":[]}
		]`),
	}
	if err := ValidateRequest("responses", responses); err != nil {
		t.Fatalf("native encrypted reasoning rejected: %v", err)
	}
	gemini := map[string]json.RawMessage{
		"contents": json.RawMessage(`[{"role":"model","parts":[{"text":"a","thoughtSignature":"c2ln"}]}]`),
	}
	if err := ValidateRequest("gemini", gemini); err != nil {
		t.Fatalf("native thought signature rejected: %v", err)
	}
	// Conversion to another protocol must still fail rather than drop the carrier.
	var decoded Obj
	raw, _ := json.Marshal(responses)
	_ = json.Unmarshal(raw, &decoded)
	if _, err := DecodeRequest("chat", decoded); err == nil {
		t.Fatal("encrypted reasoning silently converted")
	}
}

// An empty terminal frame must not be reported as a successful stream.
func TestEmptyStreamTerminalIsRejected(t *testing.T) {
	s := NewStream("chat", "chat", "m")
	if _, err := s.Push("[DONE]", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.End(); err == nil {
		t.Fatal("empty stream reported success")
	}
}
