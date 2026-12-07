package protocol

import (
	"encoding/json"
	"fmt"
	"modelharbor/internal/jsonsafe"
	"strings"
)

// ValidateRequest checks the shared text/function conversation contract without
// removing valid provider-specific options from same-protocol passthrough.
func ValidateRequest(p string, payload map[string]json.RawMessage) error {
	return validateRequest(p, payload, nil)
}
func validateRequest(p string, payload map[string]json.RawMessage, toolIDs []string) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var o Obj
	if err = jsonsafe.Unmarshal(raw, &o); err != nil {
		return err
	}
	return validateConversation(p, o, toolIDs...)
}
func nonblank(v any) bool       { s, ok := v.(string); return ok && strings.TrimSpace(s) != "" }
func obj(v any) (Obj, bool)     { m, ok := v.(map[string]any); return m, ok && m != nil }
func items(v any) ([]any, bool) { a, ok := v.([]any); return a, ok && len(a) > 0 }
func text(v any, types ...string) bool {
	if _, ok := v.(string); ok {
		return true
	}
	a, ok := items(v)
	if !ok {
		return false
	}
	for _, v := range a {
		b, ok := obj(v)
		if !ok {
			return false
		}
		known := false
		for _, t := range types {
			if b["type"] == t {
				known = true
			}
		}
		if !known {
			return false
		}
		if _, ok := b["text"].(string); !ok {
			return false
		}
	}
	return true
}
// inputMediaBlockTypes are the content-block types each protocol documents for
// inline input media, with the keys that carry the payload. The payload is
// forwarded verbatim on native passthrough, so validation only checks that the
// documented container is present; whether the upstream accepts the asset is
// the upstream's answer.
var inputMediaBlockTypes = map[string]map[string][]string{
	"chat": {
		"image_url":   {"image_url"},
		"input_image": {"image_url"},
		"input_audio": {"input_audio"},
		"file":        {"file"},
		"input_file":  {"file", "file_data", "filename", "file_id"},
	},
	"messages": {
		"image":    {"source"},
		"document": {"source"},
	},
	"responses": {
		"input_image": {"image_url", "file_id"},
		"input_file":  {"file", "file_data", "filename", "file_id"},
		"input_audio": {"input_audio"},
		"input_video": {"video_url"},
	},
}

func isTextBlock(b Obj, types []string) bool {
	for _, t := range types {
		if b["type"] == t {
			_, ok := b["text"].(string)
			return ok
		}
	}
	return false
}

// mediaBlock reports whether a block is a documented input-media block that
// actually carries a payload.
func mediaBlock(b Obj, types map[string][]string) bool {
	typ, _ := b["type"].(string)
	keys, ok := types[typ]
	if !ok {
		return false
	}
	for _, key := range keys {
		switch v := b[key].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return true
			}
		case map[string]any:
			if v != nil {
				return true
			}
		case []any:
			return true
		}
	}
	return false
}

// content accepts a plain string, an array of text blocks, or an array that
// also carries documented input-media blocks. Every other block shape stays
// refused.
func content(v any, textTypes []string, mediaTypes map[string][]string) bool {
	if _, ok := v.(string); ok {
		return true
	}
	a, ok := items(v)
	if !ok {
		return false
	}
	for _, v := range a {
		b, ok := obj(v)
		if !ok {
			return false
		}
		if !isTextBlock(b, textTypes) && !mediaBlock(b, mediaTypes) {
			return false
		}
	}
	return true
}

