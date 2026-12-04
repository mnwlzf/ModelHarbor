package protocol

// ValidChatResponse checks a non-streaming Chat envelope while preserving
// legitimate refusals, function calls, empty text and reasoning-only responses.
func ValidChatResponse(o Obj) bool {
	choices, ok := items(o["choices"])
	if !ok {
		return false
	}
	for _, v := range choices {
		c, ok := obj(v)
		if !ok {
			return false
		}
		m, ok := obj(c["message"])
		if !ok {
			return false
		}
		if role, exists := m["role"]; exists && role != "assistant" {
			return false
		}
		usable := false
		if content, exists := m["content"]; exists && content != nil {
			if !text(content, "text") {
				return false
			}
			usable = true
		}
		for _, field := range []string{"refusal", "reasoning_content"} {
			if value, exists := m[field]; exists && value != nil {
				if _, ok := value.(string); !ok {
					return false
				}
				usable = usable || nonblank(value)
			}
		}
		if value, exists := m["tool_calls"]; exists && value != nil {
			calls, ok := items(value)
			if !ok {
				return false
			}
			ids := map[string]bool{}
			for _, v := range calls {
				t, ok := obj(v)
				if !ok || t["type"] != "function" || !nonblank(t["id"]) || ids[str(t["id"])] {
					return false
				}
				ids[str(t["id"])] = true
				f, ok := obj(t["function"])
				if !ok || !nonblank(f["name"]) || !arguments(f["arguments"]) {
					return false
				}
			}
			usable = true
		}
		if value, exists := m["function_call"]; exists && value != nil {
			f, ok := obj(value)
			if !ok || !nonblank(f["name"]) || !arguments(f["arguments"]) {
				return false
			}
			usable = true
		}
		if !usable {
			return false
		}
	}
	return true
}

// InvalidToolArguments reports whether a chat envelope is only rejected because
// at least one tool call carries arguments that are not a complete JSON object.
// That happens when max_tokens truncates the arguments mid-string; it is a
// request-budget problem rather than a malformed upstream response, so callers
// should surface a precise code instead of a generic envelope error.
func InvalidToolArguments(o Obj) bool {
	choices, ok := items(o["choices"])
	if !ok || len(choices) == 0 {
		return false
	}
	broken := false
	for _, v := range choices {
		c, ok := obj(v)
		if !ok {
			return false
		}
		m, ok := obj(c["message"])
		if !ok {
			return false
		}
		calls, ok := items(m["tool_calls"])
		if !ok {
			continue
		}
		for _, item := range calls {
			t, ok := obj(item)
			if !ok {
				return false
			}
			f, ok := obj(t["function"])
			if !ok || !nonblank(f["name"]) {
				return false
			}
			if !arguments(f["arguments"]) {
				broken = true
			}
		}
	}
	return broken
}
