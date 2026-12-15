package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// 流式转换契约测试（FR-PROTO-015 / FR-PROTO-016 / FR-PROTO-020）。
// 上游模型名统一用 "upstream-secret-model"，公开模型名统一用 stTestModel，
// 以便同时验证模型名回写与上游模型名不泄漏。

const stTestModel = "public-model-x"

const stTestUpstreamModel = "upstream-secret-model"

func stSSE(event, data string) string {
	if event == "" {
		return "data: " + data
	}
	return "event: " + event + "\ndata: " + data
}

func stTestConv(t *testing.T, from, to Kind) StreamConverter {
	t.Helper()
	c, err := NewStreamConverter(from, to, stTestModel)
	if err != nil {
		t.Fatalf("NewStreamConverter(%s,%s): %v", from, to, err)
	}
	return c
}

func stTestPushAll(t *testing.T, c StreamConverter, events []string) [][]byte {
	t.Helper()
	var frames [][]byte
	for i, ev := range events {
		out, err := c.Push([]byte(ev))
		if err != nil {
			t.Fatalf("Push #%d failed: %v", i, err)
		}
		frames = append(frames, out...)
	}
	return frames
}

func stTestRun(t *testing.T, c StreamConverter, events []string) [][]byte {
	t.Helper()
	frames := stTestPushAll(t, c, events)
	end, err := c.End()
	if err != nil {
		t.Fatalf("End failed: %v", err)
	}
	return append(frames, end...)
}

type stTestFrame struct {
	event string
	data  string
}

func stTestParse(t *testing.T, frames [][]byte) []stTestFrame {
	t.Helper()
	out := make([]stTestFrame, 0, len(frames))
	for i, raw := range frames {
		s := string(raw)
		if !strings.HasSuffix(s, "\n\n") {
			t.Fatalf("frame %d must end with a blank line: %q", i, s)
		}
		f := stTestFrame{}
		for _, line := range strings.Split(strings.TrimSuffix(s, "\n\n"), "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				f.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				f.data = strings.TrimPrefix(line, "data: ")
			default:
				t.Fatalf("frame %d has unexpected line: %q", i, line)
			}
		}
		if f.data == "" {
			t.Fatalf("frame %d has no data line: %q", i, s)
		}
		if f.data != "[DONE]" && !json.Valid([]byte(f.data)) {
			t.Fatalf("frame %d data is not valid JSON: %q", i, f.data)
		}
		out = append(out, f)
	}
	return out
}

func stTestJSON(t *testing.T, f stTestFrame) map[string]any {
	t.Helper()
	if f.data == "[DONE]" {
		t.Fatalf("expected JSON data, got [DONE]")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(f.data), &m); err != nil {
		t.Fatalf("frame data is not a JSON object: %v (%q)", err, f.data)
	}
	return m
}

func stTestFind(t *testing.T, parsed []stTestFrame, event string) []stTestFrame {
	t.Helper()
	var out []stTestFrame
	for _, f := range parsed {
		if f.event == event {
			out = append(out, f)
		}
	}
	return out
}

func stTestOne(t *testing.T, parsed []stTestFrame, event string) stTestFrame {
	t.Helper()
	got := stTestFind(t, parsed, event)
	if len(got) != 1 {
		t.Fatalf("event %q count = %d, want 1", event, len(got))
	}
	return got[0]
}

// stTestCheckTerminal 校验目标协议终止帧唯一且位于最后。
func stTestCheckTerminal(t *testing.T, parsed []stTestFrame, to Kind) {
	t.Helper()
	if len(parsed) == 0 {
		t.Fatalf("no frames emitted")
	}
	last := parsed[len(parsed)-1]
	switch to {
	case KindChat:
		count := 0
		for _, f := range parsed {
			if f.data == "[DONE]" {
				count++
			}
		}
		if count != 1 || last.data != "[DONE]" {
			t.Fatalf("chat target must end with exactly one [DONE] frame; count=%d last=%q", count, last.data)
		}
	case KindMessages:
		count := 0
		for _, f := range parsed {
			if f.event == "message_stop" {
				count++
			}
		}
		if count != 1 || last.event != "message_stop" {
			t.Fatalf("messages target must end with exactly one message_stop; count=%d last=%q", count, last.event)
		}
	case KindResponses:
		count := 0
		for _, f := range parsed {
			if f.event == "response.completed" || f.event == "response.incomplete" {
				count++
			}
		}
		if count != 1 || (last.event != "response.completed" && last.event != "response.incomplete") {
			t.Fatalf("responses target must end with exactly one terminal event; count=%d last=%q", count, last.event)
		}
	case KindGemini:
		for _, f := range parsed {
			switch f.event {
			case "message_stop", "response.completed", "response.incomplete":
				t.Fatalf("gemini target must not emit terminal event %q", f.event)
			}
			if f.data == "[DONE]" {
				t.Fatalf("gemini target must not emit [DONE]")
			}
		}
		m := stTestJSON(t, last)
		cands := stList(m["candidates"])
		if len(cands) == 0 || stStr(stMap(cands[0])["finishReason"]) == "" {
			t.Fatalf("gemini final frame must carry finishReason: %q", last.data)
		}
	}
}

