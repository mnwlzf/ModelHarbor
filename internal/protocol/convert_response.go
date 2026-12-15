package protocol

import (
	"encoding/json"
	"fmt"
	"time"
)

// 非流式响应方向成对桥（FR-PROTO-013 / FR-PROTO-014 / FR-PROTO-016 / plan-m3 §2.2）：
//
//   - 文本、明文思考（chat reasoning_content / 无签名 messages thinking / responses reasoning.summary）、
//     函数调用、usage、终止原因、ID 互转；公开模型名写回 publicModel（FR-PROTO-008）；
//   - 签名/加密/redacted/Gemini thought → reasoning_unsupported；
//   - 非法工具参数 → tool_arguments_invalid；
//   - 缓存写入（仅 messages 能表达）在目标非 messages 且 >0 时 → cache_usage_unrepresentable；
//   - 无法映射的终止原因 → terminal_state_unsupported；
//   - 服务端工具块、refusal、标注/引用、多候选、日志概率等不可表达语义 → unsupported_semantics；
//   - 响应侧媒体（音频/图片等）→ media_unsupported（Media=true）。

func cvDecodeResponse(d cvDir, from Kind, o map[string]any) (cvResponse, error) {
	switch from {
	case KindChat:
		return cvDecodeChatResponse(d, o)
	case KindMessages:
		return cvDecodeMessagesResponse(d, o)
	case KindResponses:
		return cvDecodeResponsesResponse(d, o)
	case KindGemini:
		return cvDecodeGeminiResponse(d, o)
	}
	return cvResponse{}, d.invalidResponse("unsupported protocol")
}

func cvEncodeResponse(d cvDir, to Kind, r cvResponse) (map[string]any, error) {
	switch to {
	case KindChat:
		return cvEncodeChatResponse(d, r)
	case KindMessages:
		return cvEncodeMessagesResponse(d, r)
	case KindResponses:
		return cvEncodeResponsesResponse(d, r)
	case KindGemini:
		return cvEncodeGeminiResponse(d, r)
	}
	return nil, d.invalidResponse("unsupported protocol")
}

// cvFinalizeResponse 统一收尾：ID 缺省、终止原因归一、工具调用参数校验。
// 有工具调用但上游报 stop 时归为 tool_calls（与参考实现一致，目标协议据此填 tool_use 等）。
func cvFinalizeResponse(d cvDir, r *cvResponse) error {
	if r.ID == "" {
		r.ID = "converted"
	}
	switch r.Finish {
	case "stop":
		if len(r.Calls) > 0 {
			r.Finish = "tool_calls"
		}
	case "length", "tool_calls", "content_filter":
	default:
		return d.terminalUnsupported("finish reason cannot be translated")
	}
	for i := range r.Calls {
		if r.Calls[i].ID == "" || r.Calls[i].Name == "" {
			return d.invalidResponse("tool call identity is incomplete")
		}
		if !json.Valid([]byte(r.Calls[i].Arguments)) {
			return d.toolArgsInvalid("tool call arguments are not valid JSON")
		}
	}
	return nil
}

// cvReadResponseID 读取源响应 ID（chat/messages/responses 的 id，gemini 的 responseId）。
// 缺失或空串返回 ""（cvFinalizeResponse 补稳定默认值 "converted"）；类型非法按 invalid_response 拒绝。
func cvReadResponseID(d cvDir, o map[string]any, key, what string) (string, error) {
	v := o[key]
	if v == nil {
		return "", nil
	}
	s, ok := cvAsString(v)
	if !ok {
		return "", d.invalidResponse(what + " must be a string")
	}
	return s, nil
}

// cvCreatedAt 是响应里 created / created_at 的时间戳（秒）。
func cvCreatedAt() int64 { return time.Now().Unix() }

// ----------------------------- usage 公共辅助 -----------------------------

func cvUsageObject(d cvDir, o map[string]any) (map[string]any, error) {
	v := o["usage"]
	if v == nil {
		return nil, nil
	}
	m, ok := cvAsMap(v)
	if !ok {
		return nil, d.invalidResponse("usage must be an object")
	}
	return m, nil
}

func cvOptionalCount(d cvDir, o map[string]any, key string) (*int64, error) {
	v := o[key]
	if v == nil {
		return nil, nil
	}
	n, ok := cvNonNegativeInt(v)
	if !ok {
		return nil, d.invalidResponse("usage." + key + " must be a non-negative integer")
	}
	return &n, nil
}

func cvOptionalSubMap(d cvDir, o map[string]any, key string) (map[string]any, error) {
	v := o[key]
	if v == nil {
		return nil, nil
	}
	m, ok := cvAsMap(v)
	if !ok {
		return nil, d.invalidResponse("usage." + key + " must be an object")
	}
	return m, nil
}

// ----------------------------- chat 响应 -----------------------------

func cvChatFinish(d cvDir, finish string) (string, error) {
	switch finish {
	case "stop":
		return "stop", nil
	case "length":
		return "length", nil
	case "tool_calls", "function_call":
		return "tool_calls", nil
	case "content_filter":
		return "content_filter", nil
	case "":
		return "", d.terminalUnsupported("chat finish_reason is missing")
	default:
		return "", d.terminalUnsupported("chat finish_reason cannot be translated: " + finish)
	}
}

