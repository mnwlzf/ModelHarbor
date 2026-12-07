package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
	protocolpkg "modelharbor/internal/protocol"
)

// bufferedResponse 收下一次非流式上游响应，用来在本地把它重新包装成 SSE。
//
// Relay 只在成功路径写响应头/响应体，失败路径一个字节都不写，所以"先收到缓冲
// 区、再决定要不要转发"不会扣留任何错误信息，也不会让后续的渠道切换多发一次。
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
	wrote  bool
}

func newBufferedResponse() *bufferedResponse { return &bufferedResponse{header: http.Header{}} }

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(status int) {
	if !b.wrote {
		b.status = status
		b.wrote = true
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	if !b.wrote {
		b.WriteHeader(http.StatusOK)
	}
	return b.body.Write(p)
}

// SetWriteDeadline 让 http.NewResponseController 不必回退到 Unwrap：缓冲区没有
// 真实的写超时，返回 nil 比 ErrNotSupported 更准确地表达"这里不需要超时"。
func (b *bufferedResponse) SetWriteDeadline(time.Time) error { return nil }

// flushDegradedStream 把缓冲下来的非流式响应重新包装成 SSE 写给客户端。
//
// 这是"stream 被上游拒绝"的降级出口：上游只肯给完整的 JSON，而客户端是按 SSE
// 读的，所以网关在本地补一层帧，客户端感知不到差别（延迟略增）。
func flushDegradedStream(ctx context.Context, w http.ResponseWriter, buffer *bufferedResponse, protocol, model string, result RelayResult) RelayResult {
	if result.Status != "succeeded" {
		// 非流式重试本身失败了：客户端还没收到任何字节，调用方可以继续换渠道。
		return result
	}
	frames, err := sseFromResponse(protocol, model, buffer.body.Bytes())
	if err != nil {
		// 无法把完整响应翻译成流式帧时不假装成功：让这次尝试回到未知结果，
		// 后续渠道仍然可以接手（客户端什么都没收到）。
		diagnostics.Log(ctx, slog.LevelWarn, "gateway.degraded_stream_unavailable", "client_protocol", protocol, "error_class", diagnostics.ErrorClass(err))
		result.Status = "outcome_unknown"
		result.Code = "upstream_response_conversion_failed"
		result.Committed = false
		return result
	}
	status := buffer.status
	if status == 0 {
		status = http.StatusOK
	}
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	w.WriteHeader(status)
	result.Committed = true
	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
	n, writeErr := w.Write(frames)
	result.Bytes = int64(n)
	_ = controller.Flush()
	if writeErr != nil {
		result.Status = "cancelled"
		result.Code = "downstream_write_failed"
		return result
	}
	result.Status = "succeeded"
	result.Code = ""
	// 客户端拿到的是 SSE，所以这份响应证明的是流式能力，而不是非流式：
	// 证据必须按客户端实际收到的传输方式落库，否则下次会把渠道判成"不能流式"。
	var canonical protocolpkg.Obj
	if json.Unmarshal(buffer.body.Bytes(), &canonical) == nil {
		if reply, decodeErr := protocolpkg.DecodeResponse(protocol, canonical); decodeErr == nil {
			result.Observed = replyEvidence(reply, true)
		}
	}
	return result
}

// sseFromResponse 把一个完整的（非流式）响应翻译成该协议自己的 SSE 帧序列。
func sseFromResponse(protocol, model string, body []byte) ([]byte, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil || object == nil {
		return nil, fmt.Errorf("degraded stream: invalid response body")
	}
	switch protocol {
	case "chat":
		return chatSSE(object, model)
	case "messages":
		return messagesSSE(object, model)
	case "responses":
		return responsesSSE(object, model)
	case "gemini":
		return geminiSSE(object)
	}
	return nil, fmt.Errorf("degraded stream: unsupported protocol")
}

func appendSSEFrame(buf *bytes.Buffer, event string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if event != "" {
		buf.WriteString("event: ")
		buf.WriteString(event)
		buf.WriteByte('\n')
	}
	buf.WriteString("data: ")
	buf.Write(raw)
	buf.WriteString("\n\n")
	return nil
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

// chatSSE 生成 Chat Completions 的 chunk 序列：正文（以及思考内容、工具调用）
// 一帧，终止帧带 finish_reason，最后一帧带 usage，随后是 [DONE]。
func chatSSE(object map[string]json.RawMessage, model string) ([]byte, error) {
	id := rawString(object["id"])
	if id == "" {
		id = "chatcmpl_degraded"
	}
	name := rawString(object["model"])
	if name == "" {
		name = model
	}
	created := time.Now().Unix()
	if raw := object["created"]; len(raw) > 0 && string(raw) != "null" {
		var value int64
		if json.Unmarshal(raw, &value) == nil {
			created = value
		}
	}
	var choices []map[string]json.RawMessage
	_ = json.Unmarshal(object["choices"], &choices)
	chunk := func(choices any) map[string]any {
		return map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": name, "choices": choices}
	}
	buf := &bytes.Buffer{}
	if len(choices) > 0 {
		var message map[string]json.RawMessage
		_ = json.Unmarshal(choices[0]["message"], &message)
		delta := map[string]any{}
		if reasoning := rawString(message["reasoning_content"]); reasoning != "" {
			delta["reasoning_content"] = reasoning
		}
		if text := rawString(message["content"]); text != "" {
			delta["content"] = text
		}
		var calls []map[string]json.RawMessage
		if json.Unmarshal(message["tool_calls"], &calls) == nil {
			tools := make([]map[string]any, 0, len(calls))
			for i, call := range calls {
				tools = append(tools, map[string]any{
					"index":    i,
					"id":       rawString(call["id"]),
					"type":     "function",
					"function": map[string]any{"name": rawString(functionField(call, "name")), "arguments": rawString(functionField(call, "arguments"))},
				})
			}
			if len(tools) > 0 {
				delta["tool_calls"] = tools
			}
		}
		if len(delta) > 0 {
			delta["role"] = "assistant"
			if err := appendSSEFrame(buf, "", chunk([]map[string]any{{"index": 0, "delta": delta, "finish_reason": nil}})); err != nil {
				return nil, err
			}
		}
		finish := rawString(choices[0]["finish_reason"])
		if finish == "" {
			finish = "stop"
		}
		if err := appendSSEFrame(buf, "", chunk([]map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": finish}})); err != nil {
			return nil, err
		}
	}
	if raw := object["usage"]; len(raw) > 0 && string(raw) != "null" {
		frame := chunk([]any{})
		frame["usage"] = json.RawMessage(raw)
		if err := appendSSEFrame(buf, "", frame); err != nil {
			return nil, err
		}
	}
	buf.WriteString("data: [DONE]\n\n")
	return buf.Bytes(), nil
}

// functionField 读 tool_calls[].function.<name>，保留空值语义。
func functionField(call map[string]json.RawMessage, name string) json.RawMessage {
	var function map[string]json.RawMessage
	if json.Unmarshal(call["function"], &function) != nil {
		return nil
	}
	return function[name]
}

// messagesSSE 生成 Messages 的事件序列：message_start、逐块的
// content_block_start/delta/stop、message_delta、message_stop。
func messagesSSE(object map[string]json.RawMessage, model string) ([]byte, error) {
	id := rawString(object["id"])
	if id == "" {
		id = "msg_degraded"
	}
	name := rawString(object["model"])
	if name == "" {
		name = model
	}
	usage := map[string]any{"input_tokens": 0, "output_tokens": 0}
	var counts map[string]json.RawMessage
	if json.Unmarshal(object["usage"], &counts) == nil {
		if raw := counts["input_tokens"]; len(raw) > 0 {
			var n int64
			if json.Unmarshal(raw, &n) == nil {
				usage["input_tokens"] = n
			}
		}
		if raw := counts["output_tokens"]; len(raw) > 0 {
			var n int64
			if json.Unmarshal(raw, &n) == nil {
				usage["output_tokens"] = n
			}
		}
	}
	// message_start 的 usage 必须与 message_delta 的分开：同一个 map 被复用会让
	// 两个事件的 output_tokens 相互覆盖。
	start := map[string]any{"input_tokens": usage["input_tokens"], "output_tokens": 0}
	buf := &bytes.Buffer{}
	if err := appendSSEFrame(buf, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": id, "type": "message", "role": "assistant", "model": name,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": start,
		},
	}); err != nil {
		return nil, err
	}
	var blocks []map[string]json.RawMessage
	_ = json.Unmarshal(object["content"], &blocks)
	for index, block := range blocks {
		switch rawString(block["type"]) {
		case "tool_use":
			if err := appendSSEFrame(buf, "content_block_start", map[string]any{
				"type": "content_block_start", "index": index,
				"content_block": map[string]any{"type": "tool_use", "id": rawString(block["id"]), "name": rawString(block["name"]), "input": map[string]any{}},
			}); err != nil {
				return nil, err
			}
			if raw := block["input"]; len(raw) > 0 && string(raw) != "null" {
				if err := appendSSEFrame(buf, "content_block_delta", map[string]any{
					"type": "content_block_delta", "index": index,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": string(raw)},
				}); err != nil {
					return nil, err
				}
			}
		case "thinking":
			if err := appendSSEFrame(buf, "content_block_start", map[string]any{
				"type": "content_block_start", "index": index,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			}); err != nil {
				return nil, err
			}
			if text := rawString(block["thinking"]); text != "" {
				if err := appendSSEFrame(buf, "content_block_delta", map[string]any{
					"type": "content_block_delta", "index": index,
					"delta": map[string]any{"type": "thinking_delta", "thinking": text},
				}); err != nil {
					return nil, err
				}
			}
		default:
			if err := appendSSEFrame(buf, "content_block_start", map[string]any{
				"type": "content_block_start", "index": index,
				"content_block": map[string]any{"type": "text", "text": ""},
			}); err != nil {
				return nil, err
			}
			if text := rawString(block["text"]); text != "" {
				if err := appendSSEFrame(buf, "content_block_delta", map[string]any{
					"type": "content_block_delta", "index": index,
					"delta": map[string]any{"type": "text_delta", "text": text},
				}); err != nil {
					return nil, err
				}
			}
		}
		if err := appendSSEFrame(buf, "content_block_stop", map[string]any{"type": "content_block_stop", "index": index}); err != nil {
			return nil, err
		}
	}
	stopReason := rawString(object["stop_reason"])
	if stopReason == "" {
		stopReason = "end_turn"
	}
	if err := appendSSEFrame(buf, "message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": usage,
	}); err != nil {
		return nil, err
	}
	if err := appendSSEFrame(buf, "message_stop", map[string]any{"type": "message_stop"}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// responsesSSE 生成 Responses 的事件序列：response.created、逐段
// response.output_text.delta、response.completed。
func responsesSSE(object map[string]json.RawMessage, model string) ([]byte, error) {
	created := map[string]any{}
	for key, raw := range object {
		created[key] = json.RawMessage(raw)
	}
	created["status"] = "in_progress"
	if created["model"] == nil {
		created["model"] = model
	}
	id := rawString(object["id"])
	buf := &bytes.Buffer{}
	if err := appendSSEFrame(buf, "response.created", map[string]any{"type": "response.created", "response": created}); err != nil {
		return nil, err
	}
	emit := func(itemID string, index int, text string) error {
		return appendSSEFrame(buf, "response.output_text.delta", map[string]any{
			"type": "response.output_text.delta", "item_id": itemID,
			"output_index": index, "content_index": 0, "delta": text,
		})
	}
	var output []map[string]json.RawMessage
	_ = json.Unmarshal(object["output"], &output)
	for index, item := range output {
		if rawString(item["type"]) != "message" {
			continue
		}
		itemID := rawString(item["id"])
		var parts []map[string]json.RawMessage
		_ = json.Unmarshal(item["content"], &parts)
		for _, part := range parts {
			if text := rawString(part["text"]); text != "" {
				if err := emit(itemID, index, text); err != nil {
					return nil, err
				}
			}
		}
	}
	final := map[string]any{}
	for key, raw := range object {
		final[key] = json.RawMessage(raw)
	}
	if final["status"] == nil {
		final["status"] = "completed"
	}
	if _, ok := final["id"]; !ok && id != "" {
		final["id"] = id
	}
	if err := appendSSEFrame(buf, "response.completed", map[string]any{"type": "response.completed", "response": final}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// geminiSSE 生成 Gemini 的 SSE：每个 data 行就是一个完整的
// GenerateContentResponse，所以一帧携带整个答案既合法又简单（gemini 没有
// [DONE] 终止帧）。
func geminiSSE(object map[string]json.RawMessage) ([]byte, error) {
	buf := &bytes.Buffer{}
	if err := appendSSEFrame(buf, "", object); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// degradedParamsHeader 是"哪些参数被剥离"的响应头。值用逗号分隔的参数名，
// 与 degrade.retry 事件的 Fields.dropped 一一对应。
const degradedParamsHeader = "X-MH-Degraded-Params"

func setDegradedParamsHeader(w http.ResponseWriter, dropped []string) {
	if len(dropped) == 0 {
		return
	}
	w.Header().Set(degradedParamsHeader, strings.Join(dropped, ","))
}