// stTestCheckModel 校验所有模型字段等于公开模型，且上游模型名未泄漏。
func stTestCheckModel(t *testing.T, frames [][]byte, to Kind) {
	t.Helper()
	found := 0
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if k == "model" || k == "modelVersion" {
					found++
					if s, _ := val.(string); s != stTestModel {
						t.Fatalf("%s.%s = %q, want %q", path, k, s, stTestModel)
					}
				}
				walk(val, path+"."+k)
			}
		case []any:
			for i, val := range x {
				walk(val, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	}
	for _, raw := range frames {
		s := string(raw)
		if strings.Contains(s, stTestUpstreamModel) {
			t.Fatalf("upstream model name leaked into frame: %q", s)
		}
		if s == "data: [DONE]\n\n" {
			continue
		}
		for _, line := range strings.Split(s, "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var v any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &v); err != nil {
				t.Fatalf("frame data is not JSON: %v", err)
			}
			walk(v, "")
		}
	}
	if found == 0 {
		t.Fatalf("%s target emitted no model field", to)
	}
}

// stTestText 按目标协议提取全部文本增量并拼接。
func stTestText(t *testing.T, parsed []stTestFrame, to Kind) string {
	t.Helper()
	var b strings.Builder
	for _, f := range parsed {
		if f.data == "[DONE]" {
			continue
		}
		m := stTestJSON(t, f)
		switch to {
		case KindChat:
			for _, ch := range stList(m["choices"]) {
				d := stMap(stMap(ch)["delta"])
				if s, ok := d["content"].(string); ok {
					b.WriteString(s)
				}
			}
		case KindMessages:
			if f.event == "content_block_delta" {
				d := stMap(m["delta"])
				if stStr(d["type"]) == "text_delta" {
					b.WriteString(stStr(d["text"]))
				}
			}
		case KindResponses:
			if f.event == "response.output_text.delta" {
				b.WriteString(stStr(m["delta"]))
			}
		case KindGemini:
			for _, rawCand := range stList(m["candidates"]) {
				parts := stList(stMap(stMap(rawCand)["content"])["parts"])
				for _, p := range parts {
					if s, ok := stMap(p)["text"].(string); ok {
						b.WriteString(s)
					}
				}
			}
		}
	}
	return b.String()
}

func stTestChatFinish(t *testing.T, parsed []stTestFrame) string {
	t.Helper()
	for _, f := range parsed {
		if f.data == "[DONE]" {
			continue
		}
		for _, ch := range stList(stTestJSON(t, f)["choices"]) {
			if s, ok := stMap(ch)["finish_reason"].(string); ok && s != "" {
				return s
			}
		}
	}
	t.Fatalf("no chat finish_reason emitted")
	return ""
}

func stTestChatUsage(t *testing.T, parsed []stTestFrame) map[string]any {
	t.Helper()
	for _, f := range parsed {
		if f.data == "[DONE]" {
			continue
		}
		if u, ok := stTestJSON(t, f)["usage"].(map[string]any); ok {
			return u
		}
	}
	t.Fatalf("no chat usage chunk emitted")
	return nil
}

func stTestWantInt(t *testing.T, m map[string]any, key string, want float64) {
	t.Helper()
	got, ok := m[key].(float64)
	if !ok || got != want {
		t.Fatalf("%s = %v, want %v", key, m[key], want)
	}
}

// stTestUsage 按目标协议提取 usage 的 input/output 计数。
func stTestUsage(t *testing.T, parsed []stTestFrame, to Kind) (input, output float64) {
	t.Helper()
	var u map[string]any
	switch to {
	case KindChat:
		u = stTestChatUsage(t, parsed)
		return u["prompt_tokens"].(float64), u["completion_tokens"].(float64)
	case KindMessages:
		md := stTestJSON(t, stTestOne(t, parsed, "message_delta"))
		u = stMap(md["usage"])
		return u["input_tokens"].(float64), u["output_tokens"].(float64)
	case KindResponses:
		resp := stMap(stTestJSON(t, parsed[len(parsed)-1])["response"])
		u = stMap(resp["usage"])
		return u["input_tokens"].(float64), u["output_tokens"].(float64)
	case KindGemini:
		final := stTestJSON(t, parsed[len(parsed)-1])
		u = stMap(final["usageMetadata"])
		return u["promptTokenCount"].(float64), u["candidatesTokenCount"].(float64)
	}
	t.Fatalf("unsupported target %q", to)
	return 0, 0
}

// ----------------------------- 12 方向矩阵 -----------------------------

