// messages（Anthropic）协议的流式源解码与目标编码（FR-PROTO-015 / FR-PROTO-016 / FR-PROTO-020）。
package protocol

import "fmt"

// ----------------------------- messages 作为上游 -----------------------------

// pushMessages 解码 messages 的流式事件：message_start / content_block_* / message_delta / message_stop。
func (s *stStream) pushMessages(event string, data []byte) ([][]byte, error) {
	o, ok := stDecodeObject(data)
	if !ok {
		return nil, s.invalidResponse("messages stream event is not a JSON object")
	}
	typ := stStr(o["type"])
	if typ == "" {
		typ = event
	}
	if o["error"] != nil || typ == "error" {
		return nil, s.invalidResponse("upstream messages stream reported an error")
	}
	var out [][]byte
	switch typ {
	case "message_start":
		m := stMap(o["message"])
		s.noteID(stStr(m["id"]))
		if u, ok := stMessagesUsageFrom(m["usage"]); ok {
			s.setUsage(u)
		}
	case "content_block_start":
		block := stMap(o["content_block"])
		key := fmt.Sprintf("block:%d", stIndex(o["index"]))
		switch stStr(block["type"]) {
		case "text":
			text, ok := stString(block["text"])
			if !ok {
				return nil, s.invalidResponse("messages text block start has invalid text")
			}
			frames, err := s.addText(text)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		case "thinking":
			if block["signature"] != nil {
				// FR-PROTO-016：带签名的思考不可跨协议。
				return nil, s.reasoningUnsupported("signed messages thinking block cannot be converted")
			}
			thinking, ok := stString(block["thinking"])
			if !ok {
				return nil, s.invalidResponse("messages thinking block start has invalid thinking")
			}
			frames, err := s.addReasoning(thinking)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		case "redacted_thinking":
			// FR-PROTO-016：redacted 思考不可跨协议。
			return nil, s.reasoningUnsupported("redacted messages thinking cannot be converted")
		case "tool_use":
			frames, err := s.callStart(key, stStr(block["id"]), stStr(block["name"]))
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
			// 若起始块直接带了非空 input，当作参数增量发出。
			if input, ok := stString(block["input"]); ok {
				if input != "" {
					frames, err := s.callDelta(key, input)
					if err != nil {
						return nil, err
					}
					out = append(out, frames...)
				}
			} else if input := stMap(block["input"]); len(input) > 0 {
				frames, err := s.callDelta(key, string(stMarshal(input)))
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
			}
		default:
			// 服务端工具块（server_tool_use / web_search_tool_result 等）只走原生路径（FR-PROTO-018）。
			return nil, s.unsupported("messages content block type cannot be converted")
		}
	case "content_block_delta":
		d := stMap(o["delta"])
		key := fmt.Sprintf("block:%d", stIndex(o["index"]))
		switch dtyp := stStr(d["type"]); dtyp {
		case "text_delta":
			text, ok := stString(d["text"])
			if !ok {
				return nil, s.invalidResponse("messages text_delta has invalid text")
			}
			frames, err := s.addText(text)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		case "thinking_delta":
			thinking, ok := stString(d["thinking"])
			if !ok {
				return nil, s.invalidResponse("messages thinking_delta has invalid thinking")
			}
			frames, err := s.addReasoning(thinking)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		case "signature_delta":
			// FR-PROTO-016：签名思考不可跨协议。
			return nil, s.reasoningUnsupported("signed messages thinking cannot be converted")
		case "input_json_delta":
			partial, ok := stString(d["partial_json"])
			if !ok {
				return nil, s.invalidResponse("messages input_json_delta has invalid partial_json")
			}
			frames, err := s.callDelta(key, partial)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		case "citation_delta":
			return nil, s.unsupported("messages citation delta cannot be converted")
		default:
			return nil, s.unsupported("messages content delta type cannot be converted")
		}
	case "content_block_stop":
		// 块关闭由目标状态机自行管理；源块关闭不产生客户端事件。
	case "message_delta":
		if u, ok := stMessagesUsageFrom(o["usage"]); ok {
			s.setUsage(u)
		}
		stop := stStr(stMap(o["delta"])["stop_reason"])
		if stop != "" {
			mapped, err := s.messagesStopReason(stop)
			if err != nil {
				return nil, err
			}
			if err := s.setFinish(mapped); err != nil {
				return nil, err
			}
		}
	case "message_stop":
		// 上游终止事件会喂给 Push；目标终止帧统一在 End 补齐，避免重复。
	case "ping":
	case "error":
		return nil, s.invalidResponse("upstream messages stream reported an error")
	default:
		return nil, s.unsupported("unsupported messages stream event")
	}
	return out, nil
}

