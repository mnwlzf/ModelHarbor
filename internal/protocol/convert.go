// Package protocol translates a deliberately bounded text/function-tool subset.
// Unsupported semantics are rejected instead of silently removed.
package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Obj = map[string]any

// ErrMediaConversionUnsupported marks a media part this adapter cannot express
// in the target dialect. It is a limit of our translator, never a statement about
// the model: the gateway maps it to its own error code and must not record it as
// capability evidence.
var ErrMediaConversionUnsupported = errors.New("media conversion unsupported")

// mediaConversionError wraps the sentinel so a caller can tell "we cannot
// translate these images" from "the request is otherwise invalid".
func mediaConversionError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMediaConversionUnsupported, fmt.Sprintf(format, args...))
}

// Image is one inline input image in protocol-neutral form. URL is either a
// remote http(s) URL or a data URL ("data:<mime>;base64,<data>"); the data URL
// is the only shape every dialect can express without a pre-fetch.
type Image struct{ URL string }

// splitDataURL splits a base64 data URL into its media type and payload. A
// non-data URL, a non-base64 data URL or a header without a media type is not
// convertible, because Messages and Gemini both need the media type.
func splitDataURL(url string) (mime, data string, ok bool) {
	if !strings.HasPrefix(strings.ToLower(url), "data:") {
		return "", "", false
	}
	comma := strings.IndexByte(url, ',')
	if comma < 0 {
		return "", "", false
	}
	header, payload := url[len("data:"):comma], url[comma+1:]
	semicolon := strings.IndexByte(header, ';')
	if semicolon <= 0 || !strings.Contains(strings.ToLower(header[semicolon:]), "base64") {
		return "", "", false
	}
	return header[:semicolon], payload, payload != ""
}

func dataURL(mime, data string) string { return "data:" + mime + ";base64," + data }

// messagesImageEncoder renders a neutral image URL as a Messages image source:
// a data URL becomes a base64 source, anything else stays a remote url source.
func messagesImageEncoder(url string) Obj {
	if mime, data, ok := splitDataURL(url); ok {
		return Obj{"type": "base64", "media_type": mime, "data": data}
	}
	return Obj{"type": "url", "url": url}
}

// imageURLValue reads the URL of a Chat/Responses image part. Chat documents
// `image_url` as an object, Responses as a plain string, and clients send either
// shape to either endpoint.
func imageURLValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return str(object(v)["url"])
}

// messagesImageSource decodes a Messages `image` block (base64 or url source)
// into the neutral URL form.
func messagesImageSource(source Obj) (string, error) {
	switch str(source["type"]) {
	case "base64":
		mime, data := str(source["media_type"]), str(source["data"])
		if mime == "" || data == "" {
			return "", fmt.Errorf("invalid Messages base64 image")
		}
		return dataURL(mime, data), nil
	case "url":
		url := str(source["url"])
		if url == "" {
			return "", fmt.Errorf("invalid Messages image url")
		}
		return url, nil
	}
	return "", mediaConversionError("Messages image source %q", str(source["type"]))
}

// geminiInlineImage reads a Gemini inlineData part in both documented spellings.
func geminiInlineImage(part Obj) (string, bool) {
	for _, key := range []string{"inlineData", "inline_data"} {
		value, exists := part[key]
		if !exists || value == nil {
			continue
		}
		inline := object(value)
		mime := str(inline["mimeType"])
		if mime == "" {
			mime = str(inline["mime_type"])
		}
		data := str(inline["data"])
		if mime == "" || data == "" {
			return "", false
		}
		return dataURL(mime, data), true
	}
	return "", false
}

func object(v any) Obj {
	o, _ := v.(map[string]any)
	if o == nil {
		return Obj{}
	}
	return o
}
func list(v any) []any     { a, _ := v.([]any); return a }
func str(v any) string     { s, _ := v.(string); return s }
func number(v any) float64 { n, _ := v.(float64); return n }
func raw(v any) string     { b, _ := json.Marshal(v); return string(b) }
func Supported(p string) bool {
	return p == "chat" || p == "messages" || p == "responses" || p == "gemini"
}

type ToolCall struct{ ID, Name, Arguments string }
type Message struct {
	Role, Text, ToolID string
	Reasoning          string
	Calls              []ToolCall
	// Images are the inline images of this turn, appended after its text. The
	// neutral form keeps only what every dialect can express, so a document, an
	// audio part or a file reference is rejected instead of silently dropped.
	Images []Image
}
type Request struct {
	Model, System     string
	Messages          []Message
	Tools             []Obj
	Max               int
	Temperature, TopP any
	Stream            bool
	ToolChoice        any
	Stop              []string
}

func textContent(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	out := ""
	for _, v := range list(v) {
		o := object(v)
		switch str(o["type"]) {
		case "text", "input_text", "output_text":
			out += str(o["text"])
		default:
			return "", fmt.Errorf("unsupported content block: %s", str(o["type"]))
		}
	}
	return out, nil
}

// inputMediaTypes are the input media block types with no neutral equivalent.
// A cross-protocol request carrying one is a limit of this translator, not a
// malformed request, so it gets ErrMediaConversionUnsupported.
var inputMediaTypes = map[string]bool{
	"document": true, "file": true, "input_file": true,
	"audio": true, "input_audio": true, "video": true, "input_video": true,
}

// imageContent decodes a Chat- or Responses-shaped content value into text plus
// inline images. Both dialects carry the same text part names and mint images as
// `image_url`, so one decoder serves both and only the URL reader differs.
func imageContent(v any, textTypes []string, imageURL func(Obj) (string, error)) (string, []Image, error) {
	if s, ok := v.(string); ok {
		return s, nil, nil
	}
	text := ""
	out := []Image{}
	for _, v := range list(v) {
		o := object(v)
		typ := str(o["type"])
		isText := false
		for _, name := range textTypes {
			if typ == name {
				text += str(o["text"])
				isText = true
				break
			}
		}
		if isText {
			continue
		}
		if typ == "image_url" || typ == "input_image" {
			url, err := imageURL(o)
			if err != nil {
				return "", nil, err
			}
			if url == "" {
				return "", nil, fmt.Errorf("image part without a url")
			}
			out = append(out, Image{URL: url})
			continue
		}
		if inputMediaTypes[typ] {
			return "", nil, mediaConversionError("input media part %q", typ)
		}
		return "", nil, fmt.Errorf("unsupported content block: %s", typ)
	}
	return text, out, nil
}

// toolChoice is the protocol-neutral form of a tool choice. Request.ToolChoice
// stays `any` because callers such as the model pool hand in Chat-shaped JSON,
// so encoders funnel it through normalizeToolChoice and reject a constraint the
// target cannot express instead of degrading it to "auto".
type toolChoice struct {
	mode  string   // "", "auto", "none", "required", "function", "validated", "restricted"
	names []string // function names for "function" and "restricted"
}

