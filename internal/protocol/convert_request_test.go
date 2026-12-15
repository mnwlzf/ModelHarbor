package protocol

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// ============================== 测试公共辅助 ==============================
//
// 所有辅助函数用 cvTest 前缀，避免与 T2 的测试辅助重名；测试只通过导出 API
// ConvertRequest / ConvertResponse 驱动，不依赖 T1 内部解码函数做断言。

func cvTestJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("输出不是合法 JSON 对象: %v\n%s", err, body)
	}
	return m
}

func cvTestObj(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s: 期望对象，得到 %T", what, v)
	}
	return m
}

func cvTestArr(t *testing.T, v any, what string) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("%s: 期望数组，得到 %T", what, v)
	}
	return l
}

func cvTestStrv(t *testing.T, v any, what string) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("%s: 期望字符串，得到 %T", what, v)
	}
	return s
}

func cvTestAt(t *testing.T, v any, path ...any) any {
	t.Helper()
	cur := v
	for i, p := range path {
		switch key := p.(type) {
		case string:
			m, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("路径第 %d 段 %q: 当前不是对象（%T）", i, key, cur)
			}
			nv, ok := m[key]
			if !ok {
				t.Fatalf("路径第 %d 段 %q: 键不存在（现有 %v）", i, key, cvTestKeys(m))
			}
			cur = nv
		case int:
			l, ok := cur.([]any)
			if !ok {
				t.Fatalf("路径第 %d 段 [%d]: 当前不是数组（%T）", i, key, cur)
			}
			if key < 0 || key >= len(l) {
				t.Fatalf("路径第 %d 段 [%d]: 下标越界（长度 %d）", i, key, len(l))
			}
			cur = l[key]
		default:
			t.Fatalf("不支持路径段类型 %T", p)
		}
	}
	return cur
}

func cvTestKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func cvTestHas(t *testing.T, m map[string]any, key, what string) {
	t.Helper()
	if _, ok := m[key]; !ok {
		t.Fatalf("%s: 缺少字段 %q（现有 %v）", what, key, cvTestKeys(m))
	}
}

func cvTestNo(t *testing.T, m map[string]any, key, what string) {
	t.Helper()
	if _, ok := m[key]; ok {
		t.Fatalf("%s: 不应出现字段 %q", what, key)
	}
}

// cvTestNum 断言 JSON 数字字面量（保留源字面量，不走 float64）。
func cvTestNum(t *testing.T, v any, want, what string) {
	t.Helper()
	n, ok := v.(json.Number)
	if !ok {
		t.Fatalf("%s: 期望数字，得到 %T", what, v)
	}
	if n.String() != want {
		t.Fatalf("%s = %s，想要 %s", what, n.String(), want)
	}
}

func cvTestStr(t *testing.T, v any, want, what string) {
	t.Helper()
	got, ok := v.(string)
	if !ok {
		t.Fatalf("%s: 期望字符串，得到 %T", what, v)
	}
	if got != want {
		t.Fatalf("%s = %q，想要 %q", what, got, want)
	}
}

func cvTestCanon(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("规范化 JSON 失败: %v", err)
	}
	return string(b)
}

// cvTestCanonJSONText 把 JSON 文本解析后重新编码（键序/空白无关的比较）。
func cvTestCanonJSONText(t *testing.T, s string) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("非法的 JSON 文本 %q: %v", s, err)
	}
	return cvTestCanon(t, v)
}

// cvTestContentText 提取 content（字符串或 parts 数组）里的文本；非文本 part 忽略。
func cvTestContentText(v any, textTypes ...string) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		out := ""
		for _, raw := range c {
			m, _ := raw.(map[string]any)
			typ, _ := m["type"].(string)
			for _, want := range textTypes {
				if typ == want {
					s, _ := m["text"].(string)
					out += s
				}
			}
		}
		return out
	}
	return ""
}

// cvTestConvertRequest 调用 ConvertRequest 并解析输出；失败直接 Fatal。
func cvTestConvertRequest(t *testing.T, from, to Kind, body, upstreamModel string) map[string]any {
	t.Helper()
	out, err := ConvertRequest(from, to, []byte(body), upstreamModel)
	if err != nil {
		t.Fatalf("ConvertRequest(%s→%s) 失败: %v\nbody=%s", from, to, err, body)
	}
	return cvTestJSON(t, out)
}

// cvTestRequestErr 调用 ConvertRequest 并断言返回 *ConversionError，校验方向与 Media 一致性。
func cvTestRequestErr(t *testing.T, from, to Kind, body string) *ConversionError {
	t.Helper()
	out, err := ConvertRequest(from, to, []byte(body), "up-model")
	if err == nil {
		t.Fatalf("ConvertRequest(%s→%s) 意外成功，想要拒绝；输出=%s", from, to, out)
	}
	ce, ok := AsConversionError(err)
	if !ok {
		t.Fatalf("错误不是 *ConversionError：%T %v", err, err)
	}
	if ce.From != from || ce.To != to {
		t.Fatalf("ConversionError 方向 = %s→%s，想要 %s→%s", ce.From, ce.To, from, to)
	}
	if ce.Code == "" {
		t.Fatalf("ConversionError.Code 为空")
	}
	if ce.Media != (ce.Code == ConversionCodeMediaUnsupported) {
		t.Fatalf("Media=%v 与 Code=%q 不一致（Media 仅在 media_unsupported 时为 true）", ce.Media, ce.Code)
	}
	return ce
}

// cvTestConvertResponse 调用 ConvertResponse 并解析输出；失败直接 Fatal。
func cvTestConvertResponse(t *testing.T, from, to Kind, body, publicModel string) map[string]any {
	t.Helper()
	out, err := ConvertResponse(from, to, []byte(body), publicModel)
	if err != nil {
		t.Fatalf("ConvertResponse(%s→%s) 失败: %v\nbody=%s", from, to, err, body)
	}
	return cvTestJSON(t, out)
}

// cvTestResponseErr 调用 ConvertResponse 并断言返回 *ConversionError。
func cvTestResponseErr(t *testing.T, from, to Kind, body string) *ConversionError {
	t.Helper()
	out, err := ConvertResponse(from, to, []byte(body), "public-model")
	if err == nil {
		t.Fatalf("ConvertResponse(%s→%s) 意外成功，想要拒绝；输出=%s", from, to, out)
	}
	ce, ok := AsConversionError(err)
	if !ok {
		t.Fatalf("错误不是 *ConversionError：%T %v", err, err)
	}
	if ce.From != from || ce.To != to {
		t.Fatalf("ConversionError 方向 = %s→%s，想要 %s→%s", ce.From, ce.To, from, to)
	}
	if ce.Code == "" {
		t.Fatalf("ConversionError.Code 为空")
	}
	if ce.Media != (ce.Code == ConversionCodeMediaUnsupported) {
		t.Fatalf("Media=%v 与 Code=%q 不一致", ce.Media, ce.Code)
	}
	return ce
}

// ----------------------------- 请求语义视图（独立于生产解码器） -----------------------------

type cvTestReqSnapshot struct {
	System  string
	Texts   []string
	Calls   []string
	Results []string
	Tools   []string
	Choice  string
	Max     string
	Temp    string
	TopP    string
	Stop    []string
}

func cvTestNumText(v any) string {
	n, ok := v.(json.Number)
	if !ok {
		return ""
	}
	return n.String()
}

func cvTestToolView(name, desc string, params any) string {
	return name + "|" + desc + "|" + cvTestCanonNoFatal(params)
}

