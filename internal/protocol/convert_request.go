package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 请求方向成对桥（FR-PROTO-013 / FR-PROTO-015 / FR-PROTO-014）：
//
//   - 解码：严格白名单（plan-m3 §2.2），非空未知字段/不支持能力 → *ConversionError，绝不静默丢弃；
//   - 编码：只写目标协议能表达的字段；目标表达不了（stop→responses、strict→messages/gemini、
//     明文思考→gemini）时拒绝而不是降级（FR-PROTO-014）。
//
// 每个协议一个 decode/encode 函数；跨协议组合由 ConvertRequest 直接配对调用，不经过全局 IR。

func cvDecodeRequest(d cvDir, from Kind, o map[string]any) (cvRequest, error) {
	switch from {
	case KindChat:
		return cvDecodeChatRequest(d, o)
	case KindMessages:
		return cvDecodeMessagesRequest(d, o)
	case KindResponses:
		return cvDecodeResponsesRequest(d, o)
	case KindGemini:
		return cvDecodeGeminiRequest(d, o)
	}
	return cvRequest{}, d.invalidRequest("unsupported protocol")
}

func cvEncodeRequest(d cvDir, to Kind, r cvRequest) (map[string]any, error) {
	switch to {
	case KindChat:
		return cvEncodeChatRequest(d, r)
	case KindMessages:
		return cvEncodeMessagesRequest(d, r)
	case KindResponses:
		return cvEncodeResponsesRequest(d, r)
	case KindGemini:
		return cvEncodeGeminiRequest(d, r)
	}
	return nil, d.invalidRequest("unsupported protocol")
}

// cvEmptyOnly 校验可选的"空列表"字段（annotations/citations）：null 或空数组无信息量；
// 非空或类型不对都拒绝（不能悄悄丢掉标注/引用）。
func cvEmptyOnly(d cvDir, o map[string]any, key string, malformed func(string) *ConversionError) error {
	v := o[key]
	if v == nil {
		return nil
	}
	arr, ok := cvAsList(v)
	if !ok {
		return malformed(key + " must be an array")
	}
	if len(arr) > 0 {
		return d.unsupported(key + " cannot be translated")
	}
	return nil
}

// ============================== chat 请求 ==============================

// chat 请求白名单（plan-m3 §2.2）：reasoning_effort、response_format、parallel_tool_calls、
// functions/function_call、n、presence_penalty、frequency_penalty、logprobs、seed、user 等一律拒绝。
func cvDecodeChatRequest(d cvDir, o map[string]any) (cvRequest, error) {
	var r cvRequest
	if err := cvCheckAllowed(d, o,
		"model", "stream", "messages", "temperature", "top_p",
		"max_tokens", "max_completion_tokens", "stop", "tools", "tool_choice", "stream_options",
	); err != nil {
		return r, err
	}
	if err := cvReadModel(d, o); err != nil {
		return r, err
	}
	var err error
	if r.Stream, err = cvReadStream(d, o); err != nil {
		return r, err
	}
	if r.Temperature, err = cvReadNumberField(d, o, "temperature"); err != nil {
		return r, err
	}
	if r.TopP, err = cvReadNumberField(d, o, "top_p"); err != nil {
		return r, err
	}
	// max_completion_tokens 是较新的名字；同时出现时以它为准（与参考实现一致）。
	if r.MaxTokens, err = cvReadMaxTokens(d, o, "max_completion_tokens", "max_tokens"); err != nil {
		return r, err
	}
	if r.Stop, err = cvReadStop(d, o, "stop", true); err != nil {
		return r, err
	}
	if err := cvDecodeChatStreamOptions(d, o); err != nil {
		return r, err
	}

	msgsRaw, ok := cvAsList(o["messages"])
	if !ok || len(msgsRaw) == 0 {
		return r, d.invalidRequest("messages must be a non-empty array")
	}
	state := newCVIDState()
	var systemParts []string
	for i, raw := range msgsRaw {
		m, ok := cvAsMap(raw)
		if !ok {
			return r, d.invalidRequest(fmt.Sprintf("messages[%d] must be an object", i))
		}
		role, ok := cvAsString(m["role"])
		if !ok || role == "" {
			return r, d.invalidRequest(fmt.Sprintf("messages[%d].role is required", i))
		}
		if err := cvCheckChatMessageFields(d, role, m); err != nil {
			return r, err
		}
		switch role {
		case "system", "developer":
			text, _, err := cvDecodeChatContent(d, m["content"], false)
			if err != nil {
				return r, err
			}
			systemParts = append(systemParts, text)
		case "user", "assistant", "tool":
			msg := cvMessage{Role: role}
			text, images, err := cvDecodeChatContent(d, m["content"], role != "tool")
			if err != nil {
				return r, err
			}
			msg.Text, msg.Images = text, images
			if role == "assistant" {
				if rc := m["reasoning_content"]; rc != nil {
					s, ok := cvAsString(rc)
					if !ok {
						return r, d.invalidRequest(fmt.Sprintf("messages[%d].reasoning_content must be a string", i))
					}
					msg.Reasoning = s
				}
				if tcRaw := m["tool_calls"]; tcRaw != nil {
					calls, ok := cvAsList(tcRaw)
					if !ok {
						return r, d.invalidRequest(fmt.Sprintf("messages[%d].tool_calls must be an array", i))
					}
					for j, craw := range calls {
						c, ok := cvAsMap(craw)
						if !ok {
							return r, d.invalidRequest(fmt.Sprintf("messages[%d].tool_calls[%d] must be an object", i, j))
						}
						if bad := cvUnknownField(c, "id", "type", "function", "index"); bad != "" {
							return r, d.unsupported("tool call field cannot be translated: " + bad)
						}
						typ, _ := cvAsString(c["type"])
						if typ == "" {
							return r, d.invalidRequest(fmt.Sprintf("messages[%d].tool_calls[%d].type is required", i, j))
						}
						if typ != "function" {
							return r, d.unsupported("only function tool calls can be translated")
						}
						fn, ok := cvAsMap(c["function"])
						if !ok {
							return r, d.invalidRequest(fmt.Sprintf("messages[%d].tool_calls[%d].function must be an object", i, j))
						}
						if bad := cvUnknownField(fn, "name", "arguments"); bad != "" {
							return r, d.unsupported("tool call function field cannot be translated: " + bad)
						}
						name, _ := cvAsString(fn["name"])
						if name == "" {
							return r, d.invalidRequest(fmt.Sprintf("messages[%d].tool_calls[%d].function.name is required", i, j))
						}
						args, ok := cvAsString(fn["arguments"])
						if !ok {
							return r, d.toolArgsInvalid("tool call arguments must be a JSON string")
						}
						if !json.Valid([]byte(args)) {
							return r, d.toolArgsInvalid("tool call arguments are not valid JSON")
						}
						id, _ := cvAsString(c["id"])
						if cv := c["id"]; cv != nil {
							if _, ok := cvAsString(cv); !ok {
								return r, d.invalidRequest(fmt.Sprintf("messages[%d].tool_calls[%d].id must be a string", i, j))
							}
						}
						msg.Calls = append(msg.Calls, cvToolCall{
							ID:        state.addCall(id, name),
							Name:      name,
							Arguments: args,
						})
					}
				}
			}
			if role == "tool" {
				if nv := m["name"]; nv != nil {
					name, ok := cvAsString(nv)
					if !ok {
						return r, d.invalidRequest(fmt.Sprintf("messages[%d].name must be a string", i))
					}
					msg.ToolName = name
				}
				explicit := ""
				if tv := m["tool_call_id"]; tv != nil {
					s, ok := cvAsString(tv)
					if !ok {
						return r, d.invalidRequest(fmt.Sprintf("messages[%d].tool_call_id must be a string", i))
					}
					explicit = s
				}
				msg.ToolID = state.resolveResultID(explicit)
			}
			r.Messages = append(r.Messages, msg)
		case "function":
			return r, d.unsupported("legacy function role cannot be translated")
		default:
			return r, d.invalidRequest("unsupported chat role: " + role)
		}
	}
	r.System = cvJoinNonEmpty(systemParts)
	if len(r.Messages) == 0 {
		return r, d.invalidRequest("conversation has no messages")
	}

	if toolsRaw := o["tools"]; toolsRaw != nil {
		list, ok := cvAsList(toolsRaw)
		if !ok {
			return r, d.invalidRequest("tools must be an array")
		}
		for j, traw := range list {
			t, ok := cvAsMap(traw)
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("tools[%d] must be an object", j))
			}
			typ, _ := cvAsString(t["type"])
			if typ == "" {
				return r, d.invalidRequest(fmt.Sprintf("tools[%d].type is required", j))
			}
			// FR-PROTO-017：服务端/provider 工具（web_search 等）只在原生路径透传，跨协议不承载。
			if typ != "function" {
				return r, d.unsupported("only function tool declarations can be translated")
			}
			if bad := cvUnknownField(t, "type", "function"); bad != "" {
				return r, d.unsupported("tool field cannot be translated: " + bad)
			}
			fn, ok := cvAsMap(t["function"])
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("tools[%d].function must be an object", j))
			}
			if bad := cvUnknownField(fn, "name", "description", "parameters", "strict"); bad != "" {
				return r, d.unsupported("function tool field cannot be translated: " + bad)
			}
			tool, err := cvDecodeTool(d, fn["name"], fn["description"], fn["parameters"], fn["strict"])
			if err != nil {
				return r, err
			}
			r.Tools = append(r.Tools, tool)
		}
	}
	tc, err := cvDecodeChatToolChoice(d, o["tool_choice"])
	if err != nil {
		return r, err
	}
	r.ToolChoice = tc
	return r, nil
}