func TestStreamAllDirections(t *testing.T) {
	sources := map[Kind][]string{
		KindChat: {
			stSSE("", `{"id":"up-1","object":"chat.completion.chunk","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
			stSSE("", `{"id":"up-1","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"Hel"},"finish_reason":null}]}`),
			stSSE("", `{"id":"up-1","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":null}]}`),
			stSSE("", `{"id":"up-1","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
			stSSE("", `{"id":"up-1","model":"`+stTestUpstreamModel+`","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`),
		},
		KindMessages: {
			stSSE("message_start", `{"type":"message_start","message":{"id":"msg_up","type":"message","role":"assistant","model":"`+stTestUpstreamModel+`","content":[],"usage":{"input_tokens":5,"output_tokens":1}}}`),
			stSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
			stSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`),
			stSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`),
			stSSE("content_block_stop", `{"type":"content_block_stop","index":0}`),
			stSSE("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}`),
			stSSE("message_stop", `{"type":"message_stop"}`),
		},
		KindResponses: {
			stSSE("response.created", `{"type":"response.created","response":{"id":"resp_up","object":"response","model":"`+stTestUpstreamModel+`","status":"in_progress","output":[]}}`),
			stSSE("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_up","type":"message","role":"assistant","status":"in_progress","content":[]}}`),
			stSSE("response.content_part.added", `{"type":"response.content_part.added","item_id":"msg_up","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`),
			stSSE("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_up","output_index":0,"content_index":0,"delta":"Hel"}`),
			stSSE("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_up","output_index":0,"content_index":0,"delta":"lo"}`),
			stSSE("response.output_text.done", `{"type":"response.output_text.done","item_id":"msg_up","output_index":0,"content_index":0,"text":"Hello"}`),
			stSSE("response.content_part.done", `{"type":"response.content_part.done","item_id":"msg_up","output_index":0,"content_index":0,"part":{"type":"output_text","text":"Hello","annotations":[]}}`),
			stSSE("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_up","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello","annotations":[]}]}}`),
			stSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_up","object":"response","model":"`+stTestUpstreamModel+`","status":"completed","output":[{"id":"msg_up","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello","annotations":[]}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`),
		},
		KindGemini: {
			stSSE("", `{"responseId":"gem_up","modelVersion":"`+stTestUpstreamModel+`","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Hel"}]}}]}`),
			stSSE("", `{"responseId":"gem_up","modelVersion":"`+stTestUpstreamModel+`","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}`),
		},
	}
	kinds := []Kind{KindChat, KindMessages, KindResponses, KindGemini}
	for _, from := range kinds {
		for _, to := range kinds {
			if from == to {
				continue
			}
			t.Run(string(from)+"_to_"+string(to), func(t *testing.T) {
				conv := stTestConv(t, from, to)
				frames := stTestRun(t, conv, sources[from])
				parsed := stTestParse(t, frames)
				stTestCheckTerminal(t, parsed, to)
				stTestCheckModel(t, frames, to)
				if got := stTestText(t, parsed, to); got != "Hello" {
					t.Fatalf("converted text = %q, want %q", got, "Hello")
				}
				in, out := stTestUsage(t, parsed, to)
				if in != 5 || out != 2 {
					t.Fatalf("converted usage = %v/%v, want 5/2", in, out)
				}
			})
		}
	}
}

// ----------------------------- 逐方向契约 -----------------------------

func TestStreamChatToMessagesTextUsage(t *testing.T) {
	conv := stTestConv(t, KindChat, KindMessages)
	events := []string{
		stSSE("", `{"id":"chatcmpl-1","object":"chat.completion.chunk","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-1","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"Hel"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-1","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-1","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
		stSSE("", `{"id":"chatcmpl-1","model":"`+stTestUpstreamModel+`","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":4}}}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindMessages)
	stTestCheckModel(t, frames, KindMessages)

	start := stTestOne(t, parsed, "message_start")
	msg := stMap(stTestJSON(t, start)["message"])
	if msg["model"] != stTestModel {
		t.Fatalf("message_start.message.model = %v, want %q", msg["model"], stTestModel)
	}
	if got := stTestText(t, parsed, KindMessages); got != "Hello" {
		t.Fatalf("text = %q, want Hello", got)
	}
	stopBlocks := stTestFind(t, parsed, "content_block_stop")
	if len(stopBlocks) != 1 {
		t.Fatalf("content_block_stop count = %d, want 1", len(stopBlocks))
	}
	deltaFrames := stTestFind(t, parsed, "content_block_delta")
	if len(deltaFrames) != 2 {
		t.Fatalf("content_block_delta count = %d, want 2", len(deltaFrames))
	}
	for _, f := range deltaFrames {
		d := stMap(stTestJSON(t, f)["delta"])
		if stStr(d["type"]) != "text_delta" {
			t.Fatalf("delta type = %q, want text_delta", stStr(d["type"]))
		}
	}
	md := stTestJSON(t, stTestOne(t, parsed, "message_delta"))
	mdDelta := stMap(md["delta"])
	if mdDelta["stop_reason"] != "end_turn" {
		t.Fatalf("stop_reason = %v, want end_turn", mdDelta["stop_reason"])
	}
	usage := stMap(md["usage"])
	// canonical: input = prompt 10 - cached 4 = 6；messages 口径 input 不含缓存读取。
	stTestWantInt(t, usage, "input_tokens", 6)
	stTestWantInt(t, usage, "output_tokens", 3)
	stTestWantInt(t, usage, "cache_read_input_tokens", 4)
}

