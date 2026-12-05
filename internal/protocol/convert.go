// Package protocol translates a deliberately bounded text/function-tool subset.
// Unsupported semantics are rejected instead of silently removed.
package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

type Obj = map[string]any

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
			for _, d := range list(t["functionDeclarations"]) {
				for k := range object(d) {
					if k != "name" && k != "description" && k != "parameters" {
						return r, fmt.Errorf("function declaration field cannot be translated: %s", k)
					}
				}
			}
		} else {
			f := t
			if p == "chat" {
				f = object(t["function"])
			}
			for k := range f {
				if k != "type" && k != "function" && k != "name" && k != "description" && k != "parameters" && k != "input_schema" && k != "strict" {
					return r, fmt.Errorf("tool field cannot be translated: %s", k)
				}
			}
		}
	}
	if p == "messages" {
		for k := range object(o["tool_choice"]) {
			if k != "type" && k != "name" {
				return r, fmt.Errorf("tool choice field cannot be translated: %s", k)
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
			text, e := textContent(m["content"])
			if e != nil {
				return r, e
			}
			if role == "system" || role == "developer" {
				if r.System != "" {
					r.System += "\n"
				}
				r.System += text
				continue
			}
			msg := Message{Role: role, Text: text, ToolID: str(m["tool_call_id"]), Reasoning: str(m["reasoning_content"])}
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
		r.ToolChoice = o["tool_choice"]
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
					case "thinking":
						if c["signature"] != nil {
							return r, fmt.Errorf("signed reasoning requires native protocol")
						}
						msg.Reasoning += str(c["thinking"])
					case "tool_use":
						msg.Calls = append(msg.Calls, ToolCall{ID: str(c["id"]), Name: str(c["name"]), Arguments: raw(c["input"])})
					case "tool_result":
						if msg.Text != "" || len(msg.Calls) > 0 {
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
			if msg.Text != "" || msg.Reasoning != "" || len(msg.Calls) > 0 {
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
		tc := object(o["tool_choice"])
		switch str(tc["type"]) {
		case "auto":
			r.ToolChoice = "auto"
		case "any":
			r.ToolChoice = "required"
		case "none":
			r.ToolChoice = "none"
		case "tool":
			r.ToolChoice = Obj{"type": "function", "function": Obj{"name": tc["name"]}}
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
				case "", "message":
					s, e := textContent(m["content"])
					if e != nil {
						return r, e
					}
					role := str(m["role"])
					if role == "system" || role == "developer" {
						r.System += "\n" + s
					} else if role == "user" || role == "assistant" {
						msg := Message{Role: role, Text: s}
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
		switch tc := o["tool_choice"].(type) {
		case string:
			r.ToolChoice = tc
		case map[string]any:
			if str(tc["type"]) != "function" {
				return r, fmt.Errorf("unsupported tool choice")
			}
			r.ToolChoice = Obj{"type": "function", "function": Obj{"name": tc["name"]}}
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
		callNames := map[string]string{}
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
					callNames[name] = id
					msg.Calls = append(msg.Calls, ToolCall{ID: id, Name: name, Arguments: raw(c["args"])})
				} else if f, ok := part["functionResponse"]; ok {
					c := object(f)
					id := str(c["id"])
					if id == "" {
						id = callNames[str(c["name"])]
					}
					if id == "" {
						return r, fmt.Errorf("tool response has no matching call")
					}
					r.Messages = append(r.Messages, Message{Role: "tool", ToolID: id, Text: raw(c["response"])})
				} else {
					return r, fmt.Errorf("unsupported Gemini part")
				}
			}
			if msg.Text != "" || len(msg.Calls) > 0 {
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
		fc := object(object(o["toolConfig"])["functionCallingConfig"])
		switch str(fc["mode"]) {
		case "AUTO":
			r.ToolChoice = "auto"
		case "NONE":
			r.ToolChoice = "none"
		case "ANY":
			names := list(fc["allowedFunctionNames"])
			if len(names) > 1 {
				return r, fmt.Errorf("multiple allowed functions cannot be translated")
			}
			if len(names) == 1 {
				r.ToolChoice = Obj{"type": "function", "function": Obj{"name": names[0]}}
			} else {
				r.ToolChoice = "required"
			}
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
		o["tool_choice"] = r.ToolChoice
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
			tools = append(tools, Obj{"name": t["name"], "description": t["description"], "input_schema": t["parameters"]})
		}
		if r.ToolChoice != nil {
			switch v := r.ToolChoice.(type) {
			case string:
				typ := v
				if v == "required" {
					typ = "any"
				}
				o["tool_choice"] = Obj{"type": typ}
			default:
				o["tool_choice"] = Obj{"type": "tool", "name": object(object(v)["function"])["name"]}
			}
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
			if m.Text != "" {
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
			tools = append(tools, Obj{"type": "function", "name": t["name"], "description": t["description"], "parameters": t["parameters"], "strict": t["strict"]})
		}
		if r.ToolChoice != nil {
			switch v := r.ToolChoice.(type) {
			case string:
				o["tool_choice"] = v
			default:
				o["tool_choice"] = Obj{"type": "function", "name": object(object(v)["function"])["name"]}
			}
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
			tools = append(tools, Obj{"name": t["name"], "description": t["description"], "parameters": t["parameters"]})
		}
		if r.ToolChoice != nil {
			mode := "AUTO"
			fc := Obj{}
			switch v := r.ToolChoice.(type) {
			case string:
				if v == "required" {
					mode = "ANY"
				}
				if v == "none" {
					mode = "NONE"
				}
			default:
				mode = "ANY"
				fc["allowedFunctionNames"] = []any{object(object(v)["function"])["name"]}
			}
			fc["mode"] = mode
			o["toolConfig"] = Obj{"functionCallingConfig": fc}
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
		r.Write = count(u, "cache_creation_input_tokens")
	case "responses":
		status := str(o["status"])
		if status != "completed" && status != "incomplete" {
			return r, fmt.Errorf("response not completed")
		}
		if status == "incomplete" {
			r.Finish = "length"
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
		case "STOP", "":
		default:
			return r, fmt.Errorf("Gemini response blocked")
		}
		u := object(o["usageMetadata"])
		r.Input = count(u, "promptTokenCount")
		r.Output = count(u, "candidatesTokenCount")
		if n := count(u, "thoughtsTokenCount"); n != nil && r.Output != nil {
			v := *r.Output + *n
			r.Output = &v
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
	if r.Finish != "stop" && r.Finish != "length" && r.Finish != "tool_calls" {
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
func usage(p string, r Response) Obj {
	u := Obj{}
	set := func(k string, n *int64) {
		if n != nil {
			u[k] = *n
		}
	}
	sum := func(a, b *int64) *int64 {
		if a == nil {
			return nil
		}
		v := *a
		if b != nil {
			v += *b
		}
		return &v
	}
	switch p {
	case "chat":
		set("prompt_tokens", sum(r.Input, r.Read))
		set("completion_tokens", r.Output)
		if r.Input != nil && r.Output != nil {
			v := *sum(r.Input, r.Read) + *r.Output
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
		set("input_tokens", sum(r.Input, r.Read))
		set("output_tokens", r.Output)
		if r.Input != nil && r.Output != nil {
			u["total_tokens"] = *sum(r.Input, r.Read) + *r.Output
		}
		if r.Read != nil {
			u["input_tokens_details"] = Obj{"cached_tokens": *r.Read}
		}
	case "gemini":
		set("promptTokenCount", sum(r.Input, r.Read))
		set("candidatesTokenCount", r.Output)
		set("cachedContentTokenCount", r.Read)
		if r.Input != nil && r.Output != nil {
			u["totalTokenCount"] = *sum(r.Input, r.Read) + *r.Output
		}
	}
	return u
}
func EncodeResponse(p string, r Response) (Obj, error) {
	if p == "gemini" && r.Reasoning != "" {
		return nil, fmt.Errorf("reasoning conversion to Gemini is not supported")
	}
	if r.Write != nil && *r.Write > 0 && p != "messages" {
		return nil, fmt.Errorf("cache creation usage cannot be represented by target")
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
		return Obj{"id": r.ID, "object": "chat.completion", "model": r.Model, "choices": []any{Obj{"index": 0, "message": m, "finish_reason": r.Finish}}, "usage": usage(p, r)}, nil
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
		return Obj{"id": r.ID, "type": "message", "role": "assistant", "model": r.Model, "content": blocks, "stop_reason": reason, "stop_sequence": nil, "usage": usage(p, r)}, nil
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
		o := Obj{"id": r.ID, "object": "response", "model": r.Model, "status": status, "output": output, "usage": usage(p, r)}
		if r.Finish == "length" {
			o["status"] = "incomplete"
			o["incomplete_details"] = Obj{"reason": "max_output_tokens"}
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
		if r.Finish == "length" {
			finish = "MAX_TOKENS"
		}
		return Obj{"responseId": r.ID, "modelVersion": r.Model, "candidates": []any{Obj{"index": 0, "content": Obj{"role": "model", "parts": parts}, "finishReason": finish}}, "usageMetadata": usage(p, r)}, nil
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
