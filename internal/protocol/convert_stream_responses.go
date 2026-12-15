// responses（OpenAI Responses）协议的流式源解码与目标编码
// （FR-PROTO-015 / FR-PROTO-016 / FR-PROTO-020）。
package protocol

import (
	"fmt"
	"strings"
)

// ----------------------------- responses 作为上游 -----------------------------

// pushResponses 解码 responses 的流式事件（type 字段区分事件）。
func (s *stStream) pushResponses(data []byte) ([][]byte, error) {
	o, ok := stDecodeObject(data)
	if !ok {
		return nil, s.invalidResponse("responses stream event is not a JSON object")
	}
	typ := stStr(o["type"])
	if o["error"] != nil || typ == "error" {
		return nil, s.invalidResponse("upstream responses stream reported an error")
	}
	var out [][]byte
	switch typ {
	case "response.created":
		resp := stMap(o["response"])
		s.noteID(stStr(resp["id"]))
	case "response.in_progress":
	case "response.output_item.added":
		item := stMap(o["item"])
		key := fmt.Sprintf("item:%d", stIndex(o["output_index"]))
		switch ityp := stStr(item["type"]); ityp {
		case "function_call":
			id := stStr(item["call_id"])
			if id == "" {
				id = stStr(item["id"])
			}
			frames, err := s.callStart(key, id, stStr(item["name"]))
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
			if args := stStr(item["arguments"]); args != "" {
				frames, err := s.callDelta(key, args)
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
			}
		case "message":
			// 文本增量随后由 response.output_text.delta 给出。
		case "reasoning":
			// FR-PROTO-016：加密思考不可跨协议；明文 summary 由 summary_text.delta 给出。
			if stStr(item["encrypted_content"]) != "" {
				return nil, s.reasoningUnsupported("encrypted responses reasoning cannot be converted")
			}
		default:
			// 服务端工具/内置工具项（web_search_call 等）只走原生路径（FR-PROTO-018）。
			return nil, s.unsupported("responses output item type cannot be converted")
		}
	case "response.output_text.delta":
		delta, ok := stString(o["delta"])
		if !ok {
			return nil, s.invalidResponse("responses output_text.delta has invalid delta")
		}
		frames, err := s.addText(delta)
		if err != nil {
			return nil, err
		}
		out = append(out, frames...)
	case "response.function_call_arguments.delta":
		delta, ok := stString(o["delta"])
		if !ok {
			return nil, s.invalidResponse("responses function_call_arguments.delta has invalid delta")
		}
		key := fmt.Sprintf("item:%d", stIndex(o["output_index"]))
		frames, err := s.callDelta(key, delta)
		if err != nil {
			return nil, err
		}
		out = append(out, frames...)
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		delta, ok := stString(o["delta"])
		if !ok {
			return nil, s.invalidResponse("responses reasoning delta has invalid delta")
		}
		frames, err := s.addReasoning(delta)
		if err != nil {
			return nil, err
		}
		out = append(out, frames...)
	case "response.refusal.delta":
		// FR-PROTO-014：拒绝语义按思考/拒绝类诊断码处理。
		return nil, s.reasoningUnsupported("responses refusal delta cannot be converted")
	case "response.completed", "response.incomplete":
		frames, err := s.applyResponsesFinal(o)
		if err != nil {
			return nil, err
		}
		out = append(out, frames...)
	case "response.failed":
		return nil, s.terminalUnsupported("responses response.failed cannot be mapped")
	case "response.output_item.done", "response.content_part.added", "response.content_part.done",
		"response.output_text.done", "response.function_call_arguments.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
		"response.reasoning_summary_text.done", "response.output_text.annotation.added":
		// 结构性收尾事件：不携带新的内容语义，实际内容由 delta 与终止事件承载。
	default:
		return nil, s.unsupported("unsupported responses stream event")
	}
	return out, nil
}

