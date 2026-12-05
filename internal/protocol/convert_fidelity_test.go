package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

// P1-9 ①: tool envelopes must not silently drop extension keys.
func TestToolEnvelopeExtensionKeysRejected(t *testing.T) {
	chat := func(tools string) string {
		return `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":` + tools + `}`
	}
	messages := func(tools string) string {
		return `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tools":` + tools + `}`
	}
	responses := func(tools string) string {
		return `{"model":"m","input":"hi","tools":` + tools + `}`
	}
	gemini := func(tools string) string {
		return `{"model":"m","contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":` + tools + `}`
	}
	cases := []struct {
		name     string
		protocol string
		body     string
		wantErr  bool
	}{
		{"chat outer cache_control", "chat", chat(`[{"type":"function","function":{"name":"f","parameters":{}},"cache_control":{"type":"ephemeral"}}]`), true},
		{"chat outer unknown", "chat", chat(`[{"type":"function","function":{"name":"f"},"x_extra":1}]`), true},
		{"chat inner unknown", "chat", chat(`[{"type":"function","function":{"name":"f","x_extra":1}}]`), true},
		{"chat valid envelope", "chat", chat(`[{"type":"function","function":{"name":"f","description":"d","parameters":{"type":"object"},"strict":true}}]`), false},
		{"messages outer cache_control", "messages", messages(`[{"name":"f","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}]`), true},
		{"messages outer unknown", "messages", messages(`[{"name":"f","x_extra":1}]`), true},
		{"messages valid envelope", "messages", messages(`[{"name":"f","description":"d","input_schema":{"type":"object"}}]`), false},
		{"responses outer cache_control", "responses", responses(`[{"type":"function","name":"f","parameters":{"type":"object"},"cache_control":{}}]`), true},
		{"responses outer unknown", "responses", responses(`[{"type":"function","name":"f","strict":true,"x_extra":1}]`), true},
		{"responses valid envelope", "responses", responses(`[{"type":"function","name":"f","description":"d","parameters":{"type":"object"},"strict":true}]`), false},
		{"gemini outer extra", "gemini", gemini(`[{"functionDeclarations":[{"name":"f"}],"cache_control":{}}]`), true},
		{"gemini declaration extra", "gemini", gemini(`[{"functionDeclarations":[{"name":"f","x_extra":1}]}]`), true},
		{"gemini valid envelope", "gemini", gemini(`[{"functionDeclarations":[{"name":"f","description":"d","parameters":{"type":"object"}}]}]`), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body Obj
			if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
				t.Fatal(err)
			}
			_, err := DecodeRequest(tc.protocol, body)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "cannot be translated") {
				t.Fatalf("unexpected error style: %v", err)
			}
		})
	}
}

// P1-9 ①: unknown tool_choice shapes and unknown modes are rejected at decode.
func TestToolChoiceDecoding(t *testing.T) {
	cases := []struct {
		name     string
		protocol string
		choice   string
		mode     string
		names    []string
		wantErr  bool
	}{
		{"chat auto", "chat", `"auto"`, "auto", nil, false},
		{"chat none", "chat", `"none"`, "none", nil, false},
		{"chat required", "chat", `"required"`, "required", nil, false},
		{"chat function", "chat", `{"type":"function","function":{"name":"f"}}`, "function", []string{"f"}, false},
		{"chat null", "chat", `null`, "", nil, false},
		{"chat unknown string", "chat", `"sometimes"`, "", nil, true},
		{"chat unknown type", "chat", `{"type":"allowed_tools","allowed_tools":{"mode":"auto"}}`, "", nil, true},
		{"chat missing name", "chat", `{"type":"function","function":{}}`, "", nil, true},
		{"chat outer field", "chat", `{"type":"function","function":{"name":"f"},"strict":true}`, "", nil, true},
		{"chat array", "chat", `[]`, "", nil, true},
		{"messages auto", "messages", `{"type":"auto"}`, "auto", nil, false},
		{"messages any", "messages", `{"type":"any"}`, "required", nil, false},
		{"messages none", "messages", `{"type":"none"}`, "none", nil, false},
		{"messages tool", "messages", `{"type":"tool","name":"f"}`, "function", []string{"f"}, false},
		{"messages null", "messages", `null`, "", nil, false},
		{"messages unknown type", "messages", `{"type":"sometimes"}`, "", nil, true},
		{"messages string", "messages", `"auto"`, "", nil, true},
		{"messages tool without name", "messages", `{"type":"tool"}`, "", nil, true},
		{"responses auto", "responses", `"auto"`, "auto", nil, false},
		{"responses required", "responses", `"required"`, "required", nil, false},
		{"responses function", "responses", `{"type":"function","name":"f"}`, "function", []string{"f"}, false},
		{"responses null", "responses", `null`, "", nil, false},
		{"responses unknown", "responses", `{"type":"allowed_tools"}`, "", nil, true},
		{"responses no name", "responses", `{"type":"function"}`, "", nil, true},
		{"responses number", "responses", `3`, "", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body Obj
			if err := json.Unmarshal([]byte(fidelityPayload(tc.protocol, tc.choice)), &body); err != nil {
				t.Fatal(err)
			}
			r, err := DecodeRequest(tc.protocol, body)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if tc.mode == "" {
				if r.ToolChoice != nil {
					t.Fatalf("unexpected tool choice %#v", r.ToolChoice)
				}
				return
			}
			got, ok := r.ToolChoice.(toolChoice)
			if !ok || got.mode != tc.mode || strings.Join(got.names, ",") != strings.Join(tc.names, ",") {
				t.Fatalf("got %#v want mode=%q names=%v", r.ToolChoice, tc.mode, tc.names)
			}
		})
	}
}

