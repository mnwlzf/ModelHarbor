package protocol

import (
	"encoding/json"
	"fmt"
)

// PreparedRequest owns an immutable native request and a routing projection.
// The projection never replaces the native body. Translated bodies are prepared
// separately, before selecting or opening an upstream connection.
type PreparedRequest struct {
	Protocol        string
	Requirements    Requirements
	native          map[string]json.RawMessage
	bodies          map[string]map[string]json.RawMessage
	errors          map[string]error
	preview         bool
	Continuation    bool
	OpaqueReasoning bool
}

// RequirementPreview checks declared capabilities only. It cannot validate
// fields absent from a preview and must never be used to send an actual body.
func RequirementPreview(p string, r Requirements) *PreparedRequest {
	return &PreparedRequest{Protocol: p, Requirements: r, preview: true}
}

// Requirements contains only feature flags; it is safe to persist in a route
// decision without storing prompts, tool arguments or reasoning text.
//
// Multimodal and WebSearch are soft dimensions: the prober deliberately sends
// text only, so these flags are proven or refuted by real traffic instead of a
// synthetic probe and must never become a gate that nothing can ever pass.
type Requirements struct {
	Streaming     bool `json:"streaming"`
	Tools         bool `json:"tools"`
	ToolRoundtrip bool `json:"toolRoundtrip"`
	Reasoning     bool `json:"reasoning"`
	Multimodal    bool `json:"multimodal"`
	WebSearch     bool `json:"webSearch"`
}

func clonePayload(in map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}

func PrepareRequest(p string, payload map[string]json.RawMessage) (*PreparedRequest, error) {
	return prepareRequest(p, payload, nil, false)
}
func PrepareContinuation(payload map[string]json.RawMessage, toolIDs []string) (*PreparedRequest, error) {
	return prepareRequest("responses", payload, toolIDs, true)
}
func prepareRequest(p string, payload map[string]json.RawMessage, toolIDs []string, stateful bool) (*PreparedRequest, error) {
	if err := validateRequest(p, payload, toolIDs); err != nil {
		return nil, err
	}
	r := &PreparedRequest{Protocol: p, native: clonePayload(payload), bodies: map[string]map[string]json.RawMessage{}, errors: map[string]error{}}
	r.Continuation = stateful
	var o Obj
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &o); err != nil {
		return nil, err
	}
	r.Requirements.Streaming = o["stream"] == true
	r.OpaqueReasoning = HasOpaqueReasoning(o)
	r.Requirements.Tools = len(list(o["tools"])) > 0 || o["functions"] != nil
	// Examine only protocol-owned fields, never arbitrary JSON Schema property
	// names or user-supplied tool output that happen to contain these strings.
	for _, value := range list(o["messages"]) {
		m := object(value)
		if len(list(m["tool_calls"])) > 0 || m["function_call"] != nil {
			r.Requirements.Tools = true
		}
		if m["role"] == "tool" {
			r.Requirements.Tools, r.Requirements.ToolRoundtrip = true, true
		}
		if nonblank(m["reasoning_content"]) || m["reasoning_signature"] != nil {
			r.Requirements.Reasoning = true
		}
		for _, value := range list(m["content"]) {
			b := object(value)
			switch str(b["type"]) {
			case "tool_use":
				r.Requirements.Tools = true
			case "tool_result":
				r.Requirements.Tools, r.Requirements.ToolRoundtrip = true, true
			case "thinking", "redacted_thinking":
				r.Requirements.Reasoning = true
			}
		}
	}
	for _, value := range list(o["input"]) {
		switch str(object(value)["type"]) {
		case "function_call":
			r.Requirements.Tools = true
		case "function_call_output":
			r.Requirements.Tools, r.Requirements.ToolRoundtrip = true, true
		case "reasoning":
			r.Requirements.Reasoning = true
		}
	}
	for _, value := range list(o["contents"]) {
		for _, value := range list(object(value)["parts"]) {
			b := object(value)
			if b["functionCall"] != nil {
				r.Requirements.Tools = true
			}
			if b["functionResponse"] != nil {
				r.Requirements.Tools, r.Requirements.ToolRoundtrip = true, true
			}
			if b["thought"] == true || b["thoughtSignature"] != nil {
				r.Requirements.Reasoning = true
			}
		}
	}
	if o["thinking"] != nil || o["reasoning"] != nil || o["reasoning_effort"] != nil {
		r.Requirements.Reasoning = true
	}
	// Gemini enables thinking through generationConfig.thinkingConfig, which the
	// reasoning gate must recognise or the capability check is bypassed. ProtoJSON
	// accepts the snake_case spelling of both the container and the nested field,
	// and native passthrough forwards whichever the client sent: reading only the
	// camelCase pair let a `generation_config.thinking_config` body enable
	// thinking while the plan believed the request needed no reasoning at all.
	for _, cfgKey := range []string{"generationConfig", "generation_config"} {
		cfg, ok := obj(o[cfgKey])
		if !ok {
			continue
		}
		for _, thinkingKey := range []string{"thinkingConfig", "thinking_config"} {
			if cfg[thinkingKey] != nil {
				r.Requirements.Reasoning = true
			}
		}
	}
	detectSoftRequirements(p, o, &r.Requirements)
	return r, nil
}