// applyResponsesFinal 处理 response.completed / response.incomplete：
// 提取终止原因与 usage，并补齐只在终止事件里出现的尾部内容（一次性给出的上游）。
func (s *stStream) applyResponsesFinal(o map[string]any) ([][]byte, error) {
	resp := stMap(o["response"])
	if len(resp) == 0 {
		return nil, s.invalidResponse("responses terminal event has no response object")
	}
	s.noteID(stStr(resp["id"]))
	if u, ok := stResponsesUsageFrom(resp["usage"]); ok {
		s.setUsage(u)
	}
	status := stStr(resp["status"])
	reason := stStr(stMap(resp["incomplete_details"])["reason"])
	switch status {
	case "completed":
		if err := s.setFinish("stop"); err != nil {
			return nil, err
		}
	case "incomplete":
		switch reason {
		case "max_output_tokens":
			if err := s.setFinish("length"); err != nil {
				return nil, err
			}
		case "content_filter":
			if err := s.setFinish("content_filter"); err != nil {
				return nil, err
			}
		default:
			return nil, s.terminalUnsupported("unsupported responses incomplete reason")
		}
	default:
		return nil, s.terminalUnsupported("unsupported responses terminal status")
	}

	var out [][]byte
	for i, raw := range stList(resp["output"]) {
		item := stMap(raw)
		switch ityp := stStr(item["type"]); ityp {
		case "message":
			var text strings.Builder
			for _, rawPart := range stList(item["content"]) {
				part := stMap(rawPart)
				switch stStr(part["type"]) {
				case "output_text":
					text.WriteString(stStr(part["text"]))
				case "refusal":
					return nil, s.reasoningUnsupported("responses refusal content cannot be converted")
				default:
					return nil, s.unsupported("responses message content part cannot be converted")
				}
			}
			frames, err := s.reconcileText(text.String())
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		case "reasoning":
			if stStr(item["encrypted_content"]) != "" {
				return nil, s.reasoningUnsupported("encrypted responses reasoning cannot be converted")
			}
			var text strings.Builder
			for _, rawPart := range stList(item["summary"]) {
				part := stMap(rawPart)
				switch stStr(part["type"]) {
				case "summary_text", "":
					text.WriteString(stStr(part["text"]))
				default:
					return nil, s.unsupported("responses reasoning summary part cannot be converted")
				}
			}
			for _, rawPart := range stList(item["content"]) {
				part := stMap(rawPart)
				if stStr(part["type"]) != "reasoning_text" {
					return nil, s.unsupported("responses reasoning content part cannot be converted")
				}
				text.WriteString(stStr(part["text"]))
			}
			frames, err := s.reconcileReasoning(text.String())
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
		case "function_call":
			key := fmt.Sprintf("item:%d", i)
			id := stStr(item["call_id"])
			if id == "" {
				id = stStr(item["id"])
			}
			name := stStr(item["name"])
			args := stStr(item["arguments"])
			if idx, seen := s.callIndex[key]; seen {
				c := s.calls[idx]
				if args == "" {
					continue
				}
				if !strings.HasPrefix(args, c.args.String()) {
					return nil, s.invalidResponse("streamed tool arguments disagree with terminal item")
				}
				frames, err := s.callDelta(key, strings.TrimPrefix(args, c.args.String()))
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
				continue
			}
			frames, err := s.callStart(key, id, name)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
			if args != "" {
				frames, err := s.callDelta(key, args)
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
			}
		default:
			return nil, s.unsupported("responses output item type cannot be converted")
		}
	}
	return out, nil
}

// reconcileText 校验流式文本与终止事件一致，并补齐只在终止事件出现的尾部。
func (s *stStream) reconcileText(full string) ([][]byte, error) {
	seen := s.text.String()
	if !strings.HasPrefix(full, seen) {
		return nil, s.invalidResponse("streamed text disagrees with terminal response")
	}
	return s.addText(strings.TrimPrefix(full, seen))
}

// reconcileReasoning 校验流式思考与终止事件一致，并补齐尾部。
func (s *stStream) reconcileReasoning(full string) ([][]byte, error) {
	seen := s.reasoning.String()
	if !strings.HasPrefix(full, seen) {
		return nil, s.invalidResponse("streamed reasoning disagrees with terminal response")
	}
	return s.addReasoning(strings.TrimPrefix(full, seen))
}

