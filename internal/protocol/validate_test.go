package protocol

import (
	"encoding/json"
	"testing"
)

func TestConversationValidationAllProtocols(t *testing.T) {
	cases := []struct {
		protocol, raw string
		valid         bool
	}{
		{"chat", `{"messages":42}`, false}, {"chat", `{}`, false}, {"chat", `{"messages":[]}`, false},
		{"chat", `{"messages":[{"role":"user","content":false}]}`, false},
		{"chat", `{"messages":[{"role":"robot","content":"hello"}]}`, false},
		{"chat", `{"messages":[{"role":"tool","tool_call_id":"unknown","content":"ok"}]}`, false},
		{"chat", `{"messages":[{"role":"user","content":"ok"}],"provider_option":true}`, true},
		{"chat", `{"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":""}]}`, true},
		{"messages", `{"messages":[]}`, false},
		{"messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"bad","content":"ok"}]}]}`, false},
		{"messages", `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"ok"}]}]}`, true},
		{"responses", `{"input":42}`, false}, {"responses", `{"input":[]}`, false},
		{"responses", `{"input":"hello"}`, true},
		{"responses", `{"input":[{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":""}]}`, true},
		{"responses", `{"input":[{"type":"function_call_output","call_id":"bad","output":"ok"}]}`, false},
		{"gemini", `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"name":"f","response":{}}}]}]}`, true},
		{"gemini", `{"contents":[]}`, false},
		{"gemini", `{"contents":[{"role":"robot","parts":[{"text":"bad"}]}]}`, false},
		{"gemini", `{"contents":[{"parts":[{"functionResponse":{"name":"f","response":{}}}]}]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.protocol+tc.raw, func(t *testing.T) {
			var p map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.raw), &p); err != nil {
				t.Fatal(err)
			}
			err := ValidateRequest(tc.protocol, p)
			if (err == nil) != tc.valid {
				t.Fatal(err)
			}
		})
	}
}
func TestValidChatResponsePreservesLegitimateVariants(t *testing.T) {
	for _, raw := range []string{`{"choices":[{"message":{"role":"assistant","content":""}}]}`, `{"choices":[{"message":{"content":null,"refusal":"Cannot comply"}}]}`, `{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}}]}`} {
		var o Obj
		json.Unmarshal([]byte(raw), &o)
		if !ValidChatResponse(o) {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{`{"choices":[]}`, `{"choices":[null]}`, `{"choices":[{}]}`, `{"choices":[{"message":42}]}`, `{"choices":[{"message":{"content":false}}]}`} {
		var o Obj
		json.Unmarshal([]byte(raw), &o)
		if ValidChatResponse(o) {
			t.Fatal(raw)
		}
	}
}