func cvTestCanonNoFatal(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func cvTestChatChoice(v any) string {
	switch tc := v.(type) {
	case string:
		return tc
	case map[string]any:
		if typ, _ := tc["type"].(string); typ == "function" {
			fn, _ := tc["function"].(map[string]any)
			name, _ := fn["name"].(string)
			return "function:" + name
		}
	}
	return ""
}

func cvTestMessagesChoice(v any) string {
	m, _ := v.(map[string]any)
	typ, _ := m["type"].(string)
	switch typ {
	case "auto", "none":
		return typ
	case "any":
		return "required"
	case "tool":
		name, _ := m["name"].(string)
		return "function:" + name
	}
	return ""
}

func cvTestResponsesChoice(v any) string {
	switch tc := v.(type) {
	case string:
		return tc
	case map[string]any:
		if typ, _ := tc["type"].(string); typ == "function" {
			name, _ := tc["name"].(string)
			return "function:" + name
		}
	}
	return ""
}

func cvTestGeminiChoice(v any) string {
	cfg, _ := v.(map[string]any)
	fc, _ := cfg["functionCallingConfig"].(map[string]any)
	if fc == nil {
		return ""
	}
	mode, _ := fc["mode"].(string)
	names, _ := fc["allowedFunctionNames"].([]any)
	switch mode {
	case "AUTO":
		return "auto"
	case "NONE":
		return "none"
	case "ANY":
		switch len(names) {
		case 0:
			return "required"
		case 1:
			s, _ := names[0].(string)
			return "function:" + s
		}
	}
	return ""
}

// cvTestReqView 从各协议的请求 JSON 里提取"语义等价"的特徵，用于跨方向往返对比。
func cvTestReqView(t *testing.T, kind Kind, body []byte) cvTestReqSnapshot {
	t.Helper()
	m := cvTestJSON(t, body)
	v := cvTestReqSnapshot{}
	switch kind {
	case KindChat:
		for _, raw := range cvTestArr(t, m["messages"], "chat.messages") {
			msg := cvTestObj(t, raw, "chat message")
			role := cvTestStrv(t, msg["role"], "chat role")
			text := cvTestContentText(msg["content"], "text")
			switch role {
			case "system", "developer":
				if v.System != "" {
					v.System += "\n"
				}
				v.System += text
			case "user", "assistant":
				if text != "" {
					v.Texts = append(v.Texts, text)
				}
				if calls, ok := msg["tool_calls"].([]any); ok {
					for _, craw := range calls {
						c := cvTestObj(t, craw, "tool_call")
						fn := cvTestObj(t, c["function"], "tool_call.function")
						id := cvTestStrv(t, c["id"], "tool_call.id")
						name := cvTestStrv(t, fn["name"], "tool_call.function.name")
						args := cvTestStrv(t, fn["arguments"], "tool_call.function.arguments")
						v.Calls = append(v.Calls, id+"|"+name+"|"+cvTestCanonJSONText(t, args))
					}
				}
			case "tool":
				id := cvTestStrv(t, msg["tool_call_id"], "tool_call_id")
				v.Results = append(v.Results, id+"="+text)
			}
		}
		if raw, ok := m["tools"].([]any); ok {
			for _, traw := range raw {
				tm := cvTestObj(t, traw, "tool")
				fn := cvTestObj(t, tm["function"], "tool.function")
				name, _ := fn["name"].(string)
				desc, _ := fn["description"].(string)
				v.Tools = append(v.Tools, cvTestToolView(name, desc, fn["parameters"]))
			}
		}
		v.Choice = cvTestChatChoice(m["tool_choice"])
		v.Max = cvTestNumText(m["max_completion_tokens"])
		if v.Max == "" {
			v.Max = cvTestNumText(m["max_tokens"])
		}
		v.Temp = cvTestNumText(m["temperature"])
		v.TopP = cvTestNumText(m["top_p"])
		switch s := m["stop"].(type) {
		case string:
			v.Stop = append(v.Stop, s)
		case []any:
			for _, x := range s {
				if str, ok := x.(string); ok {
					v.Stop = append(v.Stop, str)
				}
			}
		}
	case KindMessages:
		switch sys := m["system"].(type) {
		case string:
			v.System = sys
		case []any:
			var parts []string
			for _, raw := range sys {
				parts = append(parts, cvTestContentText(raw, "text"))
			}
			v.System = cvJoinNonEmpty(parts)
		}
		for _, raw := range cvTestArr(t, m["messages"], "messages.messages") {
			msg := cvTestObj(t, raw, "messages message")
			content := msg["content"]
			if s, ok := content.(string); ok {
				if s != "" {
					v.Texts = append(v.Texts, s)
				}
				continue
			}
			for _, braw := range cvTestArr(t, content, "messages content") {
				b := cvTestObj(t, braw, "messages block")
				typ := cvTestStrv(t, b["type"], "messages block type")
				switch typ {
				case "text":
					if s, _ := b["text"].(string); s != "" {
						v.Texts = append(v.Texts, s)
					}
				case "tool_use":
					id := cvTestStrv(t, b["id"], "tool_use.id")
					name := cvTestStrv(t, b["name"], "tool_use.name")
					v.Calls = append(v.Calls, id+"|"+name+"|"+cvTestCanon(t, b["input"]))
				case "tool_result":
					id := cvTestStrv(t, b["tool_use_id"], "tool_result.tool_use_id")
					v.Results = append(v.Results, id+"="+cvTestContentText(b["content"], "text"))
				}
			}
		}
		if raw, ok := m["tools"].([]any); ok {
			for _, traw := range raw {
				tm := cvTestObj(t, traw, "messages tool")
				name, _ := tm["name"].(string)
				desc, _ := tm["description"].(string)
				v.Tools = append(v.Tools, cvTestToolView(name, desc, tm["input_schema"]))
			}
		}
		v.Choice = cvTestMessagesChoice(m["tool_choice"])
		v.Max = cvTestNumText(m["max_tokens"])
		v.Temp = cvTestNumText(m["temperature"])
		v.TopP = cvTestNumText(m["top_p"])
		if arr, ok := m["stop_sequences"].([]any); ok {
			for _, x := range arr {
				if str, ok := x.(string); ok {
					v.Stop = append(v.Stop, str)
				}
			}
		}
	case KindResponses:
		if s, ok := m["instructions"].(string); ok && s != "" {
			v.System = s
		}
		switch input := m["input"].(type) {
		case string:
			v.Texts = append(v.Texts, input)
		case []any:
			for _, iraw := range input {
				item := cvTestObj(t, iraw, "input item")
				typ, _ := item["type"].(string)
				switch typ {
				case "", "message":
					role, _ := item["role"].(string)
					text := cvTestContentText(item["content"], "input_text", "output_text", "text")
					if role == "system" || role == "developer" {
						if v.System != "" {
							v.System += "\n"
						}
						v.System += text
					} else if text != "" {
						v.Texts = append(v.Texts, text)
					}
				case "function_call":
					id := cvTestStrv(t, item["call_id"], "function_call.call_id")
					name := cvTestStrv(t, item["name"], "function_call.name")
					args := cvTestStrv(t, item["arguments"], "function_call.arguments")
					v.Calls = append(v.Calls, id+"|"+name+"|"+cvTestCanonJSONText(t, args))
				case "function_call_output":
					id := cvTestStrv(t, item["call_id"], "function_call_output.call_id")
					out, _ := item["output"].(string)
					v.Results = append(v.Results, id+"="+out)
				}
			}
		}
		if raw, ok := m["tools"].([]any); ok {
			for _, traw := range raw {
				tm := cvTestObj(t, traw, "responses tool")
				name, _ := tm["name"].(string)
				desc, _ := tm["description"].(string)
				v.Tools = append(v.Tools, cvTestToolView(name, desc, tm["parameters"]))
			}
		}
		v.Choice = cvTestResponsesChoice(m["tool_choice"])
		v.Max = cvTestNumText(m["max_output_tokens"])
		v.Temp = cvTestNumText(m["temperature"])
		v.TopP = cvTestNumText(m["top_p"])
	case KindGemini:
		if si, ok := m["systemInstruction"].(map[string]any); ok {
			var parts []string
			if arr, ok := si["parts"].([]any); ok {
				for _, raw := range arr {
					p := cvTestObj(t, raw, "system part")
					if s, _ := p["text"].(string); s != "" {
						parts = append(parts, s)
					}
				}
			}
			v.System = cvJoinNonEmpty(parts)
		}
		for _, craw := range cvTestArr(t, m["contents"], "contents") {
			c := cvTestObj(t, craw, "content")
			for _, praw := range cvTestArr(t, c["parts"], "content.parts") {
				p := cvTestObj(t, praw, "part")
				if s, ok := p["text"].(string); ok {
					if s != "" {
						v.Texts = append(v.Texts, s)
					}
				}
				if fc, ok := p["functionCall"].(map[string]any); ok {
					id, _ := fc["id"].(string)
					name, _ := fc["name"].(string)
					v.Calls = append(v.Calls, id+"|"+name+"|"+cvTestCanon(t, fc["args"]))
				}
				if fr, ok := p["functionResponse"].(map[string]any); ok {
					id, _ := fr["id"].(string)
					// 结果文本：Gemini 用对象承载，按规范化 JSON 对比。
					if resp, exists := fr["response"]; exists && resp != nil {
						v.Results = append(v.Results, id+"="+cvTestCanon(t, resp))
					} else {
						v.Results = append(v.Results, id+"={}")
					}
				}
			}
		}
		if raw, ok := m["tools"].([]any); ok {
			for _, traw := range raw {
				tm := cvTestObj(t, traw, "gemini tool")
				decls, _ := tm["functionDeclarations"].([]any)
				for _, draw := range decls {
					d := cvTestObj(t, draw, "function declaration")
					name, _ := d["name"].(string)
					desc, _ := d["description"].(string)
					v.Tools = append(v.Tools, cvTestToolView(name, desc, d["parameters"]))
				}
			}
		}
		v.Choice = cvTestGeminiChoice(m["toolConfig"])
		if gc, ok := m["generationConfig"].(map[string]any); ok {
			v.Max = cvTestNumText(gc["maxOutputTokens"])
			v.Temp = cvTestNumText(gc["temperature"])
			v.TopP = cvTestNumText(gc["topP"])
			if arr, ok := gc["stopSequences"].([]any); ok {
				for _, x := range arr {
					if str, ok := x.(string); ok {
						v.Stop = append(v.Stop, str)
					}
				}
			}
		}
	}
	return v
}

func cvTestAssertReqViewsEqual(t *testing.T, what string, got, want cvTestReqSnapshot) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: 请求语义不一致\n got: %+v\nwant: %+v", what, got, want)
	}
}

// cvTestCanonicalRequests 是四种协议的同一段工具闭环请求（供 12 方向矩阵与往返测试复用）。
// 语义：system "You are helpful."；user "weather?"；assistant "checking" + call_42/weather
// {"city":"Shanghai"}；tool 结果 {"temp":20}；user "thanks"；工具 weather（description + params）；
// tool_choice=指定函数 weather；max=64、temperature=0.5、top_p=0.9。
var cvTestCanonicalRequests = map[Kind]string{
	KindChat: `{
		"model":"public-model",
		"messages":[
			{"role":"system","content":"You are helpful."},
			{"role":"user","content":"weather?"},
			{"role":"assistant","content":"checking","tool_calls":[{"id":"call_42","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Shanghai\"}"}}]},
			{"role":"tool","tool_call_id":"call_42","content":"{\"temp\":20}"},
			{"role":"user","content":"thanks"}
		],
		"tools":[{"type":"function","function":{"name":"weather","description":"get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}],
		"tool_choice":{"type":"function","function":{"name":"weather"}},
		"max_tokens":64,"temperature":0.5,"top_p":0.9
	}`,
	KindMessages: `{
		"model":"public-model","max_tokens":64,"temperature":0.5,"top_p":0.9,
		"system":"You are helpful.",
		"messages":[
			{"role":"user","content":"weather?"},
			{"role":"assistant","content":[{"type":"text","text":"checking"},{"type":"tool_use","id":"call_42","name":"weather","input":{"city":"Shanghai"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_42","content":"{\"temp\":20}"}]},
			{"role":"user","content":"thanks"}
		],
		"tools":[{"name":"weather","description":"get weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}],
		"tool_choice":{"type":"tool","name":"weather"}
	}`,
	KindResponses: `{
		"model":"public-model","max_output_tokens":64,"temperature":0.5,"top_p":0.9,
		"instructions":"You are helpful.",
		"input":[
			{"role":"user","content":"weather?"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"checking"}]},
			{"type":"function_call","call_id":"call_42","name":"weather","arguments":"{\"city\":\"Shanghai\"}"},
			{"type":"function_call_output","call_id":"call_42","output":"{\"temp\":20}"},
			{"role":"user","content":[{"type":"input_text","text":"thanks"}]}
		],
		"tools":[{"type":"function","name":"weather","description":"get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}],
		"tool_choice":{"type":"function","name":"weather"},
		"store":false
	}`,
	KindGemini: `{
		"systemInstruction":{"parts":[{"text":"You are helpful."}]},
		"contents":[
			{"role":"user","parts":[{"text":"weather?"}]},
			{"role":"model","parts":[{"text":"checking"},{"functionCall":{"id":"call_42","name":"weather","args":{"city":"Shanghai"}}}]},
			{"role":"user","parts":[{"functionResponse":{"id":"call_42","name":"weather","response":{"temp":20}}}]},
			{"role":"user","parts":[{"text":"thanks"}]}
		],
		"generationConfig":{"maxOutputTokens":64,"temperature":0.5,"topP":0.9},
		"tools":[{"functionDeclarations":[{"name":"weather","description":"get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}]}],
		"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["weather"]}}
	}`,
}