// stResponsesUsageFrom 提取 responses usage：input_tokens 含缓存读取，换算成规范用量。
func stResponsesUsageFrom(v any) (stUsage, bool) {
	u := stMap(v)
	if len(u) == 0 {
		return stUsage{}, false
	}
	input := stIntPtr(u["input_tokens"])
	cached := stIntPtr(stMap(u["input_tokens_details"])["cached_tokens"])
	out := stUsage{
		Input:     stSub(input, cached),
		Output:    stIntPtr(u["output_tokens"]),
		CacheRead: cached,
	}
	return out, out.any()
}

// ----------------------------- responses 作为目标 -----------------------------

// responsesObject 构造 responses 对象骨架（起始与终止事件共用）。
func (s *stStream) responsesObject(status string) map[string]any {
	return map[string]any{
		"id":         s.id,
		"object":     "response",
		"created_at": s.createdAt,
		"status":     status,
		"model":      s.publicModel,
		"output":     []any{},
	}
}

// emitResponsesText 输出 message 输出项及文本增量。
func (s *stStream) emitResponsesText(delta string) ([][]byte, error) {
	var out [][]byte
	itemID := "msg_" + s.id
	if s.textIdx < 0 {
		s.textIdx = len(s.items)
		s.items = append(s.items, stRespItem{kind: "text", index: s.textIdx})
		out = append(out,
			stWire("response.output_item.added", map[string]any{
				"type":         "response.output_item.added",
				"output_index": s.textIdx,
				"item": map[string]any{
					"id": itemID, "type": "message", "role": "assistant",
					"status": "in_progress", "content": []any{},
				},
			}),
			stWire("response.content_part.added", map[string]any{
				"type": "response.content_part.added", "item_id": itemID,
				"output_index": s.textIdx, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
			}),
		)
	}
	out = append(out, stWire("response.output_text.delta", map[string]any{
		"type": "response.output_text.delta", "item_id": itemID,
		"output_index": s.textIdx, "content_index": 0, "delta": delta,
	}))
	return out, nil
}

// emitResponsesReasoning 输出 reasoning 输出项（summary_text 明文）及思考增量。
func (s *stStream) emitResponsesReasoning(delta string) ([][]byte, error) {
	var out [][]byte
	itemID := "rs_" + s.id
	if s.reasonIdx < 0 {
		s.reasonIdx = len(s.items)
		s.items = append(s.items, stRespItem{kind: "reasoning", index: s.reasonIdx})
		out = append(out,
			stWire("response.output_item.added", map[string]any{
				"type":         "response.output_item.added",
				"output_index": s.reasonIdx,
				"item":         map[string]any{"id": itemID, "type": "reasoning", "summary": []any{}},
			}),
			stWire("response.reasoning_summary_part.added", map[string]any{
				"type": "response.reasoning_summary_part.added", "item_id": itemID,
				"output_index": s.reasonIdx, "summary_index": 0,
				"part": map[string]any{"type": "summary_text", "text": ""},
			}),
		)
	}
	out = append(out, stWire("response.reasoning_summary_text.delta", map[string]any{
		"type": "response.reasoning_summary_text.delta", "item_id": itemID,
		"output_index": s.reasonIdx, "summary_index": 0, "delta": delta,
	}))
	return out, nil
}

// responsesCallItem 查找工具调用对应的输出项下标。
func (s *stStream) responsesCallItem(key string) (int, bool) {
	for _, it := range s.items {
		if it.kind == "call" && it.key == key {
			return it.index, true
		}
	}
	return 0, false
}

// emitResponsesCallStart 输出 function_call 输出项。
func (s *stStream) emitResponsesCallStart(c *stCall) ([][]byte, error) {
	idx := len(s.items)
	s.items = append(s.items, stRespItem{kind: "call", key: c.key, index: idx})
	return [][]byte{stWire("response.output_item.added", map[string]any{
		"type":         "response.output_item.added",
		"output_index": idx,
		"item": map[string]any{
			"id": "fc_" + c.id, "type": "function_call", "call_id": c.id,
			"name": c.name, "arguments": "", "status": "in_progress",
		},
	})}, nil
}