func TestStreamMessagesToChatTextUsage(t *testing.T) {
	conv := stTestConv(t, KindMessages, KindChat)
	events := []string{
		stSSE("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"`+stTestUpstreamModel+`","content":[],"usage":{"input_tokens":12,"output_tokens":1,"cache_read_input_tokens":4}}}`),
		stSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		stSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}`),
		stSSE("content_block_stop", `{"type":"content_block_stop","index":0}`),
		stSSE("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`),
		stSSE("message_stop", `{"type":"message_stop"}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindChat)
	stTestCheckModel(t, frames, KindChat)
	if got := stTestText(t, parsed, KindChat); got != "Hi" {
		t.Fatalf("text = %q, want Hi", got)
	}
	if got := stTestChatFinish(t, parsed); got != "stop" {
		t.Fatalf("finish_reason = %q, want stop", got)
	}
	usage := stTestChatUsage(t, parsed)
	// canonical: input 12, cacheRead 4, output 5 → chat prompt=16（含缓存读取）。
	stTestWantInt(t, usage, "prompt_tokens", 16)
	stTestWantInt(t, usage, "completion_tokens", 5)
	stTestWantInt(t, usage, "total_tokens", 21)
	stTestWantInt(t, stMap(usage["prompt_tokens_details"]), "cached_tokens", 4)
}

func TestStreamChatToResponsesText(t *testing.T) {
	conv := stTestConv(t, KindChat, KindResponses)
	events := []string{
		stSSE("", `{"id":"chatcmpl-r","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-r","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"Hel"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-r","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-r","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
		stSSE("", `{"id":"chatcmpl-r","model":"`+stTestUpstreamModel+`","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":2}}}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindResponses)
	stTestCheckModel(t, frames, KindResponses)
	if got := stTestText(t, parsed, KindResponses); got != "Hello" {
		t.Fatalf("text = %q, want Hello", got)
	}
	completed := stTestJSON(t, stTestOne(t, parsed, "response.completed"))
	resp := stMap(completed["response"])
	if resp["model"] != stTestModel || resp["status"] != "completed" {
		t.Fatalf("terminal response model/status = %v/%v", resp["model"], resp["status"])
	}
	if _, ok := resp["incomplete_details"]; ok {
		t.Fatalf("completed response must not carry incomplete_details")
	}
	output := stList(resp["output"])
	if len(output) != 1 {
		t.Fatalf("output count = %d, want 1", len(output))
	}
	item := stMap(output[0])
	if item["type"] != "message" || item["role"] != "assistant" {
		t.Fatalf("output item = %v", item)
	}
	parts := stList(item["content"])
	if len(parts) != 1 || stStr(stMap(parts[0])["text"]) != "Hello" {
		t.Fatalf("output content = %v", item["content"])
	}
	// chat prompt_tokens 10 含缓存 2 → responses input_tokens 10、cached_tokens 2、output 3。
	usage := stMap(resp["usage"])
	stTestWantInt(t, usage, "input_tokens", 10)
	stTestWantInt(t, usage, "output_tokens", 3)
	stTestWantInt(t, usage, "total_tokens", 13)
	stTestWantInt(t, stMap(usage["input_tokens_details"]), "cached_tokens", 2)
}

func TestStreamChatToResponsesReasoning(t *testing.T) {
	conv := stTestConv(t, KindChat, KindResponses)
	events := []string{
		stSSE("", `{"id":"chatcmpl-rr","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-rr","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"reasoning_content":"step"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-rr","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"ans"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-rr","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindResponses)
	stTestCheckModel(t, frames, KindResponses)

	// 明文思考 → response.reasoning_summary_text.delta；文本 → output_text.delta。
	var summaryDelta, textDelta string
	for _, f := range parsed {
		m := stTestJSON(t, f)
		switch f.event {
		case "response.reasoning_summary_text.delta":
			summaryDelta += stStr(m["delta"])
		case "response.output_text.delta":
			textDelta += stStr(m["delta"])
		}
	}
	if summaryDelta != "step" || textDelta != "ans" {
		t.Fatalf("summary=%q text=%q, want step/ans", summaryDelta, textDelta)
	}
	resp := stMap(stTestJSON(t, stTestOne(t, parsed, "response.completed"))["response"])
	var kinds []string
	for _, raw := range stList(resp["output"]) {
		item := stMap(raw)
		kinds = append(kinds, stStr(item["type"]))
		if stStr(item["type"]) == "reasoning" {
			summary := stList(item["summary"])
			if len(summary) != 1 || stStr(stMap(summary[0])["text"]) != "step" {
				t.Fatalf("reasoning item summary = %v", item["summary"])
			}
		}
	}
	if len(kinds) != 2 || kinds[0] != "reasoning" || kinds[1] != "message" {
		t.Fatalf("output item kinds = %v, want [reasoning message]", kinds)
	}
}

func TestStreamChatToResponsesIncomplete(t *testing.T) {
	conv := stTestConv(t, KindChat, KindResponses)
	events := []string{
		stSSE("", `{"id":"chatcmpl-i","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-i","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-i","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindResponses)
	stTestCheckModel(t, frames, KindResponses)
	if len(stTestFind(t, parsed, "response.completed")) != 0 {
		t.Fatalf("length finish must map to response.incomplete, not response.completed")
	}
	inc := stTestJSON(t, stTestOne(t, parsed, "response.incomplete"))
	resp := stMap(inc["response"])
	if resp["status"] != "incomplete" {
		t.Fatalf("status = %v, want incomplete", resp["status"])
	}
	if got := stStr(stMap(resp["incomplete_details"])["reason"]); got != "max_output_tokens" {
		t.Fatalf("incomplete_details.reason = %q, want max_output_tokens", got)
	}
}

func TestStreamResponsesToChatText(t *testing.T) {
	conv := stTestConv(t, KindResponses, KindChat)
	events := []string{
		stSSE("response.created", `{"type":"response.created","response":{"id":"resp_1","object":"response","model":"`+stTestUpstreamModel+`","status":"in_progress","output":[]}}`),
		stSSE("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress","content":[]}}`),
		stSSE("response.content_part.added", `{"type":"response.content_part.added","item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`),
		stSSE("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Yo"}`),
		stSSE("response.output_text.done", `{"type":"response.output_text.done","item_id":"msg_1","output_index":0,"content_index":0,"text":"Yo"}`),
		stSSE("response.content_part.done", `{"type":"response.content_part.done","item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"Yo","annotations":[]}}`),
		stSSE("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Yo","annotations":[]}]}}`),
		stSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_1","object":"response","model":"`+stTestUpstreamModel+`","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Yo","annotations":[]}]}],"usage":{"input_tokens":8,"output_tokens":2,"total_tokens":10}}}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindChat)
	stTestCheckModel(t, frames, KindChat)
	if got := stTestText(t, parsed, KindChat); got != "Yo" {
		t.Fatalf("text = %q, want Yo", got)
	}
	if got := stTestChatFinish(t, parsed); got != "stop" {
		t.Fatalf("finish_reason = %q, want stop", got)
	}
	usage := stTestChatUsage(t, parsed)
	stTestWantInt(t, usage, "prompt_tokens", 8)
	stTestWantInt(t, usage, "completion_tokens", 2)
	stTestWantInt(t, usage, "total_tokens", 10)
}

func TestStreamChatToGeminiText(t *testing.T) {
	conv := stTestConv(t, KindChat, KindGemini)
	events := []string{
		stSSE("", `{"id":"chatcmpl-g","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-g","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-g","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
		stSSE("", `{"id":"chatcmpl-g","model":"`+stTestUpstreamModel+`","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindGemini)
	stTestCheckModel(t, frames, KindGemini)
	if got := stTestText(t, parsed, KindGemini); got != "Hi" {
		t.Fatalf("text = %q, want Hi", got)
	}
	final := stTestJSON(t, parsed[len(parsed)-1])
	cand := stMap(stList(final["candidates"])[0])
	if cand["finishReason"] != "STOP" {
		t.Fatalf("finishReason = %v, want STOP", cand["finishReason"])
	}
	usage := stMap(final["usageMetadata"])
	stTestWantInt(t, usage, "promptTokenCount", 7)
	stTestWantInt(t, usage, "candidatesTokenCount", 2)
	stTestWantInt(t, usage, "totalTokenCount", 9)
}

func TestStreamGeminiToChatText(t *testing.T) {
	conv := stTestConv(t, KindGemini, KindChat)
	events := []string{
		stSSE("", `{"responseId":"gem_1","modelVersion":"`+stTestUpstreamModel+`","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Hel"}]}}]}`),
		stSSE("", `{"responseId":"gem_1","modelVersion":"`+stTestUpstreamModel+`","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":2,"totalTokenCount":9}}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindChat)
	stTestCheckModel(t, frames, KindChat)
	if got := stTestText(t, parsed, KindChat); got != "Hello" {
		t.Fatalf("text = %q, want Hello", got)
	}
	if got := stTestChatFinish(t, parsed); got != "stop" {
		t.Fatalf("finish_reason = %q, want stop", got)
	}
	usage := stTestChatUsage(t, parsed)
	stTestWantInt(t, usage, "prompt_tokens", 7)
	stTestWantInt(t, usage, "completion_tokens", 2)
	stTestWantInt(t, usage, "total_tokens", 9)
}