func fidelityPayload(protocol, choice string) string {
	switch protocol {
	case "chat":
		return `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":` + choice + `}`
	case "messages":
		return `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tool_choice":` + choice + `}`
	case "responses":
		return `{"model":"m","input":"hi","tool_choice":` + choice + `}`
	}
	return ""
}

// P1-9 ①: every normalized choice is encoded for each target, and a constraint
// the target cannot express fails closed instead of degrading to AUTO.
func TestToolChoiceEncodesToEveryTarget(t *testing.T) {
	functionShapes := map[string]string{
		"chat":      `{"function":{"name":"f"},"type":"function"}`,
		"messages":  `{"name":"f","type":"tool"}`,
		"responses": `{"name":"f","type":"function"}`,
		"gemini":    `{"functionCallingConfig":{"allowedFunctionNames":["f"],"mode":"ANY"}}`,
	}
	cases := []struct {
		name   string
		choice any
		want   map[string]string
	}{
		{"unspecified", nil, map[string]string{"chat": "", "messages": "", "responses": "", "gemini": ""}},
		{"auto", "auto", map[string]string{"chat": `"auto"`, "messages": `{"type":"auto"}`, "responses": `"auto"`, "gemini": `{"functionCallingConfig":{"mode":"AUTO"}}`}},
		{"none", "none", map[string]string{"chat": `"none"`, "messages": `{"type":"none"}`, "responses": `"none"`, "gemini": `{"functionCallingConfig":{"mode":"NONE"}}`}},
		{"required", "required", map[string]string{"chat": `"required"`, "messages": `{"type":"any"}`, "responses": `"required"`, "gemini": `{"functionCallingConfig":{"mode":"ANY"}}`}},
		{"function", toolChoice{mode: "function", names: []string{"f"}}, functionShapes},
		{"caller chat object", Obj{"type": "function", "function": Obj{"name": "f"}}, functionShapes},
		{"validated", toolChoice{mode: "validated"}, map[string]string{
			"chat": "error", "messages": "error", "responses": "error",
			"gemini": `{"functionCallingConfig":{"mode":"VALIDATED"}}`,
		}},
		{"restricted", toolChoice{mode: "restricted", names: []string{"f", "g"}}, map[string]string{
			"chat": "error", "messages": "error", "responses": "error",
			"gemini": `{"functionCallingConfig":{"allowedFunctionNames":["f","g"],"mode":"ANY"}}`,
		}},
	}
	for _, tc := range cases {
		for _, target := range []string{"chat", "messages", "responses", "gemini"} {
			t.Run(tc.name+"-"+target, func(t *testing.T) {
				o, err := EncodeRequest(target, Request{Model: "m", Messages: []Message{{Role: "user", Text: "hi"}}, Tools: []Obj{{"name": "f"}}, ToolChoice: tc.choice})
				want := tc.want[target]
				if want == "error" {
					if err == nil {
						t.Fatalf("accepted inexpressible tool choice: %v", o)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				key := "tool_choice"
				if target == "gemini" {
					key = "toolConfig"
				}
				if want == "" {
					if o[key] != nil {
						t.Fatalf("unconstrained request carries %s", key)
					}
					return
				}
				if got := fidelityJSON(t, o[key]); got != want {
					t.Fatalf("got %s want %s", got, want)
				}
			})
		}
	}
	for _, bad := range []any{Obj{"type": "allowed_tools"}, 42, []any{"auto"}} {
		if _, err := EncodeRequest("chat", Request{Model: "m", Messages: []Message{{Role: "user", Text: "hi"}}, ToolChoice: bad}); err == nil {
			t.Fatalf("accepted unknown tool choice %#v", bad)
		}
	}
}

// P1-9 ②: Gemini toolConfig is parsed, and VALIDATED/custom constraints are not
// silently downgraded.
func TestGeminiToolConfigParsed(t *testing.T) {
	cases := []struct {
		name    string
		config  string
		mode    string
		names   []string
		wantErr bool
	}{
		{"absent", "", "", nil, false},
		{"empty tool config", `{}`, "", nil, false},
		{"empty calling config", `{"functionCallingConfig":{}}`, "", nil, false},
		{"auto", `{"functionCallingConfig":{"mode":"AUTO"}}`, "auto", nil, false},
		{"none", `{"functionCallingConfig":{"mode":"NONE"}}`, "none", nil, false},
		{"any", `{"functionCallingConfig":{"mode":"ANY"}}`, "required", nil, false},
		{"any single", `{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f"]}}`, "function", []string{"f"}, false},
		{"any multiple", `{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f","g"]}}`, "restricted", []string{"f", "g"}, false},
		{"validated", `{"functionCallingConfig":{"mode":"VALIDATED"}}`, "validated", nil, false},
		{"unknown mode", `{"functionCallingConfig":{"mode":"SOMETIMES"}}`, "", nil, true},
		{"unknown tool key", `{"functionCallingConfig":{"mode":"AUTO"},"extra":1}`, "", nil, true},
		{"unknown calling key", `{"functionCallingConfig":{"mode":"AUTO","extra":1}}`, "", nil, true},
		{"names with auto", `{"functionCallingConfig":{"mode":"AUTO","allowedFunctionNames":["f"]}}`, "", nil, true},
		{"names without mode", `{"functionCallingConfig":{"allowedFunctionNames":["f"]}}`, "", nil, true},
		{"names not strings", `{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":[1]}}`, "", nil, true},
		{"tool config not object", `"AUTO"`, "", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"m","contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f"},{"name":"g"}]}]`
			if tc.config != "" {
				body += `,"toolConfig":` + tc.config
			}
			body += `}`
			var o Obj
			if err := json.Unmarshal([]byte(body), &o); err != nil {
				t.Fatal(err)
			}
			r, err := DecodeRequest("gemini", o)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if tc.mode == "" {
				if r.ToolChoice != nil {
					t.Fatalf("unexpected tool choice %#v", r.ToolChoice)
				}
				return
			}
			got, ok := r.ToolChoice.(toolChoice)
			if !ok || got.mode != tc.mode || strings.Join(got.names, ",") != strings.Join(tc.names, ",") {
				t.Fatalf("got %#v want mode=%q names=%v", r.ToolChoice, tc.mode, tc.names)
			}
		})
	}
}

func TestGeminiToolConfigConversionFailsClosed(t *testing.T) {
	base := `"model":"m","contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f"},{"name":"g"}]}]`
	convert := func(config string) (map[string]json.RawMessage, error) {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(`{`+base+`,"toolConfig":`+config+`}`), &payload); err != nil {
			t.Fatal(err)
		}
		return ConvertRequest("gemini", "chat", payload)
	}
	if _, err := convert(`{"functionCallingConfig":{"mode":"VALIDATED"}}`); err == nil {
		t.Fatal("downgraded VALIDATED to another mode")
	}
	if _, err := convert(`{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f","g"]}}`); err == nil {
		t.Fatal("dropped an allowed-function subset")
	}
	out, err := convert(`{"functionCallingConfig":{"mode":"AUTO"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if string(out["tool_choice"]) != `"auto"` {
		t.Fatalf("got %s", out["tool_choice"])
	}
	out, err = convert(`{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f"]}}`)
	if err != nil {
		t.Fatal(err)
	}
	if string(out["tool_choice"]) != `{"function":{"name":"f"},"type":"function"}` {
		t.Fatalf("got %s", out["tool_choice"])
	}
}

// P1-9 ③: parallel calls that reuse a name must keep one id per issued call.
func TestGeminiParallelSameNameCallsMapInOrder(t *testing.T) {
	decode := func(contents string) (Request, error) {
		var o Obj
		if err := json.Unmarshal([]byte(`{"model":"m","contents":`+contents+`}`), &o); err != nil {
			t.Fatal(err)
		}
		return DecodeRequest("gemini", o)
	}
	t.Run("name only responses", func(t *testing.T) {
		r, err := decode(`[
			{"role":"user","parts":[{"text":"compare"}]},
			{"role":"model","parts":[
				{"functionCall":{"name":"weather","args":{"city":"A"}}},
				{"functionCall":{"name":"weather","args":{"city":"B"}}}]},
			{"role":"user","parts":[
				{"functionResponse":{"name":"weather","response":{"temp":1}}},
				{"functionResponse":{"name":"weather","response":{"temp":2}}}]}]`)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, m := range r.Messages {
			for _, c := range m.Calls {
				ids = append(ids, c.ID)
			}
		}
		if strings.Join(ids, ",") != "call_1,call_2" {
			t.Fatalf("call ids %v", ids)
		}
		results := []string{}
		for _, m := range r.Messages {
			if m.Role == "tool" {
				results = append(results, m.ToolID+"="+m.Text)
			}
		}
		want := []string{`call_1={"temp":1}`, `call_2={"temp":2}`}
		if strings.Join(results, ",") != strings.Join(want, ",") {
			t.Fatalf("got %v want %v", results, want)
		}
	})
	t.Run("explicit id consumes its queue slot", func(t *testing.T) {
		r, err := decode(`[
			{"role":"model","parts":[
				{"functionCall":{"name":"weather","args":{"city":"A"}}},
				{"functionCall":{"name":"weather","args":{"city":"B"}}}]},
			{"role":"user","parts":[
				{"functionResponse":{"id":"call_1","name":"weather","response":{"temp":1}}},
				{"functionResponse":{"name":"weather","response":{"temp":2}}}]}]`)
		if err != nil {
			t.Fatal(err)
		}
		results := []string{}
		for _, m := range r.Messages {
			if m.Role == "tool" {
				results = append(results, m.ToolID)
			}
		}
		if strings.Join(results, ",") != "call_1,call_2" {
			t.Fatalf("got %v", results)
		}
	})
	t.Run("exhausted queue", func(t *testing.T) {
		_, err := decode(`[
			{"role":"model","parts":[{"functionCall":{"name":"weather","args":{}}}]},
			{"role":"user","parts":[
				{"functionResponse":{"name":"weather","response":{}}},
				{"functionResponse":{"name":"weather","response":{}}}]}]`)
		if err == nil || !strings.Contains(err.Error(), "tool response has no matching call") {
			t.Fatalf("err=%v", err)
		}
	})
}

// P1-9 ④: cache creation tokens are folded into the target input count instead
// of failing the conversion.
func TestCacheCreationFoldsIntoInputUsage(t *testing.T) {
	r := Response{ID: "r1", Model: "actual", Text: "hello", Finish: "stop", Input: ip(10), Output: ip(3), Read: ip(8), Write: ip(4)}
	cases := []struct {
		target  string
		usage   map[string]int64
		details string
	}{
		{"chat", map[string]int64{"prompt_tokens": 22, "completion_tokens": 3, "total_tokens": 25}, "prompt_tokens_details"},
		{"responses", map[string]int64{"input_tokens": 22, "output_tokens": 3, "total_tokens": 25}, "input_tokens_details"},
		{"gemini", map[string]int64{"promptTokenCount": 22, "candidatesTokenCount": 3, "totalTokenCount": 25, "cachedContentTokenCount": 8}, ""},
		{"messages", map[string]int64{"input_tokens": 10, "output_tokens": 3, "cache_read_input_tokens": 8, "cache_creation_input_tokens": 4}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			o, err := EncodeResponse(tc.target, r)
			if err != nil {
				t.Fatalf("cache creation must not fail conversion: %v", err)
			}
			u := fidelityUsage(t, tc.target, o)
			for key, want := range tc.usage {
				if got := int64(number(u[key])); got != want {
					t.Fatalf("%s: got %v want %d", key, u[key], want)
				}
			}
			if tc.details != "" {
				if got := int64(number(object(u[tc.details])["cached_tokens"])); got != 8 {
					t.Fatalf("cached tokens: got %d", got)
				}
			}
		})
	}
	// End to end: a Messages response that reports cache creation converts.
	source, err := EncodeResponse("messages", r)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(source)
	out, err := ConvertResponse("messages", "chat", "public", raw)
	if err != nil {
		t.Fatalf("conversion rejected cache creation: %v", err)
	}
	var o Obj
	if err := json.Unmarshal(out, &o); err != nil {
		t.Fatal(err)
	}
	if got := int64(number(fidelityUsage(t, "chat", o)["prompt_tokens"])); got != 22 {
		t.Fatalf("prompt_tokens=%d want 22", got)
	}
}