func cvDecodeChatResponse(d cvDir, o map[string]any) (cvResponse, error) {
	var r cvResponse
	id, err := cvReadResponseID(d, o, "id", "id")
	if err != nil {
		return r, err
	}
	r.ID = id
	choicesRaw, ok := o["choices"]
	if !ok || choicesRaw == nil {
		return r, d.invalidResponse("chat response is missing choices")
	}
	choices, ok := cvAsList(choicesRaw)
	if !ok {
		return r, d.invalidResponse("choices must be an array")
	}
	switch len(choices) {
	case 0:
		return r, d.invalidResponse("chat response has no choices")
	case 1:
	default:
		return r, d.unsupported("conversion requires exactly one choice")
	}
	choice, ok := cvAsMap(choices[0])
	if !ok {
		return r, d.invalidResponse("choices[0] must be an object")
	}
	// logprobs 没有跨协议等价物：非空即拒绝，不静默丢弃。
	if choice["logprobs"] != nil {
		return r, d.unsupported("choice logprobs cannot be translated")
	}
	msg, ok := cvAsMap(choice["message"])
	if !ok {
		return r, d.invalidResponse("choices[0].message must be an object")
	}
	if err := cvDecodeChatResponseMessage(d, msg, &r); err != nil {
		return r, err
	}
	finishRaw := ""
	if fv := choice["finish_reason"]; fv != nil {
		s, ok := cvAsString(fv)
		if !ok {
			return r, d.invalidResponse("finish_reason must be a string")
		}
		finishRaw = s
	}
	finish, err := cvChatFinish(d, finishRaw)
	if err != nil {
		return r, err
	}
	r.Finish = finish
	if err := cvDecodeChatUsage(d, o, &r); err != nil {
		return r, err
	}
	if err := cvFinalizeResponse(d, &r); err != nil {
		return r, err
	}
	return r, nil
}

// cvDecodeChatResponseMessage 解码 chat 响应 message：仅 content / reasoning_content /
// tool_calls 可表达；其余字段要么有明确拒绝码，要么按未知字段拒绝（FR-PROTO-014）。
func cvDecodeChatResponseMessage(d cvDir, m map[string]any, r *cvResponse) error {
	if m["refusal"] != nil {
		return d.unsupported("refusal cannot be translated")
	}
	if m["reasoning_signature"] != nil {
		return d.reasoningUnsupported("signed reasoning requires the native protocol")
	}
	if m["reasoning"] != nil || m["reasoning_details"] != nil || m["thinking"] != nil {
		return d.reasoningUnsupported("unsupported reasoning carrier; only reasoning_content is translated")
	}
	if m["audio"] != nil {
		return d.mediaUnsupported("audio output cannot be translated")
	}
	if m["function_call"] != nil {
		return d.unsupported("legacy function_call cannot be translated")
	}
	if err := cvEmptyOnly(d, m, "annotations", d.invalidResponse); err != nil {
		return err
	}
	if bad := cvUnknownField(m,
		"role", "content", "tool_calls", "reasoning_content", "annotations",
		"refusal", "reasoning_signature", "reasoning", "reasoning_details", "thinking", "audio", "function_call",
	); bad != "" {
		return d.unsupported("chat message field cannot be translated: " + bad)
	}
	text, err := cvDecodeChatResponseContent(d, m["content"])
	if err != nil {
		return err
	}
	r.Text = text
	if rc := m["reasoning_content"]; rc != nil {
		s, ok := cvAsString(rc)
		if !ok {
			return d.invalidResponse("reasoning_content must be a string")
		}
		r.Reasoning = s
	}
	if tcs := m["tool_calls"]; tcs != nil {
		list, ok := cvAsList(tcs)
		if !ok {
			return d.invalidResponse("tool_calls must be an array")
		}
		state := newCVIDState()
		for _, raw := range list {
			c, ok := cvAsMap(raw)
			if !ok {
				return d.invalidResponse("tool_calls items must be objects")
			}
			if bad := cvUnknownField(c, "id", "type", "function", "index"); bad != "" {
				return d.unsupported("tool call field cannot be translated: " + bad)
			}
			if tv := c["type"]; tv != nil {
				if s, ok := cvAsString(tv); !ok || s != "function" {
					return d.unsupported("only function tool calls can be translated")
				}
			}
			fn, ok := cvAsMap(c["function"])
			if !ok {
				return d.invalidResponse("tool_calls[].function must be an object")
			}
			if bad := cvUnknownField(fn, "name", "arguments"); bad != "" {
				return d.unsupported("tool call function field cannot be translated: " + bad)
			}
			name, _ := cvAsString(fn["name"])
			if name == "" {
				return d.invalidResponse("tool call function name is required")
			}
			args, ok := cvAsString(fn["arguments"])
			if !ok {
				return d.toolArgsInvalid("tool call arguments must be a JSON string")
			}
			if !json.Valid([]byte(args)) {
				return d.toolArgsInvalid("tool call arguments are not valid JSON")
			}
			id, _ := cvAsString(c["id"])
			if cv := c["id"]; cv != nil {
				if _, ok := cvAsString(cv); !ok {
					return d.invalidResponse("tool call id must be a string")
				}
			}
			r.Calls = append(r.Calls, cvToolCall{ID: state.addCall(id, name), Name: name, Arguments: args})
		}
	}
	return nil
}