func TestStreamChatToMessagesToolCalls(t *testing.T) {
	conv := stTestConv(t, KindChat, KindMessages)
	events := []string{
		stSSE("", `{"id":"chatcmpl-t","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-t","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_abc","type":"function","function":{"name":"get_weather","arguments":""}}]},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-t","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":\"Paris\"}"}}]},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-t","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindMessages)
	stTestCheckModel(t, frames, KindMessages)

	var toolBlock map[string]any
	for _, f := range stTestFind(t, parsed, "content_block_start") {
		cb := stMap(stTestJSON(t, f)["content_block"])
		if stStr(cb["type"]) == "tool_use" {
			toolBlock = cb
		}
	}
	if toolBlock == nil {
		t.Fatalf("no tool_use content_block_start emitted")
	}
	if toolBlock["id"] != "call_abc" || toolBlock["name"] != "get_weather" {
		t.Fatalf("tool_use block = %v", toolBlock)
	}
	var partial string
	for _, f := range stTestFind(t, parsed, "content_block_delta") {
		d := stMap(stTestJSON(t, f)["delta"])
		if stStr(d["type"]) != "input_json_delta" {
			t.Fatalf("delta type = %q, want input_json_delta", stStr(d["type"]))
		}
		partial += stStr(d["partial_json"])
	}
	if partial != `{"city":"Paris"}` {
		t.Fatalf("accumulated partial_json = %q", partial)
	}
	md := stTestJSON(t, stTestOne(t, parsed, "message_delta"))
	if stStr(stMap(md["delta"])["stop_reason"]) != "tool_use" {
		t.Fatalf("stop_reason = %v, want tool_use", md["delta"])
	}
}

// stTestToolCall 按目标协议提取首个工具调用的 name 与累积 arguments。
func stTestToolCall(t *testing.T, parsed []stTestFrame, to Kind) (name, args string) {
	t.Helper()
	switch to {
	case KindChat:
		var a strings.Builder
		for _, f := range parsed {
			if f.data == "[DONE]" {
				continue
			}
			for _, ch := range stList(stTestJSON(t, f)["choices"]) {
				d := stMap(stMap(ch)["delta"])
				for _, rawCall := range stList(d["tool_calls"]) {
					fn := stMap(stMap(rawCall)["function"])
					if s := stStr(fn["name"]); s != "" {
						name = s
					}
					a.WriteString(stStr(fn["arguments"]))
				}
			}
		}
		return name, a.String()
	case KindMessages:
		var a strings.Builder
		for _, f := range parsed {
			m := stTestJSON(t, f)
			switch f.event {
			case "content_block_start":
				cb := stMap(m["content_block"])
				if stStr(cb["type"]) == "tool_use" {
					name = stStr(cb["name"])
				}
			case "content_block_delta":
				d := stMap(m["delta"])
				if stStr(d["type"]) == "input_json_delta" {
					a.WriteString(stStr(d["partial_json"]))
				}
			}
		}
		return name, a.String()
	case KindResponses:
		last := parsed[len(parsed)-1]
		resp := stMap(stTestJSON(t, last)["response"])
		for _, raw := range stList(resp["output"]) {
			item := stMap(raw)
			if stStr(item["type"]) == "function_call" {
				return stStr(item["name"]), stStr(item["arguments"])
			}
		}
		t.Fatalf("responses terminal has no function_call output item")
	case KindGemini:
		for _, f := range parsed {
			m := stTestJSON(t, f)
			for _, rawCand := range stList(m["candidates"]) {
				for _, rawPart := range stList(stMap(stMap(rawCand)["content"])["parts"]) {
					if fc := stMap(stMap(rawPart)["functionCall"]); len(fc) > 0 {
						name = stStr(fc["name"])
						args = string(stMarshal(fc["args"]))
					}
				}
			}
		}
		return name, args
	}
	t.Fatalf("unsupported target %q", to)
	return "", ""
}

func TestStreamToolCallsAcrossDirections(t *testing.T) {
	const argsJSON = `{"city":"Paris"}`
	sources := map[Kind][]string{
		KindChat: {
			stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
			stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":""}}]},"finish_reason":null}]}`),
			stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":\"Paris\"}"}}]},"finish_reason":null}]}`),
			stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
		},
		KindMessages: {
			stSSE("message_start", `{"type":"message_start","message":{"id":"msg_t","type":"message","role":"assistant","model":"`+stTestUpstreamModel+`","content":[]}}`),
			stSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"get_weather","input":{}}}`),
			stSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"Paris\"}"}}`),
			stSSE("content_block_stop", `{"type":"content_block_stop","index":0}`),
			stSSE("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null}}`),
			stSSE("message_stop", `{"type":"message_stop"}`),
		},
		KindResponses: {
			stSSE("response.created", `{"type":"response.created","response":{"id":"resp_t","object":"response","model":"`+stTestUpstreamModel+`","status":"in_progress","output":[]}}`),
			stSSE("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get_weather","arguments":"","status":"in_progress"}}`),
			stSSE("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"city\":\"Paris\"}"}`),
			stSSE("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}","status":"completed"}}`),
			stSSE("response.completed", `{"type":"response.completed","response":{"id":"resp_t","object":"response","model":"`+stTestUpstreamModel+`","status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}","status":"completed"}]}}`),
		},
		KindGemini: {
			stSSE("", `{"responseId":"gem_t","modelVersion":"`+stTestUpstreamModel+`","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"Paris"}}}]},"finishReason":"STOP"}]}`),
		},
	}
	kinds := []Kind{KindChat, KindMessages, KindResponses, KindGemini}
	for _, from := range kinds {
		for _, to := range kinds {
			if from == to {
				continue
			}
			t.Run(string(from)+"_to_"+string(to), func(t *testing.T) {
				conv := stTestConv(t, from, to)
				frames := stTestRun(t, conv, sources[from])
				parsed := stTestParse(t, frames)
				stTestCheckTerminal(t, parsed, to)
				stTestCheckModel(t, frames, to)
				name, args := stTestToolCall(t, parsed, to)
				if name != "get_weather" {
					t.Fatalf("tool name = %q, want get_weather", name)
				}
				if args != argsJSON {
					t.Fatalf("tool arguments = %q, want %q", args, argsJSON)
				}
				switch to {
				case KindChat:
					if got := stTestChatFinish(t, parsed); got != "tool_calls" {
						t.Fatalf("finish_reason = %q, want tool_calls", got)
					}
				case KindMessages:
					md := stTestJSON(t, stTestOne(t, parsed, "message_delta"))
					if got := stStr(stMap(md["delta"])["stop_reason"]); got != "tool_use" {
						t.Fatalf("stop_reason = %q, want tool_use", got)
					}
				case KindResponses:
					if len(stTestFind(t, parsed, "response.completed")) != 1 {
						t.Fatalf("tool-call stream must end with response.completed")
					}
				case KindGemini:
					final := stTestJSON(t, parsed[len(parsed)-1])
					if got := stStr(stMap(stList(final["candidates"])[0])["finishReason"]); got != "STOP" {
						t.Fatalf("finishReason = %q, want STOP", got)
					}
				}
			})
		}
	}
}

