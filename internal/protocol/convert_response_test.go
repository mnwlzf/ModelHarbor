package protocol

import (
	"bytes"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// ============================== 响应语义视图（独立于生产解码器） ==============================

type cvTestRespSnapshot struct {
	ID         string
	Text       string
	Reasoning  string
	Calls      []string
	Finish     string
	Input      string // 非缓存输入
	CacheRead  string
	CacheWrite string
	Output     string
}

func cvTestSubCount(t *testing.T, total, part string) string {
	t.Helper()
	if total == "" {
		return ""
	}
	if part == "" {
		return total
	}
	a, err1 := strconv.ParseInt(total, 10, 64)
	b, err2 := strconv.ParseInt(part, 10, 64)
	if err1 != nil || err2 != nil {
		t.Fatalf("用量不是整数：%q / %q", total, part)
	}
	return strconv.FormatInt(a-b, 10)
}

func cvTestAddCounts(t *testing.T, a, b string) string {
	t.Helper()
	if a == "" && b == "" {
		return ""
	}
	var x, y int64
	var err error
	if a != "" {
		if x, err = strconv.ParseInt(a, 10, 64); err != nil {
			t.Fatalf("用量不是整数：%q", a)
		}
	}
	if b != "" {
		if y, err = strconv.ParseInt(b, 10, 64); err != nil {
			t.Fatalf("用量不是整数：%q", b)
		}
	}
	return strconv.FormatInt(x+y, 10)
}

func cvTestRespView(t *testing.T, kind Kind, body []byte) cvTestRespSnapshot {
	t.Helper()
	m := cvTestJSON(t, body)
	v := cvTestRespSnapshot{}
	switch kind {
	case KindChat:
		v.ID, _ = m["id"].(string)
		choices := cvTestArr(t, m["choices"], "choices")
		choice := cvTestObj(t, choices[0], "choices[0]")
		msg := cvTestObj(t, choice["message"], "message")
		v.Text = cvTestContentText(msg["content"], "text")
		if rc, ok := msg["reasoning_content"].(string); ok {
			v.Reasoning = rc
		}
		if calls, ok := msg["tool_calls"].([]any); ok {
			for _, craw := range calls {
				c := cvTestObj(t, craw, "tool_call")
				fn := cvTestObj(t, c["function"], "tool_call.function")
				args := cvTestStrv(t, fn["arguments"], "arguments")
				v.Calls = append(v.Calls, cvTestStrv(t, c["id"], "id")+"|"+cvTestStrv(t, fn["name"], "name")+"|"+cvTestCanonJSONText(t, args))
			}
		}
		switch fr, _ := choice["finish_reason"].(string); fr {
		case "stop", "length", "tool_calls", "content_filter":
			v.Finish = fr
		case "function_call":
			v.Finish = "tool_calls"
		}
		if u, ok := m["usage"].(map[string]any); ok {
			prompt := cvTestNumText(u["prompt_tokens"])
			cached := ""
			if pd, ok := u["prompt_tokens_details"].(map[string]any); ok {
				cached = cvTestNumText(pd["cached_tokens"])
			}
			v.CacheRead = cached
			v.Output = cvTestNumText(u["completion_tokens"])
			v.Input = cvTestSubCount(t, prompt, cached)
		}
	case KindMessages:
		v.ID, _ = m["id"].(string)
		var text, reasoning string
		for _, braw := range cvTestArr(t, m["content"], "content") {
			b := cvTestObj(t, braw, "block")
			switch typ, _ := b["type"].(string); typ {
			case "text":
				s, _ := b["text"].(string)
				text += s
			case "thinking":
				s, _ := b["thinking"].(string)
				reasoning += s
			case "tool_use":
				v.Calls = append(v.Calls, cvTestStrv(t, b["id"], "tool_use.id")+"|"+cvTestStrv(t, b["name"], "tool_use.name")+"|"+cvTestCanon(t, b["input"]))
			}
		}
		v.Text, v.Reasoning = text, reasoning
		switch sr, _ := m["stop_reason"].(string); sr {
		case "", "end_turn", "stop_sequence":
			v.Finish = "stop"
		case "max_tokens":
			v.Finish = "length"
		case "tool_use":
			v.Finish = "tool_calls"
		case "refusal":
			v.Finish = "content_filter"
		}
		if u, ok := m["usage"].(map[string]any); ok {
			v.Input = cvTestNumText(u["input_tokens"])
			v.Output = cvTestNumText(u["output_tokens"])
			v.CacheRead = cvTestNumText(u["cache_read_input_tokens"])
			if d, ok := u["cache_creation"].(map[string]any); ok {
				a := cvTestNumText(d["ephemeral_5m_input_tokens"])
				b := cvTestNumText(d["ephemeral_1h_input_tokens"])
				if a != "" || b != "" {
					v.CacheWrite = cvTestAddCounts(t, a, b)
				}
			}
			if v.CacheWrite == "" {
				v.CacheWrite = cvTestNumText(u["cache_creation_input_tokens"])
			}
		}
	case KindResponses:
		v.ID, _ = m["id"].(string)
		switch status, _ := m["status"].(string); status {
		case "completed":
			v.Finish = "stop"
		case "incomplete":
			det, _ := m["incomplete_details"].(map[string]any)
			switch det["reason"] {
			case "max_output_tokens", "max_tokens":
				v.Finish = "length"
			case "content_filter":
				v.Finish = "content_filter"
			}
		}
		for _, iraw := range cvTestArr(t, m["output"], "output") {
			item := cvTestObj(t, iraw, "output item")
			switch typ, _ := item["type"].(string); typ {
			case "message":
				for _, craw := range cvTestArr(t, item["content"], "message content") {
					c := cvTestObj(t, craw, "content part")
					if t2, _ := c["type"].(string); t2 == "output_text" || t2 == "text" {
						s, _ := c["text"].(string)
						v.Text += s
					}
				}
			case "function_call":
				args := cvTestStrv(t, item["arguments"], "function_call.arguments")
				v.Calls = append(v.Calls, cvTestStrv(t, item["call_id"], "call_id")+"|"+cvTestStrv(t, item["name"], "name")+"|"+cvTestCanonJSONText(t, args))
			case "reasoning":
				for _, praw := range cvTestArr(t, item["summary"], "reasoning summary") {
					p := cvTestObj(t, praw, "summary part")
					s, _ := p["text"].(string)
					v.Reasoning += s
				}
			}
		}
		if u, ok := m["usage"].(map[string]any); ok {
			in := cvTestNumText(u["input_tokens"])
			cached := ""
			if d, ok := u["input_tokens_details"].(map[string]any); ok {
				cached = cvTestNumText(d["cached_tokens"])
			}
			v.Input = cvTestSubCount(t, in, cached)
			v.CacheRead = cached
			v.Output = cvTestNumText(u["output_tokens"])
		}
	case KindGemini:
		v.ID, _ = m["responseId"].(string)
		for _, craw := range cvTestArr(t, m["candidates"], "candidates") {
			cand := cvTestObj(t, craw, "candidate")
			content := cvTestObj(t, cand["content"], "candidate.content")
			for _, praw := range cvTestArr(t, content["parts"], "parts") {
				p := cvTestObj(t, praw, "part")
				if s, ok := p["text"].(string); ok {
					v.Text += s
				}
				if fc, ok := p["functionCall"].(map[string]any); ok {
					id, _ := fc["id"].(string)
					name, _ := fc["name"].(string)
					v.Calls = append(v.Calls, id+"|"+name+"|"+cvTestCanon(t, fc["args"]))
				}
			}
			switch fr, _ := cand["finishReason"].(string); fr {
			case "", "FINISH_REASON_UNSPECIFIED", "STOP":
				v.Finish = "stop"
			case "MAX_TOKENS":
				v.Finish = "length"
			case "SAFETY":
				v.Finish = "content_filter"
			}
		}
		if u, ok := m["usageMetadata"].(map[string]any); ok {
			prompt := cvTestNumText(u["promptTokenCount"])
			cached := cvTestNumText(u["cachedContentTokenCount"])
			v.Input = cvTestSubCount(t, prompt, cached)
			v.CacheRead = cached
			v.Output = cvTestAddCounts(t, cvTestNumText(u["candidatesTokenCount"]), cvTestNumText(u["thoughtsTokenCount"]))
		}
	}
	if v.Finish == "stop" && len(v.Calls) > 0 {
		v.Finish = "tool_calls"
	}
	return v
}

func cvTestAssertRespViewsEqual(t *testing.T, what string, got, want cvTestRespSnapshot) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: 响应语义不一致\n got: %+v\nwant: %+v", what, got, want)
	}
}