func cvDecodeChatResponseContent(d cvDir, raw any) (string, error) {
	if raw == nil {
		return "", nil
	}
	switch c := raw.(type) {
	case string:
		return c, nil
	case []any:
		text := ""
		for _, v := range c {
			part, ok := cvAsMap(v)
			if !ok {
				return "", d.invalidResponse("chat content parts must be objects")
			}
			typ, _ := cvAsString(part["type"])
			switch typ {
			case "text":
				if bad := cvUnknownField(part, "type", "text", "annotations", "logprobs"); bad != "" {
					return "", d.unsupported("content part field cannot be translated: " + bad)
				}
				if err := cvEmptyOnly(d, part, "annotations", d.invalidResponse); err != nil {
					return "", err
				}
				if part["logprobs"] != nil {
					return "", d.unsupported("logprobs cannot be translated")
				}
				s, ok := cvAsString(part["text"])
				if !ok {
					return "", d.invalidResponse("text content part requires a string text")
				}
				text += s
			case "refusal":
				return "", d.unsupported("refusal cannot be translated")
			case "audio", "output_audio":
				return "", d.mediaUnsupported("audio output cannot be translated")
			default:
				if cvMediaTypes[typ] {
					return "", d.mediaUnsupported("response media cannot be translated: " + typ)
				}
				return "", d.unsupported("chat content part type cannot be translated: " + typ)
			}
		}
		return text, nil
	default:
		return "", d.invalidResponse("chat message content must be a string, array or null")
	}
}

func cvDecodeChatUsage(d cvDir, o map[string]any, r *cvResponse) error {
	um, err := cvUsageObject(d, o)
	if err != nil || um == nil {
		return err
	}
	prompt, err := cvOptionalCount(d, um, "prompt_tokens")
	if err != nil {
		return err
	}
	completion, err := cvOptionalCount(d, um, "completion_tokens")
	if err != nil {
		return err
	}
	var cached *int64
	pd, err := cvOptionalSubMap(d, um, "prompt_tokens_details")
	if err != nil {
		return err
	}
	if pd != nil {
		if cached, err = cvOptionalCount(d, pd, "cached_tokens"); err != nil {
			return err
		}
	}
	u := &cvUsage{Output: completion, CacheRead: cached}
	if prompt != nil {
		if cached != nil {
			if *cached > *prompt {
				return d.invalidResponse("cached tokens exceed prompt tokens")
			}
			v := *prompt - *cached
			u.Input = &v
		} else {
			v := *prompt
			u.Input = &v
		}
	}
	if cvUsageNonEmpty(u) {
		r.Usage = u
	}
	return nil
}

// ----------------------------- messages 响应 -----------------------------

func cvMessagesFinish(d cvDir, finish string) (string, error) {
	switch finish {
	case "", "end_turn", "stop_sequence":
		return "stop", nil
	case "max_tokens":
		return "length", nil
	case "tool_use":
		return "tool_calls", nil
	case "refusal":
		return "content_filter", nil
	default:
		return "", d.terminalUnsupported("messages stop_reason cannot be translated: " + finish)
	}
}

func cvDecodeMessagesResponse(d cvDir, o map[string]any) (cvResponse, error) {
	var r cvResponse
	id, err := cvReadResponseID(d, o, "id", "id")
	if err != nil {
		return r, err
	}
	r.ID = id
	if err := cvDecodeMessagesBlocks(d, o["content"], &r); err != nil {
		return r, err
	}
	finishRaw := ""
	if fv := o["stop_reason"]; fv != nil {
		s, ok := cvAsString(fv)
		if !ok {
			return r, d.invalidResponse("stop_reason must be a string")
		}
		finishRaw = s
	}
	finish, err := cvMessagesFinish(d, finishRaw)
	if err != nil {
		return r, err
	}
	r.Finish = finish
	if err := cvDecodeMessagesUsage(d, o, &r); err != nil {
		return r, err
	}
	if err := cvFinalizeResponse(d, &r); err != nil {
		return r, err
	}
	return r, nil
}

func cvDecodeMessagesBlocks(d cvDir, raw any, r *cvResponse) error {
	if raw == nil {
		return nil
	}
	blocks, ok := cvAsList(raw)
	if !ok {
		return d.invalidResponse("content must be an array")
	}
	state := newCVIDState()
	for _, v := range blocks {
		b, ok := cvAsMap(v)
		if !ok {
			return d.invalidResponse("content blocks must be objects")
		}
		typ, _ := cvAsString(b["type"])
		switch typ {
		case "text":
			if bad := cvUnknownField(b, "type", "text", "citations"); bad != "" {
				return d.unsupported("text block field cannot be translated: " + bad)
			}
			if err := cvEmptyOnly(d, b, "citations", d.invalidResponse); err != nil {
				return err
			}
			s, ok := cvAsString(b["text"])
			if !ok {
				if b["text"] != nil {
					return d.invalidResponse("text block requires a string text")
				}
				s = ""
			}
			r.Text += s
		case "thinking":
			// 只有无签名明文 thinking 可跨协议；带 signature 的思考必须走原生协议（FR-PROTO-016）。
			if b["signature"] != nil {
				return d.reasoningUnsupported("signed thinking requires the native protocol")
			}
			if bad := cvUnknownField(b, "type", "thinking", "signature"); bad != "" {
				return d.unsupported("thinking block field cannot be translated: " + bad)
			}
			s, ok := cvAsString(b["thinking"])
			if !ok {
				if b["thinking"] != nil {
					return d.invalidResponse("thinking block requires a string thinking")
				}
				s = ""
			}
			r.Reasoning += s
		case "redacted_thinking":
			return d.reasoningUnsupported("redacted thinking requires the native protocol")
		case "tool_use":
			if bad := cvUnknownField(b, "type", "id", "name", "input"); bad != "" {
				return d.unsupported("tool_use block field cannot be translated: " + bad)
			}
			name, _ := cvAsString(b["name"])
			if name == "" {
				return d.invalidResponse("tool_use.name is required")
			}
			id, _ := cvAsString(b["id"])
			if v := b["id"]; v != nil {
				if _, ok := cvAsString(v); !ok {
					return d.invalidResponse("tool_use.id must be a string")
				}
			}
			args := "{}"
			if iv := b["input"]; iv != nil {
				if _, ok := cvAsMap(iv); !ok {
					return d.toolArgsInvalid("tool_use.input must be a JSON object")
				}
				args = string(cvRawJSON(iv))
			}
			r.Calls = append(r.Calls, cvToolCall{ID: state.addCall(id, name), Name: name, Arguments: args})
		case "server_tool_use", "web_search_tool_result", "web_fetch_tool_result", "mcp_tool_use", "mcp_tool_result", "container_upload":
			// FR-PROTO-018：响应侧服务端工具块只在原生协议放行；跨协议转换没有等价表达。
			return d.unsupported("server tool response block cannot be translated: " + typ)
		case "refusal":
			return d.unsupported("refusal cannot be translated")
		default:
			if cvMediaTypes[typ] {
				return d.mediaUnsupported("response media cannot be translated: " + typ)
			}
			return d.unsupported("messages content block type cannot be translated: " + typ)
		}
	}
	return nil
}