func TestStreamChatToMessagesReasoning(t *testing.T) {
	conv := stTestConv(t, KindChat, KindMessages)
	events := []string{
		stSSE("", `{"id":"chatcmpl-rs","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-rs","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"reasoning_content":"step1"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-rs","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"reasoning_content":"step2"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-rs","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-rs","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
	}
	frames := stTestRun(t, conv, events)
	parsed := stTestParse(t, frames)
	stTestCheckTerminal(t, parsed, KindMessages)
	stTestCheckModel(t, frames, KindMessages)

	// 明文思考 → 无签名 thinking 块；随后 text 块。
	starts := stTestFind(t, parsed, "content_block_start")
	if len(starts) != 2 {
		t.Fatalf("content_block_start count = %d, want 2", len(starts))
	}
	thinkBlock := stMap(stTestJSON(t, starts[0])["content_block"])
	if thinkBlock["type"] != "thinking" || thinkBlock["signature"] != nil {
		t.Fatalf("thinking block = %v", thinkBlock)
	}
	textBlock := stMap(stTestJSON(t, starts[1])["content_block"])
	if textBlock["type"] != "text" {
		t.Fatalf("second block = %v, want text", textBlock)
	}
	var thinking, text strings.Builder
	for _, f := range stTestFind(t, parsed, "content_block_delta") {
		d := stMap(stTestJSON(t, f)["delta"])
		switch stStr(d["type"]) {
		case "thinking_delta":
			thinking.WriteString(stStr(d["thinking"]))
		case "text_delta":
			text.WriteString(stStr(d["text"]))
		default:
			t.Fatalf("unexpected delta type %q", stStr(d["type"]))
		}
	}
	if thinking.String() != "step1step2" || text.String() != "answer" {
		t.Fatalf("thinking=%q text=%q", thinking.String(), text.String())
	}
	md := stTestJSON(t, stTestOne(t, parsed, "message_delta"))
	if stStr(stMap(md["delta"])["stop_reason"]) != "end_turn" {
		t.Fatalf("stop_reason = %v, want end_turn", md["delta"])
	}
}

func TestStreamEndIdempotent(t *testing.T) {
	conv := stTestConv(t, KindChat, KindMessages)
	frames := stTestPushAll(t, conv, []string{
		stSSE("", `{"id":"chatcmpl-e","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-e","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]}`),
		stSSE("", `{"id":"chatcmpl-e","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
	})
	first, err := conv.End()
	if err != nil {
		t.Fatalf("first End failed: %v", err)
	}
	second, err := conv.End()
	if err != nil {
		t.Fatalf("second End failed: %v", err)
	}
	if len(second) != 0 {
		t.Fatalf("second End emitted %d frames, want 0", len(second))
	}
	parsed := stTestParse(t, append(frames, first...))
	stTestCheckTerminal(t, parsed, KindMessages)
}

func TestStreamReasoningRejected(t *testing.T) {
	cases := []struct {
		name string
		from Kind
		to   Kind
		ev   string
	}{
		{
			name: "messages signature_delta",
			from: KindMessages, to: KindChat,
			ev: stSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`),
		},
		{
			name: "messages signed thinking block",
			from: KindMessages, to: KindResponses,
			ev: stSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":"sig"}}`),
		},
		{
			name: "messages redacted thinking",
			from: KindMessages, to: KindChat,
			ev: stSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"opaque"}}`),
		},
		{
			name: "chat reasoning_signature",
			from: KindChat, to: KindMessages,
			ev: stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"reasoning_content":"x","reasoning_signature":"sig"},"finish_reason":null}]}`),
		},
		{
			name: "responses encrypted reasoning",
			from: KindResponses, to: KindChat,
			ev: stSSE("response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"opaque"}}`),
		},
		{
			name: "gemini thought",
			from: KindGemini, to: KindChat,
			ev: stSSE("", `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"secret","thought":true}]}}]}`),
		},
		{
			name: "gemini thought signature",
			from: KindGemini, to: KindChat,
			ev: stSSE("", `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"secret","thoughtSignature":"sig"}]}}]}`),
		},
		{
			name: "chat reasoning to gemini target",
			from: KindChat, to: KindGemini,
			ev: stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"reasoning_content":"step"},"finish_reason":null}]}`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conv := stTestConv(t, tc.from, tc.to)
			_, err := conv.Push([]byte(tc.ev))
			if err == nil {
				t.Fatalf("Push succeeded, want reasoning_unsupported")
			}
			ce, ok := AsConversionError(err)
			if !ok {
				t.Fatalf("error is not *ConversionError: %v", err)
			}
			if ce.Code != ConversionCodeReasoningUnsupported {
				t.Fatalf("code = %q, want %q", ce.Code, ConversionCodeReasoningUnsupported)
			}
			if ce.Media {
				t.Fatalf("Media = true, want false")
			}
			if ce.From != tc.from || ce.To != tc.to {
				t.Fatalf("direction = %s->%s, want %s->%s", ce.From, ce.To, tc.from, tc.to)
			}
		})
	}
}

func TestStreamCacheWriteUnrepresentable(t *testing.T) {
	conv := stTestConv(t, KindMessages, KindChat)
	events := []string{
		stSSE("message_start", `{"type":"message_start","message":{"id":"msg_c","type":"message","role":"assistant","model":"`+stTestUpstreamModel+`","content":[],"usage":{"input_tokens":3,"output_tokens":1,"cache_creation_input_tokens":4}}}`),
		stSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		stSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`),
		stSSE("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`),
		stSSE("message_stop", `{"type":"message_stop"}`),
	}
	stTestPushAll(t, conv, events)
	_, err := conv.End()
	if err == nil {
		t.Fatalf("End succeeded, want cache_usage_unrepresentable")
	}
	ce, ok := AsConversionError(err)
	if !ok || ce.Code != ConversionCodeCacheUsageUnrepresentable || ce.Media {
		t.Fatalf("error = %#v, want cache_usage_unrepresentable with Media=false", err)
	}
	if ce.From != KindMessages || ce.To != KindChat {
		t.Fatalf("direction = %s->%s", ce.From, ce.To)
	}
}

