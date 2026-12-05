package protocol

import "fmt"

// Visible reasoning is carried as text. It is never a cryptographic signature
// or an encrypted server-state substitute. Gemini/signed carriers stay native.
func reasoningItem(text string) Obj {
	return Obj{"type": "reasoning", "summary": []any{Obj{"type": "summary_text", "text": text}}}
}

func plainReasoningItem(o Obj) (string, error) {
	// Cross-protocol conversion can only translate visible summaries; opaque
	// carriers (encrypted_content / signatures) stay native and are rejected here.
	if err := conversionFields(o, "type", "id", "status", "summary"); err != nil {
		return "", fmt.Errorf("reasoning requires native protocol: %w", err)
	}
	if o["summary"] == nil {
		return "", nil
	}
	parts, ok := o["summary"].([]any)
	if !ok {
		return "", fmt.Errorf("invalid reasoning summary")
	}
	out := ""
	for _, v := range parts {
		b, ok := obj(v)
		if !ok || b["type"] != "summary_text" {
			return "", fmt.Errorf("unsupported reasoning summary")
		}
		if err := conversionFields(b, "type", "text"); err != nil {
			return "", err
		}
		s, ok := b["text"].(string)
		if !ok {
			return "", fmt.Errorf("invalid reasoning text")
		}
		out += s
	}
	return out, nil
}

func HasOpaqueReasoning(o Obj) bool {
	for _, value := range list(o["messages"]) {
		m := object(value)
		if m["reasoning_signature"] != nil {
			return true
		}
		for _, part := range list(m["content"]) {
			b := object(part)
			if (b["type"] == "thinking" || b["type"] == "redacted_thinking") && (b["signature"] != nil || b["data"] != nil) {
				return true
			}
		}
	}
	for _, value := range list(o["input"]) {
		b := object(value)
		if b["type"] == "reasoning" {
			if b["encrypted_content"] != nil {
				return true
			}
			for _, part := range list(b["summary"]) {
				if object(part)["signature"] != nil {
					return true
				}
			}
		}
	}
	for _, value := range list(o["contents"]) {
		for _, part := range list(object(value)["parts"]) {
			if object(part)["thoughtSignature"] != nil {
				return true
			}
		}
	}
	return false
}