func arguments(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	var a Obj
	return jsonsafe.Unmarshal([]byte(s), &a) == nil && a != nil
}
func validateConversation(p string, o Obj, priorTools ...string) error {
	bad := func() error { return fmt.Errorf("invalid %s conversation", p) }
	seen, pending := map[string]bool{}, map[string]bool{}
	prior := map[string]bool{}
	for _, id := range priorTools {
		seen[id] = true
		pending[id] = true
		prior[id] = true
	}
	add := func(id any) bool {
		s, ok := id.(string)
		if !ok || !nonblank(s) || seen[s] && !prior[s] {
			return false
		}
		seen[s] = true
		pending[s] = true
		delete(prior, s)
		return true
	}
	consume := func(id any) bool {
		s, ok := id.(string)
		if !ok || !pending[s] {
			return false
		}
		delete(pending, s)
		delete(prior, s)
		return true
	}
	switch p {
	case "chat":
		messages, ok := items(o["messages"])
		if !ok {
			return bad()
		}
		for _, v := range messages {
			m, ok := obj(v)
			if !ok {
				return bad()
			}
			role := str(m["role"])
			if value, exists := m["reasoning_content"]; exists && value != nil {
				if role != "assistant" {
					return bad()
				}
				if _, ok := value.(string); !ok {
					return bad()
				}
			}
			switch role {
			case "user", "system", "developer":
				if !content(m["content"], []string{"text"}, inputMediaBlockTypes["chat"]) {
					return bad()
				}
			case "assistant":
				hasCalls := false
				if v, exists := m["tool_calls"]; exists && v != nil {
					calls, ok := items(v)
					if !ok {
						return bad()
					}
					hasCalls = true
					for _, v := range calls {
						c, ok := obj(v)
						if !ok || c["type"] != "function" || !add(c["id"]) {
							return bad()
						}
						f, ok := obj(c["function"])
						if !ok || !nonblank(f["name"]) || !arguments(f["arguments"]) {
							return bad()
						}
					}
				}
				// Legacy function_call remains valid for direct Chat passthrough.
				if v, exists := m["function_call"]; exists && v != nil {
					f, ok := obj(v)
					if !ok || !nonblank(f["name"]) || !arguments(f["arguments"]) {
						return bad()
					}
					hasCalls = true
				}
				if content, exists := m["content"]; exists && content != nil && !text(content, "text") {
					return bad()
				}
				if !text(m["content"], "text") && !hasCalls && !nonblank(m["refusal"]) && !nonblank(m["reasoning_content"]) {
					return bad()
				}
			case "tool":
				if !consume(m["tool_call_id"]) || !text(m["content"], "text") {
					return bad()
				}
			default:
				return bad()
			}
		}
	case "messages":
		messages, ok := items(o["messages"])
		if !ok {
			return bad()
		}
		if sys, exists := o["system"]; exists && !text(sys, "text") {
			return bad()
		}
		for _, v := range messages {
			m, ok := obj(v)
			if !ok || (m["role"] != "user" && m["role"] != "assistant") {
				return bad()
			}
			if _, ok := m["content"].(string); ok {
				continue
			}
			blocks, ok := items(m["content"])
			if !ok {
				return bad()
			}
			for _, v := range blocks {
				b, ok := obj(v)
				if !ok {
					return bad()
				}
				switch b["type"] {
				case "thinking":
					// A signature is the provider's opaque reasoning token and must
					// be replayed verbatim on follow-up turns.
					if m["role"] != "assistant" {
						return bad()
					}
					if _, ok := b["thinking"].(string); !ok {
						return bad()
					}
					if sig, exists := b["signature"]; exists {
						if _, ok := sig.(string); !ok {
							return bad()
						}
					}
				case "redacted_thinking":
					// Opaque reasoning the provider will not show; only `data` exists.
					if m["role"] != "assistant" {
						return bad()
					}
					if _, ok := b["data"].(string); !ok {
						return bad()
					}
				case "text":
					if _, ok := b["text"].(string); !ok {
						return bad()
					}
				case "tool_use":
					if m["role"] != "assistant" || !add(b["id"]) || !nonblank(b["name"]) {
						return bad()
					}
					if _, ok := obj(b["input"]); !ok {
						return bad()
					}
				case "tool_result":
					if m["role"] != "user" || !consume(b["tool_use_id"]) {
						return bad()
					}
					if c, exists := b["content"]; exists && !content(c, []string{"text"}, inputMediaBlockTypes["messages"]) {
						return bad()
					}
					if val, exists := b["is_error"]; exists {
						if _, ok := val.(bool); !ok {
							return bad()
						}
					}
				case "server_tool_use":
					// Provider-executed tool call: assistant-side, opaque input.
					if m["role"] != "assistant" || !nonblank(b["name"]) {
						return bad()
					}
					if _, ok := obj(b["input"]); !ok {
						return bad()
					}
				case "web_search_tool_result", "web_fetch_tool_result":
					// Provider-owned result blocks; their payload (including any
					// encrypted signature) is forwarded untouched.
					if !nonblank(b["tool_use_id"]) {
						return bad()
					}
				case "web_search_tool_result_error", "web_fetch_tool_result_error":
					// The provider reports a failed search as a sibling block. It is
					// just as opaque and just as strippable as the result itself, so
					// refusing it rejected a history the gateway can carry.
					if !nonblank(b["error_code"]) && !nonblank(b["tool_use_id"]) {
						return bad()
					}
				case "image", "document":
					// Inline input media: the source object is forwarded verbatim.
					if _, ok := obj(b["source"]); !ok {
						return bad()
					}
				default:
					return bad()
				}
			}
		}
	case "responses":
		if input, ok := o["input"].(string); ok {
			if strings.TrimSpace(input) == "" {
				return bad()
			}
			break
		}
		input, ok := items(o["input"])
		if !ok {
			return bad()
		}
		for _, v := range input {
			m, ok := obj(v)
			if !ok {
				return bad()
			}
			switch m["type"] {
			case "reasoning":
				// Native replay may carry the provider's encrypted reasoning; the
				// payload stays opaque and is only gated when converting protocols.
				if enc := m["encrypted_content"]; enc != nil {
					if _, ok := enc.(string); !ok {
						return bad()
					}
				}
				if m["summary"] != nil {
					if _, err := plainReasoningItem(Obj{"summary": m["summary"]}); err != nil {
						return bad()
					}
				}
			case nil, "", "message":
				switch m["role"] {
				case "user", "assistant", "system", "developer":
				default:
					return bad()
				}
				if !content(m["content"], []string{"input_text", "output_text", "text"}, inputMediaBlockTypes["responses"]) {
					return bad()
				}
			case "web_search_call":
				// A provider-executed search the client is replaying. The gateway
				// strips these blocks before forwarding to a provider that cannot
				// accept them, so rejecting the body here made that stripper dead
				// code and failed a conversation the client could legitimately send.
				if !nonblank(m["id"]) {
					return bad()
				}
			case "function_call":
				if !add(m["call_id"]) || !nonblank(m["name"]) || !arguments(m["arguments"]) {
					return bad()
				}
			case "function_call_output":
				if !consume(m["call_id"]) {
					return bad()
				}
				if _, ok := m["output"].(string); !ok && !content(m["output"], []string{"input_text", "output_text", "text"}, inputMediaBlockTypes["responses"]) {
					return bad()
				}
			case "input_image", "input_file", "input_audio", "input_video":
				// A standalone input-media item is forwarded verbatim.
				if !mediaBlock(m, inputMediaBlockTypes["responses"]) {
					return bad()
				}
			default:
				return bad()
			}
		}
	case "gemini":
		contents, ok := items(o["contents"])
		if !ok {
			return bad()
		}
		names := map[string]int{}
		callNames := map[string]string{}
		for _, v := range contents {
			m, ok := obj(v)
			if !ok {
				return bad()
			}
			role := m["role"]
			if role != nil && role != "user" && role != "model" {
				return bad()
			}
			parts, ok := items(m["parts"])
			if !ok {
				return bad()
			}
			for _, v := range parts {
				b, ok := obj(v)
				if !ok {
					return bad()
				}
				// The whole key set is checked before any shape. Matching one
				// payload and then `continue`ing let a sibling key ride along
				// unvalidated: one empty `"text":""` was enough to skip both this
				// whitelist and the functionResponse `parts` ban.
				for key := range b {
					switch key {
					case "text", "thought", "thoughtSignature", "functionCall", "functionResponse",
					"inlineData", "inline_data", "fileData", "file_data":
					default:
						return bad()
					}
				}
				val, hasText := b["text"]
				call, hasCall := b["functionCall"]
				response, hasResponse := b["functionResponse"]
				sig, hasSignature := b["thoughtSignature"]
				thought, hasThought := b["thought"]
				inline, hasInline := b["inlineData"]
				if !hasInline {
					inline, hasInline = b["inline_data"]
				}
				file, hasFile := b["fileData"]
				if !hasFile {
					file, hasFile = b["file_data"]
				}
				if !hasText && !hasCall && !hasResponse && !hasSignature && !hasInline && !hasFile {
					return bad()
				}
				// `thought` only marks a part as reasoning; it is not a payload, so
				// anything but a bool is a shape this gateway does not understand.
				// Leaving it unchecked let `"thought":{}` ride along beside a text
				// part and reach the upstream verbatim.
				if hasThought {
					if _, ok := thought.(bool); !ok {
						return bad()
					}
				}
				// Part is a proto oneof: text, functionCall and functionResponse are
				// mutually exclusive. A part that mixed them was accepted and the
				// converter then kept whichever payload it tested first, silently
				// dropping the other one (text vanished beside a call). Refusing is
				// the package contract: unsupported semantics are rejected, not
				// removed.
				if hasText && hasCall || hasText && hasResponse || hasCall && hasResponse {
					return bad()
				}
				// An input-media part carries exactly one payload. A sibling text, function
				// payload or thought signature beside it is a shape this gateway does not
				// understand, so it stays refused.
				if (hasInline || hasFile) && (hasText || hasCall || hasResponse || hasSignature) {
					return bad()
				}
				if hasInline {
					f, ok := obj(inline)
					if !ok || !nonblank(f["mimeType"]) && !nonblank(f["mime_type"]) || !nonblank(f["data"]) {
						return bad()
					}
				}
				if hasFile {
					f, ok := obj(file)
					if !ok || !nonblank(f["mimeType"]) && !nonblank(f["mime_type"]) || !nonblank(f["fileUri"]) && !nonblank(f["file_uri"]) {
						return bad()
					}
				}
				if hasText {
					if _, ok := val.(string); !ok {
						return bad()
					}
				}
				if hasCall {
					f, ok := obj(call)
					if !ok || role != "model" || !nonblank(f["name"]) {
						return bad()
					}
					if _, ok := obj(f["args"]); !ok {
						return bad()
					}
					name := str(f["name"])
					names[name]++
					if id, exists := f["id"]; exists {
						if !add(id) {
							return bad()
						}
						callNames[str(id)] = name
					}
				}
				if hasResponse {
					f, ok := obj(response)
					name := str(f["name"])
					if !ok || role == "model" || !nonblank(name) || names[name] < 1 {
						return bad()
					}
					// A multi-part function response carries further content that
					// this gateway never inspects or converts, so the key itself is
					// refused: an inline payload riding beside `response` would
					// otherwise reach the upstream unvalidated. Presence, even as
					// null, is a request for the multi-part shape.
					if _, exists := f["parts"]; exists {
						return bad()
					}
					if _, ok := obj(f["response"]); !ok {
						return bad()
					}
					if id, exists := f["id"]; exists {
						if callNames[str(id)] != name || !consume(id) {
							return bad()
						}
					}
					names[name]--
				}
				// A replayable reasoning part may carry only the opaque signature;
				// Gemini restores the thought from it and rejects nothing. The
				// signature is opaque, so any sibling field would be forwarded
				// without being validated here — an inline payload beside it would
				// bypass the media gate. Only the fields of the documented part
				// shapes reach this point, and everything else stays refused.
				if hasSignature {
					if _, ok := sig.(string); !ok {
						return bad()
					}
				}
			}
		}
		// systemInstruction is forwarded verbatim on native passthrough, so an
		// unchecked part there was a second way to smuggle an inline payload past
		// the part whitelist. Only the documented text-part shape is accepted.
		// ProtoJSON accepts the snake_case spelling as the same field, so both
		// must run the same whitelist: checking only the camelCase key let a
		// `system_instruction` carry executableCode, functionCall, videoMetadata
		// and any other part this gateway never validates or prices.
		for _, key := range []string{"systemInstruction", "system_instruction"} {
			if sys, exists := o[key]; exists && sys != nil && !validGeminiSystemInstruction(sys) {
				return bad()
			}
		}
	default:
		return bad()
	}
	return validateTools(p, o["tools"])
}