// cvTestCanonicalResponses 是四种协议的同一段响应：文本 hello、调用 call_x/f({"x":1})、
// 终止原因 tool_calls、ID id_1、usage 非缓存输入 10 / 缓存读取 8 / 输出 3。
var cvTestCanonicalResponses = map[Kind]string{
	KindChat: `{
		"id":"id_1","object":"chat.completion","model":"upstream-real",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hello","tool_calls":[{"id":"call_x","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},"finish_reason":"tool_calls"}],
		"usage":{"prompt_tokens":18,"completion_tokens":3,"total_tokens":21,"prompt_tokens_details":{"cached_tokens":8}}
	}`,
	KindMessages: `{
		"id":"id_1","type":"message","role":"assistant","model":"upstream-real",
		"content":[{"type":"text","text":"hello"},{"type":"tool_use","id":"call_x","name":"f","input":{"x":1}}],
		"stop_reason":"tool_use","stop_sequence":null,
		"usage":{"input_tokens":10,"output_tokens":3,"cache_read_input_tokens":8}
	}`,
	KindResponses: `{
		"id":"id_1","object":"response","model":"upstream-real","status":"completed",
		"output":[
			{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello","annotations":[]}]},
			{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_x","name":"f","arguments":"{\"x\":1}"}
		],
		"usage":{"input_tokens":18,"output_tokens":3,"total_tokens":21,"input_tokens_details":{"cached_tokens":8}}
	}`,
	KindGemini: `{
		"responseId":"id_1","modelVersion":"upstream-real",
		"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello"},{"functionCall":{"id":"call_x","name":"f","args":{"x":1}}}]},"finishReason":"STOP"}],
		"usageMetadata":{"promptTokenCount":18,"candidatesTokenCount":3,"totalTokenCount":21,"cachedContentTokenCount":8}
	}`,
}

func cvTestTargetModel(t *testing.T, kind Kind, out map[string]any) string {
	t.Helper()
	if kind == KindGemini {
		s, _ := out["modelVersion"].(string)
		return s
	}
	s, _ := out["model"].(string)
	return s
}

// ============================== from==to 字节保留 ==============================