func TestStreamToolArgumentsInvalid(t *testing.T) {
	conv := stTestConv(t, KindChat, KindMessages)
	events := []string{
		stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"f","arguments":""}}]},"finish_reason":null}]}`),
		stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]},"finish_reason":null}]}`),
		stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
	}
	stTestPushAll(t, conv, events)
	_, err := conv.End()
	if err == nil {
		t.Fatalf("End succeeded, want tool_arguments_invalid")
	}
	ce, ok := AsConversionError(err)
	if !ok || ce.Code != ConversionCodeToolArgumentsInvalid || ce.Media {
		t.Fatalf("error = %#v, want tool_arguments_invalid", err)
	}
	if ce.From != KindChat || ce.To != KindMessages {
		t.Fatalf("direction = %s->%s", ce.From, ce.To)
	}
}

func TestStreamTerminalStateUnsupported(t *testing.T) {
	conv := stTestConv(t, KindGemini, KindChat)
	_, err := conv.Push([]byte(stSSE("", `{"candidates":[{"index":0,"content":{"role":"model","parts":[]},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`)))
	if err == nil {
		t.Fatalf("Push succeeded, want terminal_state_unsupported")
	}
	ce, ok := AsConversionError(err)
	if !ok || ce.Code != ConversionCodeTerminalStateUnsupported || ce.Media {
		t.Fatalf("error = %#v, want terminal_state_unsupported", err)
	}
	if ce.From != KindGemini || ce.To != KindChat {
		t.Fatalf("direction = %s->%s", ce.From, ce.To)
	}
}