// cvCheckChatMessageFields 校验 chat 消息对象的字段归属与白名单。
func cvCheckChatMessageFields(d cvDir, role string, m map[string]any) error {
	if m["reasoning_content"] != nil && role != "assistant" {
		return d.unsupported("reasoning_content is only valid on assistant messages")
	}
	if m["tool_calls"] != nil && role != "assistant" {
		return d.unsupported("tool_calls are only valid on assistant messages")
	}
	if m["tool_call_id"] != nil && role != "tool" {
		return d.unsupported("tool_call_id is only valid on tool messages")
	}
	if m["name"] != nil && role != "tool" {
		return d.unsupported("message name is only supported on tool messages")
	}
	if bad := cvUnknownField(m, "role", "content", "tool_calls", "tool_call_id", "reasoning_content", "name"); bad != "" {
		return d.unsupported("message field cannot be translated: " + bad)
	}
	return nil
}

// cvDecodeChatContent 解码 chat 消息 content（字符串或 text/image_url 数组）。
func cvDecodeChatContent(d cvDir, raw any, allowImages bool) (string, []cvImage, error) {
	if raw == nil {
		return "", nil, nil
	}
	switch c := raw.(type) {
	case string:
		return c, nil, nil
	case []any:
		text := ""
		var images []cvImage
		for _, v := range c {
			part, ok := cvAsMap(v)
			if !ok {
				return "", nil, d.invalidRequest("chat content parts must be objects")
			}
			typ, _ := cvAsString(part["type"])
			switch typ {
			case "text":
				if bad := cvUnknownField(part, "type", "text"); bad != "" {
					return "", nil, d.unsupported("content part field cannot be translated: " + bad)
				}
				s, ok := cvAsString(part["text"])
				if !ok {
					return "", nil, d.invalidRequest("text content part requires a string text")
				}
				text += s
			case "image_url":
				if !allowImages {
					return "", nil, d.mediaUnsupported("image content cannot be represented in this message")
				}
				if bad := cvUnknownField(part, "type", "image_url"); bad != "" {
					return "", nil, d.unsupported("content part field cannot be translated: " + bad)
				}
				url, err := cvChatImageURL(d, part["image_url"])
				if err != nil {
					return "", nil, err
				}
				images = append(images, cvImage{URL: url})
			default:
				if cvMediaTypes[typ] {
					return "", nil, d.mediaUnsupported("media content part cannot be translated: " + typ)
				}
				return "", nil, d.unsupported("content part type cannot be translated: " + typ)
			}
		}
		return text, images, nil
	default:
		return "", nil, d.invalidRequest("message content must be a string, array or null")
	}
}

// cvDecodeChatStreamOptions 校验 chat stream_options（白名单允许，但唯一已知字段是 include_usage）。
// 跨协议时下游 usage 输出由目标协议流式转换器决定，因此不写入目标体（不构成语义丢失）。
func cvDecodeChatStreamOptions(d cvDir, o map[string]any) error {
	raw := o["stream_options"]
	if raw == nil {
		return nil
	}
	so, ok := cvAsMap(raw)
	if !ok {
		return d.invalidRequest("stream_options must be an object")
	}
	if bad := cvUnknownField(so, "include_usage"); bad != "" {
		return d.unsupported("stream_options field cannot be translated: " + bad)
	}
	if v := so["include_usage"]; v != nil {
		if _, ok := cvAsBool(v); !ok {
			return d.invalidRequest("stream_options.include_usage must be a boolean")
		}
	}
	return nil
}

// ============================== messages 请求 ==============================