func TestConvertResponseSameProtocolBytesPreserved(t *testing.T) {
	// FR-PROTO-008 / DEC-001 D2：from==to 只回写公开模型名，其余字节（未知字段、空白）原样保留。
	cases := []struct {
		name string
		kind Kind
		body string
		want string
	}{
		{
			name: "chat 只改 model",
			kind: KindChat,
			body: "{\n  \"model\" : \"upstream-real\",\n  \"x_vendor\": {\"keep\": [1, 2.50, \"a\\\"b\"]},\n  \"choices\": [{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"hi\"},\"finish_reason\":\"stop\"}]\n}",
			want: "{\n  \"model\" : \"public-model\",\n  \"x_vendor\": {\"keep\": [1, 2.50, \"a\\\"b\"]},\n  \"choices\": [{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"hi\"},\"finish_reason\":\"stop\"}]\n}",
		},
		{
			name: "messages 只改 model",
			kind: KindMessages,
			body: `{"id":"m1","type":"message","model":"upstream-real","content":[{"type":"text","text":"hi"}],"x_vendor":1}`,
			want: `{"id":"m1","type":"message","model":"public-model","content":[{"type":"text","text":"hi"}],"x_vendor":1}`,
		},
		{
			name: "responses 改 model 与 modelVersion",
			kind: KindResponses,
			body: `{"id":"r1","object":"response","model":"upstream-real","modelVersion":"upstream-2025","output":[],"x_vendor":1}`,
			want: `{"id":"r1","object":"response","model":"public-model","modelVersion":"public-model","output":[],"x_vendor":1}`,
		},
		{
			name: "gemini 只改 modelVersion",
			kind: KindGemini,
			body: `{"responseId":"g1","modelVersion":"upstream-real","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"x_vendor":1}`,
			want: `{"responseId":"g1","modelVersion":"public-model","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"x_vendor":1}`,
		},
		{
			name: "缺少模型字段时保持原样",
			kind: KindChat,
			body: `{"id":"c1","choices":[]}`,
			want: `{"id":"c1","choices":[]}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			orig := []byte(c.body)
			backup := append([]byte(nil), orig...)
			out, err := ConvertResponse(c.kind, c.kind, orig, "public-model")
			if err != nil {
				t.Fatalf("from==to 不应失败: %v", err)
			}
			if string(out) != c.want {
				t.Fatalf("输出字节被改写：\n got: %s\nwant: %s", out, c.want)
			}
			if !bytes.Equal(orig, backup) {
				t.Fatal("ConvertResponse 修改了调用方传入的原体")
			}
		})
	}
	// 空公开名不改写；非法响应体按 invalid_response 拒绝。
	if got, err := ConvertResponse(KindChat, KindChat, []byte(`{"model":"up"}`), ""); err != nil || string(got) != `{"model":"up"}` {
		t.Fatalf("空 publicModel 不应改写：%s %v", got, err)
	}
	if ce := cvTestResponseErr(t, KindChat, KindChat, `not-json`); ce.Code != ConversionCodeInvalidResponse {
		t.Fatalf("code = %q", ce.Code)
	}
}

// ============================== 12 方向响应语义一致 ==============================

func TestConvertResponseAllDirectionsPreserveSemantics(t *testing.T) {
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				srcBody := []byte(cvTestCanonicalResponses[from])
				want := cvTestRespView(t, from, srcBody)
				out, err := ConvertResponse(from, to, srcBody, "public-model")
				if err != nil {
					t.Fatalf("转换失败: %v", err)
				}
				got := cvTestRespView(t, to, out)
				cvTestAssertRespViewsEqual(t, string(from)+"→"+string(to), got, want)
				m := cvTestJSON(t, out)
				cvTestStr(t, cvTestTargetModel(t, to, m), "public-model", "公开模型名")
				if !bytes.Equal(srcBody, []byte(cvTestCanonicalResponses[from])) {
					t.Fatal("转换修改了源响应体")
				}
			})
		}
	}
}

func TestConvertResponseUsageTotals(t *testing.T) {
	// usage 口径（PROP-001 §8.1）：chat 的 prompt_tokens 含缓存读取；messages 的 input 不含缓存。
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				out, err := ConvertResponse(from, to, []byte(cvTestCanonicalResponses[from]), "public-model")
				if err != nil {
					t.Fatal(err)
				}
				m := cvTestJSON(t, out)
				switch to {
				case KindChat:
					u := cvTestObj(t, m["usage"], "chat usage")
					cvTestNum(t, u["prompt_tokens"], "18", "chat.prompt_tokens")
					cvTestNum(t, u["completion_tokens"], "3", "chat.completion_tokens")
					cvTestNum(t, u["total_tokens"], "21", "chat.total_tokens")
					cvTestNum(t, cvTestAt(t, u, "prompt_tokens_details", "cached_tokens"), "8", "chat.cached_tokens")
				case KindMessages:
					u := cvTestObj(t, m["usage"], "messages usage")
					cvTestNum(t, u["input_tokens"], "10", "messages.input_tokens")
					cvTestNum(t, u["output_tokens"], "3", "messages.output_tokens")
					cvTestNum(t, u["cache_read_input_tokens"], "8", "messages.cache_read_input_tokens")
					cvTestNo(t, u, "cache_creation_input_tokens", "无缓存写入时")
				case KindResponses:
					u := cvTestObj(t, m["usage"], "responses usage")
					cvTestNum(t, u["input_tokens"], "18", "responses.input_tokens")
					cvTestNum(t, u["output_tokens"], "3", "responses.output_tokens")
					cvTestNum(t, u["total_tokens"], "21", "responses.total_tokens")
					cvTestNum(t, cvTestAt(t, u, "input_tokens_details", "cached_tokens"), "8", "responses.cached_tokens")
				case KindGemini:
					u := cvTestObj(t, m["usageMetadata"], "gemini usageMetadata")
					cvTestNum(t, u["promptTokenCount"], "18", "gemini.promptTokenCount")
					cvTestNum(t, u["candidatesTokenCount"], "3", "gemini.candidatesTokenCount")
					cvTestNum(t, u["totalTokenCount"], "21", "gemini.totalTokenCount")
					cvTestNum(t, u["cachedContentTokenCount"], "8", "gemini.cachedContentTokenCount")
				}
			})
		}
	}
}

func TestConvertResponseNoUsageOmitted(t *testing.T) {
	// 上游未报 usage 时不写空 usage / usageMetadata（"未知不等于 0"）。
	bodies := map[Kind]string{
		KindChat:      `{"id":"x","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`,
		KindMessages:  `{"id":"x","type":"message","role":"assistant","model":"u","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn"}`,
		KindResponses: `{"id":"x","object":"response","model":"u","status":"completed","output":[{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi","annotations":[]}]}]}`,
		KindGemini:    `{"responseId":"x","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}]}`,
	}
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			if from == to {
				continue
			}
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				out := cvTestConvertResponse(t, from, to, bodies[from], "public-model")
				if to == KindGemini {
					cvTestNo(t, out, "usageMetadata", "未报用量")
				} else {
					cvTestNo(t, out, "usage", "未报用量")
				}
				v := cvTestRespView(t, to, []byte(cvTestCanon(t, out)))
				if v.Text != "hi" || v.Finish != "stop" || v.Input != "" || v.Output != "" {
					t.Fatalf("纯文本响应语义不对：%+v", v)
				}
			})
		}
	}
}

// ============================== 终止原因映射 ==============================