var cvTestKinds = []Kind{KindChat, KindMessages, KindResponses, KindGemini}

// ============================== 基础契约 ==============================

func TestConvertSupportedConversionMatrix(t *testing.T) {
	// FR-PROTO-013：四个协议两两之间（含 12 个跨协议方向与 from==to）全部受支持。
	cross := 0
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			if !SupportedConversion(from, to) {
				t.Errorf("SupportedConversion(%s, %s) = false，想要 true", from, to)
			}
			if from != to {
				cross++
			}
		}
	}
	if cross != 12 {
		t.Fatalf("跨协议方向数 = %d，想要 12", cross)
	}
	for _, bad := range []Kind{"", "openai", "anthropic"} {
		for _, good := range cvTestKinds {
			if SupportedConversion(bad, good) || SupportedConversion(good, bad) {
				t.Errorf("未知协议 %q 不应受支持", bad)
			}
		}
	}
}

func TestConvertRequestSameProtocolBytesPreserved(t *testing.T) {
	// FR-PROTO-010 / DEC-001 D2：from==to 不重编码，只改顶层 model，未知字段与空白字节保留。
	cases := []struct {
		name string
		kind Kind
		body string
		want string
	}{
		{
			name: "chat 保留未知字段与空白",
			kind: KindChat,
			body: "{\n  \"model\" : \"public\",\n  \"x_vendor\": {\"keep\": [1, 2.50, \"a\\\"b\"]},\n  \"messages\": [{\"role\":\"user\",\"content\":\"hi\",\"x_msg\":true}],\n  \"stream\": false\n}",
			want: "{\n  \"model\" : \"up-stream\",\n  \"x_vendor\": {\"keep\": [1, 2.50, \"a\\\"b\"]},\n  \"messages\": [{\"role\":\"user\",\"content\":\"hi\",\"x_msg\":true}],\n  \"stream\": false\n}",
		},
		{
			name: "messages 保留未知字段",
			kind: KindMessages,
			body: `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"x_vendor":1}`,
			want: `{"model":"up-stream","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"x_vendor":1}`,
		},
		{
			name: "responses 保留未知字段",
			kind: KindResponses,
			body: `{"model":"public","input":"hi","store":true,"x_vendor":{"a":1}}`,
			want: `{"model":"up-stream","input":"hi","store":true,"x_vendor":{"a":1}}`,
		},
		{
			name: "gemini 无 model 字段：原样返回",
			kind: KindGemini,
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"x_vendor":1}`,
			want: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"x_vendor":1}`,
		},
		{
			name: "model 缺失时保持原样",
			kind: KindChat,
			body: `{"messages":[{"role":"user","content":"hi"}],"x_vendor":1}`,
			want: `{"messages":[{"role":"user","content":"hi"}],"x_vendor":1}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			orig := []byte(c.body)
			backup := append([]byte(nil), orig...)
			out, err := ConvertRequest(c.kind, c.kind, orig, "up-stream")
			if err != nil {
				t.Fatalf("from==to 不应失败: %v", err)
			}
			if string(out) != c.want {
				t.Fatalf("输出字节被改写：\n got: %s\nwant: %s", out, c.want)
			}
			if !bytes.Equal(orig, backup) {
				t.Fatalf("ConvertRequest 修改了调用方传入的原体")
			}
		})
	}
	if got, err := ConvertRequest(KindChat, KindChat, []byte(`{"model":"pub"}`), ""); err != nil || string(got) != `{"model":"pub"}` {
		t.Fatalf("空 upstreamModel 不应改写：%s %v", got, err)
	}
	// 非法请求体仍按 invalid_request 拒绝。
	if ce := cvTestRequestErr(t, KindChat, KindChat, `not-json`); ce.Code != ConversionCodeInvalidRequest {
		t.Fatalf("code = %q", ce.Code)
	}
}

func TestConvertRequestAllDirectionsPreserveSemantics(t *testing.T) {
	// FR-PROTO-013/015：12 个跨协议方向 + 4 个同协议方向，同一段工具闭环请求语义保持一致。
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				srcBody := []byte(cvTestCanonicalRequests[from])
				want := cvTestReqView(t, from, srcBody)
				out, err := ConvertRequest(from, to, srcBody, "up-model")
				if err != nil {
					t.Fatalf("转换失败: %v", err)
				}
				got := cvTestReqView(t, to, out)
				cvTestAssertReqViewsEqual(t, string(from)+"→"+string(to), got, want)
				// 模型名写回：除 gemini（模型名在路径）外，目标体 model 必须是 upstreamModel。
				if to != KindGemini {
					m := cvTestJSON(t, out)
					cvTestStr(t, m["model"], "up-model", "目标 model")
				}
				// 源请求体不被修改（FR-PROTO-010）。
				if !bytes.Equal(srcBody, []byte(cvTestCanonicalRequests[from])) {
					t.Fatal("转换修改了源请求体")
				}
			})
		}
	}
}

// ============================== 白名单拒绝（FR-PROTO-014） ==============================

func TestConvertRequestWhitelistRejections(t *testing.T) {
	type tc struct {
		name     string
		from     Kind
		to       Kind
		body     string
		wantCode string
	}
	chatBase := func(extra string) string {
		return `{"model":"m","messages":[{"role":"user","content":"hi"}]` + extra + `}`
	}
	msgsBase := func(extra string) string {
		return `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}]` + extra + `}`
	}
	respBase := func(extra string) string {
		return `{"model":"m","input":"hi"` + extra + `}`
	}
	gemBase := func(extra string) string {
		return `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]` + extra + `}`
	}
	cases := []tc{
		// --- chat ---
		{"chat response_format 结构化输出", KindChat, KindMessages, chatBase(`,"response_format":{"type":"json_object"}`), ConversionCodeUnsupportedSemantics},
		{"chat json_schema 结构化输出", KindChat, KindResponses, chatBase(`,"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":{}}}`), ConversionCodeUnsupportedSemantics},
		{"chat parallel_tool_calls", KindChat, KindMessages, chatBase(`,"parallel_tool_calls":true`), ConversionCodeUnsupportedSemantics},
		{"chat reasoning_effort", KindChat, KindMessages, chatBase(`,"reasoning_effort":"high"`), ConversionCodeUnsupportedSemantics},
		{"chat n", KindChat, KindMessages, chatBase(`,"n":2`), ConversionCodeUnsupportedSemantics},
		{"chat presence_penalty", KindChat, KindMessages, chatBase(`,"presence_penalty":0.5`), ConversionCodeUnsupportedSemantics},
		{"chat frequency_penalty", KindChat, KindResponses, chatBase(`,"frequency_penalty":0.5`), ConversionCodeUnsupportedSemantics},
		{"chat logit_bias", KindChat, KindGemini, chatBase(`,"logit_bias":{"1":2}`), ConversionCodeUnsupportedSemantics},
		{"chat seed", KindChat, KindGemini, chatBase(`,"seed":7`), ConversionCodeUnsupportedSemantics},
		{"chat user", KindChat, KindMessages, chatBase(`,"user":"u1"`), ConversionCodeUnsupportedSemantics},
		{"chat 未知顶层字段", KindChat, KindMessages, chatBase(`,"x_vendor":1`), ConversionCodeUnsupportedSemantics},
		{"chat 服务端工具 web_search", KindChat, KindMessages, chatBase(`,"tools":[{"type":"web_search_preview"}]`), ConversionCodeUnsupportedSemantics},
		{"chat 工具声明 cache_control", KindChat, KindMessages, chatBase(`,"tools":[{"type":"function","function":{"name":"f","parameters":{}},"cache_control":{"type":"ephemeral"}}]`), ConversionCodeUnsupportedSemantics},
		{"chat 工具 function 内未知字段", KindChat, KindMessages, chatBase(`,"tools":[{"type":"function","function":{"name":"f","x_extra":1}}]`), ConversionCodeUnsupportedSemantics},
		{"chat 消息字段 cache_control", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":"hi","cache_control":{"type":"ephemeral"}}]}`, ConversionCodeUnsupportedSemantics},
		{"chat content 块 cache_control", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`, ConversionCodeUnsupportedSemantics},
		{"chat tool_choice allowed_tools", KindChat, KindMessages, chatBase(`,"tool_choice":{"type":"allowed_tools","allowed_tools":{"mode":"auto"}}`), ConversionCodeUnsupportedSemantics},
		{"chat tool_choice 多余字段", KindChat, KindMessages, chatBase(`,"tool_choice":{"type":"function","function":{"name":"f"},"strict":true}`), ConversionCodeUnsupportedSemantics},
		{"chat legacy functions", KindChat, KindMessages, chatBase(`,"functions":[{"name":"f"}]`), ConversionCodeUnsupportedSemantics},
		{"chat legacy function_call", KindChat, KindMessages, `{"model":"m","messages":[{"role":"assistant","content":null,"function_call":{"name":"f","arguments":"{}"}}]}`, ConversionCodeUnsupportedSemantics},
		{"chat role=function", KindChat, KindMessages, `{"model":"m","messages":[{"role":"function","content":"x"}]}`, ConversionCodeUnsupportedSemantics},
		{"chat assistant refusal 请求字段", KindChat, KindMessages, `{"model":"m","messages":[{"role":"assistant","content":"x","refusal":"no"}]}`, ConversionCodeUnsupportedSemantics},
		{"chat image_url detail", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD","detail":"high"}}]}]}`, ConversionCodeUnsupportedSemantics},
		{"chat 外链图片", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x.test/a.png"}}]}]}`, ConversionCodeMediaUnsupported},
		{"chat 非 base64 data URL", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png,QUJD"}}]}]}`, ConversionCodeMediaUnsupported},
		{"chat 音频输入", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}]}]}`, ConversionCodeMediaUnsupported},
		{"chat 文件输入", KindChat, KindResponses, `{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"f1"}}]}]}`, ConversionCodeMediaUnsupported},
		{"chat system 消息带图片", KindChat, KindMessages, `{"model":"m","messages":[{"role":"system","content":[{"type":"text","text":"s"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}]},{"role":"user","content":"hi"}]}`, ConversionCodeMediaUnsupported},
		{"chat 未知 content part", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"mystery","x":1}]}]}`, ConversionCodeUnsupportedSemantics},
		{"chat 工具参数非法 JSON", KindChat, KindMessages, `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{not json"}}]}]}`, ConversionCodeToolArgumentsInvalid},
		{"chat 非 function 工具调用", KindChat, KindMessages, `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"custom","function":{"name":"f","arguments":"{}"}}]}]}`, ConversionCodeUnsupportedSemantics},

		// --- messages ---
		{"messages thinking 请求参数", KindMessages, KindChat, msgsBase(`,"thinking":{"type":"enabled","budget_tokens":1024}`), ConversionCodeUnsupportedSemantics},
		{"messages top_k", KindMessages, KindChat, msgsBase(`,"top_k":40`), ConversionCodeUnsupportedSemantics},
		{"messages metadata", KindMessages, KindChat, msgsBase(`,"metadata":{"user_id":"u"}`), ConversionCodeUnsupportedSemantics},
		{"messages service_tier", KindMessages, KindChat, msgsBase(`,"service_tier":"auto"`), ConversionCodeUnsupportedSemantics},
		{"messages 未知顶层字段", KindMessages, KindChat, msgsBase(`,"x_vendor":1`), ConversionCodeUnsupportedSemantics},
		{"messages system cache_control", KindMessages, KindChat, `{"model":"m","max_tokens":8,"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"hi"}]}`, ConversionCodeUnsupportedSemantics},
		{"messages 消息 cache_control", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`, ConversionCodeUnsupportedSemantics},
		{"messages 工具 cache_control", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}]}`, ConversionCodeUnsupportedSemantics},
		{"messages 服务端工具 web_search", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`, ConversionCodeUnsupportedSemantics},
		{"messages tool_choice disable_parallel_tool_use", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"auto","disable_parallel_tool_use":true}}`, ConversionCodeUnsupportedSemantics},
		{"messages tool_choice 未知类型", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"sometimes"}}`, ConversionCodeUnsupportedSemantics},
		{"messages tool_result is_error", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"boom","is_error":true}]}]}`, ConversionCodeUnsupportedSemantics},
		{"messages document 块", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"QUJD"}}]}]}`, ConversionCodeMediaUnsupported},
		{"messages 外链图片", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x.test/a.png"}}]}]}`, ConversionCodeMediaUnsupported},
		{"messages 未知 image source", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","file_id":"f1"}}]}]}`, ConversionCodeMediaUnsupported},
		{"messages server_tool_use 历史块", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"s1","name":"web_search","input":{}}]}]}`, ConversionCodeUnsupportedSemantics},
		{"messages 未知内容块", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"mystery"}]}]}`, ConversionCodeUnsupportedSemantics},
		{"messages tool_use 非法 input", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":"not-an-object"}]}]}`, ConversionCodeToolArgumentsInvalid},
		{"messages 签名思考", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"step","signature":"sig"}]}]}`, ConversionCodeReasoningUnsupported},
		{"messages redacted_thinking", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"opaque"}]}]}`, ConversionCodeReasoningUnsupported},

		// --- responses ---
		{"responses store=true", KindResponses, KindChat, respBase(`,"store":true`), ConversionCodeUnsupportedSemantics},
		{"responses previous_response_id", KindResponses, KindChat, respBase(`,"previous_response_id":"resp_1"`), ConversionCodeUnsupportedSemantics},
		{"responses conversation", KindResponses, KindChat, respBase(`,"conversation":"conv_1"`), ConversionCodeUnsupportedSemantics},
		{"responses parallel_tool_calls", KindResponses, KindChat, respBase(`,"parallel_tool_calls":true`), ConversionCodeUnsupportedSemantics},
		{"responses text.format 结构化输出", KindResponses, KindChat, respBase(`,"text":{"format":{"type":"json_schema","name":"x","schema":{}}}`), ConversionCodeUnsupportedSemantics},
		{"responses reasoning 配置", KindResponses, KindChat, respBase(`,"reasoning":{"effort":"high"}`), ConversionCodeUnsupportedSemantics},
		{"responses 未知顶层字段", KindResponses, KindChat, respBase(`,"x_vendor":1`), ConversionCodeUnsupportedSemantics},
		{"responses input item_reference", KindResponses, KindChat, `{"model":"m","input":[{"type":"item_reference","id":"msg_1"}]}`, ConversionCodeUnsupportedSemantics},
		{"responses input web_search_call", KindResponses, KindChat, `{"model":"m","input":[{"type":"web_search_call","id":"ws1","status":"completed"}]}`, ConversionCodeUnsupportedSemantics},
		{"responses 服务端工具声明", KindResponses, KindChat, respBase(`,"tools":[{"type":"web_search_preview"}]`), ConversionCodeUnsupportedSemantics},
		{"responses 工具声明未知字段", KindResponses, KindChat, respBase(`,"tools":[{"type":"function","name":"f","x_extra":1}]`), ConversionCodeUnsupportedSemantics},
		{"responses tool_choice allowed_tools", KindResponses, KindChat, respBase(`,"tool_choice":{"type":"allowed_tools","mode":"auto"}`), ConversionCodeUnsupportedSemantics},
		{"responses input reasoning encrypted_content", KindResponses, KindChat, `{"model":"m","input":[{"type":"reasoning","encrypted_content":"cipher","summary":[]},{"role":"user","content":"hi"}]}`, ConversionCodeReasoningUnsupported},
		{"responses input reasoning 原始 content", KindResponses, KindChat, `{"model":"m","input":[{"type":"reasoning","content":[{"type":"reasoning_text","text":"raw"}],"summary":[]},{"role":"user","content":"hi"}]}`, ConversionCodeReasoningUnsupported},
		{"responses input input_file", KindResponses, KindChat, `{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_id":"f1"}]}]}`, ConversionCodeMediaUnsupported},
		{"responses input 外链图片", KindResponses, KindChat, `{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://x.test/a.png"}]}]}`, ConversionCodeMediaUnsupported},
		{"responses input_image detail", KindResponses, KindChat, `{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,QUJD","detail":"high"}]}]}`, ConversionCodeUnsupportedSemantics},
		{"responses 未知 input item", KindResponses, KindChat, `{"model":"m","input":[{"type":"mystery","x":1}]}`, ConversionCodeUnsupportedSemantics},
		{"responses system 消息带图片", KindResponses, KindChat, `{"model":"m","input":[{"role":"system","content":[{"type":"input_image","image_url":"data:image/png;base64,QUJD"}]}]}`, ConversionCodeMediaUnsupported},

		// --- gemini ---
		{"gemini generationConfig.responseSchema", KindGemini, KindChat, gemBase(`,"generationConfig":{"responseSchema":{"type":"object"},"responseMimeType":"application/json"}`), ConversionCodeUnsupportedSemantics},
		{"gemini generationConfig.topK", KindGemini, KindChat, gemBase(`,"generationConfig":{"topK":40}`), ConversionCodeUnsupportedSemantics},
		{"gemini generationConfig.thinkingConfig", KindGemini, KindChat, gemBase(`,"generationConfig":{"thinkingConfig":{"thinkingBudget":1024}}`), ConversionCodeUnsupportedSemantics},
		{"gemini generationConfig.candidateCount", KindGemini, KindChat, gemBase(`,"generationConfig":{"candidateCount":2}`), ConversionCodeUnsupportedSemantics},
		{"gemini 服务端工具 googleSearch", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"googleSearch":{}}]}`, ConversionCodeUnsupportedSemantics},
		{"gemini 工具额外字段", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f"}],"cache_control":{}}]}`, ConversionCodeUnsupportedSemantics},
		{"gemini 声明额外字段", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","x_extra":1}]}]}`, ConversionCodeUnsupportedSemantics},
		{"gemini toolConfig VALIDATED", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}}}`, ConversionCodeUnsupportedSemantics},
		{"gemini toolConfig ANY 多函数", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f","g"]}}}`, ConversionCodeUnsupportedSemantics},
		{"gemini toolConfig 未知键", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"toolConfig":{"retrievalConfig":{}}}`, ConversionCodeUnsupportedSemantics},
		{"gemini 未知顶层字段", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"model":"m"}`, ConversionCodeUnsupportedSemantics},
		{"gemini fileData", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"what"},{"fileData":{"mimeType":"application/pdf","fileUri":"gs://b/x.pdf"}}]}]}`, ConversionCodeMediaUnsupported},
		{"gemini thought=true", KindGemini, KindChat, `{"contents":[{"role":"model","parts":[{"text":"a","thought":true}]}]}`, ConversionCodeReasoningUnsupported},
		{"gemini thoughtSignature", KindGemini, KindChat, `{"contents":[{"role":"model","parts":[{"text":"a","thoughtSignature":"c2ln"}]}]}`, ConversionCodeReasoningUnsupported},
		{"gemini part 混合 payload", KindGemini, KindChat, `{"contents":[{"role":"model","parts":[{"text":"a","functionCall":{"name":"f","args":{}}}]}]}`, ConversionCodeInvalidRequest},
		{"gemini 未知 part 字段", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi","executableCode":{"language":"python","code":"1"}}]}]}`, ConversionCodeUnsupportedSemantics},
		{"gemini system 图片", KindGemini, KindChat, `{"systemInstruction":{"parts":[{"inlineData":{"mimeType":"image/png","data":"QUJD"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, ConversionCodeMediaUnsupported},
		{"gemini system thought", KindGemini, KindChat, `{"systemInstruction":{"parts":[{"text":"s","thought":true}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, ConversionCodeReasoningUnsupported},
		{"gemini stream 载体类型非法", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"stream":"yes"}`, ConversionCodeInvalidRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestRequestErr(t, c.from, c.to, c.body)
			if ce.Code != c.wantCode {
				t.Fatalf("Code = %q，想要 %q（Detail=%q）", ce.Code, c.wantCode, ce.Detail)
			}
			if c.wantCode == ConversionCodeMediaUnsupported && !ce.Media {
				t.Fatalf("media_unsupported 必须 Media=true")
			}
			// 同一源体转到其它目标也必须以同一 Code 拒绝（源解码与目标无关）。
			for _, target := range cvTestKinds {
				if target == c.from {
					continue
				}
				other := cvTestRequestErr(t, c.from, target, c.body)
				if other.Code != c.wantCode {
					t.Fatalf("目标 %s 的 Code = %q，想要 %q", target, other.Code, c.wantCode)
				}
			}
		})
	}
}

func TestConvertRequestNullUnknownFieldsIgnored(t *testing.T) {
	// plan-m3 §2.2 "非空且不在允许集合内"：null 没有语义，允许忽略。
	cases := []struct {
		from Kind
		to   Kind
		body string
	}{
		{KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":"hi"}],"response_format":null,"parallel_tool_calls":null,"reasoning_effort":null}`},
		{KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"thinking":null,"top_k":null}`},
		{KindResponses, KindChat, `{"model":"m","input":"hi","store":null,"previous_response_id":null,"parallel_tool_calls":null}`},
		{KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi","thought":false}]}],"generationConfig":{"topK":null}}`},
	}
	for _, c := range cases {
		if _, err := ConvertRequest(c.from, c.to, []byte(c.body), "up"); err != nil {
			t.Errorf("%s→%s 的 null 未知字段被误拒: %v", c.from, c.to, err)
		}
	}
	// 空对象 cache_control 是"非空字段"（有值），必须拒绝。
	if ce := cvTestRequestErr(t, KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"cache_control":{}}`); ce.Code != ConversionCodeUnsupportedSemantics {
		t.Fatalf("cache_control:{} 应拒绝，得到 %q", ce.Code)
	}
}

// ============================== 目标表达不了 → 拒绝 ==============================

func TestConvertRequestUnrepresentableTargetRejections(t *testing.T) {
	// stop → responses：Responses 没有 stop 参数，不能静默丢弃。
	for _, c := range []struct {
		from Kind
		body string
	}{
		{KindChat, `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop":["END"]}`},
		{KindMessages, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"stop_sequences":["END"]}`},
		{KindGemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"stopSequences":["END"]}}`},
	} {
		ce := cvTestRequestErr(t, c.from, KindResponses, c.body)
		if ce.Code != ConversionCodeUnsupportedSemantics {
			t.Fatalf("%s→responses stop: Code=%q，想要 unsupported_semantics", c.from, ce.Code)
		}
	}
	// strict 工具 schema 只有 chat / responses 能表达：→ messages / gemini 拒绝。
	strictBodies := map[Kind]string{
		KindChat:      `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","strict":true,"parameters":{"type":"object"}}}]}`,
		KindResponses: `{"model":"m","input":"hi","tools":[{"type":"function","name":"f","strict":true,"parameters":{"type":"object"}}]}`,
	}
	for from, body := range strictBodies {
		for _, to := range []Kind{KindMessages, KindGemini} {
			ce := cvTestRequestErr(t, from, to, body)
			if ce.Code != ConversionCodeUnsupportedSemantics {
				t.Fatalf("%s→%s strict 工具: Code=%q，想要 unsupported_semantics", from, to, ce.Code)
			}
		}
		// chat ↔ responses 可表达 strict。
		to := KindResponses
		if from == KindResponses {
			to = KindChat
		}
		out := cvTestConvertRequest(t, from, to, body, "up")
		found := false
		for _, traw := range out["tools"].([]any) {
			tm := traw.(map[string]any)
			fn, _ := tm["function"].(map[string]any)
			if fn == nil {
				fn = tm
			}
			if st, ok := fn["strict"].(bool); ok && st {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s→%s strict=true 未保留：%v", from, to, out["tools"])
		}
	}
	// 明文思考 → gemini：Gemini 不承载明文 reasoning，拒绝为 reasoning_unsupported。
	for _, c := range []struct {
		from Kind
		body string
	}{
		{KindChat, `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"a","reasoning_content":"why"}]}`},
		{KindMessages, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"why"},{"type":"text","text":"a"}]}]}`},
		{KindResponses, `{"model":"m","input":[{"role":"user","content":"hi"},{"type":"reasoning","summary":[{"type":"summary_text","text":"why"}]},{"role":"assistant","content":"a"}]}`},
	} {
		ce := cvTestRequestErr(t, c.from, KindGemini, c.body)
		if ce.Code != ConversionCodeReasoningUnsupported {
			t.Fatalf("%s→gemini 明文思考: Code=%q，想要 reasoning_unsupported", c.from, ce.Code)
		}
	}
	// 工具结果缺函数名且目标为 gemini：无法构造 functionResponse。
	ce := cvTestRequestErr(t, KindChat, KindGemini, `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"tool","tool_call_id":"call_9","content":"{}"}]}`)
	if ce.Code != ConversionCodeInvalidRequest {
		t.Fatalf("无匹配调用的工具结果 → gemini: Code=%q，想要 invalid_request", ce.Code)
	}
}

// ============================== tool_choice 映射 ==============================

func TestConvertRequestToolChoiceMatrix(t *testing.T) {
	// FR-PROTO-015：auto / none / required / 指定函数 四种语义在 4×4 方向保持一致。
	choiceBodies := map[string]map[Kind]string{
		"auto": {
			KindChat:      `"auto"`,
			KindMessages:  `{"type":"auto"}`,
			KindResponses: `"auto"`,
			KindGemini:    `{"functionCallingConfig":{"mode":"AUTO"}}`,
		},
		"none": {
			KindChat:      `"none"`,
			KindMessages:  `{"type":"none"}`,
			KindResponses: `"none"`,
			KindGemini:    `{"functionCallingConfig":{"mode":"NONE"}}`,
		},
		"required": {
			KindChat:      `"required"`,
			KindMessages:  `{"type":"any"}`,
			KindResponses: `"required"`,
			KindGemini:    `{"functionCallingConfig":{"mode":"ANY"}}`,
		},
		"function:f": {
			KindChat:      `{"type":"function","function":{"name":"f"}}`,
			KindMessages:  `{"type":"tool","name":"f"}`,
			KindResponses: `{"type":"function","name":"f"}`,
			KindGemini:    `{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f"]}}`,
		},
	}
	base := map[Kind]func(choice string) string{
		KindChat: func(c string) string {
			return `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}],"tool_choice":` + c + `}`
		},
		KindMessages: func(c string) string {
			return `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":{"type":"object"}}],"tool_choice":` + c + `}`
		},
		KindResponses: func(c string) string {
			return `{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":"object"}}],"tool_choice":` + c + `}`
		},
		KindGemini: func(c string) string {
			return `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}]}],"toolConfig":` + c + `}`
		},
	}
	for want, per := range choiceBodies {
		for _, from := range cvTestKinds {
			for _, to := range cvTestKinds {
				t.Run(want+"-"+string(from)+"-"+string(to), func(t *testing.T) {
					body := base[from](per[from])
					out := cvTestConvertRequest(t, from, to, body, "up")
					got := cvTestReqView(t, to, []byte(cvTestCanon(t, out))).Choice
					if got != want {
						t.Fatalf("tool_choice 语义 = %q，想要 %q（输出 %s）", got, want, cvTestCanon(t, out))
					}
				})
			}
		}
	}
	// messages 指定函数但缺 name → invalid_request。
	ce := cvTestRequestErr(t, KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"tool"}}`)
	if ce.Code != ConversionCodeInvalidRequest {
		t.Fatalf("messages tool_choice 缺 name: Code=%q", ce.Code)
	}
}

// ============================== 图片（data URL） ==============================

const cvTestDataURL = "data:image/png;base64,QUJD"

func TestConvertRequestImagesAllDirections(t *testing.T) {
	// FR-PROTO-021/022：内联 data-URL 图片在 4 协议间互转；12 方向全部成功。
	imageBodies := map[Kind]string{
		KindChat:      `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"` + cvTestDataURL + `"}}]}]}`,
		KindMessages:  `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"QUJD"}}]}]}`,
		KindResponses: `{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"what is this"},{"type":"input_image","image_url":"` + cvTestDataURL + `"}]}]}`,
		KindGemini:    `{"contents":[{"role":"user","parts":[{"text":"what is this"},{"inlineData":{"mimeType":"image/png","data":"QUJD"}}]}]}`,
	}
	for _, from := range cvTestKinds {
		for _, to := range cvTestKinds {
			if from == to {
				continue
			}
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				out := cvTestConvertRequest(t, from, to, imageBodies[from], "up")
				switch to {
				case KindChat:
					parts := cvTestArr(t, cvTestAt(t, out, "messages", 0, "content"), "chat content")
					if len(parts) != 2 {
						t.Fatalf("chat parts = %d，想要 2：%s", len(parts), cvTestCanon(t, out))
					}
					cvTestStr(t, cvTestAt(t, parts[0], "text"), "what is this", "text part")
					cvTestStr(t, cvTestAt(t, parts[1], "type"), "image_url", "image part type")
					cvTestStr(t, cvTestAt(t, parts[1], "image_url", "url"), cvTestDataURL, "image url")
				case KindMessages:
					blocks := cvTestArr(t, cvTestAt(t, out, "messages", 0, "content"), "messages content")
					if len(blocks) != 2 {
						t.Fatalf("messages blocks = %d，想要 2：%s", len(blocks), cvTestCanon(t, out))
					}
					cvTestStr(t, cvTestAt(t, blocks[1], "type"), "image", "image block type")
					cvTestStr(t, cvTestAt(t, blocks[1], "source", "type"), "base64", "source type")
					cvTestStr(t, cvTestAt(t, blocks[1], "source", "media_type"), "image/png", "media_type")
					cvTestStr(t, cvTestAt(t, blocks[1], "source", "data"), "QUJD", "data")
				case KindResponses:
					content := cvTestArr(t, cvTestAt(t, out, "input", 0, "content"), "responses content")
					if len(content) != 2 {
						t.Fatalf("responses parts = %d，想要 2：%s", len(content), cvTestCanon(t, out))
					}
					cvTestStr(t, cvTestAt(t, content[0], "type"), "input_text", "text part type")
					cvTestStr(t, cvTestAt(t, content[1], "type"), "input_image", "image part type")
					cvTestStr(t, cvTestAt(t, content[1], "image_url"), cvTestDataURL, "image_url")
				case KindGemini:
					parts := cvTestArr(t, cvTestAt(t, out, "contents", 0, "parts"), "gemini parts")
					if len(parts) != 2 {
						t.Fatalf("gemini parts = %d，想要 2：%s", len(parts), cvTestCanon(t, out))
					}
					cvTestStr(t, cvTestAt(t, parts[0], "text"), "what is this", "text part")
					cvTestStr(t, cvTestAt(t, parts[1], "inlineData", "mimeType"), "image/png", "mimeType")
					cvTestStr(t, cvTestAt(t, parts[1], "inlineData", "data"), "QUJD", "data")
				}
			})
		}
	}
	// 只含图片、不含文本的轮次仍保留图片位置。
	out := cvTestConvertRequest(t, KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"`+cvTestDataURL+`"}}]}]}`, "up")
	blocks := cvTestArr(t, cvTestAt(t, out, "messages", 0, "content"), "image-only blocks")
	if len(blocks) != 1 || cvTestAt(t, blocks[0], "type") != "image" {
		t.Fatalf("image-only 轮次丢失：%s", cvTestCanon(t, out))
	}
	// 非 data URL 一律 media_unsupported（Media=true）。
	for _, c := range []struct {
		from Kind
		body string
	}{
		{KindChat, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x.test/a.png"}}]}]}`},
		{KindMessages, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x.test/a.png"}}]}]}`},
		{KindResponses, `{"model":"m","input":[{"type":"input_image","image_url":"https://x.test/a.png"}]}`},
		{KindGemini, `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/png","fileUri":"https://x.test/a.png"}}]}]}`},
	} {
		ce := cvTestRequestErr(t, c.from, func() Kind {
			if c.from == KindChat {
				return KindMessages
			}
			return KindChat
		}(), c.body)
		if ce.Code != ConversionCodeMediaUnsupported || !ce.Media {
			t.Fatalf("%s 外链图片: Code=%q Media=%v", c.from, ce.Code, ce.Media)
		}
	}
}

// ============================== 明文思考 ==============================

func TestConvertRequestPlainReasoningDirections(t *testing.T) {
	// FR-PROTO-016：明文思考只在 chat / messages / responses 之间受限转换；→ gemini 拒绝。
	bodies := map[Kind]string{
		KindChat:      `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"a","reasoning_content":"why"}]}`,
		KindMessages:  `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"why"},{"type":"text","text":"a"}]}]}`,
		KindResponses: `{"model":"m","input":[{"role":"user","content":"hi"},{"type":"reasoning","summary":[{"type":"summary_text","text":"why"}]},{"role":"assistant","content":"a"}]}`,
	}
	check := map[Kind]func(t *testing.T, out map[string]any){
		KindChat: func(t *testing.T, out map[string]any) {
			cvTestStr(t, cvTestAt(t, out, "messages", 1, "reasoning_content"), "why", "chat reasoning_content")
		},
		KindMessages: func(t *testing.T, out map[string]any) {
			blocks := cvTestArr(t, cvTestAt(t, out, "messages", 1, "content"), "assistant blocks")
			if cvTestAt(t, blocks[0], "type") != "thinking" || cvTestAt(t, blocks[0], "thinking") != "why" {
				t.Fatalf("messages 明文 thinking 块不对：%s", cvTestCanon(t, out))
			}
			if _, has := blocks[0].(map[string]any)["signature"]; has {
				t.Fatalf("不应伪造签名：%s", cvTestCanon(t, out))
			}
		},
		KindResponses: func(t *testing.T, out map[string]any) {
			items := cvTestArr(t, out["input"], "input")
			if cvTestAt(t, items[1], "type") != "reasoning" {
				t.Fatalf("responses 缺少 reasoning 项：%s", cvTestCanon(t, out))
			}
			cvTestStr(t, cvTestAt(t, items[1], "summary", 0, "text"), "why", "reasoning summary")
			cvTestStr(t, cvTestAt(t, items[1], "summary", 0, "type"), "summary_text", "summary type")
		},
	}
	for from, body := range bodies {
		for to, verify := range check {
			if from == to {
				continue
			}
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				out := cvTestConvertRequest(t, from, to, body, "up")
				verify(t, out)
			})
		}
		ce := cvTestRequestErr(t, from, KindGemini, body)
		if ce.Code != ConversionCodeReasoningUnsupported {
			t.Fatalf("%s→gemini 明文思考: Code=%q", from, ce.Code)
		}
	}
}