// messages 请求白名单（plan-m3 §2.2）：thinking 请求参数、top_k、metadata、service_tier、
// cache_control 等一律拒绝；messages 消息里只允许无签名明文 thinking 块。
func cvDecodeMessagesRequest(d cvDir, o map[string]any) (cvRequest, error) {
	var r cvRequest
	if err := cvCheckAllowed(d, o,
		"model", "stream", "max_tokens", "temperature", "top_p", "stop_sequences",
		"system", "messages", "tools", "tool_choice",
	); err != nil {
		return r, err
	}
	if err := cvReadModel(d, o); err != nil {
		return r, err
	}
	var err error
	if r.Stream, err = cvReadStream(d, o); err != nil {
		return r, err
	}
	if r.Temperature, err = cvReadNumberField(d, o, "temperature"); err != nil {
		return r, err
	}
	if r.TopP, err = cvReadNumberField(d, o, "top_p"); err != nil {
		return r, err
	}
	if r.MaxTokens, err = cvReadMaxTokens(d, o, "max_tokens"); err != nil {
		return r, err
	}
	if r.Stop, err = cvReadStop(d, o, "stop_sequences", false); err != nil {
		return r, err
	}
	if r.System, err = cvDecodeMessagesSystem(d, o["system"]); err != nil {
		return r, err
	}

	msgsRaw, ok := cvAsList(o["messages"])
	if !ok || len(msgsRaw) == 0 {
		return r, d.invalidRequest("messages must be a non-empty array")
	}
	state := newCVIDState()
	for i, raw := range msgsRaw {
		m, ok := cvAsMap(raw)
		if !ok {
			return r, d.invalidRequest(fmt.Sprintf("messages[%d] must be an object", i))
		}
		role, _ := cvAsString(m["role"])
		if role != "user" && role != "assistant" {
			return r, d.invalidRequest(fmt.Sprintf("messages[%d].role must be user or assistant", i))
		}
		if bad := cvUnknownField(m, "role", "content"); bad != "" {
			return r, d.unsupported("message field cannot be translated: " + bad)
		}
		content := m["content"]
		if content == nil {
			return r, d.invalidRequest(fmt.Sprintf("messages[%d].content is required", i))
		}
		if _, isStr := cvAsString(content); !isStr {
			if _, isList := cvAsList(content); !isList {
				return r, d.invalidRequest(fmt.Sprintf("messages[%d].content must be a string or array", i))
			}
		}
		pending := cvMessage{Role: role}
		producedTool := false
		flush := func(force bool) {
			if !cvMessageEmpty(pending) {
				r.Messages = append(r.Messages, pending)
				pending = cvMessage{Role: role}
				return
			}
			if force {
				r.Messages = append(r.Messages, pending)
				pending = cvMessage{Role: role}
			}
		}
		if s, ok := cvAsString(content); ok {
			pending.Text = s
			flush(true)
		} else {
			blocks, _ := cvAsList(content)
			for j, braw := range blocks {
				b, ok := cvAsMap(braw)
				if !ok {
					return r, d.invalidRequest(fmt.Sprintf("messages[%d].content[%d] must be an object", i, j))
				}
				typ, _ := cvAsString(b["type"])
				switch typ {
				case "text":
					if bad := cvUnknownField(b, "type", "text", "citations"); bad != "" {
						return r, d.unsupported("content block field cannot be translated: " + bad)
					}
					if err := cvEmptyOnly(d, b, "citations", d.invalidRequest); err != nil {
						return r, err
					}
					s, ok := cvAsString(b["text"])
					if !ok {
						return r, d.invalidRequest("text block requires a string text")
					}
					pending.Text += s
				case "image":
					if bad := cvUnknownField(b, "type", "source"); bad != "" {
						return r, d.unsupported("image block field cannot be translated: " + bad)
					}
					url, err := cvMessagesImageURL(d, b["source"])
					if err != nil {
						return r, err
					}
					pending.Images = append(pending.Images, cvImage{URL: url})
				case "thinking":
					if b["signature"] != nil {
						return r, d.reasoningUnsupported("signed thinking blocks require the native protocol")
					}
					if bad := cvUnknownField(b, "type", "thinking", "signature"); bad != "" {
						return r, d.unsupported("thinking block field cannot be translated: " + bad)
					}
					s, ok := cvAsString(b["thinking"])
					if !ok {
						if b["thinking"] != nil {
							return r, d.invalidRequest("thinking block requires a string thinking")
						}
						s = ""
					}
					pending.Reasoning += s
				case "redacted_thinking":
					return r, d.reasoningUnsupported("redacted thinking blocks require the native protocol")
				case "tool_use":
					if bad := cvUnknownField(b, "type", "id", "name", "input"); bad != "" {
						return r, d.unsupported("tool_use block field cannot be translated: " + bad)
					}
					name, _ := cvAsString(b["name"])
					if name == "" {
						return r, d.invalidRequest("tool_use.name is required")
					}
					inputRaw := b["input"]
					if inputRaw == nil {
						return r, d.invalidRequest("tool_use.input is required")
					}
					if _, ok := cvAsMap(inputRaw); !ok {
						return r, d.toolArgsInvalid("tool_use.input must be a JSON object")
					}
					id, _ := cvAsString(b["id"])
					if v := b["id"]; v != nil {
						if _, ok := cvAsString(v); !ok {
							return r, d.invalidRequest("tool_use.id must be a string")
						}
					}
					pending.Calls = append(pending.Calls, cvToolCall{
						ID:        state.addCall(id, name),
						Name:      name,
						Arguments: string(cvRawJSON(inputRaw)),
					})
				case "tool_result":
					if bad := cvUnknownField(b, "type", "tool_use_id", "content", "is_error"); bad != "" {
						return r, d.unsupported("tool_result block field cannot be translated: " + bad)
					}
					if ie := b["is_error"]; ie != nil {
						isErr, ok := cvAsBool(ie)
						if !ok {
							return r, d.invalidRequest("tool_result.is_error must be a boolean")
						}
						if isErr {
							return r, d.unsupported("tool error semantics cannot be translated")
						}
					}
					explicit := ""
					if v := b["tool_use_id"]; v != nil {
						s, ok := cvAsString(v)
						if !ok {
							return r, d.invalidRequest("tool_result.tool_use_id must be a string")
						}
						explicit = s
					}
					text, err := cvDecodeMessagesTextContent(d, b["content"])
					if err != nil {
						return r, err
					}
					// 同一 user 消息里文本与 tool_result 混排时按出现顺序拆分，不丢顺序。
					flush(false)
					r.Messages = append(r.Messages, cvMessage{
						Role:   "tool",
						ToolID: state.resolveResultID(explicit),
						Text:   text,
					})
					producedTool = true
					if cvMessageEmpty(pending) {
						pending = cvMessage{Role: role}
					}
				case "document":
					return r, d.mediaUnsupported("Messages document blocks cannot be translated")
				case "server_tool_use", "web_search_tool_result", "web_fetch_tool_result", "mcp_tool_use", "mcp_tool_result", "container_upload", "search_result":
					// FR-PROTO-017/019：服务端工具历史只在原生协议处理；跨协议转换明确拒绝。
					return r, d.unsupported("server tool history cannot be translated: " + typ)
				default:
					if cvMediaTypes[typ] {
						return r, d.mediaUnsupported("media content block cannot be translated: " + typ)
					}
					return r, d.unsupported("content block type cannot be translated: " + typ)
				}
			}
			// 只有 tool_result 的 user 消息不产生空消息；其余空内容保留轮次（assistant 占位）。
			if !cvMessageEmpty(pending) || !producedTool {
				r.Messages = append(r.Messages, pending)
			}
		}
	}
	if len(r.Messages) == 0 {
		return r, d.invalidRequest("conversation has no messages")
	}

	if toolsRaw := o["tools"]; toolsRaw != nil {
		list, ok := cvAsList(toolsRaw)
		if !ok {
			return r, d.invalidRequest("tools must be an array")
		}
		for j, traw := range list {
			t, ok := cvAsMap(traw)
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("tools[%d] must be an object", j))
			}
			if t["type"] != nil {
				return r, d.unsupported("provider-specific tools cannot be translated")
			}
			if bad := cvUnknownField(t, "name", "description", "input_schema"); bad != "" {
				return r, d.unsupported("tool field cannot be translated: " + bad)
			}
			tool, err := cvDecodeTool(d, t["name"], t["description"], t["input_schema"], nil)
			if err != nil {
				return r, err
			}
			r.Tools = append(r.Tools, tool)
		}
	}
	tc, err := cvDecodeMessagesToolChoice(d, o["tool_choice"])
	if err != nil {
		return r, err
	}
	r.ToolChoice = tc
	return r, nil
}

// cvDecodeMessagesSystem 解码 messages 的 system（字符串或 text 块数组；cache_control 等拒绝）。
func cvDecodeMessagesSystem(d cvDir, raw any) (string, error) {
	if raw == nil {
		return "", nil
	}
	switch s := raw.(type) {
	case string:
		return s, nil
	case []any:
		var parts []string
		for _, v := range s {
			b, ok := cvAsMap(v)
			if !ok {
				return "", d.invalidRequest("system blocks must be objects")
			}
			typ, _ := cvAsString(b["type"])
			if typ != "text" {
				if cvMediaTypes[typ] {
					return "", d.mediaUnsupported("media in system content cannot be translated")
				}
				return "", d.unsupported("system block type cannot be translated: " + typ)
			}
			if bad := cvUnknownField(b, "type", "text"); bad != "" {
				return "", d.unsupported("system block field cannot be translated: " + bad)
			}
			s, ok := cvAsString(b["text"])
			if !ok {
				return "", d.invalidRequest("system text block requires a string text")
			}
			parts = append(parts, s)
		}
		return cvJoinNonEmpty(parts), nil
	default:
		return "", d.invalidRequest("system must be a string or array of text blocks")
	}
}

// cvDecodeMessagesTextContent 解码 messages 的纯文本内容（tool_result.content）：
// 字符串或 text 块数组；图片/文档/服务端工具块拒绝。
func cvDecodeMessagesTextContent(d cvDir, raw any) (string, error) {
	if raw == nil {
		return "", nil
	}
	switch c := raw.(type) {
	case string:
		return c, nil
	case []any:
		text := ""
		for _, v := range c {
			b, ok := cvAsMap(v)
			if !ok {
				return "", d.invalidRequest("tool_result content blocks must be objects")
			}
			typ, _ := cvAsString(b["type"])
			switch typ {
			case "text":
				if bad := cvUnknownField(b, "type", "text"); bad != "" {
					return "", d.unsupported("tool_result text block field cannot be translated: " + bad)
				}
				s, ok := cvAsString(b["text"])
				if !ok {
					return "", d.invalidRequest("text block requires a string text")
				}
				text += s
			default:
				if cvMediaTypes[typ] {
					return "", d.mediaUnsupported("tool_result media cannot be translated: " + typ)
				}
				return "", d.unsupported("tool_result content block type cannot be translated: " + typ)
			}
		}
		return text, nil
	default:
		return "", d.invalidRequest("tool_result.content must be a string or array of text blocks")
	}
}

