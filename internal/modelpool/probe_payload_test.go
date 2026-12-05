package modelpool

import (
	"encoding/json"
	"testing"
)

func probeLimit(t *testing.T, payload map[string]json.RawMessage, name string) int64 {
	t.Helper()
	raw := payload[name]
	var n int64
	if raw == nil || json.Unmarshal(raw, &n) != nil {
		t.Fatalf("missing %s in %v", name, payload)
	}
	return n
}

// The old 32-token basic probe made reasoning models stop with
// finish_reason=length before producing any visible text.
func TestBasicProbeLeavesRoomForReasoningTokens(t *testing.T) {
	plain := probePayload("some-model", "chat")
	if n := probeLimit(t, plain, "max_tokens"); n < 1024 {
		t.Fatalf("plain chat probe budget=%d", n)
	}
	reasoning := probePayload("o3-mini", "chat")
	if reasoning["max_tokens"] != nil {
		t.Fatal("reasoning chat probe still sends max_tokens")
	}
	if n := probeLimit(t, reasoning, "max_completion_tokens"); n < 1024 {
		t.Fatalf("reasoning chat probe budget=%d", n)
	}
	if n := probeLimit(t, probePayload("some-model", "messages"), "max_tokens"); n < 1024 {
		t.Fatalf("messages probe budget=%d", n)
	}
	if n := probeLimit(t, probePayload("some-model", "responses"), "max_output_tokens"); n < 1024 {
		t.Fatalf("responses probe budget=%d", n)
	}
	gemini := probePayload("gemini-2.5-pro", "gemini")
	var config map[string]json.RawMessage
	if err := json.Unmarshal(gemini["generationConfig"], &config); err != nil {
		t.Fatal(err)
	}
	if n := probeLimit(t, config, "maxOutputTokens"); n < 1024 {
		t.Fatalf("gemini probe budget=%d", n)
	}
}