// ============================== 空轮次 / 调用 ID ==============================

func TestConvertRequestEmptyAssistantTurnPreserved(t *testing.T) {
	// plan-m3 §2.2：空的 assistant 消息保留为占位文本，不丢轮次。
	bodies := map[Kind]string{
		KindChat:      `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":""},{"role":"user","content":"again"}]}`,
		KindMessages:  `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[]},{"role":"user","content":"again"}]}`,
		KindResponses: `{"model":"m","input":[{"role":"user","content":"hi"},{"role":"assistant","content":""},{"role":"user","content":"again"}]}`,
		KindGemini:    `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[]},{"role":"user","parts":[{"text":"again"}]}]}`,
	}
	assistantText := map[Kind]func(t *testing.T, out map[string]any) string{
		KindChat: func(t *testing.T, out map[string]any) string {
			for _, raw := range cvTestArr(t, out["messages"], "messages") {
				m := raw.(map[string]any)
				if m["role"] == "assistant" {
					return cvTestContentText(m["content"], "text")
				}
			}
			t.Fatalf("chat 输出缺少 assistant 轮次：%s", cvTestCanon(t, out))
			return ""
		},
		KindMessages: func(t *testing.T, out map[string]any) string {
			for _, raw := range cvTestArr(t, out["messages"], "messages") {
				m := raw.(map[string]any)
				if m["role"] != "assistant" {
					continue
				}
				text := ""
				for _, braw := range cvTestArr(t, m["content"], "assistant content") {
					b := braw.(map[string]any)
					if b["type"] == "text" {
						s, _ := b["text"].(string)
						text += s
					}
				}
				return text
			}
			t.Fatalf("messages 输出缺少 assistant 轮次：%s", cvTestCanon(t, out))
			return ""
		},
		KindResponses: func(t *testing.T, out map[string]any) string {
			for _, iraw := range cvTestArr(t, out["input"], "input") {
				item := iraw.(map[string]any)
				typ, _ := item["type"].(string)
				if (typ == "" || typ == "message") && item["role"] == "assistant" {
					return cvTestContentText(item["content"], "output_text", "input_text", "text")
				}
			}
			t.Fatalf("responses 输出缺少 assistant 轮次：%s", cvTestCanon(t, out))
			return ""
		},
		KindGemini: func(t *testing.T, out map[string]any) string {
			for _, craw := range cvTestArr(t, out["contents"], "contents") {
				c := craw.(map[string]any)
				if c["role"] != "model" {
					continue
				}
				text := ""
				for _, praw := range cvTestArr(t, c["parts"], "parts") {
					if p, ok := praw.(map[string]any); ok {
						if s, ok := p["text"].(string); ok {
							text += s
						}
					}
				}
				return text
			}
			t.Fatalf("gemini 输出缺少 model 轮次：%s", cvTestCanon(t, out))
			return ""
		},
	}
	for from, body := range bodies {
		for _, to := range cvTestKinds {
			if from == to {
				continue
			}
			t.Run(string(from)+"-"+string(to), func(t *testing.T) {
				out := cvTestConvertRequest(t, from, to, body, "up")
				got := assistantText[to](t, out)
				if got != " " {
					t.Fatalf("空 assistant 轮次占位文本 = %q，想要单空格占位；输出 %s", got, cvTestCanon(t, out))
				}
			})
		}
	}
}