func toolChoiceFields(o Obj, allowed ...string) error {
	for k := range o {
		known := false
		for _, name := range allowed {
			if k == name {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("tool choice field cannot be translated: %s", k)
		}
	}
	return nil
}

func namedToolChoice(v any, allowed ...string) (toolChoice, error) {
	s, ok := v.(string)
	if !ok {
		return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", raw(v))
	}
	for _, name := range allowed {
		if s == name {
			return toolChoice{mode: s}, nil
		}
	}
	return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", s)
}

func chatToolChoice(v any) (toolChoice, error) {
	if v == nil {
		return toolChoice{}, nil
	}
	if _, ok := v.(string); ok {
		return namedToolChoice(v, "auto", "none", "required")
	}
	tc, ok := v.(map[string]any)
	if !ok {
		return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", raw(v))
	}
	if err := toolChoiceFields(tc, "type", "function"); err != nil {
		return toolChoice{}, err
	}
	if str(tc["type"]) != "function" {
		return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", raw(v))
	}
	f := object(tc["function"])
	if err := toolChoiceFields(f, "name"); err != nil {
		return toolChoice{}, err
	}
	name := str(f["name"])
	if name == "" {
		return toolChoice{}, fmt.Errorf("tool choice function name is required")
	}
	return toolChoice{mode: "function", names: []string{name}}, nil
}

func messagesToolChoice(v any) (toolChoice, error) {
	if v == nil {
		return toolChoice{}, nil
	}
	tc, ok := v.(map[string]any)
	if !ok {
		return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", raw(v))
	}
	if err := toolChoiceFields(tc, "type", "name"); err != nil {
		return toolChoice{}, err
	}
	switch str(tc["type"]) {
	case "auto":
		return toolChoice{mode: "auto"}, nil
	case "none":
		return toolChoice{mode: "none"}, nil
	case "any":
		return toolChoice{mode: "required"}, nil
	case "tool":
		name := str(tc["name"])
		if name == "" {
			return toolChoice{}, fmt.Errorf("tool choice function name is required")
		}
		return toolChoice{mode: "function", names: []string{name}}, nil
	}
	return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", raw(v))
}

func responsesToolChoice(v any) (toolChoice, error) {
	if v == nil {
		return toolChoice{}, nil
	}
	if _, ok := v.(string); ok {
		return namedToolChoice(v, "auto", "none", "required")
	}
	tc, ok := v.(map[string]any)
	if !ok {
		return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", raw(v))
	}
	if err := toolChoiceFields(tc, "type", "name"); err != nil {
		return toolChoice{}, err
	}
	if str(tc["type"]) != "function" {
		return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", raw(v))
	}
	name := str(tc["name"])
	if name == "" {
		return toolChoice{}, fmt.Errorf("tool choice function name is required")
	}
	return toolChoice{mode: "function", names: []string{name}}, nil
}

// geminiToolChoice normalizes toolConfig.functionCallingConfig. VALIDATED is a
// Gemini-only constraint and must never collapse into AUTO, so it keeps its own
// mode and fails closed when the target cannot express it.
func geminiToolChoice(v any) (toolChoice, error) {
	if v == nil {
		return toolChoice{}, nil
	}
	cfg, ok := v.(map[string]any)
	if !ok {
		return toolChoice{}, fmt.Errorf("invalid Gemini tool configuration")
	}
	for k := range cfg {
		if k != "functionCallingConfig" {
			return toolChoice{}, fmt.Errorf("Gemini tool setting cannot be translated: %s", k)
		}
	}
	fc := object(cfg["functionCallingConfig"])
	for k := range fc {
		if k != "mode" && k != "allowedFunctionNames" {
			return toolChoice{}, fmt.Errorf("Gemini tool setting cannot be translated: %s", k)
		}
	}
	names := []string{}
	if v, exists := fc["allowedFunctionNames"]; exists && v != nil {
		a, ok := v.([]any)
		if !ok {
			return toolChoice{}, fmt.Errorf("invalid Gemini allowed function names")
		}
		for _, v := range a {
			name := str(v)
			if name == "" {
				return toolChoice{}, fmt.Errorf("invalid Gemini allowed function names")
			}
			names = append(names, name)
		}
	}
	mode := str(fc["mode"])
	if len(names) > 0 && mode != "ANY" {
		return toolChoice{}, fmt.Errorf("Gemini allowed function names require ANY mode")
	}
	switch mode {
	case "":
		return toolChoice{}, nil
	case "AUTO":
		return toolChoice{mode: "auto"}, nil
	case "NONE":
		return toolChoice{mode: "none"}, nil
	case "VALIDATED":
		return toolChoice{mode: "validated"}, nil
	case "ANY":
		switch len(names) {
		case 0:
			return toolChoice{mode: "required"}, nil
		case 1:
			return toolChoice{mode: "function", names: names}, nil
		}
		return toolChoice{mode: "restricted", names: names}, nil
	}
	return toolChoice{}, fmt.Errorf("unsupported Gemini function calling mode: %s", mode)
}

// normalizeToolChoice accepts the canonical shapes an encoder can receive: nil,
// a plain mode string, a Chat/Responses-shaped object, or a decoded toolChoice.
func normalizeToolChoice(v any) (toolChoice, error) {
	switch tc := v.(type) {
	case nil:
		return toolChoice{}, nil
	case toolChoice:
		return tc, nil
	case string:
		switch tc {
		case "auto", "none", "required":
			return toolChoice{mode: tc}, nil
		}
		return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", tc)
	case map[string]any:
		switch str(tc["type"]) {
		case "function":
			if err := toolChoiceFields(tc, "type", "function", "name"); err != nil {
				return toolChoice{}, err
			}
			if f, exists := tc["function"]; exists {
				if err := toolChoiceFields(object(f), "name"); err != nil {
					return toolChoice{}, err
				}
			}
			name := str(object(tc["function"])["name"])
			if name == "" {
				name = str(tc["name"])
			}
			if name == "" {
				return toolChoice{}, fmt.Errorf("tool choice function name is required")
			}
			return toolChoice{mode: "function", names: []string{name}}, nil
		case "validated":
			return toolChoice{mode: "validated"}, nil
		}
	}
	return toolChoice{}, fmt.Errorf("unsupported tool choice: %s", raw(v))
}

// encodeToolChoice renders a normalized choice for the target protocol. For
// Gemini the returned value is the complete toolConfig; for the other protocols
// it is the tool_choice value. A nil result means tool use is unconstrained.
func encodeToolChoice(p string, tc toolChoice) (any, error) {
	switch tc.mode {
	case "":
		return nil, nil
	case "auto", "none":
		switch p {
		case "chat", "responses":
			return tc.mode, nil
		case "messages":
			return Obj{"type": tc.mode}, nil
		case "gemini":
			mode := "AUTO"
			if tc.mode == "none" {
				mode = "NONE"
			}
			return Obj{"functionCallingConfig": Obj{"mode": mode}}, nil
		}
	case "required":
		switch p {
		case "chat", "responses":
			return "required", nil
		case "messages":
			return Obj{"type": "any"}, nil
		case "gemini":
			return Obj{"functionCallingConfig": Obj{"mode": "ANY"}}, nil
		}
	case "function":
		if len(tc.names) != 1 {
			return nil, fmt.Errorf("unsupported tool choice")
		}
		name := tc.names[0]
		switch p {
		case "chat":
			return Obj{"type": "function", "function": Obj{"name": name}}, nil
		case "messages":
			return Obj{"type": "tool", "name": name}, nil
		case "responses":
			return Obj{"type": "function", "name": name}, nil
		case "gemini":
			return Obj{"functionCallingConfig": Obj{"mode": "ANY", "allowedFunctionNames": []string{name}}}, nil
		}
	case "restricted":
		if p == "gemini" {
			return Obj{"functionCallingConfig": Obj{"mode": "ANY", "allowedFunctionNames": tc.names}}, nil
		}
		return nil, fmt.Errorf("tool choice restricted to multiple functions cannot be represented by target")
	case "validated":
		if p == "gemini" {
			return Obj{"functionCallingConfig": Obj{"mode": "VALIDATED"}}, nil
		}
		return nil, fmt.Errorf("validated tool choice cannot be represented by target")
	}
	return nil, fmt.Errorf("unsupported tool choice")
}

func DecodeRequest(p string, o Obj) (Request, error) {
	r := Request{Model: str(o["model"]), Stream: o["stream"] == true, Max: 4096}
	if !Supported(p) {
		return r, fmt.Errorf("unsupported protocol")
	}
	if err := conversionMessageFields(p, o); err != nil {
		return r, err
	}
	// These fields have provider-specific semantics that cannot be translated.
	allowed := map[string]bool{}
	common := map[string][]string{
		"chat":      {"model", "stream", "temperature", "top_p", "tools", "tool_choice", "max_tokens", "max_completion_tokens", "messages", "stream_options", "stop"},
		"messages":  {"model", "stream", "temperature", "top_p", "tools", "tool_choice", "max_tokens", "messages", "system", "stop_sequences"},
		"responses": {"model", "stream", "temperature", "top_p", "tools", "tool_choice", "max_output_tokens", "input", "instructions", "store"},
		"gemini":    {"model", "stream", "contents", "systemInstruction", "generationConfig", "toolConfig", "tools"},
	}[p]
	for _, k := range common {
		allowed[k] = true
	}
	for k, v := range o {
		if !allowed[k] && v != nil {
			return r, fmt.Errorf("field cannot be translated: %s", k)
		}
	}
	for _, tool := range list(o["tools"]) {
		t := object(tool)
		if t["functionDeclarations"] != nil {
			for k := range t {
				if k != "functionDeclarations" {
					return r, fmt.Errorf("tool field cannot be translated: %s", k)
				}
			}
			for _, d := range list(t["functionDeclarations"]) {
				for k := range object(d) {
					if k != "name" && k != "description" && k != "parameters" {
						return r, fmt.Errorf("function declaration field cannot be translated: %s", k)
					}
				}
			}
			continue
		}
		// Validate the tool envelope itself: an unknown outer key such as
		// cache_control would otherwise be dropped while its function is kept.
		for k := range t {
			switch p {
			case "chat":
				if k != "type" && k != "function" {
					return r, fmt.Errorf("tool field cannot be translated: %s", k)
				}
			case "messages":
				if k != "type" && k != "name" && k != "description" && k != "input_schema" {
					return r, fmt.Errorf("tool field cannot be translated: %s", k)
				}
			case "responses":
				if k != "type" && k != "name" && k != "description" && k != "parameters" && k != "strict" {
					return r, fmt.Errorf("tool field cannot be translated: %s", k)
				}
			case "gemini":
				return r, fmt.Errorf("tool field cannot be translated: %s", k)
			}
		}
		if p == "chat" {
			for k := range object(t["function"]) {
				if k != "name" && k != "description" && k != "parameters" && k != "strict" {
					return r, fmt.Errorf("tool field cannot be translated: %s", k)
				}
			}
		}
	}
	r.Temperature = o["temperature"]
	r.TopP = o["top_p"]
	for _, name := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		if n := int(number(o[name])); n > 0 {
			r.Max = n
		}
	}
	var err error
	switch p {
	case "chat":
		for _, v := range list(o["messages"]) {
			m := object(v)
			role := str(m["role"])
			if role != "user" && role != "assistant" && role != "system" && role != "developer" && role != "tool" {
				return r, fmt.Errorf("unsupported role")
			}
			text, images, e := imageContent(m["content"], []string{"text", "input_text", "output_text"}, func(o Obj) (string, error) {
				return imageURLValue(o["image_url"]), nil
			})
			if e != nil {
				return r, e
			}
			if role == "system" || role == "developer" {
				if len(images) > 0 {
					return r, mediaConversionError("image in a system message")
				}
				if r.System != "" {
					r.System += "\n"
				}
				r.System += text
				continue
			}
			msg := Message{Role: role, Text: text, ToolID: str(m["tool_call_id"]), Reasoning: str(m["reasoning_content"]), Images: images}
			for _, t := range list(m["tool_calls"]) {
				c := object(t)
				f := object(c["function"])
				if str(c["type"]) != "function" {
					return r, fmt.Errorf("unsupported tool call")
				}
				msg.Calls = append(msg.Calls, ToolCall{ID: str(c["id"]), Name: str(f["name"]), Arguments: str(f["arguments"])})
			}
			r.Messages = append(r.Messages, msg)
		}
		for _, v := range list(o["tools"]) {
			t := object(v)
			if str(t["type"]) != "function" {
				return r, fmt.Errorf("only function tools can be translated")
			}
			r.Tools = append(r.Tools, object(t["function"]))
		}
		tc, e := chatToolChoice(o["tool_choice"])
		if e != nil {
			return r, e
		}
		if tc.mode != "" {
			r.ToolChoice = tc
		}
	case "messages":
		r.System, err = textContent(o["system"])
		if err != nil {
			return r, err
		}
		for _, v := range list(o["messages"]) {
			m := object(v)
			role := str(m["role"])
			if role != "user" && role != "assistant" {
				return r, fmt.Errorf("unsupported role")
			}
			msg := Message{Role: role}
			if s, ok := m["content"].(string); ok {
				msg.Text = s
			} else {
				for _, v := range list(m["content"]) {
					c := object(v)
					switch str(c["type"]) {
					case "text":
						msg.Text += str(c["text"])
					case "image":
						url, e := messagesImageSource(object(c["source"]))
						if e != nil {
							return r, e
						}
						msg.Images = append(msg.Images, Image{URL: url})
					case "document":
						// A document has no neutral form: Chat and Gemini cannot carry
						// a Messages document, and pretending it is text would answer the
						// wrong question.
						return r, mediaConversionError("Messages document part")
					case "thinking":
						if c["signature"] != nil {
							return r, fmt.Errorf("signed reasoning requires native protocol")
						}
						msg.Reasoning += str(c["thinking"])
					case "tool_use":
						msg.Calls = append(msg.Calls, ToolCall{ID: str(c["id"]), Name: str(c["name"]), Arguments: raw(c["input"])})
					case "tool_result":
						if msg.Text != "" || len(msg.Calls) > 0 || len(msg.Images) > 0 {
							r.Messages = append(r.Messages, msg)
							msg = Message{Role: role}
						}
						s, e := textContent(c["content"])
						if e != nil {
							return r, e
						}
						if c["is_error"] == true {
							return r, fmt.Errorf("tool error semantics cannot be translated")
						}
						r.Messages = append(r.Messages, Message{Role: "tool", ToolID: str(c["tool_use_id"]), Text: s})
					default:
						return r, fmt.Errorf("unsupported Messages content")
					}
				}
			}
			if msg.Text != "" || msg.Reasoning != "" || len(msg.Calls) > 0 || len(msg.Images) > 0 {
				r.Messages = append(r.Messages, msg)
			}
		}
		for _, v := range list(o["tools"]) {
			t := object(v)
			if t["type"] != nil {
				return r, fmt.Errorf("provider-specific tools cannot be translated")
			}
			r.Tools = append(r.Tools, Obj{"name": t["name"], "description": t["description"], "parameters": t["input_schema"]})
		}
		tc, e := messagesToolChoice(o["tool_choice"])
		if e != nil {
			return r, e
		}
		if tc.mode != "" {
			r.ToolChoice = tc
		}
	case "responses":
		r.System = str(o["instructions"])
		pendingReasoning := ""
		if s, ok := o["input"].(string); ok {
			r.Messages = append(r.Messages, Message{Role: "user", Text: s})
		} else {
			for _, v := range list(o["input"]) {
				m := object(v)
				switch str(m["type"]) {
				case "reasoning":
					thought, e := plainReasoningItem(m)
					if e != nil {
						return r, e
					}
					pendingReasoning += thought
				case "function_call":
					r.Messages = append(r.Messages, Message{Role: "assistant", Reasoning: pendingReasoning, Calls: []ToolCall{{ID: str(m["call_id"]), Name: str(m["name"]), Arguments: str(m["arguments"])}}})
					pendingReasoning = ""
				case "function_call_output":
					s, ok := m["output"].(string)
					if !ok {
						return r, fmt.Errorf("tool output must be text")
					}
					r.Messages = append(r.Messages, Message{Role: "tool", ToolID: str(m["call_id"]), Text: s})
				case "input_image":
					// An image is a valid standalone input item, not only a part of a
					// message item.
					url := imageURLValue(m["image_url"])
					if url == "" {
						return r, fmt.Errorf("image item without a url")
					}
					r.Messages = append(r.Messages, Message{Role: "user", Images: []Image{{URL: url}}})
				case "", "message":
					s, images, e := imageContent(m["content"], []string{"input_text", "output_text", "text"}, func(o Obj) (string, error) {
						return imageURLValue(o["image_url"]), nil
					})
					if e != nil {
						return r, e
					}
					role := str(m["role"])
					if role == "system" || role == "developer" {
						if len(images) > 0 {
							return r, mediaConversionError("image in a system message")
						}
						r.System += "\n" + s
					} else if role == "user" || role == "assistant" {
						msg := Message{Role: role, Text: s, Images: images}
						if role == "assistant" {
							msg.Reasoning = pendingReasoning
							pendingReasoning = ""
						} else if pendingReasoning != "" {
							return r, fmt.Errorf("reasoning must precede an assistant turn")
						}
						r.Messages = append(r.Messages, msg)
					} else {
						return r, fmt.Errorf("unsupported role")
					}
				default:
					return r, fmt.Errorf("unsupported Responses input item")
				}
			}
			if pendingReasoning != "" {
				return r, fmt.Errorf("orphan reasoning history")
			}
		}
		for _, v := range list(o["tools"]) {
			t := object(v)
			if str(t["type"]) != "function" {
				return r, fmt.Errorf("only function tools can be translated")
			}
			r.Tools = append(r.Tools, Obj{"name": t["name"], "description": t["description"], "parameters": t["parameters"], "strict": t["strict"]})
		}
		tc, e := responsesToolChoice(o["tool_choice"])
		if e != nil {
			return r, e
		}
		if tc.mode != "" {
			r.ToolChoice = tc
		}
	case "gemini":
		if sys := object(o["systemInstruction"]); len(sys) > 0 {
			for _, part := range list(sys["parts"]) {
				x := object(part)
				if len(x) != 1 || x["text"] == nil {
					return r, fmt.Errorf("unsupported system part")
				}
				r.System += str(x["text"])
			}
		}
		// Parallel calls may reuse a name, so each name keeps its call ids in
		// issue order and a response without an id consumes the oldest one.
		callIDs := map[string][]string{}
		serial := 0
		for _, v := range list(o["contents"]) {
			m := object(v)
			role := str(m["role"])
			if role == "" {
				role = "user"
			}
			if role == "model" {
				role = "assistant"
			}
			if role != "user" && role != "assistant" {
				return r, fmt.Errorf("unsupported Gemini role")
			}
			msg := Message{Role: role}
			for _, v := range list(m["parts"]) {
				part := object(v)
				// A part is a proto oneof. Validation refuses a mixed part, but
				// DecodeRequest is also called directly, and keeping only the first
				// payload it matches drops the other one without a trace.
				if part["text"] != nil && (part["functionCall"] != nil || part["functionResponse"] != nil) {
					return r, fmt.Errorf("Gemini part mixes text with a function payload")
				}
				if part["text"] != nil && len(part) == 1 {
					msg.Text += str(part["text"])
				} else if f, ok := part["functionCall"]; ok {
					c := object(f)
					serial++
					id := str(c["id"])
					if id == "" {
						id = fmt.Sprintf("call_%d", serial)
					}
					name := str(c["name"])
					callIDs[name] = append(callIDs[name], id)
					msg.Calls = append(msg.Calls, ToolCall{ID: id, Name: name, Arguments: raw(c["args"])})
				} else if f, ok := part["functionResponse"]; ok {
					c := object(f)
					name := str(c["name"])
					id := str(c["id"])
					if id == "" {
						queue := callIDs[name]
						if len(queue) == 0 {
							return r, fmt.Errorf("tool response has no matching call")
						}
						id = queue[0]
						callIDs[name] = queue[1:]
					} else if queue := callIDs[name]; len(queue) > 0 {
						// An explicit id also consumes its queued call so a later
						// name-only response cannot be matched to it twice.
						for i, queued := range queue {
							if queued == id {
								callIDs[name] = append(queue[:i:i], queue[i+1:]...)
								break
							}
						}
					}
					r.Messages = append(r.Messages, Message{Role: "tool", ToolID: id, Text: raw(c["response"])})
				} else if url, inline := geminiInlineImage(part); inline {
					if part["text"] != nil {
						return r, fmt.Errorf("Gemini part mixes text with an image")
					}
					msg.Images = append(msg.Images, Image{URL: url})
				} else if part["fileData"] != nil || part["file_data"] != nil {
					// A file reference names an object on the provider's side: this
					// gateway can neither fetch it nor express it in another dialect.
					return r, mediaConversionError("Gemini fileData part")
				} else {
					return r, fmt.Errorf("unsupported Gemini part")
				}
			}
			if msg.Text != "" || len(msg.Calls) > 0 || len(msg.Images) > 0 {
				r.Messages = append(r.Messages, msg)
			}
		}
		cfg := object(o["generationConfig"])
		for k := range cfg {
			if k != "maxOutputTokens" && k != "temperature" && k != "topP" && k != "stopSequences" {
				return r, fmt.Errorf("Gemini generation setting cannot be translated: %s", k)
			}
		}
		if n := int(number(cfg["maxOutputTokens"])); n > 0 {
			r.Max = n
		}
		r.Temperature = cfg["temperature"]
		r.TopP = cfg["topP"]
		for _, s := range list(cfg["stopSequences"]) {
			r.Stop = append(r.Stop, str(s))
		}
		for _, v := range list(o["tools"]) {
			t := object(v)
			if len(t) != 1 || t["functionDeclarations"] == nil {
				return r, fmt.Errorf("unsupported Gemini tool")
			}
			for _, d := range list(t["functionDeclarations"]) {
				r.Tools = append(r.Tools, object(d))
			}
		}
		tc, e := geminiToolChoice(o["toolConfig"])
		if e != nil {
			return r, e
		}
		if tc.mode != "" {
			r.ToolChoice = tc
		}
	}
	for _, name := range []string{"stop", "stop_sequences"} {
		switch v := o[name].(type) {
		case string:
			r.Stop = []string{v}
		case []any:
			for _, s := range v {
				r.Stop = append(r.Stop, str(s))
			}
		}
	}
	if len(r.Messages) == 0 {
		return r, fmt.Errorf("empty conversation")
	}
	for _, m := range r.Messages {
		for _, c := range m.Calls {
			if c.ID == "" || c.Name == "" || !json.Valid([]byte(c.Arguments)) {
				return r, fmt.Errorf("invalid function call arguments")
			}
		}
	}
	return r, nil
}