func TestStreamCacheCreationFoldsIntoInputUsage(t *testing.T) {
	events := []struct{ event, data string }{
		{"message_start", `{"type":"message_start","message":{"id":"m1","model":"actual","usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":8,"cache_creation_input_tokens":4}}}`},
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`},
		{"message_stop", `{"type":"message_stop"}`},
	}
	for _, target := range []string{"chat", "messages", "responses", "gemini"} {
		t.Run(target, func(t *testing.T) {
			s := NewStream("messages", target, "public")
			wire := ""
			for _, e := range events {
				parts, err := s.Push(e.data, e.event)
				if err != nil {
					t.Fatal(err)
				}
				wire += strings.Join(parts, "")
			}
			end, err := s.End()
			if err != nil {
				t.Fatalf("streamed cache creation must not fail at the terminal frame: %v", err)
			}
			wire += strings.Join(end, "")
			// Billing keeps the native count on Response.
			if s.Response.Write == nil || *s.Response.Write != 4 {
				t.Fatalf("native cache creation count lost: %+v", s.Response)
			}
			switch target {
			case "chat":
				if !strings.Contains(wire, `"prompt_tokens":22`) {
					t.Fatalf("chat usage did not fold cache creation: %s", wire)
				}
			case "messages":
				if !strings.Contains(wire, `"input_tokens":10`) || !strings.Contains(wire, `"cache_creation_input_tokens":4`) {
					t.Fatalf("messages usage changed: %s", wire)
				}
			case "responses":
				if !strings.Contains(wire, `"input_tokens":22`) {
					t.Fatalf("responses usage did not fold cache creation: %s", wire)
				}
			case "gemini":
				if !strings.Contains(wire, `"promptTokenCount":22`) {
					t.Fatalf("gemini usage did not fold cache creation: %s", wire)
				}
			}
			// The streamed terminal usage must be byte-identical to the one-shot
			// encoder, proving both paths share the same logic.
			one, err := EncodeResponse(target, s.Response)
			if err != nil {
				t.Fatal(err)
			}
			want := fidelityJSON(t, streamedUsage(wire))
			got := fidelityJSON(t, fidelityUsage(t, target, one))
			if got != want {
				t.Fatalf("streamed usage %s differs from one-shot %s", want, got)
			}
		})
	}
}

func fidelityJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fidelityUsage normalizes an encoded usage object through JSON so numbers match
// what a real HTTP round trip produces.
func fidelityUsage(t *testing.T, target string, o Obj) Obj {
	t.Helper()
	var normalized Obj
	if err := json.Unmarshal([]byte(fidelityJSON(t, o)), &normalized); err != nil {
		t.Fatal(err)
	}
	if target == "gemini" {
		return object(normalized["usageMetadata"])
	}
	return object(normalized["usage"])
}

// streamedUsage returns the last usage object carried by the wire frames.
func streamedUsage(wire string) Obj {
	found := Obj{}
	for _, block := range strings.Split(wire, "\n\n") {
		for _, line := range strings.Split(block, "\n") {
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				continue
			}
			var o Obj
			if json.Unmarshal([]byte(data), &o) != nil {
				continue
			}
			if u := object(o["usage"]); len(u) > 0 {
				found = u
			}
			if u := object(o["usageMetadata"]); len(u) > 0 {
				found = u
			}
			if u := object(object(o["response"])["usage"]); len(u) > 0 {
				found = u
			}
		}
	}
	return found
}