// ============================== responses 请求 ==============================

// responses 请求白名单（plan-m3 §2.2）：只允许 store=false/缺省；previous_response_id、
// conversation、item_reference、parallel_tool_calls、reasoning、text（结构化输出）等全部拒绝。
func cvDecodeResponsesRequest(d cvDir, o map[string]any) (cvRequest, error) {
	var r cvRequest
	if err := cvCheckAllowed(d, o,
		"model", "stream", "input", "instructions", "max_output_tokens",
		"temperature", "top_p", "tools", "tool_choice", "store",
	); err != nil {
		return r, err
	}
	if err := cvReadModel(d, o); err != nil {
		return r, err
	}
	if sv := o["store"]; sv != nil {
		store, ok := cvAsBool(sv)
		if !ok {
			return r, d.invalidRequest("store must be a boolean")
		}
		if store {
			return r, d.unsupported("store=true cannot be translated (FR-PROTO-030/031)")
		}
	}
	var err error
	if r.Stream, err = cvReadStream(d, o); err != nil {
		return r, err
	}
	if r.Temperature, err = cvReadNumberField(d, o, "temperature"); err != nil {
		return r, err
	}
	if r.TopP, err = cvReadNumberField(d, o, "top_p"); err != nil {
		return r, err
	}
	if r.MaxTokens, err = cvReadMaxTokens(d, o, "max_output_tokens"); err != nil {
		return r, err
	}

	var systemParts []string
	if iv := o["instructions"]; iv != nil {
		s, ok := cvAsString(iv)
		if !ok {
			return r, d.invalidRequest("instructions must be a string")
		}
		systemParts = append(systemParts, s)
	}

	input := o["input"]
	if input == nil {
		return r, d.invalidRequest("input is required")
	}
	state := newCVIDState()
	pendingReasoning := ""
	if s, ok := cvAsString(input); ok {
		r.Messages = append(r.Messages, cvMessage{Role: "user", Text: s})
	} else {
		items, ok := cvAsList(input)
		if !ok {
			return r, d.invalidRequest("input must be a string or array")
		}
		for i, iraw := range items {
			item, ok := cvAsMap(iraw)
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("input[%d] must be an object", i))
			}
			typ, _ := cvAsString(item["type"])
			switch typ {
			case "reasoning":
				thought, err := cvDecodeResponsesReasoningItem(d, item)
				if err != nil {
					return r, err
				}
				pendingReasoning += thought
			case "function_call":
				if bad := cvUnknownField(item, "type", "id", "status", "call_id", "name", "arguments"); bad != "" {
					return r, d.unsupported("function_call item field cannot be translated: " + bad)
				}
				call, err := cvDecodeResponsesFunctionCall(d, item, state, i)
				if err != nil {
					return r, err
				}
				if n := len(r.Messages); n > 0 && r.Messages[n-1].Role == "assistant" && pendingReasoning == "" {
					r.Messages[n-1].Calls = append(r.Messages[n-1].Calls, call)
				} else {
					r.Messages = append(r.Messages, cvMessage{Role: "assistant", Reasoning: pendingReasoning, Calls: []cvToolCall{call}})
					pendingReasoning = ""
				}
			case "function_call_output":
				if pendingReasoning != "" {
					return r, d.invalidRequest("reasoning item must precede an assistant turn")
				}
				if bad := cvUnknownField(item, "type", "id", "status", "call_id", "output"); bad != "" {
					return r, d.unsupported("function_call_output item field cannot be translated: " + bad)
				}
				text, err := cvDecodeResponsesToolOutput(d, item["output"])
				if err != nil {
					return r, err
				}
				explicit := ""
				if cv := item["call_id"]; cv != nil {
					s, ok := cvAsString(cv)
					if !ok {
						return r, d.invalidRequest("function_call_output.call_id must be a string")
					}
					explicit = s
				}
				r.Messages = append(r.Messages, cvMessage{
					Role:   "tool",
					ToolID: state.resolveResultID(explicit),
					Text:   text,
				})
			case "input_image":
				if pendingReasoning != "" {
					return r, d.invalidRequest("reasoning item must precede an assistant turn")
				}
				url, err := cvResponsesImagePart(d, item)
				if err != nil {
					return r, err
				}
				if n := len(r.Messages); n > 0 && r.Messages[n-1].Role == "user" {
					r.Messages[n-1].Images = append(r.Messages[n-1].Images, cvImage{URL: url})
				} else {
					r.Messages = append(r.Messages, cvMessage{Role: "user", Images: []cvImage{{URL: url}}})
				}
			case "", "message":
				if bad := cvUnknownField(item, "type", "role", "content", "id", "status"); bad != "" {
					return r, d.unsupported("message item field cannot be translated: " + bad)
				}
				role, _ := cvAsString(item["role"])
				text, images, err := cvDecodeResponsesContent(d, item["content"])
				if err != nil {
					return r, err
				}
				switch role {
				case "system", "developer":
					if len(images) > 0 {
						return r, d.mediaUnsupported("image in a system message cannot be translated")
					}
					systemParts = append(systemParts, text)
				case "assistant":
					msg := cvMessage{Role: "assistant", Text: text, Images: images, Reasoning: pendingReasoning}
					pendingReasoning = ""
					r.Messages = append(r.Messages, msg)
				case "user":
					if pendingReasoning != "" {
						return r, d.invalidRequest("reasoning item must precede an assistant turn")
					}
					r.Messages = append(r.Messages, cvMessage{Role: "user", Text: text, Images: images})
				default:
					return r, d.invalidRequest(fmt.Sprintf("input[%d].role is unsupported", i))
				}
			case "item_reference":
				return r, d.unsupported("item_reference cannot be translated (FR-PROTO-031)")
			case "web_search_call", "file_search_call", "computer_call", "computer_call_output",
				"code_interpreter_call", "image_generation_call", "mcp_call", "mcp_list_tools",
				"mcp_approval_request", "mcp_approval_response", "local_shell_call",
				"custom_tool_call", "custom_tool_call_output", "apply_patch_call", "apply_patch_call_output":
				// FR-PROTO-017：provider 工具项只在原生路径透传。
				return r, d.unsupported("server/provider tool item cannot be translated: " + typ)
			default:
				return r, d.unsupported("Responses input item type cannot be translated: " + typ)
			}
		}
		if pendingReasoning != "" {
			return r, d.invalidRequest("orphan reasoning item in input")
		}
	}
	r.System = cvJoinNonEmpty(systemParts)
	if len(r.Messages) == 0 {
		return r, d.invalidRequest("conversation has no messages")
	}

	if toolsRaw := o["tools"]; toolsRaw != nil {
		list, ok := cvAsList(toolsRaw)
		if !ok {
			return r, d.invalidRequest("tools must be an array")
		}
		for j, traw := range list {
			t, ok := cvAsMap(traw)
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("tools[%d] must be an object", j))
			}
			typ, _ := cvAsString(t["type"])
			if typ == "" {
				return r, d.invalidRequest(fmt.Sprintf("tools[%d].type is required", j))
			}
			if typ != "function" {
				return r, d.unsupported("server/provider tool declarations cannot be translated")
			}
			if bad := cvUnknownField(t, "type", "name", "description", "parameters", "strict"); bad != "" {
				return r, d.unsupported("tool field cannot be translated: " + bad)
			}
			tool, err := cvDecodeTool(d, t["name"], t["description"], t["parameters"], t["strict"])
			if err != nil {
				return r, err
			}
			r.Tools = append(r.Tools, tool)
		}
	}
	tc, err := cvDecodeResponsesToolChoice(d, o["tool_choice"])
	if err != nil {
		return r, err
	}
	r.ToolChoice = tc
	return r, nil
}