func EncodeRequest(p string, r Request) (Obj, error) {
	if p == "gemini" {
		for _, m := range r.Messages {
			if m.Reasoning != "" {
				return nil, fmt.Errorf("reasoning conversion to Gemini is not supported")
			}
		}
	}
	o := Obj{"model": r.Model, "stream": r.Stream}
	choice, err := normalizeToolChoice(r.ToolChoice)
	if err != nil {
		return nil, err
	}
	tools := []any{}
	for _, t := range r.Tools {
		if t["strict"] == true && p != "chat" && p != "responses" {
			return nil, fmt.Errorf("strict function schema unsupported by target")
		}
	}
	switch p {
	case "chat":
		messages := []any{}
		if r.System != "" {
			messages = append(messages, Obj{"role": "system", "content": r.System})
		}
		for _, m := range r.Messages {
			x := Obj{"role": m.Role, "content": m.Text}
			if len(m.Images) > 0 {
				// A string content cannot carry an image, so the text becomes its own
				// part and the images follow in order.
				content := []any{}
				if m.Text != "" {
					content = append(content, Obj{"type": "text", "text": m.Text})
				}
				for _, img := range m.Images {
					content = append(content, Obj{"type": "image_url", "image_url": Obj{"url": img.URL}})
				}
				x["content"] = content
			}
			if m.Reasoning != "" {
				x["reasoning_content"] = m.Reasoning
			}
			if m.Role == "tool" {
				x["tool_call_id"] = m.ToolID
			}
			if len(m.Calls) > 0 {
				calls := []any{}
				for _, c := range m.Calls {
					calls = append(calls, Obj{"id": c.ID, "type": "function", "function": Obj{"name": c.Name, "arguments": c.Arguments}})
				}
				x["tool_calls"] = calls
			}
			messages = append(messages, x)
		}
		o["messages"] = messages
		o["max_tokens"] = r.Max
		for _, t := range r.Tools {
			tools = append(tools, Obj{"type": "function", "function": t})
		}
		if v, e := encodeToolChoice("chat", choice); e != nil {
			return nil, e
		} else if v != nil {
			o["tool_choice"] = v
		}
	case "messages":
		messages := []any{}
		for _, m := range r.Messages {
			blocks := []any{}
			role := m.Role
			if role == "tool" {
				role = "user"
				blocks = append(blocks, Obj{"type": "tool_result", "tool_use_id": m.ToolID, "content": m.Text})
			} else {
				if m.Reasoning != "" {
					blocks = append(blocks, Obj{"type": "thinking", "thinking": m.Reasoning})
				}
				if m.Text != "" {
					blocks = append(blocks, Obj{"type": "text", "text": m.Text})
				}
				for _, img := range m.Images {
					blocks = append(blocks, Obj{"type": "image", "source": messagesImageEncoder(img.URL)})
				}
				for _, c := range m.Calls {
					var args any
					if json.Unmarshal([]byte(c.Arguments), &args) != nil {
						return nil, fmt.Errorf("invalid tool args")
					}
					blocks = append(blocks, Obj{"type": "tool_use", "id": c.ID, "name": c.Name, "input": args})
				}
			}
			if len(messages) > 0 && str(object(messages[len(messages)-1])["role"]) == role {
				prev := object(messages[len(messages)-1])
				prev["content"] = append(list(prev["content"]), blocks...)
			} else {
				messages = append(messages, Obj{"role": role, "content": blocks})
			}
		}
		o["messages"] = messages
		o["max_tokens"] = r.Max
		if r.System != "" {
			o["system"] = r.System
		}
		for _, t := range r.Tools {
			tools = append(tools, toolDescription(Obj{"name": t["name"], "description": t["description"], "input_schema": t["parameters"]}))
		}
		if v, e := encodeToolChoice("messages", choice); e != nil {
			return nil, e
		} else if v != nil {
			o["tool_choice"] = v
		}
	case "responses":
		if len(r.Stop) > 0 {
			return nil, fmt.Errorf("stop sequences cannot be represented by Responses")
		}
		input := []any{}
		for _, m := range r.Messages {
			if m.Reasoning != "" {
				input = append(input, reasoningItem(m.Reasoning))
			}
			if m.Role == "tool" {
				input = append(input, Obj{"type": "function_call_output", "call_id": m.ToolID, "output": m.Text})
				continue
			}
			if len(m.Images) > 0 {
				parts := []any{}
				if m.Text != "" {
					parts = append(parts, Obj{"type": "input_text", "text": m.Text})
				}
				for _, img := range m.Images {
					parts = append(parts, Obj{"type": "input_image", "image_url": img.URL})
				}
				input = append(input, Obj{"type": "message", "role": m.Role, "content": parts})
			} else if m.Text != "" {
				input = append(input, Obj{"type": "message", "role": m.Role, "content": m.Text})
			}
			for _, c := range m.Calls {
				input = append(input, Obj{"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": c.Arguments})
			}
		}
		o["input"] = input
		o["max_output_tokens"] = r.Max
		o["store"] = false
		if r.System != "" {
			o["instructions"] = r.System
		}
		for _, t := range r.Tools {
			tools = append(tools, toolDescription(Obj{"type": "function", "name": t["name"], "description": t["description"], "parameters": t["parameters"], "strict": t["strict"]}))
		}
		if v, e := encodeToolChoice("responses", choice); e != nil {
			return nil, e
		} else if v != nil {
			o["tool_choice"] = v
		}
	case "gemini":
		delete(o, "model")
		delete(o, "stream")
		contents := []any{}
		names := map[string]string{}
		for _, m := range r.Messages {
			role := m.Role
			if role == "assistant" {
				role = "model"
			}
			parts := []any{}
			if m.Role == "tool" {
				role = "user"
				name := names[m.ToolID]
				if name == "" {
					return nil, fmt.Errorf("tool response has no matching call")
				}
				var response any
				if json.Unmarshal([]byte(m.Text), &response) != nil {
					response = Obj{"result": m.Text}
				}
				if _, ok := response.(map[string]any); !ok {
					response = Obj{"result": response}
				}
				parts = append(parts, Obj{"functionResponse": Obj{"id": m.ToolID, "name": name, "response": response}})
			} else {
				if m.Text != "" {
					parts = append(parts, Obj{"text": m.Text})
				}
				for _, img := range m.Images {
					// Gemini carries inline bytes only: a remote URL would need a
					// pre-fetch this translator does not do, so it is a conversion
					// limit rather than a rejected request.
					mime, data, ok := splitDataURL(img.URL)
					if !ok {
						return nil, mediaConversionError("Gemini requires base64 inline images")
					}
					parts = append(parts, Obj{"inlineData": Obj{"mimeType": mime, "data": data}})
				}
				for _, c := range m.Calls {
					names[c.ID] = c.Name
					var args any
					if json.Unmarshal([]byte(c.Arguments), &args) != nil {
						return nil, fmt.Errorf("invalid tool args")
					}
					parts = append(parts, Obj{"functionCall": Obj{"id": c.ID, "name": c.Name, "args": args}})
				}
			}
			contents = append(contents, Obj{"role": role, "parts": parts})
		}
		o["contents"] = contents
		if r.System != "" {
			o["systemInstruction"] = Obj{"parts": []any{Obj{"text": r.System}}}
		}
		cfg := Obj{"maxOutputTokens": r.Max}
		if r.Temperature != nil {
			cfg["temperature"] = r.Temperature
		}
		if r.TopP != nil {
			cfg["topP"] = r.TopP
		}
		if len(r.Stop) > 0 {
			cfg["stopSequences"] = r.Stop
		}
		o["generationConfig"] = cfg
		for _, t := range r.Tools {
			tools = append(tools, toolDescription(Obj{"name": t["name"], "description": t["description"], "parameters": t["parameters"]}))
		}
		if v, e := encodeToolChoice("gemini", choice); e != nil {
			return nil, e
		} else if v != nil {
			o["toolConfig"] = v
		}
	default:
		return nil, fmt.Errorf("unsupported target protocol")
	}
	if len(tools) > 0 {
		if p == "gemini" {
			o["tools"] = []any{Obj{"functionDeclarations": tools}}
		} else {
			o["tools"] = tools
		}
	}
	if p != "gemini" {
		if r.Temperature != nil {
			o["temperature"] = r.Temperature
		}
		if r.TopP != nil {
			o["top_p"] = r.TopP
		}
		if len(r.Stop) > 0 {
			field := "stop"
			if p == "messages" {
				field = "stop_sequences"
			}
			o[field] = r.Stop
		}
	}
	for k, v := range o {
		if v == nil {
			delete(o, k)
		}
	}
	return o, nil
}
func ConvertRequest(from, to string, payload map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if err := ValidateRequest(from, payload); err != nil {
		return nil, err
	}
	if from == to {
		return payload, nil
	}
	var o Obj
	b, _ := json.Marshal(payload)
	if json.Unmarshal(b, &o) != nil {
		return nil, fmt.Errorf("invalid JSON")
	}
	r, err := DecodeRequest(from, o)
	if err != nil {
		return nil, err
	}
	out, err := EncodeRequest(to, r)
	if err != nil {
		return nil, err
	}
	data, _ := json.Marshal(out)
	var result map[string]json.RawMessage
	err = json.Unmarshal(data, &result)
	return result, err
}

