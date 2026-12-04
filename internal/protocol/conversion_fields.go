package protocol

import "fmt"

func conversionFields(o Obj, allowed ...string) error {
	for k, v := range o {
		if v == nil {
			continue
		}
		known := false
		for _, name := range allowed {
			if k == name {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("field cannot be translated: %s", k)
		}
	}
	return nil
}

func plainConversionBlocks(v any) error {
	for _, v := range list(v) {
		if err := conversionFields(object(v), "type", "text"); err != nil {
			return err
		}
	}
	return nil
}

// Validate protocol-owned nested fields too. A top-level whitelist alone would
// silently remove cache_control, function_call, signatures or other semantic
// fields from message blocks. JSON Schema itself is opaque and is not walked.
func conversionMessageFields(p string, o Obj) error {
	switch p {
	case "chat":
		for _, v := range list(o["messages"]) {
			m := object(v)
			if err := conversionFields(m, "role", "content", "tool_calls", "tool_call_id", "reasoning_content"); err != nil {
				return err
			}
			if err := plainConversionBlocks(m["content"]); err != nil {
				return err
			}
			for _, v := range list(m["tool_calls"]) {
				c := object(v)
				if err := conversionFields(c, "id", "type", "function"); err != nil {
					return err
				}
				if err := conversionFields(object(c["function"]), "name", "arguments"); err != nil {
					return err
				}
			}
		}
	case "messages":
		if err := plainConversionBlocks(o["system"]); err != nil {
			return err
		}
		for _, v := range list(o["messages"]) {
			m := object(v)
			if err := conversionFields(m, "role", "content"); err != nil {
				return err
			}
			for _, v := range list(m["content"]) {
				b := object(v)
				var err error
				switch str(b["type"]) {
				case "thinking":
					err = conversionFields(b, "type", "thinking")
				case "text":
					err = conversionFields(b, "type", "text")
				case "tool_use":
					err = conversionFields(b, "type", "id", "name", "input")
				case "tool_result":
					err = conversionFields(b, "type", "tool_use_id", "content", "is_error")
					if err == nil {
						err = plainConversionBlocks(b["content"])
					}
				}
				if err != nil {
					return err
				}
			}
		}
	case "responses":
		for _, v := range list(o["input"]) {
			m := object(v)
			var err error
			switch str(m["type"]) {
			case "reasoning":
				_, err = plainReasoningItem(m)
			case "", "message":
				err = conversionFields(m, "type", "role", "content")
				if err == nil {
					err = plainConversionBlocks(m["content"])
				}
			case "function_call":
				err = conversionFields(m, "type", "call_id", "name", "arguments")
			case "function_call_output":
				err = conversionFields(m, "type", "call_id", "output")
			}
			if err != nil {
				return err
			}
		}
	case "gemini":
		for _, v := range list(o["contents"]) {
			m := object(v)
			if err := conversionFields(m, "role", "parts"); err != nil {
				return err
			}
			for _, v := range list(m["parts"]) {
				b := object(v)
				if err := conversionFields(b, "text", "functionCall", "functionResponse"); err != nil {
					return err
				}
				if b["functionCall"] != nil {
					if err := conversionFields(object(b["functionCall"]), "id", "name", "args"); err != nil {
						return err
					}
				}
				if b["functionResponse"] != nil {
					if err := conversionFields(object(b["functionResponse"]), "id", "name", "response"); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}