// cvDecodeResponsesReasoningItem 解码 responses reasoning 项：仅允许明文 summary_text；
// encrypted_content、非 summary 的推理载体都按 reasoning_unsupported 拒绝（FR-PROTO-016）。
func cvDecodeResponsesReasoningItem(d cvDir, item map[string]any) (string, error) {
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
		return "", d.invalidRequest("reasoning.summary must be an array")
	}
	var out string
	for _, v := range parts {
		part, ok := cvAsMap(v)
		if !ok {
			return "", d.invalidRequest("reasoning.summary parts must be objects")
		}
		if typ, _ := cvAsString(part["type"]); typ != "summary_text" {
			return "", d.reasoningUnsupported("unsupported reasoning summary type")
		}
		if bad := cvUnknownField(part, "type", "text"); bad != "" {
			return "", d.unsupported("reasoning summary field cannot be translated: " + bad)
		}
		s, ok := cvAsString(part["text"])
		if !ok {
			return "", d.invalidRequest("reasoning summary text must be a string")
		}
		out += s
	}
	return out, nil
}

// cvDecodeResponsesFunctionCall 解码 responses function_call 项（arguments 必须是合法 JSON 字符串）。
func cvDecodeResponsesFunctionCall(d cvDir, item map[string]any, state *cvIDState, i int) (cvToolCall, error) {
	var call cvToolCall
	name, _ := cvAsString(item["name"])
	if name == "" {
		return call, d.invalidRequest(fmt.Sprintf("input[%d].name is required", i))
	}
	args, ok := cvAsString(item["arguments"])
	if !ok {
		return call, d.toolArgsInvalid("function_call.arguments must be a JSON string")
	}
	if !json.Valid([]byte(args)) {
		return call, d.toolArgsInvalid("function_call arguments are not valid JSON")
	}
	explicit := ""
	if v := item["call_id"]; v != nil {
		s, ok := cvAsString(v)
		if !ok {
			return call, d.invalidRequest("function_call.call_id must be a string")
		}
		explicit = s
	}
	call.ID = state.addCall(explicit, name)
	call.Name = name
	call.Arguments = args
	return call, nil
}

// cvDecodeResponsesToolOutput 解码 function_call_output.output：字符串或 text 内容数组。
func cvDecodeResponsesToolOutput(d cvDir, raw any) (string, error) {
	if raw == nil {
		return "", nil
	}
	switch v := raw.(type) {
	case string:
		return v, nil
	case []any:
		text := ""
		for _, p := range v {
			part, ok := cvAsMap(p)
			if !ok {
				return "", d.invalidRequest("function_call_output.output parts must be objects")
			}
			typ, _ := cvAsString(part["type"])
			switch typ {
			case "input_text", "output_text", "text":
				if bad := cvUnknownField(part, "type", "text"); bad != "" {
					return "", d.unsupported("tool output part field cannot be translated: " + bad)
				}
				s, ok := cvAsString(part["text"])
				if !ok {
					return "", d.invalidRequest("tool output text part requires a string text")
				}
				text += s
			default:
				if cvMediaTypes[typ] {
					return "", d.mediaUnsupported("tool output media cannot be translated: " + typ)
				}
				return "", d.unsupported("tool output part type cannot be translated: " + typ)
			}
		}
		return text, nil
	default:
		return "", d.invalidRequest("function_call_output.output must be a string or array")
	}
}

// cvDecodeResponsesContent 解码 responses message 的 content（字符串或输入/输出文本块 + 内联图片）。
func cvDecodeResponsesContent(d cvDir, raw any) (string, []cvImage, error) {
	if raw == nil {
		return "", nil, nil
	}
	switch c := raw.(type) {
	case string:
		return c, nil, nil
	case []any:
		text := ""
		var images []cvImage
		for _, v := range c {
			part, ok := cvAsMap(v)
			if !ok {
				return "", nil, d.invalidRequest("content parts must be objects")
			}
			typ, _ := cvAsString(part["type"])
			switch typ {
			case "input_text", "output_text", "text":
				if bad := cvUnknownField(part, "type", "text", "annotations"); bad != "" {
					return "", nil, d.unsupported("content part field cannot be translated: " + bad)
				}
				if err := cvEmptyOnly(d, part, "annotations", d.invalidRequest); err != nil {
					return "", nil, err
				}
				s, ok := cvAsString(part["text"])
				if !ok {
					return "", nil, d.invalidRequest("text content part requires a string text")
				}
				text += s
			case "input_image":
				url, err := cvResponsesImagePart(d, part)
				if err != nil {
					return "", nil, err
				}
				images = append(images, cvImage{URL: url})
			default:
				if cvMediaTypes[typ] {
					return "", nil, d.mediaUnsupported("input media part cannot be translated: " + typ)
				}
				return "", nil, d.unsupported("content part type cannot be translated: " + typ)
			}
		}
		return text, images, nil
	default:
		return "", nil, d.invalidRequest("message content must be a string or array")
	}
}

// ============================== gemini 请求 ==============================