func cvTestFinishSource(kind Kind, finish string) string {
	// finish: stop | length | tool_calls | content_filter
	switch kind {
	case KindChat:
		chatFinish := map[string]string{"stop": "stop", "length": "length", "tool_calls": "tool_calls", "content_filter": "content_filter"}[finish]
		msg := `{"role":"assistant","content":"ok"}`
		if finish == "tool_calls" {
			msg = `{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]}`
		}
		return `{"id":"r1","object":"chat.completion","model":"u","choices":[{"index":0,"message":` + msg + `,"finish_reason":"` + chatFinish + `"}]}`
	case KindMessages:
		stop := map[string]string{"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use", "content_filter": "refusal"}[finish]
		blocks := `[{"type":"text","text":"ok"}]`
		if finish == "tool_calls" {
			blocks = `[{"type":"tool_use","id":"c1","name":"f","input":{}}]`
		}
		return `{"id":"r1","type":"message","role":"assistant","model":"u","content":` + blocks + `,"stop_reason":"` + stop + `"}`
	case KindResponses:
		status := "completed"
		incomplete := ""
		item := `{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}`
		switch finish {
		case "length":
			status = "incomplete"
			incomplete = `,"incomplete_details":{"reason":"max_output_tokens"}`
		case "content_filter":
			status = "incomplete"
			incomplete = `,"incomplete_details":{"reason":"content_filter"}`
		case "tool_calls":
			item = `{"id":"fc1","type":"function_call","status":"completed","call_id":"c1","name":"f","arguments":"{}"}`
		}
		return `{"id":"r1","object":"response","model":"u","status":"` + status + `"` + incomplete + `,"output":[` + item + `]}`
	case KindGemini:
		fr := map[string]string{"stop": "STOP", "length": "MAX_TOKENS", "tool_calls": "STOP", "content_filter": "SAFETY"}[finish]
		parts := `[{"text":"ok"}]`
		if finish == "tool_calls" {
			parts = `[{"functionCall":{"id":"c1","name":"f","args":{}}}]`
		}
		return `{"responseId":"r1","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":` + parts + `},"finishReason":"` + fr + `"}]}`
	}
	return "{}"
}

func cvTestFinishOf(t *testing.T, kind Kind, out map[string]any) string {
	t.Helper()
	switch kind {
	case KindChat:
		return cvTestStrv(t, cvTestAt(t, out, "choices", 0, "finish_reason"), "chat finish_reason")
	case KindMessages:
		return cvTestStrv(t, out["stop_reason"], "messages stop_reason")
	case KindResponses:
		status := cvTestStrv(t, out["status"], "responses status")
		if status == "completed" {
			return "completed"
		}
		if status == "incomplete" {
			return "incomplete:" + cvTestStrv(t, cvTestAt(t, out, "incomplete_details", "reason"), "incomplete_details.reason")
		}
		return status
	case KindGemini:
		return cvTestStrv(t, cvTestAt(t, out, "candidates", 0, "finishReason"), "gemini finishReason")
	}
	return ""
}

func TestConvertResponseFinishMatrix(t *testing.T) {
	// FR-PROTO-014/015：终止原因在四个目标协议上的映射；无法映射的拒绝见下个测试。
	want := map[string]map[Kind]string{
		"stop": {
			KindChat: "stop", KindMessages: "end_turn", KindResponses: "completed", KindGemini: "STOP",
		},
		"length": {
			KindChat: "length", KindMessages: "max_tokens", KindResponses: "incomplete:max_output_tokens", KindGemini: "MAX_TOKENS",
		},
		"tool_calls": {
			KindChat: "tool_calls", KindMessages: "tool_use", KindResponses: "completed", KindGemini: "STOP",
		},
		"content_filter": {
			KindChat: "content_filter", KindMessages: "refusal", KindResponses: "incomplete:content_filter", KindGemini: "SAFETY",
		},
	}
	for finish, perTarget := range want {
		for _, from := range cvTestKinds {
			for _, to := range cvTestKinds {
				t.Run(finish+"-"+string(from)+"-"+string(to), func(t *testing.T) {
					out := cvTestConvertResponse(t, from, to, cvTestFinishSource(from, finish), "public-model")
					got := cvTestFinishOf(t, to, out)
					if got != perTarget[to] {
						t.Fatalf("%s 终止原因 → %s = %q，想要 %q（输出 %s）", finish, to, got, perTarget[to], cvTestCanon(t, out))
					}
				})
			}
		}
	}
}

func TestConvertResponseTerminalStateUnsupported(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{"messages pause_turn", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"partial"}],"stop_reason":"pause_turn"}`},
		{"messages model_context_window_exceeded", KindMessages, KindResponses, `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"partial"}],"stop_reason":"model_context_window_exceeded"}`},
		{"messages 未知 stop_reason", KindMessages, KindGemini, `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"x"}],"stop_reason":"weird"}`},
		{"responses status=failed", KindResponses, KindChat, `{"id":"r","model":"u","status":"failed","output":[],"error":{"code":"x","message":"boom"}}`},
		{"responses status=cancelled", KindResponses, KindChat, `{"id":"r","model":"u","status":"cancelled","output":[]}`},
		{"responses status=in_progress", KindResponses, KindMessages, `{"id":"r","model":"u","status":"in_progress","output":[]}`},
		{"responses 缺 status", KindResponses, KindChat, `{"id":"r","model":"u","output":[]}`},
		{"responses incomplete 缺 details", KindResponses, KindChat, `{"id":"r","model":"u","status":"incomplete","output":[]}`},
		{"responses incomplete 未知 reason", KindResponses, KindChat, `{"id":"r","model":"u","status":"incomplete","incomplete_details":{"reason":"max_tool_calls"},"output":[]}`},
		{"gemini MALFORMED_FUNCTION_CALL", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`},
		{"gemini OTHER", KindGemini, KindMessages, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"OTHER"}]}`},
		{"chat finish_reason 未知", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"weird"}]}`},
		{"chat 缺 finish_reason", KindChat, KindResponses, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x"}}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestResponseErr(t, c.from, c.to, c.body)
			if ce.Code != ConversionCodeTerminalStateUnsupported {
				t.Fatalf("Code = %q（%s），想要 terminal_state_unsupported", ce.Code, ce.Detail)
			}
			if ce.Media {
				t.Fatal("terminal_state_unsupported 的 Media 必须为 false")
			}
		})
	}
}

// ============================== 明文思考 / 不透明思考 ==============================