func cvDecodeMessagesUsage(d cvDir, o map[string]any, r *cvResponse) error {
	um, err := cvUsageObject(d, o)
	if err != nil || um == nil {
		return err
	}
	u := &cvUsage{}
	if u.Input, err = cvOptionalCount(d, um, "input_tokens"); err != nil {
		return err
	}
	if u.Output, err = cvOptionalCount(d, um, "output_tokens"); err != nil {
		return err
	}
	if u.CacheRead, err = cvOptionalCount(d, um, "cache_read_input_tokens"); err != nil {
		return err
	}
	// cache_creation 分桶优先（5m/1h 之和）；缺失时回退到扁平 cache_creation_input_tokens。
	details, err := cvOptionalSubMap(d, um, "cache_creation")
	if err != nil {
		return err
	}
	if details != nil {
		a, err := cvOptionalCount(d, details, "ephemeral_5m_input_tokens")
		if err != nil {
			return err
		}
		b, err := cvOptionalCount(d, details, "ephemeral_1h_input_tokens")
		if err != nil {
			return err
		}
		if a != nil || b != nil {
			u.CacheWrite = cvSumCounts(a, b)
		}
	}
	if u.CacheWrite == nil {
		if u.CacheWrite, err = cvOptionalCount(d, um, "cache_creation_input_tokens"); err != nil {
			return err
		}
	}
	if cvUsageNonEmpty(u) {
		r.Usage = u
	}
	return nil
}

// ----------------------------- responses 响应 -----------------------------

func cvDecodeResponsesResponse(d cvDir, o map[string]any) (cvResponse, error) {
	var r cvResponse
	id, err := cvReadResponseID(d, o, "id", "id")
	if err != nil {
		return r, err
	}
	r.ID = id
	statusRaw := o["status"]
	if statusRaw == nil {
		return r, d.terminalUnsupported("responses status is missing")
	}
	status, ok := cvAsString(statusRaw)
	if !ok {
		return r, d.invalidResponse("status must be a string")
	}
	switch status {
	case "completed":
		r.Finish = "stop"
	case "incomplete":
		detRaw := o["incomplete_details"]
		if detRaw == nil {
			return r, d.terminalUnsupported("responses incomplete_details is missing")
		}
		details, ok := cvAsMap(detRaw)
		if !ok {
			return r, d.invalidResponse("incomplete_details must be an object")
		}
		reason, _ := cvAsString(details["reason"])
		switch reason {
		case "max_output_tokens", "max_tokens":
			r.Finish = "length"
		case "content_filter", "content_filtered", "safety", "blocked":
			r.Finish = "content_filter"
		default:
			return r, d.terminalUnsupported("responses incomplete reason cannot be translated")
		}
	default:
		return r, d.terminalUnsupported("responses status cannot be translated: " + status)
	}
	if o["error"] != nil {
		return r, d.invalidResponse("responses body carries an error object")
	}
	if err := cvDecodeResponsesOutput(d, o["output"], &r); err != nil {
		return r, err
	}
	if err := cvDecodeResponsesUsage(d, o, &r); err != nil {
		return r, err
	}
	if err := cvFinalizeResponse(d, &r); err != nil {
		return r, err
	}
	return r, nil
}

func cvDecodeResponsesOutput(d cvDir, raw any, r *cvResponse) error {
	if raw == nil {
		return nil
	}
	items, ok := cvAsList(raw)
	if !ok {
		return d.invalidResponse("output must be an array")
	}
	state := newCVIDState()
	for _, v := range items {
		item, ok := cvAsMap(v)
		if !ok {
			return d.invalidResponse("output items must be objects")
		}
		typ, _ := cvAsString(item["type"])
		switch typ {
		case "message":
			if bad := cvUnknownField(item, "type", "id", "status", "role", "content"); bad != "" {
				return d.unsupported("message item field cannot be translated: " + bad)
			}
			text, err := cvDecodeResponsesOutputContent(d, item["content"])
			if err != nil {
				return err
			}
			r.Text += text
		case "function_call":
			if bad := cvUnknownField(item, "type", "id", "status", "call_id", "name", "arguments"); bad != "" {
				return d.unsupported("function_call item field cannot be translated: " + bad)
			}
			name, _ := cvAsString(item["name"])
			if name == "" {
				return d.invalidResponse("function_call.name is required")
			}
			args, ok := cvAsString(item["arguments"])
			if !ok {
				return d.toolArgsInvalid("function_call.arguments must be a JSON string")
			}
			if !json.Valid([]byte(args)) {
				return d.toolArgsInvalid("function_call arguments are not valid JSON")
			}
			id, _ := cvAsString(item["call_id"])
			if cv := item["call_id"]; cv != nil {
				if _, ok := cvAsString(cv); !ok {
					return d.invalidResponse("function_call.call_id must be a string")
				}
			}
			r.Calls = append(r.Calls, cvToolCall{ID: state.addCall(id, name), Name: name, Arguments: args})
		case "reasoning":
			thought, err := cvDecodeResponsesReasoningOutputItem(d, item)
			if err != nil {
				return err
			}
			r.Reasoning += thought
		case "web_search_call", "file_search_call", "computer_call", "computer_call_output",
			"code_interpreter_call", "image_generation_call", "mcp_call", "mcp_list_tools",
			"mcp_approval_request", "local_shell_call", "custom_tool_call", "custom_tool_call_output",
			"apply_patch_call", "apply_patch_call_output", "item_reference":
			// FR-PROTO-018：响应侧服务端工具项只在原生协议放行。
			return d.unsupported("server/provider tool item cannot be translated: " + typ)
		default:
			if cvMediaTypes[typ] {
				return d.mediaUnsupported("response media item cannot be translated: " + typ)
			}
			return d.unsupported("responses output item type cannot be translated: " + typ)
		}
	}
	return nil
}