// gemini 请求白名单（plan-m3 §2.2）：contents/systemInstruction/generationConfig/tools/toolConfig。
// 额外接受一个可选的 `stream` 布尔载体：Gemini 请求体本身没有 stream（流式在路径），
// 但目标 chat/messages/responses 需要按它写 stream；由网关在转换路径注入副本（不改原生体）。
func cvDecodeGeminiRequest(d cvDir, o map[string]any) (cvRequest, error) {
	var r cvRequest
	if err := cvCheckAllowed(d, o,
		"contents", "systemInstruction", "generationConfig", "tools", "toolConfig", "stream",
	); err != nil {
		return r, err
	}
	var err error
	if r.Stream, err = cvReadStream(d, o); err != nil {
		return r, err
	}

	systemParts, err := cvDecodeGeminiSystem(d, o["systemInstruction"])
	if err != nil {
		return r, err
	}
	r.System = cvJoinNonEmpty(systemParts)

	contentsRaw, ok := cvAsList(o["contents"])
	if !ok || len(contentsRaw) == 0 {
		return r, d.invalidRequest("contents must be a non-empty array")
	}
	state := newCVIDState()
	for i, craw := range contentsRaw {
		content, ok := cvAsMap(craw)
		if !ok {
			return r, d.invalidRequest(fmt.Sprintf("contents[%d] must be an object", i))
		}
		if bad := cvUnknownField(content, "role", "parts"); bad != "" {
			return r, d.unsupported("content field cannot be translated: " + bad)
		}
		role := "user"
		if rv := content["role"]; rv != nil {
			s, ok := cvAsString(rv)
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("contents[%d].role must be a string", i))
			}
			role = s
		}
		targetRole := ""
		switch role {
		case "", "user", "function":
			targetRole = "user"
		case "model":
			targetRole = "assistant"
		default:
			return r, d.invalidRequest(fmt.Sprintf("contents[%d].role is unsupported: %s", i, role))
		}
		var parts []any
		if pv := content["parts"]; pv != nil {
			parts, ok = cvAsList(pv)
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("contents[%d].parts must be an array", i))
			}
		}
		pending := cvMessage{Role: targetRole}
		producedTool := false
		flushPending := func() {
			if !cvMessageEmpty(pending) {
				r.Messages = append(r.Messages, pending)
				pending = cvMessage{Role: targetRole}
			}
		}
		for j, praw := range parts {
			part, ok := cvAsMap(praw)
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("contents[%d].parts[%d] must be an object", i, j))
			}
			if tv := part["thought"]; tv != nil {
				b, ok := cvAsBool(tv)
				if !ok {
					return r, d.invalidRequest("Gemini part.thought must be a boolean")
				}
				if b {
					return r, d.reasoningUnsupported("Gemini thought cannot be translated")
				}
			}
			if part["thoughtSignature"] != nil {
				return r, d.reasoningUnsupported("Gemini thought signature cannot be translated")
			}
			if part["fileData"] != nil || part["file_data"] != nil {
				return r, d.mediaUnsupported("Gemini fileData references cannot be translated")
			}
			payloadCount := 0
			payload := ""
			for _, k := range []string{"text", "functionCall", "functionResponse", "inlineData", "inline_data"} {
				if part[k] != nil {
					if payloadCount == 0 {
						payload = k
					}
					payloadCount++
				}
			}
			if payloadCount > 1 {
				return r, d.invalidRequest("Gemini part mixes multiple payload types")
			}
			switch payload {
			case "text":
				if bad := cvUnknownField(part, "text", "thought", "thoughtSignature"); bad != "" {
					if cvMediaTypes[bad] {
						return r, d.mediaUnsupported("media part cannot be translated: " + bad)
					}
					return r, d.unsupported("Gemini part field cannot be translated: " + bad)
				}
				s, ok := cvAsString(part["text"])
				if !ok {
					return r, d.invalidRequest("Gemini text part requires a string text")
				}
				pending.Text += s
			case "functionCall":
				if bad := cvUnknownField(part, "functionCall", "thought", "thoughtSignature"); bad != "" {
					return r, d.unsupported("Gemini part field cannot be translated: " + bad)
				}
				fc, ok := cvAsMap(part["functionCall"])
				if !ok {
					return r, d.invalidRequest("functionCall must be an object")
				}
				if bad := cvUnknownField(fc, "id", "name", "args"); bad != "" {
					return r, d.unsupported("functionCall field cannot be translated: " + bad)
				}
				name, _ := cvAsString(fc["name"])
				if name == "" {
					return r, d.invalidRequest("functionCall.name is required")
				}
				args := "{}"
				if av := fc["args"]; av != nil {
					if _, ok := cvAsMap(av); !ok {
						return r, d.invalidRequest("functionCall.args must be a JSON object")
					}
					args = string(cvRawJSON(av))
				}
				explicit := ""
				if iv := fc["id"]; iv != nil {
					s, ok := cvAsString(iv)
					if !ok {
						return r, d.invalidRequest("functionCall.id must be a string")
					}
					explicit = s
				}
				pending.Calls = append(pending.Calls, cvToolCall{
					ID:        state.addCall(explicit, name),
					Name:      name,
					Arguments: args,
				})
			case "functionResponse":
				if bad := cvUnknownField(part, "functionResponse", "thought", "thoughtSignature"); bad != "" {
					return r, d.unsupported("Gemini part field cannot be translated: " + bad)
				}
				fr, ok := cvAsMap(part["functionResponse"])
				if !ok {
					return r, d.invalidRequest("functionResponse must be an object")
				}
				if bad := cvUnknownField(fr, "id", "name", "response"); bad != "" {
					return r, d.unsupported("functionResponse field cannot be translated: " + bad)
				}
				name, _ := cvAsString(fr["name"])
				explicit := ""
				if iv := fr["id"]; iv != nil {
					s, ok := cvAsString(iv)
					if !ok {
						return r, d.invalidRequest("functionResponse.id must be a string")
					}
					explicit = s
				}
				id := ""
				if explicit != "" {
					state.consumeID(explicit)
					id = explicit
					if name == "" {
						name = state.names[id]
					}
					if name == "" {
						return r, d.invalidRequest("functionResponse has no matching function call")
					}
				} else {
					if name == "" {
						return r, d.invalidRequest("functionResponse.name is required")
					}
					id = state.consumeName(name)
					if id == "" {
						return r, d.invalidRequest("Gemini functionResponse has no matching functionCall")
					}
				}
				respText := "{}"
				if rv := fr["response"]; rv != nil {
					respText = string(cvRawJSON(rv))
				}
				flushPending()
				r.Messages = append(r.Messages, cvMessage{
					Role:     "tool",
					ToolID:   id,
					ToolName: name,
					Text:     respText,
				})
				producedTool = true
			case "inlineData", "inline_data":
				if bad := cvUnknownField(part, "inlineData", "inline_data", "thought", "thoughtSignature"); bad != "" {
					if cvMediaTypes[bad] {
						return r, d.mediaUnsupported("media part cannot be translated: " + bad)
					}
					return r, d.unsupported("Gemini part field cannot be translated: " + bad)
				}
				url, err := cvGeminiInlineImage(d, part)
				if err != nil {
					return r, err
				}
				pending.Images = append(pending.Images, cvImage{URL: url})
			default:
				if bad := cvUnknownField(part, "thought", "thoughtSignature"); bad != "" {
					if cvMediaTypes[bad] {
						return r, d.mediaUnsupported("media part cannot be translated: " + bad)
					}
					return r, d.unsupported("Gemini part field cannot be translated: " + bad)
				}
				return r, d.invalidRequest("Gemini part has no content payload")
			}
		}
		// 保留空轮次（例如只有空 text 的 model content）；只含 functionResponse 的 content 不产生空 user 消息。
		if !cvMessageEmpty(pending) {
			r.Messages = append(r.Messages, pending)
		} else if !producedTool {
			r.Messages = append(r.Messages, pending)
		}
	}
	if len(r.Messages) == 0 {
		return r, d.invalidRequest("conversation has no messages")
	}

	if gcRaw := o["generationConfig"]; gcRaw != nil {
		gc, ok := cvAsMap(gcRaw)
		if !ok {
			return r, d.invalidRequest("generationConfig must be an object")
		}
		if bad := cvUnknownField(gc, "maxOutputTokens", "temperature", "topP", "stopSequences"); bad != "" {
			return r, d.unsupported("Gemini generationConfig field cannot be translated: " + bad)
		}
		if r.MaxTokens, err = cvReadMaxTokens(d, gc, "maxOutputTokens"); err != nil {
			return r, err
		}
		if r.Temperature, err = cvReadNumberField(d, gc, "temperature"); err != nil {
			return r, err
		}
		if r.TopP, err = cvReadNumberField(d, gc, "topP"); err != nil {
			return r, err
		}
		if r.Stop, err = cvReadStop(d, gc, "stopSequences", false); err != nil {
			return r, err
		}
	}

	if toolsRaw := o["tools"]; toolsRaw != nil {
		list, ok := cvAsList(toolsRaw)
		if !ok {
			return r, d.invalidRequest("tools must be an array")
		}
		for j, traw := range list {
			t, ok := cvAsMap(traw)
			if !ok {
				return r, d.invalidRequest(fmt.Sprintf("tools[%d] must be an object", j))
			}
			if bad := cvUnknownField(t, "functionDeclarations"); bad != "" {
				return r, d.unsupported("Gemini tool field cannot be translated: " + bad)
			}
			declsRaw := t["functionDeclarations"]
			if declsRaw == nil {
				return r, d.invalidRequest("Gemini tool must declare functionDeclarations")
			}
			decls, ok := cvAsList(declsRaw)
			if !ok {
				return r, d.invalidRequest("functionDeclarations must be an array")
			}
			for k, draw := range decls {
				decl, ok := cvAsMap(draw)
				if !ok {
					return r, d.invalidRequest(fmt.Sprintf("functionDeclarations[%d] must be an object", k))
				}
				if bad := cvUnknownField(decl, "name", "description", "parameters"); bad != "" {
					return r, d.unsupported("function declaration field cannot be translated: " + bad)
				}
				tool, err := cvDecodeTool(d, decl["name"], decl["description"], decl["parameters"], nil)
				if err != nil {
					return r, err
				}
				r.Tools = append(r.Tools, tool)
			}
		}
	}
	tc, err := cvDecodeGeminiToolChoice(d, o["toolConfig"])
	if err != nil {
		return r, err
	}
	r.ToolChoice = tc
	return r, nil
}

