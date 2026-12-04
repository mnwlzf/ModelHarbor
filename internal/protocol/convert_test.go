package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRequestConversionAllPairsRoundTripsToolIdentity(t *testing.T) {
	base := Request{Model: "public", System: "You are helpful.", Max: 64, Messages: []Message{{Role: "user", Text: "weather?"}, {Role: "assistant", Calls: []ToolCall{{ID: "call_42", Name: "weather", Arguments: `{"city":"Shanghai"}`}}}, {Role: "tool", ToolID: "call_42", Text: `{"temp":20}`}, {Role: "user", Text: "answer"}}, Tools: []Obj{{"name": "weather", "parameters": Obj{"type": "object", "properties": Obj{"city": Obj{"type": "string"}}}}}}
	for _, from := range []string{"chat", "messages", "responses", "gemini"} {
		for _, to := range []string{"chat", "messages", "responses", "gemini"} {
			t.Run(from+"-"+to, func(t *testing.T) {
				o, err := EncodeRequest(from, base)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(o)
				var payload map[string]json.RawMessage
				_ = json.Unmarshal(raw, &payload)
				converted, err := ConvertRequest(from, to, payload)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ = json.Marshal(converted)
				var result Obj
				_ = json.Unmarshal(raw, &result)
				r, err := DecodeRequest(to, result)
				if err != nil {
					t.Fatal(err)
				}
				if len(r.Tools) != 1 || r.Max != 64 || !strings.Contains(r.System, "helpful") {
					t.Fatalf("%+v", r)
				}
				callFound, resultFound := false, false
				for _, m := range r.Messages {
					for _, c := range m.Calls {
						if c.ID == "call_42" && c.Name == "weather" && strings.Contains(c.Arguments, "Shanghai") {
							callFound = true
						}
					}
					if m.Role == "tool" && m.ToolID == "call_42" {
						resultFound = true
					}
				}
				if !callFound || !resultFound {
					t.Fatalf("lost tool identity %+v", r.Messages)
				}
			})
		}
	}
}
func TestResponseConversionAllPairsToolsAndCache(t *testing.T) {
	r := Response{ID: "r1", Model: "actual", Text: "hello", Finish: "tool_calls", Calls: []ToolCall{{ID: "call_x", Name: "f", Arguments: `{"x":1}`}}, Input: ip(10), Output: ip(3), Read: ip(8)}
	for _, from := range []string{"chat", "messages", "responses", "gemini"} {
		o, err := EncodeResponse(from, r)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(o)
		for _, to := range []string{"chat", "messages", "responses", "gemini"} {
			converted, err := ConvertResponse(from, to, "public", raw)
			if err != nil {
				t.Fatal(from, to, err)
			}
			var out Obj
			_ = json.Unmarshal(converted, &out)
			got, err := DecodeResponse(to, out)
			if err != nil || got.Text != "hello" || got.Model != "public" || len(got.Calls) != 1 || got.Calls[0].ID != "call_x" || got.Input == nil || *got.Input != 10 || got.Read == nil || *got.Read != 8 {
				t.Fatal(from, to, string(converted), got, err)
			}
		}
	}
}
func TestStreamToolsAllSourceTargetPairs(t *testing.T) {
	source := []string{
		`{"id":"r1","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_x","type":"function","function":{"name":"f","arguments":"{\"x\":"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":18,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":8}}}`,
		"[DONE]"}
	for _, from := range []string{"chat", "messages", "responses", "gemini"} {
		upstream := NewStream("chat", from, "actual")
		parts := []string{}
		for _, line := range source {
			out, err := upstream.Push(line, "")
			if err != nil {
				t.Fatal(err)
			}
			parts = append(parts, out...)
		}
		end, err := upstream.End()
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, end...)
		for _, to := range []string{"chat", "messages", "responses", "gemini"} {
			t.Run(from+"-"+to, func(t *testing.T) {
				downstream := NewStream(from, to, "public")
				for _, event := range strings.Split(strings.Join(parts, ""), "\n\n") {
					if strings.TrimSpace(event) == "" {
						continue
					}
					data, typ := "", ""
					for _, line := range strings.Split(event, "\n") {
						if strings.HasPrefix(line, "data:") {
							data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
						}
						if strings.HasPrefix(line, "event:") {
							typ = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
						}
					}
					if data != "" {
						if _, err := downstream.Push(data, typ); err != nil {
							t.Fatal(from, to, data, err)
						}
					}
				}
				if _, err := downstream.End(); err != nil {
					t.Fatal(from, to, err)
				}
				r := downstream.Response
				if r.Text != "hello" || len(r.Calls) != 1 || r.Calls[0].ID != "call_x" || r.Calls[0].Arguments != `{"x":1}` || r.Input == nil || *r.Input != 10 || r.Read == nil || *r.Read != 8 {
					t.Fatalf("%+v", r)
				}
			})
		}
	}
}

func ip(n int64) *int64 { return &n }
func TestStreamTranslationAllTargetsWithToolArgumentDeltas(t *testing.T) {
	events := []string{
		`{"id":"r1","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_x","type":"function","function":{"name":"weather","arguments":"{\"city\":"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Shanghai\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":18,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":8}}}`,
		"[DONE]",
	}
	for _, to := range []string{"chat", "messages", "responses", "gemini"} {
		t.Run(to, func(t *testing.T) {
			s := NewStream("chat", to, "public")
			wire := ""
			for _, e := range events {
				parts, err := s.Push(e, "")
				if err != nil {
					t.Fatal(err)
				}
				wire += strings.Join(parts, "")
			}
			ending, err := s.End()
			if err != nil {
				t.Fatal(err)
			}
			wire += strings.Join(ending, "")
			if !strings.Contains(wire, "Shanghai") || !strings.Contains(wire, "public") || !strings.Contains(wire, "call_x") {
				t.Fatal(wire)
			}
			if s.Response.Input == nil || *s.Response.Input != 10 || *s.Response.Read != 8 {
				t.Fatal(s.Response)
			}
			terminal := map[string]string{"chat": "[DONE]", "messages": "message_stop", "responses": "response.completed", "gemini": "finishReason"}[to]
			if !strings.Contains(wire, terminal) {
				t.Fatal(wire)
			}
			if to != "gemini" && !strings.Contains(wire, "hello") {
				t.Fatal(wire)
			}
		})
	}
}
func TestStreamMissingTerminalAndUnrepresentableFieldsFail(t *testing.T) {
	s := NewStream("chat", "messages", "public")
	_, err := s.Push(`{"choices":[{"delta":{"content":"partial"}}]}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.End(); err == nil {
		t.Fatal("accepted truncated stream")
	}
	var body Obj
	_ = json.Unmarshal([]byte(`{"model":"x","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"json_object"}}`), &body)
	if _, err = DecodeRequest("chat", body); err == nil {
		t.Fatal("silently dropped response_format")
	}
	if _, err = DecodeResponse("messages", Obj{"content": []any{Obj{"type": "thinking", "thinking": "secret", "signature": "signed"}}}); err == nil {
		t.Fatal("accepted signed reasoning conversion")
	}
}