// cvDecodeResponsesReasoningOutputItem 只接受明文 summary_text；encrypted_content、
// 原始 reasoning content、其它 summary 类型都拒绝（FR-PROTO-016）。
func cvDecodeResponsesReasoningOutputItem(d cvDir, item map[string]any) (string, error) {
	if item["encrypted_content"] != nil {
		return "", d.reasoningUnsupported("encrypted reasoning requires the native protocol")
	}
	if item["content"] != nil {
		return "", d.reasoningUnsupported("raw reasoning content cannot be translated; only summary text is supported")
	}
	if bad := cvUnknownField(item, "type", "id", "status", "summary", "encrypted_content", "content"); bad != "" {
		return "", d.unsupported("reasoning item field cannot be translated: " + bad)
	}
	summaryRaw := item["summary"]
	if summaryRaw == nil {
		return "", nil
	}
	parts, ok := cvAsList(summaryRaw)
	if !ok {
		return "", d.invalidResponse("reasoning.summary must be an array")
	}
	var out string
	for _, v := range parts {
		part, ok := cvAsMap(v)
		if !ok {
			return "", d.invalidResponse("reasoning.summary parts must be objects")
		}
		if typ, _ := cvAsString(part["type"]); typ != "summary_text" {
			return "", d.reasoningUnsupported("unsupported reasoning summary type")
		}
		if bad := cvUnknownField(part, "type", "text"); bad != "" {
			return "", d.unsupported("reasoning summary field cannot be translated: " + bad)
		}
		s, ok := cvAsString(part["text"])
		if !ok {
			return "", d.invalidResponse("reasoning summary text must be a string")
		}
		out += s
	}
	return out, nil
}

func cvDecodeResponsesOutputContent(d cvDir, raw any) (string, error) {
	if raw == nil {
		return "", nil
	}
	switch c := raw.(type) {
	case string:
		return c, nil
	case []any:
		text := ""
		for _, v := range c {
			part, ok := cvAsMap(v)
			if !ok {
				return "", d.invalidResponse("output content parts must be objects")
			}
			typ, _ := cvAsString(part["type"])
			switch typ {
			case "output_text", "text", "input_text":
				if bad := cvUnknownField(part, "type", "text", "annotations", "logprobs"); bad != "" {
					return "", d.unsupported("output_text field cannot be translated: " + bad)
				}
				if err := cvEmptyOnly(d, part, "annotations", d.invalidResponse); err != nil {
					return "", err
				}
				if part["logprobs"] != nil {
					return "", d.unsupported("logprobs cannot be translated")
				}
				s, ok := cvAsString(part["text"])
				if !ok {
					return "", d.invalidResponse("output_text requires a string text")
				}
				text += s
			case "refusal":
				return "", d.unsupported("refusal cannot be translated")
			default:
				if cvMediaTypes[typ] {
					return "", d.mediaUnsupported("response media cannot be translated: " + typ)
				}
				return "", d.unsupported("output content part type cannot be translated: " + typ)
			}
		}
		return text, nil
	default:
		return "", d.invalidResponse("message content must be a string or array")
	}
}

func cvDecodeResponsesUsage(d cvDir, o map[string]any, r *cvResponse) error {
	um, err := cvUsageObject(d, o)
	if err != nil || um == nil {
		return err
	}
	input, err := cvOptionalCount(d, um, "input_tokens")
	if err != nil {
		return err
	}
	output, err := cvOptionalCount(d, um, "output_tokens")
	if err != nil {
		return err
	}
	var cached *int64
	details, err := cvOptionalSubMap(d, um, "input_tokens_details")
	if err != nil {
		return err
	}
	if details != nil {
		if cached, err = cvOptionalCount(d, details, "cached_tokens"); err != nil {
			return err
		}
	}
	u := &cvUsage{Output: output, CacheRead: cached}
	if input != nil {
		if cached != nil {
			if *cached > *input {
				return d.invalidResponse("cached tokens exceed input tokens")
			}
			v := *input - *cached
			u.Input = &v
		} else {
			v := *input
			u.Input = &v
		}
	}
	if cvUsageNonEmpty(u) {
		r.Usage = u
	}
	return nil
}

// ----------------------------- gemini 响应 -----------------------------

