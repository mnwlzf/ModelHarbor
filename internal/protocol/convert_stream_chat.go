// chat 协议的流式源解码与目标编码（FR-PROTO-015 / FR-PROTO-020）。
package protocol

import (
	"fmt"
	"strings"
)

// ----------------------------- chat 作为上游 -----------------------------

// pushChat 解码 chat 的流式 chunk（choices[].delta，usage 在最终 chunk）。
func (s *stStream) pushChat(data []byte) ([][]byte, error) {
	o, ok := stDecodeObject(data)
	if !ok {
		return nil, s.invalidResponse("chat stream event is not a JSON object")
	}
	if o["error"] != nil {
		return nil, s.invalidResponse("upstream chat stream reported an error")
	}
	s.noteID(stStr(o["id"]))
	if u, ok := stChatUsageFrom(o["usage"]); ok {
		s.setUsage(u)
	}
	var out [][]byte
	choices := stList(o["choices"])
	for _, raw := range choices {
		c := stMap(raw)
		if idx := stIndex(c["index"]); idx != 0 {
			// 多候选无法无损映射到单候选目标（FR-PROTO-014）。
			return nil, s.unsupported("multiple chat choices cannot be converted")
		}
		d := stMap(c["delta"])
		if stStr(d["refusal"]) != "" {
			// FR-PROTO-014：拒绝语义按思考/拒绝类诊断码处理。
			return nil, s.reasoningUnsupported("chat refusal delta cannot be converted")
		}
		if d["reasoning_signature"] != nil {
			// FR-PROTO-016：签名思考不可跨协议。
			return nil, s.reasoningUnsupported("signed chat reasoning cannot be converted")
		}
		if v, exists := d["reasoning_content"]; exists && v != nil {
			text, ok := stString(v)
			if !ok {
				return nil, s.invalidResponse("chat reasoning_content delta is not a string")
			}
			frames, err := s.addReasoning(text)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		}
		if v, exists := d["content"]; exists && v != nil {
			text, ok := stString(v)
			if !ok {
				return nil, s.unsupported("non-text chat content delta cannot be converted")
			}
			frames, err := s.addText(text)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		}
		for pos, rawCall := range stList(d["tool_calls"]) {
			t := stMap(rawCall)
			fn := stMap(t["function"])
			key := fmt.Sprintf("call:%d", stIndex(t["index"]))
			if _, has := t["index"]; !has {
				// 无 index 时按本 chunk 内的位置稳定编号，避免不同调用相互覆盖。
				key = fmt.Sprintf("call:pos:%d", pos)
			}
			id := stStr(t["id"])
			name := stStr(fn["name"])
			if id != "" || name != "" {
				frames, err := s.callStart(key, id, name)
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
			}
			if v, exists := fn["arguments"]; exists && v != nil {
				args, ok := stString(v)
				if !ok {
					return nil, s.invalidResponse("chat tool arguments delta is not a string")
				}
				frames, err := s.callDelta(key, args)
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
			}
		}
		if finish := stStr(c["finish_reason"]); finish != "" {
			mapped, err := s.chatFinish(finish)
			if err != nil {
				return nil, err
			}
			if err := s.setFinish(mapped); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// chatFinish 把 chat finish_reason 映射为规范终止原因；未知原因 → terminal_state_unsupported。
func (s *stStream) chatFinish(finish string) (string, error) {
	switch finish {
	case "stop":
		return "stop", nil
	case "length":
		return "length", nil
	case "tool_calls", "function_call":
		return "tool_calls", nil
	case "content_filter":
		return "content_filter", nil
	}
	return "", s.terminalUnsupported("unsupported chat finish_reason")
}

// stChatUsageFrom 提取 chat usage：prompt_tokens 含缓存读取，换算成规范用量。
func stChatUsageFrom(v any) (stUsage, bool) {
	u := stMap(v)
	if len(u) == 0 {
		return stUsage{}, false
	}
	prompt := stIntPtr(u["prompt_tokens"])
	cached := stIntPtr(stMap(u["prompt_tokens_details"])["cached_tokens"])
	out := stUsage{
		Input:     stSub(prompt, cached),
		Output:    stIntPtr(u["completion_tokens"]),
		CacheRead: cached,
	}
	return out, out.any()
}

// ----------------------------- chat 作为目标 -----------------------------

// emitChatText 输出 chat 文本增量 chunk。
func (s *stStream) emitChatText(delta string) ([][]byte, error) {
	return [][]byte{s.chatChunk(map[string]any{"content": delta}, nil)}, nil
}

// emitChatReasoning 输出 chat 明文思考增量（reasoning_content）。
func (s *stStream) emitChatReasoning(delta string) ([][]byte, error) {
	return [][]byte{s.chatChunk(map[string]any{"reasoning_content": delta}, nil)}, nil
}

// emitChatCallStart 输出工具调用首个 chunk（带 id/type/name）。
func (s *stStream) emitChatCallStart(idx int, c *stCall) ([][]byte, error) {
	call := map[string]any{
		"index":    idx,
		"id":       c.id,
		"type":     "function",
		"function": map[string]any{"name": c.name, "arguments": ""},
	}
	return [][]byte{s.chatChunk(map[string]any{"tool_calls": []any{call}}, nil)}, nil
}

// emitChatCallDelta 输出工具参数增量 chunk（仅 index + arguments）。
func (s *stStream) emitChatCallDelta(idx int, delta string) ([][]byte, error) {
	call := map[string]any{
		"index":    idx,
		"function": map[string]any{"arguments": delta},
	}
	return [][]byte{s.chatChunk(map[string]any{"tool_calls": []any{call}}, nil)}, nil
}

// chatChunk 构造一个 choices[0] chunk；finish 非 nil 时写入 finish_reason。
func (s *stStream) chatChunk(delta map[string]any, finish any) []byte {
	return stWire("", map[string]any{
		"id":      s.id,
		"object":  "chat.completion.chunk",
		"created": s.createdAt,
		"model":   s.publicModel,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	})
}

// finishChat 补齐 chat 终止序列：finish chunk（+ usage chunk）+ data: [DONE]，各恰好一次。
func (s *stStream) finishChat(finish string, usage map[string]any) ([][]byte, error) {
	out, err := s.ensureStart()
	if err != nil {
		return nil, err
	}
	// 无参数工具调用：首块 arguments 为空，收尾补空对象，避免客户端拿到非法 arguments 文本。
	for i, c := range s.calls {
		if strings.TrimSpace(c.args.String()) == "" {
			out = append(out, s.chatChunk(map[string]any{
				"tool_calls": []any{map[string]any{"index": i, "function": map[string]any{"arguments": "{}"}}},
			}, nil))
		}
	}
	out = append(out, stWire("", map[string]any{
		"id":      s.id,
		"object":  "chat.completion.chunk",
		"created": s.createdAt,
		"model":   s.publicModel,
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}},
	}))
	if len(usage) > 0 {
		out = append(out, stWire("", map[string]any{
			"id":      s.id,
			"object":  "chat.completion.chunk",
			"created": s.createdAt,
			"model":   s.publicModel,
			"choices": []any{},
			"usage":   usage,
		}))
	}
	out = append(out, []byte("data: [DONE]\n\n"))
	return out, nil
}
