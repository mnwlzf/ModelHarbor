package protocol

import (
	"encoding/json"
	"os"
	"strings"
)

// Server-side tool declarations. The provider executes these on its own
// infrastructure, so the gateway forwards the declaration verbatim instead of
// rejecting it as a non-token feature. They add no local token accounting and
// only affect the provider's own bill.
var serverToolTypes = map[string]bool{
	"web_search": true, "web_search_preview": true, "web_search_preview_2025_03_11": true,
	"web_search_20250305": true, "web_search_2025_03_05": true,
	"google_search": true, "deepseek_web_search": true, "deepseek_read_url": true,
	"url_context": true,
}

// IsServerToolType reports whether a tools[].type value is a provider-executed
// tool rather than a client function.
func IsServerToolType(t string) bool { return serverToolTypes[strings.ToLower(strings.TrimSpace(t))] }

// PaidServerToolsAllowed reports whether the operator explicitly accepted
// provider-executed tools that are billed per use. The gateway prices tokens
// only, so these tools would otherwise pass a cost gate that estimates zero.
// The switch is intentionally opt-in: no request body can enable it.
func PaidServerToolsAllowed() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// geminiPaidToolKeys are the siblings Gemini uses to declare a provider-executed,
// per-use billed tool next to functionDeclarations. ProtoJSON accepts both the
// camelCase and the snake_case spelling, so both must be gated; `retrieval` is the
// legacy semantic-retriever entry and is billed the same way.
var geminiPaidToolKeys = []string{
	"googleSearch", "google_search",
	"googleSearchRetrieval", "google_search_retrieval",
	"codeExecution", "code_execution",
	"urlContext", "url_context",
	"retrieval",
}

// GeminiPaidToolKeys lists the provider-executed tool keys of one Gemini tool
// object. A tool entry that mixes them with functionDeclarations is rejected:
// the declarations would shield the paid tool from the hosted-tool gate.
func GeminiPaidToolKeys(tool map[string]any) []string {
	out := []string{}
	for _, key := range geminiPaidToolKeys {
		if tool[key] != nil {
			out = append(out, key)
		}
	}
	return out
}

// ServerToolBlockTypes are content blocks a provider may return for its own
// tools. They are not client functions and carry no local execution.
var serverToolBlockTypes = map[string]bool{
	"server_tool_use": true, "web_search_tool_result": true, "web_fetch_tool_result": true,
	"web_search_tool_result_error": true, "web_fetch_tool_result_error": true,
	"web_search_call": true,
}

// PassbackRequired reports whether an upstream model rejects provider tool
// blocks replayed inside conversation history. DeepSeek/Kimi/GLM style
// Anthropic-compatible endpoints only accept text/thinking/image/tool_use/
// tool_result and answer 400 "invalid value: server_tool_use" otherwise.
// Anthropic's own models keep the blocks because they carry the encrypted
// `signature` that restores fetched pages on later turns.
func PassbackRequired(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return true
	}
	// Anthropic first-party IDs, proxy aliases, and the Bedrock/Vertex regional
	// forms (`us.anthropic.claude-*`, `eu.anthropic.claude-*`,
	// `apac.anthropic.claude-*`). Those models keep the encrypted signature that
	// restores fetched pages on later turns.
	if strings.HasPrefix(model, "claude") || strings.HasPrefix(model, "anthropic/") || strings.HasPrefix(model, "anthropic.") || strings.Contains(model, "anthropic.claude") {
		return false
	}
	// Vertex publishes the same Anthropic models under a publisher path. The model
	// string is either the bare `publishers/anthropic/models/claude-*` form or the
	// fully qualified `projects/<project>/locations/<location>/publishers/anthropic/
	// models/claude-*` one, so the match cannot be anchored at the start: only the
	// short form was recognised, and stripping the signed blocks of a fully
	// qualified model broke the replay of a conversation the model itself produced.
	if strings.Contains(model, "publishers/anthropic/") {
		return false
	}
	// OpenAI Responses-native models execute hosted web search themselves and
	// accept their own `web_search_call` items in replayed input. The prefix list
	// mirrors the repository's reasoning-model detection in modelpool, plus the
	// gpt-4o/gpt-4.1 families, the chatgpt-* aliases, the codex-* endpoints and
	// namespaced openai/* ids, which are all the same Responses-capable models:
	// missing them stripped items the model had just emitted.
	for _, prefix := range []string{"o1", "o3", "o4", "gpt-5", "gpt-4o", "gpt-4.1", "chatgpt-", "codex-", "openai/"} {
		if strings.HasPrefix(model, prefix) {
			return false
		}
	}
	return true
}