// validGeminiSystemInstruction applies the contents-part whitelist to a system
// instruction object. Both the camelCase and the snake_case field spelling reach
// the upstream verbatim, so a body may only carry the documented text-part
// shape: `parts` of single-text-key objects plus an optional role.
func validGeminiSystemInstruction(v any) bool {
	s, ok := obj(v)
	if !ok {
		return false
	}
	for key := range s {
		if key != "parts" && key != "role" {
			return false
		}
	}
	if role := s["role"]; role != nil && role != "user" && role != "system" && role != "model" {
		return false
	}
	sysParts, ok := items(s["parts"])
	if !ok {
		return false
	}
	for _, v := range sysParts {
		p, ok := obj(v)
		if !ok || len(p) != 1 {
			return false
		}
		if _, ok := p["text"].(string); !ok {
			return false
		}
	}
	return true
}

func validateTools(p string, v any) error {
	if v == nil {
		return nil
	}
	a, ok := v.([]any)
	if !ok {
		return fmt.Errorf("invalid tools")
	}
	check := func(f Obj, schema string) bool {
		if !nonblank(f["name"]) {
			return false
		}
		if v, exists := f[schema]; exists {
			_, ok := obj(v)
			return ok
		}
		return true
	}
	for _, v := range a {
		t, ok := obj(v)
		if !ok {
			return fmt.Errorf("invalid tool")
		}
		valid := false
		switch p {
		case "chat":
			f, ok := obj(t["function"])
			valid = ok && t["type"] == "function" && check(f, "parameters")
			if !valid {
				// Provider-executed tools are forwarded verbatim; the provider
				// owns their schema and execution.
				valid = IsServerToolType(str(t["type"]))
			}
		case "messages":
			valid = (t["type"] == nil || t["type"] == "custom") && check(t, "input_schema")
			if !valid {
				valid = IsServerToolType(str(t["type"]))
			}
		case "responses":
			valid = t["type"] == "function" && check(t, "parameters")
			if !valid {
				valid = IsServerToolType(str(t["type"]))
			}
		case "gemini":
			// A Gemini tool entry is either a list of client function
			// declarations or exactly one provider-executed tool. Mixing them let
			// `codeExecution`/`googleSearch` ride along with declarations and skip
			// the hosted-tool gate, so the two forms are mutually exclusive.
			paid := GeminiPaidToolKeys(t)
			decl, hasDecl := t["functionDeclarations"]
			if hasDecl {
				// Declarations must be the only key in the entry: any extra field
				// (paid tool, retrieval, ...) would ride along ungated.
				valid = len(paid) == 0 && len(t) == 1
				decls, ok := items(decl)
				valid = valid && ok
				for _, v := range decls {
					f, ok := obj(v)
					valid = valid && ok && check(f, "parameters")
				}
			} else {
				valid = len(paid) == 1 && len(t) == 1
			}
		}
		if !valid {
			return fmt.Errorf("invalid function tool")
		}
	}
	return nil
}