// messagesStopReason 把 Anthropic stop_reason 映射为规范终止原因。
func (s *stStream) messagesStopReason(stop string) (string, error) {
	switch stop {
	case "end_turn", "stop_sequence":
		return "stop", nil
	case "tool_use":
		return "tool_calls", nil
	case "max_tokens", "model_context_window_exceeded":
		return "length", nil
	case "refusal":
		return "content_filter", nil
	}
	return "", s.terminalUnsupported("unsupported messages stop_reason")
}

// stMessagesUsageFrom 提取 messages usage；Anthropic 口径 input_tokens 不含缓存读取。
func stMessagesUsageFrom(v any) (stUsage, bool) {
	u := stMap(v)
	if len(u) == 0 {
		return stUsage{}, false
	}
	out := stUsage{
		Input:      stIntPtr(u["input_tokens"]),
		Output:     stIntPtr(u["output_tokens"]),
		CacheRead:  stIntPtr(u["cache_read_input_tokens"]),
		CacheWrite: stIntPtr(u["cache_creation_input_tokens"]),
	}
	return out, out.any()
}

// ----------------------------- messages 作为目标 -----------------------------

// messagesOpenBlock 关闭当前块并开启新块；块必须顺序出现，交错不可表达。
func (s *stStream) messagesOpenBlock(key string, block map[string]any) ([][]byte, error) {
	if s.openBlock == key {
		return nil, nil
	}
	if s.closedBlock[key] {
		return nil, s.unsupported("interleaved messages content blocks cannot be converted")
	}
	var out [][]byte
	if s.openBlock != "" {
		prev := s.openBlock
		idx := s.blockIndex[prev]
		s.closedBlock[prev] = true
		s.openBlock = ""
		out = append(out, stWire("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}))
	}
	idx, ok := s.blockIndex[key]
	if !ok {
		idx = s.nextBlock
		s.blockIndex[key] = idx
		s.nextBlock++
	}
	s.openBlock = key
	out = append(out, stWire("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": block}))
	return out, nil
}

// emitMessagesText 输出 text 内容块增量。
func (s *stStream) emitMessagesText(delta string) ([][]byte, error) {
	out, err := s.messagesOpenBlock("text", map[string]any{"type": "text", "text": ""})
	if err != nil {
		return nil, err
	}
	out = append(out, stWire("content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": s.blockIndex["text"],
		"delta": map[string]any{"type": "text_delta", "text": delta},
	}))
	return out, nil
}

// emitMessagesReasoning 输出无签名 thinking 内容块增量（FR-PROTO-016）。
func (s *stStream) emitMessagesReasoning(delta string) ([][]byte, error) {
	out, err := s.messagesOpenBlock("reasoning", map[string]any{"type": "thinking", "thinking": ""})
	if err != nil {
		return nil, err
	}
	out = append(out, stWire("content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": s.blockIndex["reasoning"],
		"delta": map[string]any{"type": "thinking_delta", "thinking": delta},
	}))
	return out, nil
}

// emitMessagesCallStart 开启 tool_use 内容块。
func (s *stStream) emitMessagesCallStart(c *stCall) ([][]byte, error) {
	return s.messagesOpenBlock(c.key, map[string]any{
		"type":  "tool_use",
		"id":    c.id,
		"name":  c.name,
		"input": map[string]any{},
	})
}

// emitMessagesCallDelta 输出 input_json_delta；块已关闭时的交错增量拒绝。
func (s *stStream) emitMessagesCallDelta(key, delta string) ([][]byte, error) {
	if s.closedBlock[key] || s.openBlock != key {
		return nil, s.unsupported("interleaved tool arguments cannot be converted")
	}
	return [][]byte{stWire("content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": s.blockIndex[key],
		"delta": map[string]any{"type": "input_json_delta", "partial_json": delta},
	})}, nil
}

// finishMessages 补齐 messages 终止序列：关闭未结束块 + message_delta + message_stop，各恰好一次。
func (s *stStream) finishMessages(finish string, usage map[string]any) ([][]byte, error) {
	out, err := s.ensureStart()
	if err != nil {
		return nil, err
	}
	if s.openBlock != "" {
		idx := s.blockIndex[s.openBlock]
		s.closedBlock[s.openBlock] = true
		s.openBlock = ""
		out = append(out, stWire("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}))
	}
	stopReason := "end_turn"
	switch finish {
	case "length":
		stopReason = "max_tokens"
	case "tool_calls":
		stopReason = "tool_use"
	case "content_filter":
		stopReason = "refusal"
	}
	delta := map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
	}
	if len(usage) > 0 {
		delta["usage"] = usage
	}
	out = append(out, stWire("message_delta", delta), stWire("message_stop", map[string]any{"type": "message_stop"}))
	return out, nil
}