type Response struct {
	ID, Model, Text, Finish    string
	Reasoning                  string
	Calls                      []ToolCall
	Input, Output, Read, Write *int64
}

func count(o Obj, k string) *int64 {
	n, ok := o[k].(float64)
	if !ok || n < 0 || n > 1e10 {
		return nil
	}
	v := int64(n)
	return &v
}

// cacheCreation reads Anthropic cache-creation usage. The two TTL buckets are
// authoritative when present (a missing bucket counts as zero); the flat total
// is the fallback for providers that report only that.
func cacheCreation(u Obj) *int64 {
	details := object(u["cache_creation"])
	a, b := count(details, "ephemeral_5m_input_tokens"), count(details, "ephemeral_1h_input_tokens")
	if a != nil || b != nil {
		total := int64(0)
		if a != nil {
			total += *a
		}
		if b != nil {
			total += *b
		}
		if total <= 1e10 {
			return &total
		}
		return nil
	}
	return count(u, "cache_creation_input_tokens")
}
func DecodeResponse(p string, o Obj) (Response, error) {
	r := Response{ID: str(o["id"]), Model: str(o["model"]), Finish: "stop"}
	switch p {
	case "chat":
		choices := list(o["choices"])
		if len(choices) != 1 {
			return r, fmt.Errorf("conversion requires exactly one choice")
		}
		c := object(choices[0])
		m := object(c["message"])
		if m["refusal"] != nil {
			return r, fmt.Errorf("refusal cannot be translated")
		}
		if m["reasoning_content"] != nil {
			v, ok := m["reasoning_content"].(string)
			if !ok {
				return r, fmt.Errorf("invalid reasoning content")
			}
			r.Reasoning = v
		}
		if m["reasoning_signature"] != nil {
			return r, fmt.Errorf("signed reasoning requires native protocol")
		}
		var err error
		r.Text, err = textContent(m["content"])
		if err != nil {
			return r, err
		}
		r.Finish = str(c["finish_reason"])
		for _, v := range list(m["tool_calls"]) {
			t := object(v)
			f := object(t["function"])
			r.Calls = append(r.Calls, ToolCall{ID: str(t["id"]), Name: str(f["name"]), Arguments: str(f["arguments"])})
		}
		u := object(o["usage"])
		r.Input = count(u, "prompt_tokens")
		r.Output = count(u, "completion_tokens")
		r.Read = count(object(u["prompt_tokens_details"]), "cached_tokens")
		if r.Input != nil && r.Read != nil {
			if *r.Read > *r.Input {
				return r, fmt.Errorf("invalid cached usage")
			}
			v := *r.Input - *r.Read
			r.Input = &v
		}
	case "messages":
		for _, v := range list(o["content"]) {
			c := object(v)
			switch str(c["type"]) {
			case "text":
				r.Text += str(c["text"])
			case "thinking":
				if c["signature"] != nil {
					return r, fmt.Errorf("signed reasoning requires native protocol")
				}
				if err := conversionFields(c, "type", "thinking"); err != nil {
					return r, err
				}
				v, ok := c["thinking"].(string)
				if !ok {
					return r, fmt.Errorf("invalid thinking block")
				}
				r.Reasoning += v
			case "tool_use":
				r.Calls = append(r.Calls, ToolCall{ID: str(c["id"]), Name: str(c["name"]), Arguments: raw(c["input"])})
			default:
				return r, fmt.Errorf("response content cannot be translated")
			}
		}
		switch stop := str(o["stop_reason"]); stop {
		case "", "end_turn", "stop_sequence":
			r.Finish = "stop"
		case "max_tokens":
			r.Finish = "length"
		case "tool_use":
			r.Finish = "tool_calls"
		case "refusal":
			r.Finish = "content_filter"
		default:
			// pause_turn / model_context_window_exceeded and any future reason
			// cannot be represented losslessly; refuse instead of calling it "stop".
			return r, fmt.Errorf("unsupported stop reason %q", stop)
		}
		u := object(o["usage"])
		r.Input = count(u, "input_tokens")
		r.Output = count(u, "output_tokens")
		r.Read = count(u, "cache_read_input_tokens")
		r.Write = cacheCreation(u)
	case "responses":
		status := str(o["status"])
		if status != "completed" && status != "incomplete" {
			return r, fmt.Errorf("response not completed")
		}
		if status == "incomplete" {
			// `incomplete` covers both a truncated answer and a filtered one. The
			// detail decides: treating a content filter as `length` told the client
			// to retry a request the provider refused.
			switch str(object(o["incomplete_details"])["reason"]) {
			case "content_filter", "content_filtered", "safety", "blocked":
				r.Finish = "content_filter"
			default:
				r.Finish = "length"
			}
		}
		for _, v := range list(o["output"]) {
			item := object(v)
			switch str(item["type"]) {
			case "message":
				s, e := textContent(item["content"])
				if e != nil {
					return r, e
				}
				r.Text += s
			case "function_call":
				r.Calls = append(r.Calls, ToolCall{ID: str(item["call_id"]), Name: str(item["name"]), Arguments: str(item["arguments"])})
			case "reasoning":
				thought, e := plainReasoningItem(item)
				if e != nil {
					return r, e
				}
				r.Reasoning += thought
			default:
				return r, fmt.Errorf("unsupported response item")
			}
		}
		u := object(o["usage"])
		r.Input = count(u, "input_tokens")
		r.Output = count(u, "output_tokens")
		r.Read = count(object(u["input_tokens_details"]), "cached_tokens")
		if r.Input != nil && r.Read != nil {
			if *r.Read > *r.Input {
				return r, fmt.Errorf("invalid cached usage")
			}
			v := *r.Input - *r.Read
			r.Input = &v
		}
	case "gemini":
		r.ID = str(o["responseId"])
		r.Model = str(o["modelVersion"])
		candidates := list(o["candidates"])
		if len(candidates) != 1 {
			return r, fmt.Errorf("conversion requires exactly one candidate")
		}
		candidate := object(candidates[0])
		for i, v := range list(object(candidate["content"])["parts"]) {
			part := object(v)
			// A provider that puts text and a function call in one part would lose
			// the call here: the text branch wins and the tool call is dropped.
			if part["text"] != nil && part["functionCall"] != nil {
				return r, fmt.Errorf("Gemini part mixes text and a function call")
			}
			if part["thought"] == true {
				return r, fmt.Errorf("reasoning content cannot be translated")
			}
			if part["text"] != nil {
				r.Text += str(part["text"])
			} else if part["functionCall"] != nil {
				f := object(part["functionCall"])
				id := str(f["id"])
				if id == "" {
					id = fmt.Sprintf("call_%d", i)
				}
				r.Calls = append(r.Calls, ToolCall{ID: id, Name: str(f["name"]), Arguments: raw(f["args"])})
			} else {
				return r, fmt.Errorf("unsupported Gemini part")
			}
		}
		switch str(candidate["finishReason"]) {
		case "MAX_TOKENS":
			r.Finish = "length"
		case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
			r.Finish = "content_filter"
		case "STOP", "FINISH_REASON_UNSPECIFIED", "":
			// UNSPECIFIED is the proto default for an ordinary completion.
		default:
			return r, fmt.Errorf("Gemini response blocked")
		}
		u := object(o["usageMetadata"])
		r.Input = count(u, "promptTokenCount")
		r.Output = count(u, "candidatesTokenCount")
		if n := count(u, "thoughtsTokenCount"); n != nil {
			if r.Output == nil {
				r.Output = n
			} else {
				v := *r.Output + *n
				r.Output = &v
			}
		}
		r.Read = count(u, "cachedContentTokenCount")
		if r.Input != nil && r.Read != nil {
			if *r.Read > *r.Input {
				return r, fmt.Errorf("invalid cached usage")
			}
			v := *r.Input - *r.Read
			r.Input = &v
		}
	default:
		return r, fmt.Errorf("unsupported response protocol")
	}
	if r.ID == "" {
		r.ID = "converted"
	}
	if r.Finish != "stop" && r.Finish != "length" && r.Finish != "tool_calls" && r.Finish != "content_filter" {
		return r, fmt.Errorf("finish reason cannot be translated")
	}
	if len(r.Calls) > 0 && r.Finish == "stop" {
		r.Finish = "tool_calls"
	}
	for _, c := range r.Calls {
		if !json.Valid([]byte(c.Arguments)) {
			return r, fmt.Errorf("invalid function arguments")
		}
	}
	return r, nil
}

