package protocol

import (
	"encoding/json"
	"testing"
)

func TestPreparedRequestPreservesNativeAndIsolation(t *testing.T) {
	var payload map[string]json.RawMessage
	json.Unmarshal([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":10,"future_option":{"enabled":true}}`), &payload)
	r, err := PrepareRequest("chat", payload)
	if err != nil {
		t.Fatal(err)
	}
	payload["future_option"] = json.RawMessage(`null`)
	first, err := r.Body("chat")
	if err != nil {
		t.Fatal(err)
	}
	if string(first["future_option"]) != `{"enabled":true}` {
		t.Fatal("native option was lost")
	}
	first["model"][1] = 'x'
	second, _ := r.Body("chat")
	if string(second["model"]) != `"m"` {
		t.Fatal("attempt mutated native payload")
	}
	if _, err = r.Body("responses"); err == nil {
		t.Fatal("silently dropped a native-only option")
	}
	if _, err = r.Body("chat"); err != nil {
		t.Fatal("failed conversion poisoned native path")
	}
}

func TestNestedSemanticOptionsRequireNativeAndAreNotStripped(t *testing.T) {
	for _, tt := range []struct{ p, other, body string }{
		{"messages", "chat", `{"model":"m","max_tokens":10,"system":[{"type":"text","text":"system","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"hi"}]}`},
		{"chat", "responses", `{"model":"m","max_tokens":10,"messages":[{"role":"assistant","content":"hi","name":"named-agent"},{"role":"user","content":"hello"}]}`},
	} {
		var payload map[string]json.RawMessage
		json.Unmarshal([]byte(tt.body), &payload)
		r, err := PrepareRequest(tt.p, payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Body(tt.other); err == nil {
			t.Fatal("silently removed nested semantic option", tt)
		}
		if _, err = r.Body(tt.p); err != nil {
			t.Fatal("native path rejected", err)
		}
	}
}

func TestRequirementsIgnoreSchemaAndToolResultKeys(t *testing.T) {
	for _, tt := range []struct {
		body                     string
		tools, roundtrip, stream bool
	}{
		{`{"model":"m","messages":[{"role":"user","content":"thinking"}],"max_tokens":10}`, false, false, false},
		{`{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true,"max_tokens":10,"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"reasoning_content":{"type":"string"}}}}}]}`, true, false, true},
		{`{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"a","content":"{\"thinking\":true}"}],"max_tokens":10}`, true, true, false},
	} {
		var payload map[string]json.RawMessage
		json.Unmarshal([]byte(tt.body), &payload)
		r, err := PrepareRequest("chat", payload)
		if err != nil {
			t.Fatal(err)
		}
		v := r.Requirements
		if v.Tools != tt.tools || v.ToolRoundtrip != tt.roundtrip || v.Streaming != tt.stream || v.Reasoning {
			t.Fatalf("wrong requirements %+v", v)
		}
	}
}