// StripServerToolHistory removes provider tool blocks from replayed history so
// an upstream that cannot accept them does not reject the whole request.
// It returns true when the payload changed. Anthropic-native models keep the
// blocks, including their signatures.
func StripServerToolHistory(payload map[string]json.RawMessage, protocol, upstreamModel string) (bool, error) {
	if payload == nil || !PassbackRequired(upstreamModel) {
		return false, nil
	}
	switch protocol {
	case "messages":
		return stripMessageBlocks(payload)
	case "responses":
		return stripResponseItems(payload)
	}
	return false, nil
}

func stripMessageBlocks(payload map[string]json.RawMessage) (bool, error) {
	raw, ok := payload["messages"]
	if !ok {
		return false, nil
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(raw, &messages) != nil {
		return false, nil
	}
	changed := false
	for _, message := range messages {
		content, exists := message["content"]
		if !exists {
			continue
		}
		var blocks []map[string]json.RawMessage
		if json.Unmarshal(content, &blocks) != nil {
			continue // plain string content
		}
		kept := make([]map[string]json.RawMessage, 0, len(blocks))
		// The placeholder is decided per message. Reusing the outer flag injected
		// "[provider search results omitted]" into every later message that merely
		// had an empty `content: []`, once an earlier message had been stripped.
		msgChanged := false
		for _, block := range blocks {
			var kind string
			_ = json.Unmarshal(block["type"], &kind)
			if serverToolBlockTypes[strings.ToLower(kind)] {
				msgChanged = true
				continue
			}
			kept = append(kept, block)
		}
		if !msgChanged {
			continue
		}
		changed = true
		if len(kept) == 0 {
			kept = append(kept, map[string]json.RawMessage{
				"type": json.RawMessage(`"text"`),
				"text": json.RawMessage(`"[provider search results omitted]"`),
			})
		}
		encoded, err := json.Marshal(kept)
		if err != nil {
			return false, err
		}
		message["content"] = encoded
	}
	if !changed {
		return false, nil
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return false, err
	}
	payload["messages"] = encoded
	return true, nil
}

func stripResponseItems(payload map[string]json.RawMessage) (bool, error) {
	raw, ok := payload["input"]
	if !ok {
		return false, nil
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return false, nil
	}
	kept := make([]map[string]json.RawMessage, 0, len(items))
	changed := false
	for _, item := range items {
		var kind string
		_ = json.Unmarshal(item["type"], &kind)
		if serverToolBlockTypes[strings.ToLower(kind)] {
			changed = true
			continue
		}
		kept = append(kept, item)
	}
	if !changed {
		return false, nil
	}
	if len(kept) == 0 {
		// Every item was a provider tool block. Returning "unchanged" here sent the
		// original body back, so the upstream rejected the whole conversation with
		// the very blocks this function exists to remove. Degrade to the same
		// placeholder the Messages path inserts instead.
		kept = append(kept, map[string]json.RawMessage{
			"type":    json.RawMessage(`"message"`),
			"role":    json.RawMessage(`"user"`),
			"content": json.RawMessage(`[{"type":"input_text","text":"[provider search results omitted]"}]`),
		})
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return false, err
	}
	payload["input"] = encoded
	return true, nil
}
