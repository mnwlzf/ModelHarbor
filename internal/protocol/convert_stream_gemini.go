// gemini（Google Gemini）协议的流式源解码与目标编码
// （FR-PROTO-015 / FR-PROTO-016 / FR-PROTO-020）。
package protocol

import "fmt"

// ----------------------------- gemini 作为上游 -----------------------------

// pushGemini 解码 gemini alt=sse 的候选块：candidates[0].content.parts + finishReason + usageMetadata。
func (s *stStream) pushGemini(data []byte) ([][]byte, error) {
	o, ok := stDecodeObject(data)
	if !ok {
		return nil, s.invalidResponse("gemini stream event is not a JSON object")
	}
	if o["error"] != nil {
		return nil, s.invalidResponse("upstream gemini stream reported an error")
	}
	s.noteID(stStr(o["responseId"]))
	if u, ok := stGeminiUsageFrom(o["usageMetadata"]); ok {
		s.setUsage(u)
	}
	candidates := stList(o["candidates"])
	if len(candidates) > 1 {
		return nil, s.unsupported("multiple gemini candidates cannot be converted")
	}
	var out [][]byte
	if len(candidates) == 1 {
		c := stMap(candidates[0])
		for _, rawPart := range stList(stMap(c["content"])["parts"]) {
			part := stMap(rawPart)
			if stBool(part["thought"]) {
				// FR-PROTO-016：Gemini thought 明确拒绝。
				return nil, s.reasoningUnsupported("gemini thought parts cannot be converted")
			}
			if part["thoughtSignature"] != nil {
				return nil, s.reasoningUnsupported("gemini thought signatures cannot be converted")
			}
			switch {
			case part["text"] != nil:
				text, ok := stString(part["text"])
				if !ok {
					return nil, s.invalidResponse("gemini text part is not a string")
				}
				frames, err := s.addText(text)
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
			case len(stMap(part["functionCall"])) > 0:
				fc := stMap(part["functionCall"])
				name := stStr(fc["name"])
				if name == "" {
					return nil, s.invalidResponse("gemini functionCall has no name")
				}
				args := stMap(fc["args"])
				if args == nil {
					args = map[string]any{}
				}
				key := fmt.Sprintf("gemini:%d", len(s.calls))
				frames, err := s.callStart(key, stStr(fc["id"]), name)
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
				frames, err = s.callDelta(key, string(stMarshal(args)))
				if err != nil {
					return nil, err
				}
				out = append(out, frames...)
			default:
				// inlineData / fileData / executableCode 等无法跨协议转换（FR-PROTO-014）。
				return nil, s.unsupported("gemini part type cannot be converted")
			}
		}
		if finish := stStr(c["finishReason"]); finish != "" {
			mapped, err := s.geminiFinish(finish)
			if err != nil {
				return nil, err
			}
			if mapped != "" {
				if err := s.setFinish(mapped); err != nil {
					return nil, err
				}
			}
		}
	}
	if block := stStr(stMap(o["promptFeedback"])["blockReason"]); block != "" && !s.finishSeen {
		if err := s.setFinish("content_filter"); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// geminiFinish 把 Gemini finishReason 映射为规范终止原因；空串表示尚未终止（UNSPECIFIED）。
func (s *stStream) geminiFinish(finish string) (string, error) {
	switch finish {
	case "FINISH_REASON_UNSPECIFIED":
		return "", nil
	case "STOP":
		return "stop", nil
	case "MAX_TOKENS":
		return "length", nil
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return "content_filter", nil
	}
	return "", s.terminalUnsupported("unsupported gemini finishReason")
}

// stGeminiUsageFrom 提取 usageMetadata：promptTokenCount 含缓存读取，换算成规范用量。
func stGeminiUsageFrom(v any) (stUsage, bool) {
	u := stMap(v)
	if len(u) == 0 {
		return stUsage{}, false
	}
	prompt := stIntPtr(u["promptTokenCount"])
	cached := stIntPtr(u["cachedContentTokenCount"])
	candidates := stIntPtr(u["candidatesTokenCount"])
	thoughts := stIntPtr(u["thoughtsTokenCount"])
	if candidates == nil && thoughts != nil {
		candidates = stInt64(0)
	}
	out := stUsage{
		Input:     stSub(prompt, cached),
		Output:    stSum(candidates, thoughts),
		CacheRead: cached,
	}
	return out, out.any()
}

// ----------------------------- gemini 作为目标 -----------------------------

// emitGeminiText 输出 gemini 文本增量块。
func (s *stStream) emitGeminiText(delta string) ([][]byte, error) {
	return [][]byte{stWire("", map[string]any{
		"responseId":   s.id,
		"modelVersion": s.publicModel,
		"candidates": []any{map[string]any{
			"index": 0,
			"content": map[string]any{
				"role":  "model",
				"parts": []any{map[string]any{"text": delta}},
			},
		}},
	})}, nil
}

// finishGemini 补齐 gemini 结束块：缓冲的工具调用（functionCall 只能整块给出）+ finishReason + usage，
// 不产生终止事件（gemini 无独立终止帧，FR-PROTO-020）。
func (s *stStream) finishGemini(finish string, usage map[string]any) ([][]byte, error) {
	var out [][]byte
	if len(s.calls) > 0 {
		parts := make([]any, 0, len(s.calls))
		for _, c := range s.calls {
			args, ok := stDecodeValue(stCallFinalArgs(c))
			if !ok {
				return nil, s.toolArgsInvalid("streamed tool arguments are not valid JSON")
			}
			fc := map[string]any{"name": c.name, "args": args}
			if c.id != "" {
				fc["id"] = c.id
			}
			parts = append(parts, map[string]any{"functionCall": fc})
		}
		out = append(out, stWire("", map[string]any{
			"responseId":   s.id,
			"modelVersion": s.publicModel,
			"candidates": []any{map[string]any{
				"index":   0,
				"content": map[string]any{"role": "model", "parts": parts},
			}},
		}))
	}
	finishReason := "STOP"
	switch finish {
	case "length":
		finishReason = "MAX_TOKENS"
	case "content_filter":
		finishReason = "SAFETY"
	}
	final := map[string]any{
		"responseId":   s.id,
		"modelVersion": s.publicModel,
		"candidates": []any{map[string]any{
			"index":        0,
			"content":      map[string]any{"role": "model", "parts": []any{}},
			"finishReason": finishReason,
		}},
	}
	if len(usage) > 0 {
		final["usageMetadata"] = usage
	}
	out = append(out, stWire("", final))
	return out, nil
}