func TestConvertRequestMissingCallIDsStable(t *testing.T) {
	// plan-m3 §2.2：缺少调用 ID 时按协议生成稳定 ID，并在结果处引用。
	t.Run("gemini 按名配对生成稳定 ID", func(t *testing.T) {
		body := `{
			"contents":[
				{"role":"user","parts":[{"text":"compare"}]},
				{"role":"model","parts":[
					{"functionCall":{"name":"weather","args":{"city":"A"}}},
					{"functionCall":{"name":"weather","args":{"city":"B"}}}
				]},
				{"role":"user","parts":[
					{"functionResponse":{"name":"weather","response":{"temp":1}}},
					{"functionResponse":{"name":"weather","response":{"temp":2}}}
				]}
			]
		}`
		out := cvTestConvertRequest(t, KindGemini, KindChat, body, "up")
		view := cvTestReqView(t, KindChat, []byte(cvTestCanon(t, out)))
		wantCalls := []string{`call_1|weather|{"city":"A"}`, `call_2|weather|{"city":"B"}`}
		if !reflect.DeepEqual(view.Calls, wantCalls) {
			t.Fatalf("Calls = %v，想要 %v", view.Calls, wantCalls)
		}
		wantResults := []string{`call_1={"temp":1}`, `call_2={"temp":2}`}
		if !reflect.DeepEqual(view.Results, wantResults) {
			t.Fatalf("Results = %v，想要 %v", view.Results, wantResults)
		}
		// 稳定：重复转换输出一致。
		out2 := cvTestConvertRequest(t, KindGemini, KindChat, body, "up")
		if cvTestCanon(t, out) != cvTestCanon(t, out2) {
			t.Fatal("相同输入生成不一致的 ID")
		}
	})
	t.Run("gemini 显式 id 消耗队列槽位", func(t *testing.T) {
		body := `{"contents":[
			{"role":"model","parts":[
				{"functionCall":{"name":"weather","args":{"city":"A"}}},
				{"functionCall":{"name":"weather","args":{"city":"B"}}}
			]},
			{"role":"user","parts":[
				{"functionResponse":{"id":"call_1","name":"weather","response":{"temp":1}}},
				{"functionResponse":{"name":"weather","response":{"temp":2}}}
			]}
		]}`
		out := cvTestConvertRequest(t, KindGemini, KindChat, body, "up")
		view := cvTestReqView(t, KindChat, []byte(cvTestCanon(t, out)))
		wantResults := []string{`call_1={"temp":1}`, `call_2={"temp":2}`}
		if !reflect.DeepEqual(view.Results, wantResults) {
			t.Fatalf("Results = %v，想要 %v", view.Results, wantResults)
		}
	})
	t.Run("gemini 无匹配调用的 functionResponse 拒绝", func(t *testing.T) {
		ce := cvTestRequestErr(t, KindGemini, KindChat, `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"weather","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"name":"weather","response":{}}},{"functionResponse":{"name":"weather","response":{}}}]}]}`)
		if ce.Code != ConversionCodeInvalidRequest {
			t.Fatalf("Code = %q，想要 invalid_request", ce.Code)
		}
	})
	t.Run("chat 缺 tool_call_id 按 FIFO 配对", func(t *testing.T) {
		body := `{"model":"m","messages":[
			{"role":"assistant","content":null,"tool_calls":[{"type":"function","function":{"name":"weather","arguments":"{\"city\":\"A\"}"}}]},
			{"role":"tool","content":"{\"temp\":1}"}
		]}`
		out := cvTestConvertRequest(t, KindChat, KindMessages, body, "up")
		view := cvTestReqView(t, KindMessages, []byte(cvTestCanon(t, out)))
		if len(view.Calls) != 1 || !strings.HasPrefix(view.Calls[0], "call_1|weather|") {
			t.Fatalf("Calls = %v", view.Calls)
		}
		if len(view.Results) != 1 || view.Results[0] != `call_1={"temp":1}` {
			t.Fatalf("Results = %v", view.Results)
		}
	})
	t.Run("messages 缺 tool_use_id 时配对最早调用", func(t *testing.T) {
		body := `{"model":"m","max_tokens":8,"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"call_a","name":"f","input":{"x":1}}]},
			{"role":"user","content":[{"type":"tool_result","content":"ok"}]}
		]}`
		out := cvTestConvertRequest(t, KindMessages, KindChat, body, "up")
		view := cvTestReqView(t, KindChat, []byte(cvTestCanon(t, out)))
		if len(view.Results) != 1 || view.Results[0] != "call_a=ok" {
			t.Fatalf("Results = %v", view.Results)
		}
	})
	t.Run("responses 缺 call_id 时生成并在结果处引用", func(t *testing.T) {
		body := `{"model":"m","input":[
			{"type":"function_call","name":"f","arguments":"{\"x\":1}"},
			{"type":"function_call_output","output":"done"}
		]}`
		out := cvTestConvertRequest(t, KindResponses, KindMessages, body, "up")
		view := cvTestReqView(t, KindMessages, []byte(cvTestCanon(t, out)))
		if len(view.Calls) != 1 || !strings.HasPrefix(view.Calls[0], "call_1|f|") {
			t.Fatalf("Calls = %v", view.Calls)
		}
		if len(view.Results) != 1 || view.Results[0] != "call_1=done" {
			t.Fatalf("Results = %v", view.Results)
		}
	})
	t.Run("显式 ID 与生成 ID 不冲突", func(t *testing.T) {
		body := `{"contents":[
			{"role":"model","parts":[{"functionCall":{"id":"call_1","name":"a","args":{}}},{"functionCall":{"name":"b","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"a","response":{}}},{"functionResponse":{"name":"b","response":{}}}]}
		]}`
		out := cvTestConvertRequest(t, KindGemini, KindChat, body, "up")
		view := cvTestReqView(t, KindChat, []byte(cvTestCanon(t, out)))
		if len(view.Calls) != 2 || !strings.HasPrefix(view.Calls[0], "call_1|a|") {
			t.Fatalf("Calls = %v", view.Calls)
		}
		if !strings.HasPrefix(view.Calls[1], "call_2|b|") {
			t.Fatalf("生成 ID 与显式 ID 冲突：%v", view.Calls)
		}
	})
}