func cvDecodeGeminiResponse(d cvDir, o map[string]any) (cvResponse, error) {
	var r cvResponse
	id, err := cvReadResponseID(d, o, "responseId", "responseId")
	if err != nil {
		return r, err
	}
	r.ID = id
	if err := cvDecodeGeminiCandidates(d, o, &r); err != nil {
		return r, err
	}
	if err := cvDecodeGeminiUsage(d, o, &r); err != nil {
		return r, err
	}
	if err := cvFinalizeResponse(d, &r); err != nil {
		return r, err
	}
	return r, nil
}

func cvDecodeGeminiCandidates(d cvDir, o map[string]any, r *cvResponse) error {
	raw := o["candidates"]
	var candidates []any
	if raw != nil {
		var ok bool
		candidates, ok = cvAsList(raw)
		if !ok {
			return d.invalidResponse("candidates must be an array")
		}
	}
	var promptFeedback map[string]any
	if pv := o["promptFeedback"]; pv != nil {
		m, ok := cvAsMap(pv)
		if !ok {
			return d.invalidResponse("promptFeedback must be an object")
		}
		promptFeedback = m
	}
	blockReason := ""
	if promptFeedback != nil {
		if br := promptFeedback["blockReason"]; br != nil {
			s, ok := cvAsString(br)
			if !ok {
				return d.invalidResponse("promptFeedback.blockReason must be a string")
			}
			blockReason = s
		}
	}
	if len(candidates) == 0 {
		// 请求被安全策略拦截时 Gemini 只回 promptFeedback（无 candidate），映射为 content_filter。
		if blockReason != "" {
			r.Finish = "content_filter"
			return nil
		}
		return d.invalidResponse("Gemini response has no candidates")
	}
	if len(candidates) > 1 {
		return d.unsupported("conversion requires exactly one candidate")
	}
	candidate, ok := cvAsMap(candidates[0])
	if !ok {
		return d.invalidResponse("candidates[0] must be an object")
	}
	if bad := cvUnknownField(candidate, "index", "content", "finishReason", "safetyRatings", "tokenCount", "avgLogprobs"); bad != "" {
		return d.unsupported("candidate field cannot be translated: " + bad)
	}
	if contentRaw := candidate["content"]; contentRaw != nil {
		content, ok := cvAsMap(contentRaw)
		if !ok {
			return d.invalidResponse("candidate content must be an object")
		}
		if bad := cvUnknownField(content, "role", "parts"); bad != "" {
			return d.unsupported("candidate content field cannot be translated: " + bad)
		}
		if pv := content["parts"]; pv != nil {
			parts, ok := cvAsList(pv)
			if !ok {
				return d.invalidResponse("candidate content parts must be an array")
			}
			state := newCVIDState()
			for _, praw := range parts {
				part, ok := cvAsMap(praw)
				if !ok {
					return d.invalidResponse("candidate parts must contain objects")
				}
				if tv := part["thought"]; tv != nil {
					b, ok := cvAsBool(tv)
					if !ok {
						return d.invalidResponse("part.thought must be a boolean")
					}
					if b {
						return d.reasoningUnsupported("Gemini thought cannot be translated")
					}
				}
				if part["thoughtSignature"] != nil {
					return d.reasoningUnsupported("Gemini thought signature cannot be translated")
				}
				if part["fileData"] != nil || part["file_data"] != nil {
					return d.mediaUnsupported("Gemini fileData references cannot be translated")
				}
				if part["inlineData"] != nil || part["inline_data"] != nil {
					return d.mediaUnsupported("Gemini inline image output cannot be converted")
				}
				if part["executableCode"] != nil || part["codeExecutionResult"] != nil {
					return d.unsupported("Gemini code execution parts cannot be translated")
				}
				hasText := part["text"] != nil
				hasCall := part["functionCall"] != nil
				if hasText && hasCall {
					return d.invalidResponse("Gemini part mixes text and a function call")
				}
				switch {
				case hasText:
					if bad := cvUnknownField(part, "text", "thought", "thoughtSignature"); bad != "" {
						return d.unsupported("Gemini part field cannot be translated: " + bad)
					}
					s, ok := cvAsString(part["text"])
					if !ok {
						return d.invalidResponse("Gemini text part requires a string text")
					}
					r.Text += s
				case hasCall:
					if bad := cvUnknownField(part, "functionCall", "thought", "thoughtSignature"); bad != "" {
						return d.unsupported("Gemini part field cannot be translated: " + bad)
					}
					fc, ok := cvAsMap(part["functionCall"])
					if !ok {
						return d.invalidResponse("functionCall must be an object")
					}
					if bad := cvUnknownField(fc, "id", "name", "args"); bad != "" {
						return d.unsupported("functionCall field cannot be translated: " + bad)
					}
					name, _ := cvAsString(fc["name"])
					if name == "" {
						return d.invalidResponse("functionCall.name is required")
					}
					args := "{}"
					if av := fc["args"]; av != nil {
						if _, ok := cvAsMap(av); !ok {
							return d.invalidResponse("functionCall.args must be a JSON object")
						}
						args = string(cvRawJSON(av))
					}
					id, _ := cvAsString(fc["id"])
					if iv := fc["id"]; iv != nil {
						if _, ok := cvAsString(iv); !ok {
							return d.invalidResponse("functionCall.id must be a string")
						}
					}
					r.Calls = append(r.Calls, cvToolCall{ID: state.addCall(id, name), Name: name, Arguments: args})
				default:
					if bad := cvUnknownField(part, "thought", "thoughtSignature"); bad != "" {
						return d.unsupported("Gemini part field cannot be translated: " + bad)
					}
					return d.unsupported("unsupported Gemini response part")
				}
			}
		}
	}
	finishRaw := ""
	if fv := candidate["finishReason"]; fv != nil {
		s, ok := cvAsString(fv)
		if !ok {
			return d.invalidResponse("finishReason must be a string")
		}
		finishRaw = s
	}
	switch finishRaw {
	case "", "FINISH_REASON_UNSPECIFIED", "STOP":
		r.Finish = "stop"
	case "MAX_TOKENS":
		r.Finish = "length"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		r.Finish = "content_filter"
	default:
		return d.terminalUnsupported("Gemini finishReason cannot be translated: " + finishRaw)
	}
	return nil
}