// cvDecodeGeminiSystem 解码 systemInstruction（parts 只允许明文 text；思考/媒体/未知字段拒绝）。
func cvDecodeGeminiSystem(d cvDir, raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	si, ok := cvAsMap(raw)
	if !ok {
		return nil, d.invalidRequest("systemInstruction must be an object")
	}
	if bad := cvUnknownField(si, "parts", "role"); bad != "" {
		return nil, d.unsupported("systemInstruction field cannot be translated: " + bad)
	}
	pv := si["parts"]
	if pv == nil {
		return nil, nil
	}
	parts, ok := cvAsList(pv)
	if !ok {
		return nil, d.invalidRequest("systemInstruction.parts must be an array")
	}
	var out []string
	for _, praw := range parts {
		part, ok := cvAsMap(praw)
		if !ok {
			return nil, d.invalidRequest("systemInstruction.parts must contain objects")
		}
		if tv := part["thought"]; tv != nil {
			if b, ok := cvAsBool(tv); ok && b {
				return nil, d.reasoningUnsupported("Gemini thought cannot be translated")
			}
		}
		if part["thoughtSignature"] != nil {
			return nil, d.reasoningUnsupported("Gemini thought signature cannot be translated")
		}
		if part["inlineData"] != nil || part["inline_data"] != nil || part["fileData"] != nil || part["file_data"] != nil {
			return nil, d.mediaUnsupported("system media cannot be translated")
		}
		if bad := cvUnknownField(part, "text", "thought", "thoughtSignature"); bad != "" {
			if cvMediaTypes[bad] {
				return nil, d.mediaUnsupported("system media cannot be translated: " + bad)
			}
			return nil, d.unsupported("systemInstruction part field cannot be translated: " + bad)
		}
		s, ok := cvAsString(part["text"])
		if !ok {
			return nil, d.invalidRequest("systemInstruction text part requires a string text")
		}
		out = append(out, s)
	}
	return out, nil
}

// ============================== 目标编码 ==============================