// ============================== 参数映射 / stream / 精度 ==============================

func TestConvertRequestStopSequences(t *testing.T) {
	// chat / messages / gemini 的 stop 互转；responses 目标拒绝（见上）。
	chatBody := `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop":"END"}`
	out := cvTestConvertRequest(t, KindChat, KindMessages, chatBody, "up")
	if got := out["stop_sequences"].([]any); len(got) != 1 || got[0] != "END" {
		t.Fatalf("chat→messages stop_sequences = %v", out["stop_sequences"])
	}
	out = cvTestConvertRequest(t, KindChat, KindGemini, chatBody, "up")
	if got := cvTestAt(t, out, "generationConfig", "stopSequences").([]any); len(got) != 1 || got[0] != "END" {
		t.Fatalf("chat→gemini stopSequences = %v", cvTestAt(t, out, "generationConfig", "stopSequences"))
	}
	msgsBody := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"stop_sequences":["A","B"]}`
	out = cvTestConvertRequest(t, KindMessages, KindChat, msgsBody, "up")
	if got := out["stop"].([]any); len(got) != 2 || got[0] != "A" || got[1] != "B" {
		t.Fatalf("messages→chat stop = %v", out["stop"])
	}
	gemBody := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"stopSequences":["Z"]}}`
	out = cvTestConvertRequest(t, KindGemini, KindChat, gemBody, "up")
	if got := out["stop"].([]any); len(got) != 1 || got[0] != "Z" {
		t.Fatalf("gemini→chat stop = %v", out["stop"])
	}
}