func cvDecodeGeminiUsage(d cvDir, o map[string]any, r *cvResponse) error {
	var um map[string]any
	if uv := o["usageMetadata"]; uv != nil {
		m, ok := cvAsMap(uv)
		if !ok {
			return d.invalidResponse("usageMetadata must be an object")
		}
		um = m
	}
	if um == nil {
		return nil
	}
	prompt, err := cvOptionalCount(d, um, "promptTokenCount")
	if err != nil {
		return err
	}
	candidates, err := cvOptionalCount(d, um, "candidatesTokenCount")
	if err != nil {
		return err
	}
	thoughts, err := cvOptionalCount(d, um, "thoughtsTokenCount")
	if err != nil {
		return err
	}
	cached, err := cvOptionalCount(d, um, "cachedContentTokenCount")
	if err != nil {
		return err
	}
	u := &cvUsage{CacheRead: cached, Output: cvSumCounts(candidates, thoughts)}
	if prompt != nil {
		if cached != nil {
			if *cached > *prompt {
				return d.invalidResponse("cached tokens exceed prompt tokens")
			}
			v := *prompt - *cached
			u.Input = &v
		} else {
			v := *prompt
			u.Input = &v
		}
	}
	if cvUsageNonEmpty(u) {
		r.Usage = u
	}
	return nil
}

// ============================== 目标编码 ==============================

// cvFinishForTarget 把规范终止原因映射为 chat / messages 的取值；responses / gemini 单独处理。
func cvFinishForTarget(d cvDir, target Kind, finish string) (string, error) {
	switch target {
	case KindChat:
		switch finish {
		case "stop", "length", "tool_calls", "content_filter":
			return finish, nil
		}
	case KindMessages:
		switch finish {
		case "stop":
			return "end_turn", nil
		case "length":
			return "max_tokens", nil
		case "tool_calls":
			return "tool_use", nil
		case "content_filter":
			return "refusal", nil
		}
	}
	return "", d.terminalUnsupported("finish reason cannot be mapped to target protocol")
}

// cvCheckCacheWriteRepresentable：缓存写入计数只有 messages 能单独表达（cache_creation_input_tokens）。
// 源给了 >0 的缓存写入而目标不是 messages 时，按 cache_usage_unrepresentable 拒绝（plan-m3 §2.2）。
// 参考实现会把写入折进输入计数；本重写按规格拒绝（见交付说明的偏差登记）。
func cvCheckCacheWriteRepresentable(d cvDir, target Kind, u *cvUsage) error {
	if u == nil || target == KindMessages {
		return nil
	}
	if u.CacheWrite != nil && *u.CacheWrite > 0 {
		return d.cacheUsageUnrepresentable("cache write usage cannot be represented by target protocol")
	}
	return nil
}

// cvAttachUsage 把规范用量写到目标响应的 usage / usageMetadata；源未报任何用量时不写空 usage。
func cvAttachUsage(d cvDir, target Kind, out map[string]any, r cvResponse) (map[string]any, error) {
	u := r.Usage
	if !cvUsageNonEmpty(u) {
		return out, nil
	}
	if err := cvCheckCacheWriteRepresentable(d, target, u); err != nil {
		return nil, err
	}
	body := map[string]any{}
	set := func(k string, v *int64) {
		if v != nil {
			body[k] = *v
		}
	}
	switch target {
	case KindChat:
		// chat 的 prompt_tokens 含缓存读取（PROP-001 §8.1）：prompt = 非缓存输入 + 缓存读取 + 缓存写入。
		prompt := cvSumCounts(u.Input, u.CacheRead, u.CacheWrite)
		set("prompt_tokens", prompt)
		set("completion_tokens", u.Output)
		if prompt != nil && u.Output != nil {
			body["total_tokens"] = *prompt + *u.Output
		}
		if u.CacheRead != nil {
			body["prompt_tokens_details"] = map[string]any{"cached_tokens": *u.CacheRead}
		}
	case KindMessages:
		set("input_tokens", u.Input)
		set("output_tokens", u.Output)
		set("cache_read_input_tokens", u.CacheRead)
		set("cache_creation_input_tokens", u.CacheWrite)
	case KindResponses:
		input := cvSumCounts(u.Input, u.CacheRead, u.CacheWrite)
		set("input_tokens", input)
		set("output_tokens", u.Output)
		if input != nil && u.Output != nil {
			body["total_tokens"] = *input + *u.Output
		}
		if u.CacheRead != nil {
			body["input_tokens_details"] = map[string]any{"cached_tokens": *u.CacheRead}
		}
	case KindGemini:
		prompt := cvSumCounts(u.Input, u.CacheRead, u.CacheWrite)
		set("promptTokenCount", prompt)
		set("candidatesTokenCount", u.Output)
		set("cachedContentTokenCount", u.CacheRead)
		if prompt != nil && u.Output != nil {
			body["totalTokenCount"] = *prompt + *u.Output
		}
	}
	if len(body) == 0 {
		return out, nil
	}
	if target == KindGemini {
		out["usageMetadata"] = body
	} else {
		out["usage"] = body
	}
	return out, nil
}

