package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func gatewayFrame(t *testing.T, frame string) map[string]any {
	t.Helper()
	line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(frame), "data:"))
	var event map[string]any
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatalf("frame is not JSON: %q (%v)", frame, err)
	}
	return event
}

func TestNormalizeChatEventLinesAddsRoleAndNullsFinish(t *testing.T) {
	roleSent := false
	lines := []string{
		`data: {"choices":[{"index":0,"delta":{"content":"p","extra_fields":null,"function_call":null,"tool_calls":[]},"finish_reason":""}],"usage":null}`,
	}
	out := normalizeChatEventLines(lines, &roleSent, false)
	event := gatewayFrame(t, out[0])
	choice := event["choices"].([]any)[0].(map[string]any)
	delta := choice["delta"].(map[string]any)
	if delta["role"] != "assistant" {
		t.Fatalf("role not injected: %v", delta)
	}
	if choice["finish_reason"] != nil {
		t.Fatalf("empty finish_reason must become null: %v", choice["finish_reason"])
	}
	for _, key := range []string{"extra_fields", "function_call", "tool_calls"} {
		if _, ok := delta[key]; ok {
			t.Fatalf("%s must be stripped: %v", key, delta)
		}
	}
	if _, ok := event["usage"]; ok {
		t.Fatalf("usage must be stripped before the terminal chunk: %v", event["usage"])
	}
}

func TestNormalizeChatEventLinesKeepsTerminalUsage(t *testing.T) {
	roleSent := true
	lines := []string{
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`,
	}
	out := normalizeChatEventLines(lines, &roleSent, false)
	event := gatewayFrame(t, out[0])
	if _, ok := event["usage"]; !ok {
		t.Fatalf("terminal usage must be kept: %v", event)
	}
}

func TestNormalizeChatEventLinesKeepsUsageWhenRequested(t *testing.T) {
	roleSent := false
	lines := []string{
		`data: {"choices":[{"index":0,"delta":{"content":"p"},"finish_reason":""}],"usage":null}`,
	}
	out := normalizeChatEventLines(lines, &roleSent, true)
	event := gatewayFrame(t, out[0])
	if _, ok := event["usage"]; !ok {
		t.Fatalf("usage must be kept when include_usage=true: %v", event)
	}
}

func TestAddResponsesSequenceNumbers(t *testing.T) {
	sequence := 0
	lines := []string{
		"event: response.created",
		`data: {"type":"response.created","response":{"id":"r1"}}`,
		"",
		`data: {"type":"response.completed","response":{"id":"r1"}}`,
	}
	out := addResponsesSequenceNumbers(lines, &sequence)
	first := gatewayFrame(t, out[1])
	second := gatewayFrame(t, out[3])
	if first["sequence_number"] != float64(0) || second["sequence_number"] != float64(1) {
		t.Fatalf("unexpected sequence numbers: %v %v", first, second)
	}
	if out[0] != "event: response.created" || out[2] != "" {
		t.Fatalf("non-data lines must be preserved: %v", out)
	}
}

func TestClientChatIncludeUsagePrefersContext(t *testing.T) {
	payload := map[string]json.RawMessage{
		"stream_options": json.RawMessage(`{"include_usage":true}`),
	}
	ctx := context.WithValue(context.Background(), clientChatIncludeUsageKey{}, false)
	if clientChatIncludeUsage(ctx, payload) {
		t.Fatal("context must override the gateway-injected stream_options")
	}
	if !clientChatIncludeUsage(context.Background(), payload) {
		t.Fatal("payload fallback must keep working")
	}
}

func TestChatRejectsRestrictedToolChoice(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{`{"thinking":{"type":"enabled"},"tool_choice":"required"}`, true},
		{`{"thinking":{"type":"enabled"},"tool_choice":{"type":"function","function":{"name":"f"}}}`, true},
		{`{"thinking":{"type":"disabled"},"tool_choice":"required"}`, false},
		{`{"thinking":{"type":"enabled"},"tool_choice":"auto"}`, false},
		{`{"tool_choice":"required"}`, false},
	}
	for _, tc := range cases {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.body), &payload); err != nil {
			t.Fatal(err)
		}
		if got := chatRejectsRestrictedToolChoice(payload); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.body, got, tc.want)
		}
	}
}

var _ = context.Background