func TestConvertResponsePlainReasoningDirections(t *testing.T) {
	// FR-PROTO-016：明文思考只在 chat / messages / responses 之间转换（chat reasoning_content、
	// 无签名 messages thinking、responses reasoning.summary）；→ gemini 拒绝。
	bodies := map[Kind]string{
		KindChat:      `{"id":"r","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"answer","reasoning_content":"because"},"finish_reason":"stop"}]}`,
		KindMessages:  `{"id":"r","role":"assistant","model":"u","content":[{"type":"thinking","thinking":"because"},{"type":"text","text":"answer"}],"stop_reason":"end_turn"}`,
		KindResponses: `{"id":"r","object":"response","model":"u","status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"because"}]},{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}]}`,
	}
	check := map[Kind]func(t *testing.T, out map[string]any){
		KindChat: func(t *testing.T, out map[string]any) {
			cvTestStr(t, cvTestAt(t, out, "choices", 0, "message", "reasoning_content"), "because", "reasoning_content")
			cvTestStr(t, cvTestAt(t, out, "choices", 0, "message", "content"), "answer", "content")
		},
		KindMessages: func(t *testing.T, out map[string]any) {
			blocks := cvTestArr(t, out["content"], "content")
			first := cvTestObj(t, blocks[0], "first block")
			cvTestStr(t, first["type"], "thinking", "thinking block type")
			cvTestStr(t, first["thinking"], "because", "thinking")
			if _, has := first["signature"]; has {
				t.Fatalf("不应伪造签名：%s", cvTestCanon(t, out))
			}
			cvTestStr(t, cvTestAt(t, blocks[1], "text"), "answer", "text")
		},
		KindResponses: func(t *testing.T, out map[string]any) {
			items := cvTestArr(t, out["output"], "output")
			cvTestStr(t, cvTestAt(t, items[0], "type"), "reasoning", "reasoning item")
			cvTestStr(t, cvTestAt(t, items[0], "summary", 0, "text"), "because", "summary text")
			cvTestStr(t, cvTestAt(t, items[1], "type"), "message", "message item")
		},
	}
	for from, body := range bodies {
		for to, verify := range check {
			if from == to {
				continue
			}
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				out := cvTestConvertResponse(t, from, to, body, "public-model")
				verify(t, out)
			})
		}
		ce := cvTestResponseErr(t, from, KindGemini, body)
		if ce.Code != ConversionCodeReasoningUnsupported {
			t.Fatalf("%s→gemini 明文思考: Code=%q", from, ce.Code)
		}
	}
}

func TestConvertResponseOpaqueReasoningRejected(t *testing.T) {
	// FR-PROTO-016：签名/加密/redacted/Gemini thought 一律拒绝为 reasoning_unsupported（Media=false）。
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{"messages 签名 thinking", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"thinking","thinking":"step","signature":"sig-abc"},{"type":"text","text":"done"}],"stop_reason":"end_turn"}`},
		{"messages 空串 signature 也拒绝", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"thinking","thinking":"step","signature":""}],"stop_reason":"end_turn"}`},
		{"messages redacted_thinking", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"redacted_thinking","data":"opaque"}],"stop_reason":"end_turn"}`},
		{"responses encrypted_content", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"type":"reasoning","encrypted_content":"cipher","summary":[]},{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"done","annotations":[]}]}]}`},
		{"responses reasoning_text 非 summary", KindResponses, KindMessages, `{"id":"r","model":"u","status":"completed","output":[{"type":"reasoning","summary":[{"type":"reasoning_text","text":"raw"}]}]}`},
		{"responses reasoning 原始 content", KindResponses, KindMessages, `{"id":"r","model":"u","status":"completed","output":[{"type":"reasoning","content":[{"type":"reasoning_text","text":"raw"}],"summary":[]}]}`},
		{"chat reasoning_signature", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"done","reasoning_content":"step","reasoning_signature":"sig"},"finish_reason":"stop"}]}`},
		{"chat reasoning 字段（非 reasoning_content）", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"done","reasoning":"step"},"finish_reason":"stop"}]}`},
		{"chat reasoning_details", KindChat, KindResponses, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"done","reasoning_details":[{"type":"reasoning.text","text":"step"}]},"finish_reason":"stop"}]}`},
		{"chat thinking 字段", KindChat, KindResponses, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"done","thinking":"step"},"finish_reason":"stop"}]}`},
		{"gemini thought 部件", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"secret thought","thought":true},{"text":"answer"}]},"finishReason":"STOP"}]}`},
		{"gemini thoughtSignature", KindGemini, KindMessages, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"answer","thoughtSignature":"c2ln"}]},"finishReason":"STOP"}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestResponseErr(t, c.from, c.to, c.body)
			if ce.Code != ConversionCodeReasoningUnsupported {
				t.Fatalf("Code = %q（%s），想要 reasoning_unsupported", ce.Code, ce.Detail)
			}
			if ce.Media {
				t.Fatal("reasoning_unsupported 的 Media 必须为 false")
			}
			// 源体解码与目标无关：转到其它目标同样拒绝。
			for _, target := range cvTestKinds {
				if target == c.from {
					continue
				}
				if other := cvTestResponseErr(t, c.from, target, c.body); other.Code != ConversionCodeReasoningUnsupported {
					t.Fatalf("目标 %s 的 Code = %q，想要 reasoning_unsupported", target, other.Code)
				}
			}
		})
	}
}

// ============================== 工具参数 / 缓存用量 ==============================

func TestConvertResponseToolArgumentsInvalid(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{"chat arguments 非 JSON", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{not json"}}]},"finish_reason":"tool_calls"}]}`},
		{"chat arguments 缺失", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f"}}]},"finish_reason":"tool_calls"}]}`},
		{"responses arguments 非 JSON", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"type":"function_call","call_id":"c1","name":"f","arguments":"{not json"}]}`},
		{"chat arguments 非对象 → messages 要求对象", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"[1,2]"}}]},"finish_reason":"tool_calls"}]}`},
		{"messages input 非对象 → gemini 要求对象", KindMessages, KindGemini, `{"id":"m","role":"assistant","model":"u","content":[{"type":"tool_use","id":"c1","name":"f","input":[1,2]}],"stop_reason":"tool_use"}`},
		{"responses arguments 非对象 → gemini 要求对象", KindResponses, KindGemini, `{"id":"r","model":"u","status":"completed","output":[{"type":"function_call","call_id":"c1","name":"f","arguments":"\"plain\""}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestResponseErr(t, c.from, c.to, c.body)
			if ce.Code != ConversionCodeToolArgumentsInvalid {
				t.Fatalf("Code = %q（%s），想要 tool_arguments_invalid", ce.Code, ce.Detail)
			}
			if ce.Media {
				t.Fatal("tool_arguments_invalid 的 Media 必须为 false")
			}
		})
	}
	// 同一批“非对象参数”转向 chat / responses 时字符串原样保留（它们只要求合法 JSON 字符串）。
	out := cvTestConvertResponse(t, KindChat, KindResponses, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"[1,2]"}}]},"finish_reason":"tool_calls"}]}`, "public-model")
	cvTestStr(t, cvTestAt(t, out, "output", 0, "arguments"), "[1,2]", "arguments 保留")
}