func cvEncodeChatResponse(d cvDir, r cvResponse) (map[string]any, error) {
	msg := map[string]any{"role": "assistant", "content": r.Text}
	if r.Reasoning != "" {
		msg["reasoning_content"] = r.Reasoning
	}
	if len(r.Calls) > 0 {
		calls := []any{}
		for _, c := range r.Calls {
			if c.ID == "" || c.Name == "" {
				return nil, d.invalidResponse("tool call identity is incomplete")
			}
			if !json.Valid([]byte(c.Arguments)) {
				return nil, d.toolArgsInvalid("tool call arguments are not valid JSON")
			}
			calls = append(calls, map[string]any{
				"id":   c.ID,
				"type": "function",
				"function": map[string]any{
					"name":      c.Name,
					"arguments": c.Arguments,
				},
			})
		}
		msg["tool_calls"] = calls
	}
	finish, err := cvFinishForTarget(d, KindChat, r.Finish)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"id":     r.ID,
		"object": "chat.completion",
		// created 是 OpenAI ChatCompletion 的必备字段（SDK 反序列化依赖）；取当前秒。
		"created": cvCreatedAt(),
		"model":   r.Model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       msg,
			"finish_reason": finish,
		}},
	}
	return cvAttachUsage(d, KindChat, out, r)
}

func cvEncodeMessagesResponse(d cvDir, r cvResponse) (map[string]any, error) {
	blocks := []any{}
	if r.Reasoning != "" {
		// FR-PROTO-016：无签名明文 thinking 块。
		blocks = append(blocks, map[string]any{"type": "thinking", "thinking": r.Reasoning})
	}
	if r.Text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": r.Text})
	}
	for _, c := range r.Calls {
		if c.ID == "" || c.Name == "" {
			return nil, d.invalidResponse("tool call identity is incomplete")
		}
		input, err := cvToolArgumentsObject(d, c.Arguments)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": input})
	}
	stopReason, err := cvFinishForTarget(d, KindMessages, r.Finish)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"id":            r.ID,
		"type":          "message",
		"role":          "assistant",
		"model":         r.Model,
		"content":       blocks,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
	}
	return cvAttachUsage(d, KindMessages, out, r)
}

func cvEncodeResponsesResponse(d cvDir, r cvResponse) (map[string]any, error) {
	output := []any{}
	if r.Reasoning != "" {
		output = append(output, map[string]any{
			"type":    "reasoning",
			"id":      "rs_" + r.ID,
			"summary": []any{map[string]any{"type": "summary_text", "text": r.Reasoning}},
		})
	}
	if r.Text != "" {
		output = append(output, map[string]any{
			"id":     "msg_" + r.ID,
			"type":   "message",
			"role":   "assistant",
			"status": "completed",
			"content": []any{map[string]any{
				"type":        "output_text",
				"text":        r.Text,
				"annotations": []any{},
			}},
		})
	}
	for i, c := range r.Calls {
		if c.ID == "" || c.Name == "" {
			return nil, d.invalidResponse("tool call identity is incomplete")
		}
		if !json.Valid([]byte(c.Arguments)) {
			return nil, d.toolArgsInvalid("tool call arguments are not valid JSON")
		}
		output = append(output, map[string]any{
			"id":        fmt.Sprintf("fc_%s_%d", r.ID, i),
			"type":      "function_call",
			"status":    "completed",
			"call_id":   c.ID,
			"name":      c.Name,
			"arguments": c.Arguments,
		})
	}
	status := "completed"
	var incomplete any
	switch r.Finish {
	case "stop", "tool_calls":
	case "length":
		status = "incomplete"
		incomplete = map[string]any{"reason": "max_output_tokens"}
	case "content_filter":
		status = "incomplete"
		incomplete = map[string]any{"reason": "content_filter"}
	default:
		return nil, d.terminalUnsupported("finish reason cannot be mapped to responses")
	}
	out := map[string]any{
		"id":         r.ID,
		"object":     "response",
		"created_at": cvCreatedAt(),
		"model":      r.Model,
		"status":     status,
		"output":     output,
	}
	if incomplete != nil {
		out["incomplete_details"] = incomplete
	}
	return cvAttachUsage(d, KindResponses, out, r)
}

func cvEncodeGeminiResponse(d cvDir, r cvResponse) (map[string]any, error) {
	// FR-PROTO-016：明文思考不转换到 Gemini（Gemini 只承载 thought/signature 载体，本波拒绝）。
	if r.Reasoning != "" {
		return nil, d.reasoningUnsupported("plain reasoning cannot be represented by Gemini")
	}
	parts := []any{}
	if r.Text != "" {
		parts = append(parts, map[string]any{"text": r.Text})
	}
	for _, c := range r.Calls {
		if c.ID == "" || c.Name == "" {
			return nil, d.invalidResponse("tool call identity is incomplete")
		}
		args, err := cvToolArgumentsObject(d, c.Arguments)
		if err != nil {
			return nil, err
		}
		parts = append(parts, map[string]any{
			"functionCall": map[string]any{"id": c.ID, "name": c.Name, "args": args},
		})
	}
	finish := "STOP"
	switch r.Finish {
	case "stop", "tool_calls":
	case "length":
		finish = "MAX_TOKENS"
	case "content_filter":
		finish = "SAFETY"
	default:
		return nil, d.terminalUnsupported("finish reason cannot be mapped to Gemini")
	}
	out := map[string]any{
		"responseId":   r.ID,
		"modelVersion": r.Model,
		"candidates": []any{map[string]any{
			"index": 0,
			"content": map[string]any{
				"role":  "model",
				"parts": parts,
			},
			"finishReason": finish,
		}},
	}
	return cvAttachUsage(d, KindGemini, out, r)
}
