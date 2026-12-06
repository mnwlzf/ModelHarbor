package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

// P1-9: FINISH_REASON_UNSPECIFIED is Gemini's proto default and the native relay
// tolerates it. A converted stream must keep reading instead of ending early.
func TestGeminiUnspecifiedFinishDoesNotTerminate(t *testing.T) {
	s := NewStream("gemini", "chat", "public")
	if _, err := s.Push(`{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`, ""); err != nil {
		t.Fatal(err)
	}
	if s.Terminal {
		t.Fatal("FINISH_REASON_UNSPECIFIED ended the converted stream")
	}
	if _, err := s.Push(`{"candidates":[{"content":{"parts":[{"text":"!"}]},"finishReason":"STOP"}]}`, ""); err != nil {
		t.Fatal(err)
	}
	if !s.Terminal {
		t.Fatal("STOP did not end the converted stream")
	}
	out, err := s.End()
	if err != nil {
		t.Fatalf("normal Gemini completion rejected: %v", err)
	}
	if !strings.Contains(strings.Join(out, ""), `"finish_reason":"stop"`) {
		t.Fatalf("terminal frame missing: %s", strings.Join(out, ""))
	}
}

// P1-9: a provider-side filter can end a stream before any text. That is a
// normal terminal outcome carrying the finish reason, not a transport error
// (which also cooled the channel down for 15 seconds).
func TestGeminiContentFilterWithoutTextEndsNormally(t *testing.T) {
	s := NewStream("gemini", "chat", "public")
	if _, err := s.Push(`{"candidates":[{"finishReason":"SAFETY"}]}`, ""); err != nil {
		t.Fatalf("zero-text safety stop rejected: %v", err)
	}
	if !s.Terminal {
		t.Fatal("SAFETY did not terminate the stream")
	}
	out, err := s.End()
	if err != nil {
		t.Fatalf("zero-text content filter reported as transport error: %v", err)
	}
	wire := strings.Join(out, "")
	if !strings.Contains(wire, `"finish_reason":"content_filter"`) {
		t.Fatalf("filtered finish reason not forwarded: %s", wire)
	}
}

// P1-9: Anthropic may report cache creation only through the two TTL buckets.
// Both the one-shot and streamed converters must sum them, with a missing bucket
// counting as zero.
func TestAnthropicCacheCreationBucketsAreRead(t *testing.T) {
	var response Obj
	if err := json.Unmarshal([]byte(`{"id":"m","type":"message","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":5}}}`), &response); err != nil {
		t.Fatal(err)
	}
	r, err := DecodeResponse("messages", response)
	if err != nil {
		t.Fatal(err)
	}
	if r.Write == nil || *r.Write != 8 {
		t.Fatalf("one-shot cache creation = %v, want 8", r.Write)
	}

	for _, tc := range []struct {
		usage string
		want  int64
	}{
		{`{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":5}`, 8},
		{`{"ephemeral_5m_input_tokens":3}`, 3},
		{`{"ephemeral_1h_input_tokens":7}`, 7},
	} {
		s := NewStream("messages", "chat", "public")
		if _, err := s.Push(`{"type":"message_start","message":{"id":"m","usage":{"input_tokens":10,"output_tokens":0,"cache_creation":`+tc.usage+`}}}`, "message_start"); err != nil {
			t.Fatal(err)
		}
		if s.Response.Write == nil || *s.Response.Write != tc.want {
			t.Fatalf("streamed cache creation for %s = %v, want %d", tc.usage, s.Response.Write, tc.want)
		}
	}
}