// multimodalPartTypes are input part types defined by the protocols themselves.
// They describe media actually present in the request; a tool schema that merely
// declares a property with one of these names is not an input.
var multimodalPartTypes = map[string]bool{
	"image_url": true, "input_image": true, "image": true,
	"document": true, "file": true, "input_file": true,
}

// detectSoftRequirements fills the two dimensions that no probe can cover.
// Only protocol-owned fields are inspected, exactly like the Tools/Reasoning
// detection above: hosted tool declarations, the Chat Completions
// web_search_options block, and protocol-defined media content parts. Arbitrary
// JSON Schema property names and user text are never scanned.
func detectSoftRequirements(p string, o Obj, r *Requirements) {
	// Chat Completions asks for provider-hosted search through a top-level
	// option; Messages and Responses declare it as a hosted tool.
	if p == "chat" && o["web_search_options"] != nil {
		r.WebSearch = true
	}
	for _, value := range list(o["tools"]) {
		tool := object(value)
		// Every provider-executed tool type counts, not just the two Chat spellings:
		// the soft dimension exists so real traffic can prove or refute the path, and
		// a code_execution or url_context request was invisible to it.
		if IsServerToolType(str(tool["type"])) {
			r.WebSearch = true
			continue
		}
		// Gemini declares its hosted tools as sibling keys of functionDeclarations.
		if len(GeminiPaidToolKeys(tool)) > 0 {
			r.WebSearch = true
		}
	}
	switch p {
	case "chat", "messages":
		for _, value := range list(o["messages"]) {
			for _, value := range list(object(value)["content"]) {
				if multimodalPartTypes[str(object(value)["type"])] {
					r.Multimodal = true
				}
			}
		}
	case "responses":
		for _, value := range list(o["input"]) {
			item := object(value)
			if multimodalPartTypes[str(item["type"])] {
				r.Multimodal = true
			}
			// Media may be the item itself or a part of a message item.
			for _, value := range list(item["content"]) {
				if multimodalPartTypes[str(object(value)["type"])] {
					r.Multimodal = true
				}
			}
		}
	case "gemini":
		// Gemini carries media as base64 or file references inside parts.
		for _, value := range list(o["contents"]) {
			for _, value := range list(object(value)["parts"]) {
				part := object(value)
				if part["inlineData"] != nil || part["fileData"] != nil {
					r.Multimodal = true
				}
			}
		}
	}
}

func (r *PreparedRequest) CanSend(target string) error {
	if r.Continuation && target != "responses" {
		return fmt.Errorf("continuation requires native responses")
	}
	if !Supported(target) {
		return fmt.Errorf("unsupported target protocol")
	}
	if target == r.Protocol {
		return nil
	}
	if r.OpaqueReasoning || r.Requirements.Reasoning && (r.Protocol == "gemini" || target == "gemini") {
		return fmt.Errorf("reasoning requires native Gemini protocol")
	}
	if r.preview {
		return nil
	}
	if err := r.errors[target]; err != nil {
		return err
	}
	if _, ok := r.bodies[target]; ok {
		return nil
	}
	body, err := ConvertRequest(r.Protocol, target, r.native)
	if err != nil {
		r.errors[target] = err
		return err
	}
	r.bodies[target] = body
	return nil
}

func (r *PreparedRequest) Body(target string) (map[string]json.RawMessage, error) {
	if r.preview {
		return nil, fmt.Errorf("cannot send a requirement preview")
	}
	if err := r.CanSend(target); err != nil {
		return nil, err
	}
	if target == r.Protocol {
		return clonePayload(r.native), nil
	}
	return clonePayload(r.bodies[target]), nil
}