func cvEncodeChatRequest(d cvDir, r cvRequest) (map[string]any, error) {
	out := map[string]any{"model": r.Model, "stream": r.Stream}
	msgs := []any{}
	if r.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": r.System})
	}
	for _, m := range r.Messages {
		if err := cvValidateMessage(d, m); err != nil {
			return nil, err
		}
		text := cvTurnText(m)
		switch m.Role {
		case "user", "assistant":
			msg := map[string]any{"role": m.Role}
			if len(m.Images) > 0 {
				parts := []any{}
				if text != "" {
					parts = append(parts, map[string]any{"type": "text", "text": text})
				}
				for _, img := range m.Images {
					url, err := cvImageURL(d, img)
					if err != nil {
						return nil, err
					}
					parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
				}
				msg["content"] = parts
			} else {
				msg["content"] = text
			}
			if m.Role == "assistant" {
				if m.Reasoning != "" {
					msg["reasoning_content"] = m.Reasoning
				}
				if len(m.Calls) > 0 {
					calls := []any{}
					for _, c := range m.Calls {
						if c.ID == "" || c.Name == "" {
							return nil, d.invalidRequest("tool call identity is incomplete")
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
			}
			msgs = append(msgs, msg)
		case "tool":
			if m.ToolID == "" {
				return nil, d.invalidRequest("tool result is missing a call id")
			}
			msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": m.ToolID, "content": text})
		}
	}
	out["messages"] = msgs
	if r.MaxTokens != nil {
		out["max_tokens"] = *r.MaxTokens
	}
	if r.Temperature != nil {
		out["temperature"] = r.Temperature
	}
	if r.TopP != nil {
		out["top_p"] = r.TopP
	}
	if len(r.Stop) > 0 {
		out["stop"] = cvStringSliceAny(r.Stop)
	}
	if len(r.Tools) > 0 {
		tools := []any{}
		for _, t := range r.Tools {
			if t.Name == "" {
				return nil, d.invalidRequest("tool name is required")
			}
			fn := map[string]any{"name": t.Name}
			if t.Description != "" {
				fn["description"] = t.Description
			}
			if t.Parameters != nil {
				fn["parameters"] = t.Parameters
			}
			if t.Strict {
				fn["strict"] = true
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		out["tools"] = tools
	}
	tc, err := cvEncodeToolChoice(d, KindChat, r.ToolChoice)
	if err != nil {
		return nil, err
	}
	if tc != nil {
		out["tool_choice"] = tc
	}
	return out, nil
}

func cvEncodeMessagesRequest(d cvDir, r cvRequest) (map[string]any, error) {
	out := map[string]any{"model": r.Model, "stream": r.Stream}
	// Messages 协议 max_tokens 必填；源未给时用 4096（FR-PROTO-036 的默认输出上限口径）。
	maxTokens := int64(DefaultOutputLimit)
	if r.MaxTokens != nil {
		maxTokens = *r.MaxTokens
	}
	out["max_tokens"] = maxTokens
	if r.System != "" {
		out["system"] = r.System
	}
	msgs := []any{}
	appendBlocks := func(role string, blocks []any) {
		if n := len(msgs); n > 0 {
			last := msgs[n-1].(map[string]any)
			if last["role"] == role {
				last["content"] = append(last["content"].([]any), blocks...)
				return
			}
		}
		msgs = append(msgs, map[string]any{"role": role, "content": blocks})
	}
	for _, m := range r.Messages {
		if err := cvValidateMessage(d, m); err != nil {
			return nil, err
		}
		switch m.Role {
		case "tool":
			if m.ToolID == "" {
				return nil, d.invalidRequest("tool result is missing a call id")
			}
			appendBlocks("user", []any{map[string]any{
				"type": "tool_result", "tool_use_id": m.ToolID, "content": m.Text,
			}})
		case "user", "assistant":
			blocks := []any{}
			if m.Reasoning != "" {
				// FR-PROTO-016：明文思考（无签名）在 chat↔messages↔responses 间受限转换。
				blocks = append(blocks, map[string]any{"type": "thinking", "thinking": m.Reasoning})
			}
			text := m.Text
			if text == "" && cvMessageEmpty(m) {
				// messages 要求 content 非空：空轮次用单空格占位（assistant 占位是 plan-m3 §2.2 的明确要求）。
				// 只含 tool_use 的 assistant 轮次不算空轮次，不补占位文本。
				text = " "
			}
			if text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
			for _, img := range m.Images {
				mime, data, ok := cvSplitDataURL(img.URL)
				if !ok {
					return nil, d.mediaUnsupported("only inline base64 data URLs can be converted")
				}
				blocks = append(blocks, map[string]any{
					"type": "image",
					"source": map[string]any{
						"type": "base64", "media_type": mime, "data": data,
					},
				})
			}
			for _, c := range m.Calls {
				if c.ID == "" || c.Name == "" {
					return nil, d.invalidRequest("tool call identity is incomplete")
				}
				input, err := cvToolArgumentsObject(d, c.Arguments)
				if err != nil {
					return nil, err
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": input})
			}
			appendBlocks(m.Role, blocks)
		}
	}
	out["messages"] = msgs
	if r.Temperature != nil {
		out["temperature"] = r.Temperature
	}
	if r.TopP != nil {
		out["top_p"] = r.TopP
	}
	if len(r.Stop) > 0 {
		out["stop_sequences"] = cvStringSliceAny(r.Stop)
	}
	if len(r.Tools) > 0 {
		tools := []any{}
		for _, t := range r.Tools {
			if t.Name == "" {
				return nil, d.invalidRequest("tool name is required")
			}
			if t.Strict {
				return nil, d.unsupported("strict function schema cannot be represented by messages")
			}
			tool := map[string]any{"name": t.Name}
			if t.Description != "" {
				tool["description"] = t.Description
			}
			if t.Parameters != nil {
				tool["input_schema"] = t.Parameters
			} else {
				// Messages 要求 input_schema；未声明参数的工具用空对象 schema 表达"无参数"。
				tool["input_schema"] = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, tool)
		}
		out["tools"] = tools
	}
	tc, err := cvEncodeToolChoice(d, KindMessages, r.ToolChoice)
	if err != nil {
		return nil, err
	}
	if tc != nil {
		out["tool_choice"] = tc
	}
	return out, nil
}

func cvEncodeResponsesRequest(d cvDir, r cvRequest) (map[string]any, error) {
	// Responses 协议没有 stop 参数：源有 stop 时不能静默丢弃，按 unsupported_semantics 拒绝。
	if len(r.Stop) > 0 {
		return nil, d.unsupported("stop sequences cannot be represented by responses")
	}
	out := map[string]any{"model": r.Model, "stream": r.Stream, "store": false}
	input := []any{}
	for _, m := range r.Messages {
		if err := cvValidateMessage(d, m); err != nil {
			return nil, err
		}
		switch m.Role {
		case "tool":
			if m.ToolID == "" {
				return nil, d.invalidRequest("tool result is missing a call id")
			}
			input = append(input, map[string]any{"type": "function_call_output", "call_id": m.ToolID, "output": m.Text})
		case "assistant":
			if m.Reasoning != "" {
				input = append(input, map[string]any{
					"type":    "reasoning",
					"summary": []any{map[string]any{"type": "summary_text", "text": m.Reasoning}},
				})
			}
			text := m.Text
			if text == "" && m.Reasoning == "" && len(m.Calls) == 0 && len(m.Images) == 0 {
				text = " "
			}
			if len(m.Images) > 0 {
				parts := []any{}
				if text != "" {
					parts = append(parts, map[string]any{"type": "input_text", "text": text})
				}
				for _, img := range m.Images {
					url, err := cvImageURL(d, img)
					if err != nil {
						return nil, err
					}
					parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
				}
				input = append(input, map[string]any{"type": "message", "role": "assistant", "content": parts})
			} else if text != "" {
				input = append(input, map[string]any{"type": "message", "role": "assistant", "content": text})
			}
			for _, c := range m.Calls {
				if c.ID == "" || c.Name == "" {
					return nil, d.invalidRequest("tool call identity is incomplete")
				}
				if !json.Valid([]byte(c.Arguments)) {
					return nil, d.toolArgsInvalid("tool call arguments are not valid JSON")
				}
				input = append(input, map[string]any{
					"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": c.Arguments,
				})
			}
		case "user":
			text := m.Text
			if len(m.Images) > 0 {
				parts := []any{}
				if text != "" {
					parts = append(parts, map[string]any{"type": "input_text", "text": text})
				}
				for _, img := range m.Images {
					url, err := cvImageURL(d, img)
					if err != nil {
						return nil, err
					}
					parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
				}
				input = append(input, map[string]any{"type": "message", "role": "user", "content": parts})
			} else {
				input = append(input, map[string]any{"type": "message", "role": "user", "content": text})
			}
		}
	}
	out["input"] = input
	if r.System != "" {
		out["instructions"] = r.System
	}
	if r.MaxTokens != nil {
		out["max_output_tokens"] = *r.MaxTokens
	}
	if r.Temperature != nil {
		out["temperature"] = r.Temperature
	}
	if r.TopP != nil {
		out["top_p"] = r.TopP
	}
	if len(r.Tools) > 0 {
		tools := []any{}
		for _, t := range r.Tools {
			if t.Name == "" {
				return nil, d.invalidRequest("tool name is required")
			}
			tool := map[string]any{"type": "function", "name": t.Name}
			if t.Description != "" {
				tool["description"] = t.Description
			}
			if t.Parameters != nil {
				tool["parameters"] = t.Parameters
			}
			if t.Strict {
				tool["strict"] = true
			}
			tools = append(tools, tool)
		}
		out["tools"] = tools
	}
	tc, err := cvEncodeToolChoice(d, KindResponses, r.ToolChoice)
	if err != nil {
		return nil, err
	}
	if tc != nil {
		out["tool_choice"] = tc
	}
	return out, nil
}

func cvEncodeGeminiRequest(d cvDir, r cvRequest) (map[string]any, error) {
	// 工具结果转 Gemini functionResponse 需要函数名：从历史调用 ID 反查。
	callNames := map[string]string{}
	for _, m := range r.Messages {
		for _, c := range m.Calls {
			if c.ID != "" && c.Name != "" {
				callNames[c.ID] = c.Name
			}
		}
	}
	out := map[string]any{}
	contents := []any{}
	appendParts := func(role string, parts []any) {
		if n := len(contents); n > 0 {
			last := contents[n-1].(map[string]any)
			if last["role"] == role {
				last["parts"] = append(last["parts"].([]any), parts...)
				return
			}
		}
		contents = append(contents, map[string]any{"role": role, "parts": parts})
	}
	for _, m := range r.Messages {
		if err := cvValidateMessage(d, m); err != nil {
			return nil, err
		}
		// FR-PROTO-016：明文思考不转换到 Gemini（Gemini 只承载 thought 载体，本波拒绝）。
		if m.Reasoning != "" {
			return nil, d.reasoningUnsupported("plain reasoning cannot be represented by Gemini")
		}
		switch m.Role {
		case "tool":
			if m.ToolID == "" {
				return nil, d.invalidRequest("tool result is missing a call id")
			}
			name := m.ToolName
			if name == "" {
				name = callNames[m.ToolID]
			}
			if name == "" {
				return nil, d.invalidRequest("tool result has no matching function call")
			}
			appendParts("user", []any{map[string]any{
				"functionResponse": map[string]any{
					"id":       m.ToolID,
					"name":     name,
					"response": cvGeminiFunctionResponse(m.Text),
				},
			}})
		case "assistant", "user":
			role := "user"
			if m.Role == "assistant" {
				role = "model"
			}
			parts := []any{}
			text := m.Text
			if text == "" && cvMessageEmpty(m) {
				// 空轮次补单空格占位；只含 functionCall 的 model 轮次不补文本。
				text = " "
			}
			if text != "" {
				parts = append(parts, map[string]any{"text": text})
			}
			for _, img := range m.Images {
				mime, data, ok := cvSplitDataURL(img.URL)
				if !ok {
					return nil, d.mediaUnsupported("only inline base64 data URLs can be converted")
				}
				parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": mime, "data": data}})
			}
			for _, c := range m.Calls {
				if c.ID == "" || c.Name == "" {
					return nil, d.invalidRequest("tool call identity is incomplete")
				}
				args, err := cvToolArgumentsObject(d, c.Arguments)
				if err != nil {
					return nil, err
				}
				parts = append(parts, map[string]any{
					"functionCall": map[string]any{"id": c.ID, "name": c.Name, "args": args},
				})
			}
			if len(parts) == 0 {
				parts = append(parts, map[string]any{"text": " "})
			}
			appendParts(role, parts)
		}
	}
	out["contents"] = contents
	if r.System != "" {
		out["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": r.System}}}
	}
	gc := map[string]any{}
	if r.MaxTokens != nil {
		gc["maxOutputTokens"] = *r.MaxTokens
	}
	if r.Temperature != nil {
		gc["temperature"] = r.Temperature
	}
	if r.TopP != nil {
		gc["topP"] = r.TopP
	}
	if len(r.Stop) > 0 {
		gc["stopSequences"] = cvStringSliceAny(r.Stop)
	}
	if len(gc) > 0 {
		out["generationConfig"] = gc
	}
	if len(r.Tools) > 0 {
		decls := []any{}
		for _, t := range r.Tools {
			if t.Name == "" {
				return nil, d.invalidRequest("tool name is required")
			}
			if t.Strict {
				return nil, d.unsupported("strict function schema cannot be represented by Gemini")
			}
			decl := map[string]any{"name": t.Name}
			if t.Description != "" {
				decl["description"] = t.Description
			}
			if t.Parameters != nil {
				decl["parameters"] = t.Parameters
			}
			decls = append(decls, decl)
		}
		out["tools"] = []any{map[string]any{"functionDeclarations": decls}}
	}
	tc, err := cvEncodeToolChoice(d, KindGemini, r.ToolChoice)
	if err != nil {
		return nil, err
	}
	if tc != nil {
		out["toolConfig"] = tc
	}
	return out, nil
}

// cvGeminiFunctionResponse 把工具结果文本映射为 Gemini functionResponse.response（Struct）：
// 文本是合法 JSON 对象则原样作为对象；是其它 JSON 值或纯文本则包成 {"result": ...}。
func cvGeminiFunctionResponse(text string) any {
	if strings.TrimSpace(text) == "" {
		return map[string]any{"result": ""}
	}
	v, ok := cvDecodeJSON(text)
	if !ok {
		return map[string]any{"result": text}
	}
	if m, ok := cvAsMap(v); ok {
		return m
	}
	return map[string]any{"result": v}
}
