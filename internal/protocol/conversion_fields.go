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

// conversionBlocks validates a content array that may carry inline images. Only
// the shapes the translator can express are allowed: text parts and image parts.
// Every other media type is a limit of this adapter, so it reports the media
// sentinel instead of the generic "cannot be translated" field error.
func conversionBlocks(v any, allowImages bool) error {
	for _, v := range list(v) {
		b := object(v)
		typ := str(b["type"])
		switch {
		case typ == "text" || typ == "input_text" || typ == "output_text":
			if err := conversionFields(b, "type", "text"); err != nil {
				return err
			}
		case allowImages && (typ == "image_url" || typ == "input_image"):
			if err := conversionFields(b, "type", "image_url"); err != nil {
				return err
			}
		case inputMediaTypes[typ]:
			return mediaConversionError("input media part %q", typ)
		default:
			return fmt.Errorf("field cannot be translated: %s", typ)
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
			if err := conversionBlocks(m["content"], true); err != nil {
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
				case "image":
					err = conversionFields(b, "type", "source")
					if err == nil {
						err = conversionFields(object(b["source"]), "type", "media_type", "data", "url")
					}
				case "document":
					// Chat, Responses and Gemini have no document part: refusing it is
					// the adapter's limit, not a malformed request.
					err = mediaConversionError("Messages document part")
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
					err = conversionBlocks(m["content"], true)
				}
			case "input_image":
				err = conversionFields(m, "type", "image_url")
			case "function_call":
				// Responses clients echo the item id and status back; they are
				// correlation metadata, not part of the call identity (call_id is).
				err = conversionFields(m, "type", "id", "status", "call_id", "name", "arguments")
			case "function_call_output":
				err = conversionFields(m, "type", "id", "status", "call_id", "output")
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
				if b["fileData"] != nil || b["file_data"] != nil {
					// A file reference names an object on the provider's side; this
					// translator can neither fetch it nor express it elsewhere.
					return mediaConversionError("Gemini fileData part")
				}
				if err := conversionFields(b, "text", "functionCall", "functionResponse", "inlineData", "inline_data"); err != nil {
					return err
				}
				for _, key := range []string{"inlineData", "inline_data"} {
					if b[key] == nil {
						continue
					}
					if err := conversionFields(object(b[key]), "mimeType", "mime_type", "data"); err != nil {
						return err
					}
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
