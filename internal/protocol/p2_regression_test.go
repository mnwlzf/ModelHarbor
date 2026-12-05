package protocol

import (
	"strings"
	"testing"
)

// P2: unknown usage must be omitted from every converted stream protocol. An
// empty `"usage": {}` (or `usageMetadata`) is rejected by strict clients.
func TestStreamWithoutUsageOmitsEmptyUsageObject(t *testing.T) {
	for _, target := range []string{"chat", "messages", "responses", "gemini"} {
		t.Run(target, func(t *testing.T) {
			s := NewStream("chat", target, "public")
			events := []string{
				`{"id":"up","choices":[{"index":0,"delta":{"content":"hi"}}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
				"[DONE]",
			}
			wire := ""
			for _, event := range events {
				parts, err := s.Push(event, "")
				if err != nil {
					t.Fatal(err)
				}
				wire += strings.Join(parts, "")
			}
			end, err := s.End()
			if err != nil {
				t.Fatal(err)
			}
			wire += strings.Join(end, "")
			if strings.Contains(wire, `"usage":{}`) || strings.Contains(wire, `"usageMetadata":{}`) {
				t.Fatalf("empty usage object in %s stream: %s", target, wire)
			}
		})
	}
}

// P2: when the source reports usage before the first content delta, the
// Messages message_start can carry the real counts instead of an empty object.
func TestMessagesStreamStartCarriesKnownUsage(t *testing.T) {
	s := NewStream("messages", "messages", "public")
	if _, err := s.Push(`{"type":"message_start","message":{"id":"m1","model":"actual","usage":{"input_tokens":10,"output_tokens":0,"cache_read_input_tokens":8,"cache_creation_input_tokens":4}}}`, "message_start"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Push(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, "content_block_start"); err != nil {
		t.Fatal(err)
	}
	parts, err := s.Push(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`, "content_block_delta")
	if err != nil {
		t.Fatal(err)
	}
	wire := strings.Join(parts, "")
	if !strings.HasPrefix(wire, "event: message_start\n") {
		t.Fatalf("message_start missing: %s", wire)
	}
	for _, want := range []string{`"input_tokens":10`, `"cache_read_input_tokens":8`, `"cache_creation_input_tokens":4`} {
		if !strings.Contains(wire, want) {
			t.Fatalf("message_start lost %s: %s", want, wire)
		}
	}
	if strings.Contains(wire, `"usage":{}`) {
		t.Fatalf("message_start emitted empty usage: %s", wire)
	}
}