func TestConvertRequestGenerationParams(t *testing.T) {
	// max_tokens / temperature / top_p 的跨协议字段名与缺省行为。
	out := cvTestConvertRequest(t, KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, "up")
	cvTestNum(t, out["max_tokens"], "4096", "messages 缺省 max_tokens") // messages 必填，用默认输出上限
	if _, has := out["temperature"]; has {
		t.Fatal("未给 temperature 不应写入")
	}
	// messages 缺省 max_tokens → 目标 responses 不伪造 4096。
	if m, err := ConvertRequest(KindMessages, KindResponses, []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`), "up"); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(m), "max_output_tokens") {
		t.Fatalf("源未给 max_tokens 不应写 max_output_tokens：%s", m)
	}
	// chat max_completion_tokens 优先于 max_tokens。
	out = cvTestConvertRequest(t, KindChat, KindResponses, `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":10,"max_completion_tokens":77}`, "up")
	cvTestNum(t, out["max_output_tokens"], "77", "chat max_completion_tokens 优先")
	// messages → chat 用 max_tokens。
	out = cvTestConvertRequest(t, KindMessages, KindChat, `{"model":"m","max_tokens":12,"messages":[{"role":"user","content":"hi"}],"temperature":0.25,"top_p":0.75}`, "up")
	cvTestNum(t, out["max_tokens"], "12", "messages→chat max_tokens")
	cvTestNum(t, out["temperature"], "0.25", "temperature")
	cvTestNum(t, out["top_p"], "0.75", "top_p")
	// gemini generationConfig 映射。
	out = cvTestConvertRequest(t, KindGemini, KindMessages, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":33,"temperature":0.1,"topP":0.8,"stopSequences":["X"]}}`, "up")
	cvTestNum(t, out["max_tokens"], "33", "gemini maxOutputTokens")
	cvTestNum(t, out["temperature"], "0.1", "gemini temperature")
	cvTestNum(t, out["top_p"], "0.8", "gemini topP")
	// 非法类型拒绝。
	for _, bad := range []string{
		`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":0}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":-5}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":"10"}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":"hot"}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"}],"top_p":[]}`,
	} {
		if ce := cvTestRequestErr(t, KindChat, KindMessages, bad); ce.Code != ConversionCodeInvalidRequest {
			t.Fatalf("非法参数 %s: Code=%q，想要 invalid_request", bad, ce.Code)
		}
	}
}

func TestConvertRequestGeminiStreamCarrier(t *testing.T) {
	// Gemini 请求体没有 stream（流式在路径）；转换路径由网关注入可选 stream 载体。
	base := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]`
	for _, to := range []Kind{KindChat, KindMessages, KindResponses} {
		out := cvTestConvertRequest(t, KindGemini, to, base+`,"stream":true}`, "up")
		if b, ok := out["stream"].(bool); !ok || !b {
			t.Fatalf("gemini(stream=true)→%s: stream 未透传：%s", to, cvTestCanon(t, out))
		}
		out = cvTestConvertRequest(t, KindGemini, to, base+`}`, "up")
		if b, ok := out["stream"].(bool); !ok || b {
			t.Fatalf("gemini(无 stream)→%s: 应写 stream=false：%s", to, cvTestCanon(t, out))
		}
	}
	// 目标是 gemini 时绝不写 stream 字段（路径决定）。
	out := cvTestConvertRequest(t, KindChat, KindGemini, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "up")
	cvTestNo(t, out, "stream", "gemini 目标体")
	cvTestNo(t, out, "model", "gemini 目标体")
	// stream 载体类型非法 → invalid_request。
	if ce := cvTestRequestErr(t, KindGemini, KindChat, base+`,"stream":"yes"}`); ce.Code != ConversionCodeInvalidRequest {
		t.Fatalf("Code = %q", ce.Code)
	}
}

func TestConvertRequestStreamOptions(t *testing.T) {
	// plan-m3 §2.2 白名单允许 chat stream_options（唯一已知字段 include_usage）；跨协议不写入目标体。
	out := cvTestConvertRequest(t, KindChat, KindMessages, `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`, "up")
	if b, _ := out["stream"].(bool); !b {
		t.Fatalf("stream 未保留：%s", cvTestCanon(t, out))
	}
	cvTestNo(t, out, "stream_options", "messages 目标体")
	// 未知子字段 / 类型错误拒绝。
	if ce := cvTestRequestErr(t, KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream_options":{"continuous_usage_stats":true}}`); ce.Code != ConversionCodeUnsupportedSemantics {
		t.Fatalf("stream_options 未知子字段: Code=%q", ce.Code)
	}
	if ce := cvTestRequestErr(t, KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream_options":{"include_usage":"yes"}}`); ce.Code != ConversionCodeInvalidRequest {
		t.Fatalf("include_usage 类型: Code=%q", ce.Code)
	}
}

