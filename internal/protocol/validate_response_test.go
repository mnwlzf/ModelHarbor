package protocol

import "testing"

func TestInvalidToolArgumentsDetectsTruncatedArguments(t *testing.T) {
	valid := Obj{"choices": []any{map[string]any{"message": map[string]any{
		"role":    "assistant",
		"content": "",
		"tool_calls": []any{map[string]any{
			"id":   "call_1",
			"type": "function",
			"function": map[string]any{
				"name":      "clock",
				"arguments": `{"tz":"UTC"}`,
			},
		}},
	}}}}
	if ValidChatResponse(valid) != true {
		t.Fatal("valid tool call rejected")
	}
	if InvalidToolArguments(valid) {
		t.Fatal("complete arguments flagged as invalid")
	}

	truncated := Obj{"choices": []any{map[string]any{"message": map[string]any{
		"role":    "assistant",
		"content": "",
		"tool_calls": []any{map[string]any{
			"id":   "call_1",
			"type": "function",
			"function": map[string]any{
				"name":      "clock",
				"arguments": `{"tz":"UT`,
			},
		}},
	}}}}
	if ValidChatResponse(truncated) {
		t.Fatal("truncated arguments accepted")
	}
	if !InvalidToolArguments(truncated) {
		t.Fatal("truncated arguments not classified")
	}

	plain := Obj{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "hi"}}}}
	if InvalidToolArguments(plain) {
		t.Fatal("plain text response classified as tool argument failure")
	}
	if !ValidChatResponse(plain) {
		t.Fatal("plain text response rejected")
	}
}