func TestConvertResponseCacheUsage(t *testing.T) {
	// plan-m3 §2.2/§2.3：缓存写入只有 messages 能表达；其它目标收到 >0 缓存写入 → cache_usage_unrepresentable。
	bodies := map[string]string{
		"扁平 cache_creation_input_tokens": `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":3,"cache_read_input_tokens":8,"cache_creation_input_tokens":5}}`,
		"分桶 cache_creation":              `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":3,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}}`,
	}
	for name, body := range bodies {
		for _, to := range []Kind{KindChat, KindResponses, KindGemini} {
			t.Run(name+"-"+string(to), func(t *testing.T) {
				ce := cvTestResponseErr(t, KindMessages, to, body)
				if ce.Code != ConversionCodeCacheUsageUnrepresentable {
					t.Fatalf("Code = %q（%s），想要 cache_usage_unrepresentable", ce.Code, ce.Detail)
				}
				if ce.Media {
					t.Fatal("cache_usage_unrepresentable 的 Media 必须为 false")
				}
			})
		}
	}
	// 缓存写入为 0 时不算语义丢失：正常转换，且不出现 cache_creation 字段。
	out := cvTestConvertResponse(t, KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":3,"cache_read_input_tokens":8,"cache_creation_input_tokens":0}}`, "public-model")
	u := cvTestObj(t, out["usage"], "chat usage")
	cvTestNum(t, u["prompt_tokens"], "18", "prompt_tokens")
	cvTestNum(t, u["total_tokens"], "21", "total_tokens")
	// 缓存读取大于输入/提示总量 → 上游响应非法。
	cases := []struct {
		from Kind
		body string
	}{
		{KindChat, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"prompt_tokens_details":{"cached_tokens":9}}}`},
		{KindResponses, `{"id":"r","model":"u","status":"completed","output":[],"usage":{"input_tokens":5,"input_tokens_details":{"cached_tokens":9}}}`},
		{KindGemini, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"cachedContentTokenCount":9}}`},
	}
	for _, c := range cases {
		to := KindMessages
		if c.from == KindMessages {
			to = KindChat
		}
		ce := cvTestResponseErr(t, c.from, to, c.body)
		if ce.Code != ConversionCodeInvalidResponse {
			t.Fatalf("%s cached > input: Code=%q，想要 invalid_response", c.from, ce.Code)
		}
	}
	// usage 字段类型非法 → invalid_response（不是静默当 0）。
	for _, body := range []string{
		`{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":"lots"}`,
		`{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":"18"}}`,
		`{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":-1}}`,
	} {
		if ce := cvTestResponseErr(t, KindChat, KindMessages, body); ce.Code != ConversionCodeInvalidResponse {
			t.Fatalf("非法 usage: Code=%q，想要 invalid_response", ce.Code)
		}
	}
}

// ============================== 其它不可表达语义 / 媒体 ==============================

func TestConvertResponseUnsupportedSemantics(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{"chat refusal", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"no"},"finish_reason":"stop"}]}`},
		{"chat logprobs", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop","logprobs":{"content":[]}}]}`},
		{"chat annotations 非空", KindChat, KindResponses, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x","annotations":[{"type":"url_citation"}]},"finish_reason":"stop"}]}`},
		{"chat 多候选", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"a"},"finish_reason":"stop"},{"index":1,"message":{"role":"assistant","content":"b"},"finish_reason":"stop"}]}`},
		{"chat message 未知字段", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x","x_extra":1},"finish_reason":"stop"}]}`},
		{"chat legacy function_call", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"function_call":{"name":"f","arguments":"{}"}},"finish_reason":"function_call"}]}`},
		{"chat content refusal 部件", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"refusal","refusal":"no"}]},"finish_reason":"stop"}]}`},
		{"messages server_tool_use 块", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"server_tool_use","id":"s1","name":"web_search","input":{}},{"type":"text","text":"done"}],"stop_reason":"end_turn"}`},
		{"messages web_search_tool_result 块", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"web_search_tool_result","tool_use_id":"s1","content":[]}],"stop_reason":"end_turn"}`},
		{"messages citations 非空", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"text","text":"x","citations":[{"type":"char_location","cited_text":"a"}]}],"stop_reason":"end_turn"}`},
		{"messages 未知内容块", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"mystery","x":1}],"stop_reason":"end_turn"}`},
		{"responses server 工具项", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"type":"web_search_call","id":"ws1","status":"completed","action":{"type":"search","query":"x"}}]}`},
		{"responses output_text annotations 非空", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"x","annotations":[{"type":"url_citation","url":"https://x.test"}]}]}]}`},
		{"responses refusal 部件", KindResponses, KindMessages, `{"id":"r","model":"u","status":"completed","output":[{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"refusal","refusal":"no"}]}]}`},
		{"responses 未知输出项", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"type":"mystery","x":1}]}`},
		{"responses function_call 未知字段", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"type":"function_call","call_id":"c1","name":"f","arguments":"{}","x_extra":1}]}`},
		{"gemini groundingMetadata", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q"]}}]}`},
		{"gemini citationMetadata", KindGemini, KindMessages, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP","citationMetadata":{"citationSources":[{"uri":"https://x.test"}]}}]}`},
		{"gemini executableCode", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"executableCode":{"language":"python","code":"print(1)"}}]},"finishReason":"STOP"}]}`},
		{"gemini 多候选", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"a"}]},"finishReason":"STOP"},{"index":1,"content":{"role":"model","parts":[{"text":"b"}]},"finishReason":"STOP"}]}`},
		{"gemini 空部件", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{}]},"finishReason":"STOP"}]}`},
		{"gemini 候选未知字段", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP","x_extra":1}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestResponseErr(t, c.from, c.to, c.body)
			if ce.Code != ConversionCodeUnsupportedSemantics {
				t.Fatalf("Code = %q（%s），想要 unsupported_semantics", ce.Code, ce.Detail)
			}
			if ce.Media {
				t.Fatal("unsupported_semantics 的 Media 必须为 false")
			}
		})
	}
}

// TestConvertResponseStructuralMismatchInvalid 覆盖"报文结构自相矛盾"的拒绝：
// 例如 Gemini 同一 part 同时带 text 与 functionCall，属于响应结构非法（invalid_response），
// 不是"语义不可表达"（unsupported_semantics）。
func TestConvertResponseStructuralMismatchInvalid(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{"gemini 文本与函数调用同部件", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"x","functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}]}`},
		{"gemini 响应携带 error 对象", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[],"error":{"code":"x"}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestResponseErr(t, c.from, c.to, c.body)
			if ce.Code != ConversionCodeInvalidResponse {
				t.Fatalf("Code = %q（%s），想要 invalid_response", ce.Code, ce.Detail)
			}
		})
	}
}