func TestConvertRequestJSONPrecision(t *testing.T) {
	// temperature / 工具参数数字保留字面量，不经过 float64 改写。
	const precise = "0.1234567890123456789"
	body := `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"n\":12345678901234567890}"}}]}],"temperature":` + precise + `}`
	out, err := ConvertRequest(KindChat, KindMessages, []byte(body), "up")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(precise)) {
		t.Fatalf("temperature 字面量被改写：%s", out)
	}
	if !bytes.Contains(out, []byte("12345678901234567890")) {
		t.Fatalf("工具参数大整数被改写：%s", out)
	}
	// 转回 chat 后 arguments 仍是原数字字面量。
	back, err := ConvertRequest(KindMessages, KindChat, out, "up")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(back, []byte("12345678901234567890")) {
		t.Fatalf("回写后工具参数大整数丢失：%s", back)
	}
}

func TestConvertRequestInvalidInputs(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		to   Kind
		body string
	}{
		{"非 JSON", KindChat, KindMessages, `not-json`},
		{"JSON 数组", KindChat, KindMessages, `[{"role":"user","content":"hi"}]`},
		{"空体", KindChat, KindMessages, ``},
		{"尾部垃圾", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":"hi"}]} trailing`},
		{"chat 空 messages", KindChat, KindMessages, `{"model":"m","messages":[]}`},
		{"chat messages 非数组", KindChat, KindMessages, `{"model":"m","messages":"hi"}`},
		{"chat 仅 system", KindChat, KindMessages, `{"model":"m","messages":[{"role":"system","content":"s"}]}`},
		{"chat 未知 role", KindChat, KindMessages, `{"model":"m","messages":[{"role":"narrator","content":"hi"}]}`},
		{"chat 缺 role", KindChat, KindMessages, `{"model":"m","messages":[{"content":"hi"}]}`},
		{"chat 非 function 工具声明", KindChat, KindMessages, `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f"}]}`},
		{"messages 缺 content", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user"}]}`},
		{"messages 非法 role", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"system","content":"s"}]}`},
		{"messages 空 messages", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[]}`},
		{"messages stop_sequences 标量", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"stop_sequences":"END"}`},
		{"messages 缺 tool_use.input", KindMessages, KindChat, `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f"}]}]}`},
		{"responses 缺 input", KindResponses, KindChat, `{"model":"m"}`},
		{"responses input 空数组", KindResponses, KindChat, `{"model":"m","input":[]}`},
		{"responses 缺 instructions 类型", KindResponses, KindChat, `{"model":"m","instructions":1,"input":"hi"}`},
		{"responses store 非布尔", KindResponses, KindChat, `{"model":"m","input":"hi","store":"false"}`},
		{"responses 推理悬挂", KindResponses, KindChat, `{"model":"m","input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"why"}]}]}`},
		{"responses 推理后接 user", KindResponses, KindChat, `{"model":"m","input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"why"}]},{"role":"user","content":"hi"}]}`},
		{"responses 缺 tools type", KindResponses, KindChat, `{"model":"m","input":"hi","tools":[{"name":"f"}]}`},
		{"responses 未知 role", KindResponses, KindChat, `{"model":"m","input":[{"role":"narrator","content":"hi"}]}`},
		{"gemini 空 contents", KindGemini, KindChat, `{"contents":[]}`},
		{"gemini 未知 role", KindGemini, KindChat, `{"contents":[{"role":"tool","parts":[{"text":"hi"}]}]}`},
		{"gemini 缺 functionCall.name", KindGemini, KindChat, `{"contents":[{"role":"model","parts":[{"functionCall":{"args":{}}}]}]}`},
		{"gemini functionCall.args 非对象", KindGemini, KindChat, `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":"x"}}]}]}`},
		{"gemini 空 part", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{}]}]}`},
		{"gemini 空工具对象", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{}]}`},
		{"gemini functionResponse 无 name", KindGemini, KindChat, `{"contents":[{"role":"user","parts":[{"functionResponse":{"response":{}}}]}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ce := cvTestRequestErr(t, c.from, c.to, c.body)
			if ce.Code != ConversionCodeInvalidRequest {
				t.Fatalf("Code = %q（%s），想要 invalid_request", ce.Code, ce.Detail)
			}
		})
	}
	// 未知协议对 → invalid_request。
	if ce := cvTestRequestErr(t, Kind("openai"), KindChat, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`); ce.Code != ConversionCodeInvalidRequest {
		t.Fatalf("未知源协议: Code=%q", ce.Code)
	}
	if ce := cvTestRequestErr(t, KindChat, Kind("openai"), `{"model":"m","messages":[{"role":"user","content":"hi"}]}`); ce.Code != ConversionCodeInvalidRequest {
		t.Fatalf("未知目标协议: Code=%q", ce.Code)
	}
}

func TestConvertRequestToolResultSemantics(t *testing.T) {
	// 工具结果文本是纯文本/JSON 字符串时的映射；messages tool_result 的 is_error=false 允许。
	msgs := `{"model":"m","max_tokens":8,"messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","content":[{"type":"tool_use","id":"call_7","name":"lookup","input":{"q":"x"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_7","content":[{"type":"text","text":"plain result"}],"is_error":false}]}
	]}`
	out := cvTestConvertRequest(t, KindMessages, KindChat, msgs, "up")
	view := cvTestReqView(t, KindChat, []byte(cvTestCanon(t, out)))
	if !reflect.DeepEqual(view.Results, []string{"call_7=plain result"}) {
		t.Fatalf("Results = %v", view.Results)
	}
	// 工具结果转 Gemini：纯文本包成 {"result": ...}。
	out = cvTestConvertRequest(t, KindMessages, KindGemini, msgs, "up")
	found := false
	for _, craw := range cvTestArr(t, out["contents"], "contents") {
		c := craw.(map[string]any)
		for _, praw := range cvTestArr(t, c["parts"], "parts") {
			p := praw.(map[string]any)
			if fr, ok := p["functionResponse"].(map[string]any); ok {
				cvTestStr(t, cvTestAt(t, fr, "name"), "lookup", "functionResponse.name")
				cvTestStr(t, cvTestAt(t, fr, "id"), "call_7", "functionResponse.id")
				resp := cvTestObj(t, fr["response"], "functionResponse.response")
				cvTestStr(t, resp["result"], "plain result", "functionResponse.response.result")
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("缺少 functionResponse：%s", cvTestCanon(t, out))
	}
	// 工具结果的 JSON 对象文本在 Gemini 侧按对象承载。
	msgsJSON := `{"model":"m","max_tokens":8,"messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","content":[{"type":"tool_use","id":"call_8","name":"lookup","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_8","content":"{\"temp\":20}"}]}
	]}`
	out = cvTestConvertRequest(t, KindMessages, KindGemini, msgsJSON, "up")
	found = false
	for _, craw := range cvTestArr(t, out["contents"], "contents") {
		c := craw.(map[string]any)
		for _, praw := range cvTestArr(t, c["parts"], "parts") {
			p := praw.(map[string]any)
			if fr, ok := p["functionResponse"].(map[string]any); ok {
				cvTestNum(t, cvTestAt(t, fr, "response", "temp"), "20", "response.temp")
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("缺少 functionResponse：%s", cvTestCanon(t, out))
	}
	// chat tool 消息带 name 时，转 Gemini 使用该函数名。
	out = cvTestConvertRequest(t, KindChat, KindGemini, `{"model":"m","messages":[{"role":"tool","tool_call_id":"call_3","name":"lookup","content":"done"}]}`, "up")
	if !strings.Contains(cvTestCanon(t, out), `"name":"lookup"`) {
		t.Fatalf("chat tool.name 未用于 functionResponse：%s", cvTestCanon(t, out))
	}
}

func TestConvertRequestToolCallOnlyAssistantHasNoPlaceholderText(t *testing.T) {
	// 只含工具调用的 assistant 轮次不是"空轮次"：目标 messages/gemini 不补占位文本。
	chat := `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"ok"}]}`
	out := cvTestConvertRequest(t, KindChat, KindMessages, chat, "up")
	blocks := cvTestArr(t, cvTestAt(t, out, "messages", 1, "content"), "assistant blocks")
	if len(blocks) != 1 || cvTestAt(t, blocks[0], "type") != "tool_use" {
		t.Fatalf("messages assistant 轮次不应补占位文本：%s", cvTestCanon(t, out))
	}
	out = cvTestConvertRequest(t, KindChat, KindGemini, chat, "up")
	parts := cvTestArr(t, cvTestAt(t, out, "contents", 1, "parts"), "model parts")
	if len(parts) != 1 || parts[0].(map[string]any)["functionCall"] == nil {
		t.Fatalf("gemini model 轮次不应补占位文本：%s", cvTestCanon(t, out))
	}
	// 真正空的 assistant 轮次仍补单空格占位。
	empty := `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":""},{"role":"user","content":"again"}]}`
	out = cvTestConvertRequest(t, KindChat, KindMessages, empty, "up")
	blocks = cvTestArr(t, cvTestAt(t, out, "messages", 1, "content"), "assistant blocks")
	if len(blocks) != 1 || cvTestAt(t, blocks[0], "text") != " " {
		t.Fatalf("空 assistant 轮次应补单空格：%s", cvTestCanon(t, out))
	}
}

func TestConvertRequestChatToolCallTypeRequired(t *testing.T) {
	ce := cvTestRequestErr(t, KindChat, KindMessages, `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","function":{"name":"f","arguments":"{}"}}]}]}`)
	if ce.Code != ConversionCodeInvalidRequest {
		t.Fatalf("chat tool_calls 缺 type: Code=%q，想要 invalid_request", ce.Code)
	}
}