// toolDescription removes a missing description instead of rendering it as a
// JSON null, which providers reject as an invalid tool declaration.
func toolDescription(o Obj) Obj {
	if _, ok := o["description"].(string); !ok {
		delete(o, "description")
	}
	return o
}

// withUsage attaches usage only when the provider reported something. Emitting
// an empty `"usage": {}` makes strict clients reject an otherwise valid reply.
// Gemini names the object usageMetadata instead of usage.
func withUsage(o Obj, p string, r Response) Obj {
	u := usage(p, r)
	if len(u) == 0 {
		return o
	}
	if p == "gemini" {
		o["usageMetadata"] = u
	} else {
		o["usage"] = u
	}
	return o
}

// usage renders provider usage. Only Messages can report a separate cache
// creation count, so the other protocols fold it into their input count instead
// of failing after the body has already been streamed to the client.
func usage(p string, r Response) Obj {
	u := Obj{}
	set := func(k string, n *int64) {
		if n != nil {
			u[k] = *n
		}
	}
	sum := func(a *int64, rest ...*int64) *int64 {
		if a == nil {
			return nil
		}
		v := *a
		for _, b := range rest {
			if b != nil {
				v += *b
			}
		}
		return &v
	}
	switch p {
	case "chat":
		set("prompt_tokens", sum(r.Input, r.Read, r.Write))
		set("completion_tokens", r.Output)
		if r.Input != nil && r.Output != nil {
			v := *sum(r.Input, r.Read, r.Write) + *r.Output
			u["total_tokens"] = v
		}
		if r.Read != nil {
			u["prompt_tokens_details"] = Obj{"cached_tokens": *r.Read}
		}
	case "messages":
		set("input_tokens", r.Input)
		set("output_tokens", r.Output)
		set("cache_read_input_tokens", r.Read)
		set("cache_creation_input_tokens", r.Write)
	case "responses":
		set("input_tokens", sum(r.Input, r.Read, r.Write))
		set("output_tokens", r.Output)
		if r.Input != nil && r.Output != nil {
			u["total_tokens"] = *sum(r.Input, r.Read, r.Write) + *r.Output
		}
		if r.Read != nil {
			u["input_tokens_details"] = Obj{"cached_tokens": *r.Read}
		}
	case "gemini":
		set("promptTokenCount", sum(r.Input, r.Read, r.Write))
		set("candidatesTokenCount", r.Output)
		set("cachedContentTokenCount", r.Read)
		if r.Input != nil && r.Output != nil {
			u["totalTokenCount"] = *sum(r.Input, r.Read, r.Write) + *r.Output
		}
	}
	return u
}
func EncodeResponse(p string, r Response) (Obj, error) {
	if p == "gemini" && r.Reasoning != "" {
		return nil, fmt.Errorf("reasoning conversion to Gemini is not supported")
	}
	switch p {
	case "chat":
		m := Obj{"role": "assistant", "content": r.Text}
		if r.Reasoning != "" {
			m["reasoning_content"] = r.Reasoning
		}
		calls := []any{}
		for _, c := range r.Calls {
			calls = append(calls, Obj{"id": c.ID, "type": "function", "function": Obj{"name": c.Name, "arguments": c.Arguments}})
		}
		if len(calls) > 0 {
			m["tool_calls"] = calls
		}
		return withUsage(Obj{"id": r.ID, "object": "chat.completion", "model": r.Model, "choices": []any{Obj{"index": 0, "message": m, "finish_reason": r.Finish}}}, p, r), nil
	case "messages":
		blocks := []any{}
		if r.Reasoning != "" {
			blocks = append(blocks, Obj{"type": "thinking", "thinking": r.Reasoning})
		}
		if r.Text != "" {
			blocks = append(blocks, Obj{"type": "text", "text": r.Text})
		}
		for _, c := range r.Calls {
			var a any
			_ = json.Unmarshal([]byte(c.Arguments), &a)
			blocks = append(blocks, Obj{"type": "tool_use", "id": c.ID, "name": c.Name, "input": a})
		}
		reason := "end_turn"
		if r.Finish == "length" {
			reason = "max_tokens"
		}
		if r.Finish == "tool_calls" {
			reason = "tool_use"
		}
		if r.Finish == "content_filter" {
			reason = "refusal"
		}
		return withUsage(Obj{"id": r.ID, "type": "message", "role": "assistant", "model": r.Model, "content": blocks, "stop_reason": reason, "stop_sequence": nil}, p, r), nil
	case "responses":
		output := []any{}
		if r.Reasoning != "" {
			item := reasoningItem(r.Reasoning)
			item["id"] = "rs_" + r.ID
			output = append(output, item)
		}
		if r.Text != "" {
			output = append(output, Obj{"id": "msg_" + r.ID, "type": "message", "role": "assistant", "status": "completed", "content": []any{Obj{"type": "output_text", "text": r.Text, "annotations": []any{}}}})
		}
		for i, c := range r.Calls {
			output = append(output, Obj{"id": fmt.Sprintf("fc_%s_%d", r.ID, i), "type": "function_call", "status": "completed", "call_id": c.ID, "name": c.Name, "arguments": c.Arguments})
		}
		status := "completed"
		o := withUsage(Obj{"id": r.ID, "object": "response", "model": r.Model, "created_at": time.Now().Unix(), "status": status, "output": output}, p, r)
		if r.Finish == "length" {
			o["status"] = "incomplete"
			o["incomplete_details"] = Obj{"reason": "max_output_tokens"}
		}
		if r.Finish == "content_filter" {
			o["status"] = "incomplete"
			o["incomplete_details"] = Obj{"reason": "content_filter"}
		}
		return o, nil
	case "gemini":
		parts := []any{}
		if r.Text != "" {
			parts = append(parts, Obj{"text": r.Text})
		}
		for _, c := range r.Calls {
			var a any
			_ = json.Unmarshal([]byte(c.Arguments), &a)
			parts = append(parts, Obj{"functionCall": Obj{"id": c.ID, "name": c.Name, "args": a}})
		}
		finish := "STOP"
		switch r.Finish {
		case "length":
			finish = "MAX_TOKENS"
		case "content_filter":
			// Gemini expresses a refusal as SAFETY, not as a normal stop: encoding it
			// as STOP told a Gemini SDK the answer was complete.
			finish = "SAFETY"
		}
		return withUsage(Obj{"responseId": r.ID, "modelVersion": r.Model, "candidates": []any{Obj{"index": 0, "content": Obj{"role": "model", "parts": parts}, "finishReason": finish}}}, p, r), nil
	}
	return nil, fmt.Errorf("unsupported target")
}
func ConvertResponse(from, to, model string, body []byte) ([]byte, error) {
	var o Obj
	if json.Unmarshal(body, &o) != nil {
		return nil, fmt.Errorf("invalid response")
	}
	r, err := DecodeResponse(from, o)
	if err != nil {
		return nil, err
	}
	r.Model = model
	out, err := EncodeResponse(to, r)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}
func GeminiPath(path string) (string, bool, bool) {
	prefix := "/v1beta/models/"
	if !strings.HasPrefix(path, prefix) {
		return "", false, false
	}
	value := strings.TrimPrefix(path, prefix)
	for _, suffix := range []string{":streamGenerateContent", ":generateContent"} {
		if strings.HasSuffix(value, suffix) {
			model := strings.TrimSuffix(value, suffix)
			return model, suffix == ":streamGenerateContent", model != ""
		}
	}
	return "", false, false
}