// emitResponsesCallDelta 输出工具参数增量。
func (s *stStream) emitResponsesCallDelta(c *stCall, delta string) ([][]byte, error) {
	idx, ok := s.responsesCallItem(c.key)
	if !ok {
		return nil, s.invalidResponse("tool call item missing before arguments")
	}
	return [][]byte{stWire("response.function_call_arguments.delta", map[string]any{
		"type": "response.function_call_arguments.delta", "item_id": "fc_" + c.id,
		"output_index": idx, "delta": delta,
	})}, nil
}

// finishResponses 补齐 responses 终止序列：各输出项 done 事件 + response.completed/incomplete。
// 终止事件恰好一次；截断类终止状态映射为 response.incomplete（FR-PROTO-020）。
func (s *stStream) finishResponses(finish string, usage map[string]any) ([][]byte, error) {
	out, err := s.ensureStart()
	if err != nil {
		return nil, err
	}
	status := "completed"
	typ := "response.completed"
	incompleteReason := ""
	switch finish {
	case "length":
		status, typ, incompleteReason = "incomplete", "response.incomplete", "max_output_tokens"
	case "content_filter":
		status, typ, incompleteReason = "incomplete", "response.incomplete", "content_filter"
	}
	output := make([]any, 0, len(s.items))
	for _, it := range s.items {
		switch it.kind {
		case "text":
			itemID := "msg_" + s.id
			text := s.text.String()
			part := map[string]any{"type": "output_text", "text": text, "annotations": []any{}}
			item := map[string]any{
				"id": itemID, "type": "message", "role": "assistant",
				"status": status, "content": []any{part},
			}
			out = append(out,
				stWire("response.output_text.done", map[string]any{
					"type": "response.output_text.done", "item_id": itemID,
					"output_index": it.index, "content_index": 0, "text": text,
				}),
				stWire("response.content_part.done", map[string]any{
					"type": "response.content_part.done", "item_id": itemID,
					"output_index": it.index, "content_index": 0, "part": part,
				}),
				stWire("response.output_item.done", map[string]any{
					"type": "response.output_item.done", "output_index": it.index, "item": item,
				}),
			)
			output = append(output, item)
		case "reasoning":
			itemID := "rs_" + s.id
			text := s.reasoning.String()
			part := map[string]any{"type": "summary_text", "text": text}
			item := map[string]any{
				"id": itemID, "type": "reasoning", "summary": []any{part},
			}
			out = append(out,
				stWire("response.reasoning_summary_text.done", map[string]any{
					"type": "response.reasoning_summary_text.done", "item_id": itemID,
					"output_index": it.index, "summary_index": 0, "text": text,
				}),
				stWire("response.reasoning_summary_part.done", map[string]any{
					"type": "response.reasoning_summary_part.done", "item_id": itemID,
					"output_index": it.index, "summary_index": 0, "part": part,
				}),
				stWire("response.output_item.done", map[string]any{
					"type": "response.output_item.done", "output_index": it.index, "item": item,
				}),
			)
			output = append(output, item)
		case "call":
			c := s.calls[s.callIndex[it.key]]
			args := stCallFinalArgs(c)
			item := map[string]any{
				"id": "fc_" + c.id, "type": "function_call", "call_id": c.id,
				"name": c.name, "arguments": args, "status": status,
			}
			out = append(out,
				stWire("response.function_call_arguments.done", map[string]any{
					"type": "response.function_call_arguments.done", "item_id": "fc_" + c.id,
					"output_index": it.index, "arguments": args,
				}),
				stWire("response.output_item.done", map[string]any{
					"type": "response.output_item.done", "output_index": it.index, "item": item,
				}),
			)
			output = append(output, item)
		}
	}
	resp := s.responsesObject(status)
	resp["output"] = output
	if incompleteReason != "" {
		resp["incomplete_details"] = map[string]any{"reason": incompleteReason}
	}
	if len(usage) > 0 {
		resp["usage"] = usage
	}
	out = append(out, stWire(typ, map[string]any{"type": typ, "response": resp}))
	return out, nil
}
