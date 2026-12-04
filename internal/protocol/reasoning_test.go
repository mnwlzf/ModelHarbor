package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestVisibleReasoningResponseAndToolHistoryAllThreeProtocols(t *testing.T) {
	for _, from := range []string{"chat", "messages", "responses"} {
		for _, to := range []string{"chat", "messages", "responses"} {
			t.Run(from+"-"+to, func(t *testing.T) {
				r := Response{ID: "r", Model: "m", Reasoning: "思考α", Text: "answer", Finish: "tool_calls", Calls: []ToolCall{{ID: "c", Name: "f", Arguments: `{"x":1}`}}}
				o, err := EncodeResponse(from, r)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(o)
				converted, err := ConvertResponse(from, to, "public", raw)
				if err != nil {
					t.Fatal(err)
				}
				var final Obj
				json.Unmarshal(converted, &final)
				got, err := DecodeResponse(to, final)
				if err != nil || got.Reasoning != r.Reasoning || got.Text != r.Text || len(got.Calls) != 1 {
					t.Fatal(got, err)
				}
				history := Request{Model: "m", Max: 32, Messages: []Message{{Role: "user", Text: "hi"}, {Role: "assistant", Reasoning: r.Reasoning, Text: r.Text, Calls: r.Calls}, {Role: "tool", ToolID: "c", Text: "result"}}}
				body, _ := EncodeRequest(from, history)
				data, _ := json.Marshal(body)
				var payload map[string]json.RawMessage
				json.Unmarshal(data, &payload)
				prepared, err := PrepareRequest(from, payload)
				if err != nil {
					t.Fatal(err)
				}
				out, err := prepared.Body(to)
				if err != nil {
					t.Fatal(err)
				}
				data, _ = json.Marshal(out)
				if !strings.Contains(string(data), r.Reasoning) {
					t.Fatal("thinking history lost", string(data))
				}
			})
		}
	}
}

func TestVisibleReasoningStreamToAllThreeProtocols(t *testing.T) {
	for _, to := range []string{"chat", "messages", "responses"} {
		s := NewStream("chat", to, "m")
		wireOut := ""
		for _, frame := range []string{`{"id":"r","choices":[{"index":0,"delta":{"reasoning_content":"思考"}}]}`, `{"choices":[{"index":0,"delta":{"reasoning_content":"α","content":"answer"},"finish_reason":"stop"}]}`, `[DONE]`} {
			out, err := s.Push(frame, "")
			if err != nil {
				t.Fatal(to, err)
			}
			wireOut += strings.Join(out, "")
		}
		out, err := s.End()
		if err != nil {
			t.Fatal(to, err)
		}
		wireOut += strings.Join(out, "")
		// Parse the emitted target protocol again; compare both visible channels.
		read := NewStream(to, "chat", "m")
		events := strings.Split(wireOut, "\n\n")
		for _, event := range events {
			data := ""
			typ := ""
			for _, line := range strings.Split(event, "\n") {
				if strings.HasPrefix(line, "data: ") {
					data = strings.TrimPrefix(line, "data: ")
				}
				if strings.HasPrefix(line, "event: ") {
					typ = strings.TrimPrefix(line, "event: ")
				}
			}
			if data != "" {
				if _, err = read.Push(data, typ); err != nil {
					t.Fatal(to, err, event)
				}
			}
		}
		if _, err = read.End(); err != nil {
			t.Fatal(to, err)
		}
		if read.Response.Reasoning != "思考α" || read.Response.Text != "answer" {
			t.Fatal(to, read.Response)
		}
	}
}

func TestSignedEncryptedAndLateReasoningFail(t *testing.T) {
	for _, body := range []Obj{{"type": "reasoning", "summary": []any{}, "encrypted_content": "secret"}, {"type": "reasoning", "summary": []any{Obj{"type": "summary_text", "text": "hi"}}, "signature": "signed"}} {
		if _, err := plainReasoningItem(body); err == nil {
			t.Fatal("accepted private carrier")
		}
	}
	s := NewStream("chat", "messages", "m")
	s.Push(`{"choices":[{"delta":{"content":"answer"}}]}`, "")
	if _, err := s.Push(`{"choices":[{"delta":{"reasoning_content":"late"}}]}`, ""); err == nil {
		t.Fatal("flattened interleaved reasoning")
	}
}

func TestMalformedReasoningStreamIsRejected(t *testing.T) {
	for _, tc := range []struct{ from, body string }{
		{"chat", `{"choices":[{"delta":{"reasoning_content":123}}]}`},
		{"messages", `{"type":"content_block_start","content_block":{"type":"thinking","thinking":123}}`},
		{"messages", `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":null}}`},
		{"responses", `{"type":"response.reasoning_summary_text.delta","delta":{}}`},
	} {
		if _, err := NewStream(tc.from, "chat", "m").Push(tc.body, ""); err == nil {
			t.Fatal("malformed reasoning accepted", tc)
		}
	}
}

func TestContinuationPriorToolCannotBeConsumedTwice(t *testing.T) {
	for _, input := range []string{
		`[{"type":"function_call_output","call_id":"old","output":"a"},{"type":"function_call","call_id":"old","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"old","output":"b"}]`,
		`[{"type":"function_call_output","call_id":"old","output":"a"},{"type":"function_call_output","call_id":"old","output":"b"}]`,
	} {
		var payload map[string]json.RawMessage
		json.Unmarshal([]byte(`{"model":"m","input":`+input+`}`), &payload)
		if _, err := PrepareContinuation(payload, []string{"old"}); err == nil {
			t.Fatal("duplicate prior tool accepted")
		}
	}
}

func TestPlainThinkingBlocksAndResponsesItemParseStrictly(t *testing.T) {
	for _, p := range []string{"chat", "messages", "responses"} {
		var request map[string]json.RawMessage
		switch p {
		case "chat":
			json.Unmarshal([]byte(`{"model":"m","max_tokens":20,"messages":[{"role":"assistant","reasoning_content":"r","content":"a"},{"role":"user","content":"next"}]}`), &request)
		case "messages":
			json.Unmarshal([]byte(`{"model":"m","max_tokens":20,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"r"},{"type":"text","text":"a"}]},{"role":"user","content":"next"}]}`), &request)
		case "responses":
			json.Unmarshal([]byte(`{"model":"m","max_output_tokens":20,"input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"r"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`), &request)
		}
		prepared, err := PrepareRequest(p, request)
		if err != nil {
			t.Fatal(p, err)
		}
		body, err := prepared.Body("messages")
		if p == "messages" {
			body, err = prepared.Body("messages")
		}
		if p == "responses" {
			body, err = prepared.Body("chat")
		}
		if err != nil {
			t.Fatal(p, err)
		}
		var decoded Obj
		raw, _ := json.Marshal(body)
		json.Unmarshal(raw, &decoded)
		target := "messages"
		if p == "responses" {
			target = "chat"
		}
		canonical, err := DecodeRequest(target, decoded)
		if err != nil || canonical.Messages[0].Reasoning != "r" {
			t.Fatal(p, canonical, err)
		}
	}
	if _, err := DecodeResponse("responses", Obj{"status": "completed", "output": []any{Obj{"type": "reasoning", "encrypted_content": "x"}}}); err == nil {
		t.Fatal("accepted encrypted reasoning in conversion")
	}
}