func TestStreamUnsupportedSemantics(t *testing.T) {
	conv := stTestConv(t, KindMessages, KindChat)
	_, err := conv.Push([]byte(stSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{}}}`)))
	if err == nil {
		t.Fatalf("Push succeeded, want unsupported_semantics")
	}
	ce, ok := AsConversionError(err)
	if !ok || ce.Code != ConversionCodeUnsupportedSemantics || ce.Media {
		t.Fatalf("error = %#v, want unsupported_semantics", err)
	}
}

func TestStreamSameProtocolPassthrough(t *testing.T) {
	conv := stTestConv(t, KindChat, KindChat)
	raw := stSSE("", `{"id":"c","model":"`+stTestUpstreamModel+`","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"stop"}]}`)
	out, err := conv.Push([]byte(raw))
	if err != nil {
		t.Fatalf("Push failed: %v", err)
	}
	if len(out) != 1 || string(out[0]) != raw+"\n\n" {
		t.Fatalf("passthrough frame = %q, want raw event + blank line", out)
	}
	end, err := conv.End()
	if err != nil || len(end) != 0 {
		t.Fatalf("End = %d frames, err=%v; want 0, nil", len(end), err)
	}
	// 同协议不做模型回写（DEC-001 D2：原生路径字节不变）。
	if strings.Contains(string(out[0]), stTestModel) {
		t.Fatalf("passthrough must not rewrite model")
	}
}

func TestNewStreamConverterRejectsUnknownKind(t *testing.T) {
	_, err := NewStreamConverter(Kind("bogus"), KindChat, stTestModel)
	if err == nil {
		t.Fatalf("expected error for unknown protocol kind")
	}
	ce, ok := AsConversionError(err)
	if !ok || ce.Code != ConversionCodeInvalidRequest || ce.Media {
		t.Fatalf("error = %#v, want invalid_request ConversionError", err)
	}
}