func TestConvertResponseMediaUnsupported(t *testing.T) {
	// 响应侧媒体不可转换 → media_unsupported（Media=true；网关统一映射 protocol_conversion_unsupported）。
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{"chat 音频部件", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}]},"finish_reason":"stop"}]}`},
		{"chat message.audio", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x","audio":{"id":"a1","data":"AAAA"}},"finish_reason":"stop"}]}`},
		{"messages image 块", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"QUJD"}}],"stop_reason":"end_turn"}`},
		{"messages document 块", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"QUJD"}}],"stop_reason":"end_turn"}`},
		{"responses 图片输出项", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"type":"image","url":"https://x.test/a.png"}]}`},
		{"responses audio 输出项", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"type":"audio","id":"a1"}]}`},
		{"gemini inlineData 输出", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"QUJD"}}]},"finishReason":"STOP"}]}`},
		{"gemini fileData 输出", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"fileData":{"mimeType":"application/pdf","fileUri":"gs://b/x.pdf"}}]},"finishReason":"STOP"}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestResponseErr(t, c.from, c.to, c.body)
			if ce.Code != ConversionCodeMediaUnsupported {
				t.Fatalf("Code = %q（%s），想要 media_unsupported", ce.Code, ce.Detail)
			}
			if !ce.Media {
				t.Fatal("media_unsupported 必须 Media=true")
			}
		})
	}
}

// ============================== ID / 模型名 / 边界输入 ==============================

func TestConvertResponseIDs(t *testing.T) {
	// ID 原样映射；缺失时用稳定默认值 "converted"；缺失调用 ID 时生成稳定 ID。
	t.Run("ID 保留到所有目标", func(t *testing.T) {
		for _, from := range cvTestKinds {
			for _, to := range cvTestKinds {
				if from == to {
					continue
				}
				out := cvTestConvertResponse(t, from, to, cvTestCanonicalResponses[from], "public-model")
				switch to {
				case KindGemini:
					cvTestStr(t, out["responseId"], "id_1", "gemini responseId")
				default:
					cvTestStr(t, out["id"], "id_1", string(to)+" id")
				}
			}
		}
	})
	t.Run("缺失 ID 默认 converted", func(t *testing.T) {
		bodies := map[Kind]string{
			KindChat:      `{"model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`,
			KindMessages:  `{"role":"assistant","model":"u","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn"}`,
			KindResponses: `{"model":"u","status":"completed","output":[{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi","annotations":[]}]}]}`,
			KindGemini:    `{"modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}]}`,
		}
		for _, from := range cvTestKinds {
			for _, to := range cvTestKinds {
				if from == to {
					continue
				}
				out := cvTestConvertResponse(t, from, to, bodies[from], "public-model")
				if to == KindGemini {
					cvTestStr(t, out["responseId"], "converted", "默认 responseId")
				} else {
					cvTestStr(t, out["id"], "converted", "默认 id")
				}
			}
		}
	})
	t.Run("缺失调用 ID 生成稳定 call_N", func(t *testing.T) {
		cases := []struct {
			from Kind
			body string
		}{
			{KindChat, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"type":"function","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`},
			{KindMessages, `{"id":"m","role":"assistant","model":"u","content":[{"type":"tool_use","name":"f","input":{}}],"stop_reason":"tool_use"}`},
			{KindResponses, `{"id":"r","model":"u","status":"completed","output":[{"type":"function_call","name":"f","arguments":"{}"}]}`},
			{KindGemini, `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}]}`},
		}
		for _, c := range cases {
			to := KindMessages
			if c.from == KindMessages {
				to = KindChat
			}
			out := cvTestConvertResponse(t, c.from, to, c.body, "public-model")
			v := cvTestRespView(t, to, []byte(cvTestCanon(t, out)))
			if len(v.Calls) != 1 || !strings.HasPrefix(v.Calls[0], "call_1|f|") {
				t.Fatalf("%s→%s: Calls = %v，想要 call_1|f|…", c.from, to, v.Calls)
			}
		}
	})
	t.Run("responses 目标嵌套 ID 由响应 ID 派生", func(t *testing.T) {
		body := `{"id":"abc","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"hi","reasoning_content":"why","tool_calls":[{"id":"call_9","type":"function","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
		out := cvTestConvertResponse(t, KindChat, KindResponses, body, "public-model")
		output := cvTestArr(t, out["output"], "output")
		if len(output) != 3 {
			t.Fatalf("output 项数 = %d，想要 3：%s", len(output), cvTestCanon(t, out))
		}
		cvTestStr(t, cvTestAt(t, output[0], "id"), "rs_abc", "reasoning id")
		cvTestStr(t, cvTestAt(t, output[1], "id"), "msg_abc", "message id")
		cvTestStr(t, cvTestAt(t, output[2], "id"), "fc_abc_0", "function_call id")
		cvTestStr(t, cvTestAt(t, output[2], "call_id"), "call_9", "call_id")
	})
}

func TestConvertResponseGeminiBlockedPrompt(t *testing.T) {
	// Gemini 请求被安全策略拦截：只有 promptFeedback.blockReason、无 candidate → content_filter。
	body := `{"promptFeedback":{"blockReason":"SAFETY","safetyRatings":[{"category":"HARM_CATEGORY_DANGEROUS_CONTENT","probability":"HIGH"}]}}`
	out := cvTestConvertResponse(t, KindGemini, KindChat, body, "public-model")
	cvTestStr(t, cvTestAt(t, out, "choices", 0, "finish_reason"), "content_filter", "chat finish_reason")
	cvTestStr(t, cvTestAt(t, out, "choices", 0, "message", "content"), "", "chat content")
	out = cvTestConvertResponse(t, KindGemini, KindResponses, body, "public-model")
	cvTestStr(t, out["status"], "incomplete", "responses status")
	cvTestStr(t, cvTestAt(t, out, "incomplete_details", "reason"), "content_filter", "incomplete reason")
	out = cvTestConvertResponse(t, KindGemini, KindMessages, body, "public-model")
	cvTestStr(t, out["stop_reason"], "refusal", "messages stop_reason")
}

func TestConvertResponseInvalidBodies(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{"非 JSON", KindChat, KindMessages, `not-json`},
		{"JSON 数组", KindChat, KindMessages, `[]`},
		{"空体", KindChat, KindMessages, ``},
		{"chat 缺 choices", KindChat, KindMessages, `{"id":"c","model":"u"}`},
		{"chat choices 非数组", KindChat, KindMessages, `{"id":"c","model":"u","choices":{}}`},
		{"chat choices 为空", KindChat, KindMessages, `{"id":"c","model":"u","choices":[]}`},
		{"chat 缺 message", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"finish_reason":"stop"}]}`},
		{"chat message 非对象", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":"hi","finish_reason":"stop"}]}`},
		{"chat content 类型非法", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":42},"finish_reason":"stop"}]}`},
		{"chat finish_reason 非字符串", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":1}]}`},
		{"chat tool_calls 非数组", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":"x","tool_calls":"f"},"finish_reason":"stop"}]}`},
		{"chat 工具缺少 name", KindChat, KindMessages, `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`},
		{"messages content 非数组", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":"hi","stop_reason":"end_turn"}`},
		{"messages 块非对象", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":["hi"],"stop_reason":"end_turn"}`},
		{"messages tool_use 缺 name", KindMessages, KindChat, `{"id":"m","role":"assistant","model":"u","content":[{"type":"tool_use","id":"t1","input":{}}],"stop_reason":"tool_use"}`},
		{"responses output 非数组", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":{}}`},
		{"responses 输出项非对象", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":["hi"]}`},
		{"responses function_call 缺 name", KindResponses, KindChat, `{"id":"r","model":"u","status":"completed","output":[{"type":"function_call","call_id":"c1","arguments":"{}"}]}`},
		{"responses status 非字符串", KindResponses, KindChat, `{"id":"r","model":"u","status":1,"output":[]}`},
		{"gemini candidates 非数组", KindGemini, KindChat, `{"responseId":"g","candidates":{}}`},
		{"gemini 无 candidates 且无 blockReason", KindGemini, KindChat, `{"responseId":"g","modelVersion":"u"}`},
		{"gemini candidate content 非对象", KindGemini, KindChat, `{"responseId":"g","candidates":[{"content":"hi","finishReason":"STOP"}]}`},
		{"gemini parts 非数组", KindGemini, KindChat, `{"responseId":"g","candidates":[{"content":{"role":"model","parts":{}},"finishReason":"STOP"}]}`},
		{"gemini functionCall 缺 name", KindGemini, KindChat, `{"responseId":"g","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"args":{}}}]},"finishReason":"STOP"}]}`},
		{"gemini functionCall args 非对象", KindGemini, KindChat, `{"responseId":"g","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":"x"}}]},"finishReason":"STOP"}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestResponseErr(t, c.from, c.to, c.body)
			if ce.Code != ConversionCodeInvalidResponse {
				t.Fatalf("Code = %q（%s），想要 invalid_response", ce.Code, ce.Detail)
			}
		})
	}
	// 未知协议对 → invalid_response。
	if ce := cvTestResponseErr(t, Kind("openai"), KindChat, `{"choices":[]}`); ce.Code != ConversionCodeInvalidResponse {
		t.Fatalf("未知源协议: Code=%q", ce.Code)
	}
	if ce := cvTestResponseErr(t, KindChat, Kind("openai"), `{"choices":[]}`); ce.Code != ConversionCodeInvalidResponse {
		t.Fatalf("未知目标协议: Code=%q", ce.Code)
	}
}

func TestConvertResponseEmptyTextToolsOnly(t *testing.T) {
	// 只有工具调用、没有文本的响应：各目标协议不伪造文本，工具调用保留。
	cases := map[Kind]string{
		KindChat:      `{"id":"c","model":"u","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"a\":1}"}}]},"finish_reason":"tool_calls"}]}`,
		KindMessages:  `{"id":"m","role":"assistant","model":"u","content":[{"type":"tool_use","id":"call_1","name":"f","input":{"a":1}}],"stop_reason":"tool_use"}`,
		KindResponses: `{"id":"r","model":"u","status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"f","arguments":"{\"a\":1}"}]}`,
		KindGemini:    `{"responseId":"g","modelVersion":"u","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"call_1","name":"f","args":{"a":1}}}]},"finishReason":"STOP"}]}`,
	}
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			if from == to {
				continue
			}
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				v := cvTestRespView(t, to, func() []byte {
					out, err := ConvertResponse(from, to, []byte(cases[from]), "public-model")
					if err != nil {
						t.Fatal(err)
					}
					return out
				}())
				if v.Text != "" || len(v.Calls) != 1 || v.Calls[0] != `call_1|f|{"a":1}` || v.Finish != "tool_calls" {
					t.Fatalf("工具调用响应语义不对：%+v", v)
				}
			})
		}
	}
}
