package protocol

import (
	"encoding/json"
	"testing"
)

// A Gemini tool entry is either client function declarations or exactly one
// provider-executed tool. ProtoJSON also accepts snake_case spellings, so those
// must be recognised before they can ride along with the declarations.
func TestGeminiToolEntryCannotMixDeclarationsAndHostedTools(t *testing.T) {
	base := func(tools string) map[string]json.RawMessage {
		return map[string]json.RawMessage{
			"contents": json.RawMessage(`[{"role":"user","parts":[{"text":"hi"}]}]`),
			"tools":    json.RawMessage(tools),
		}
	}
	mixed := []string{
		`[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}],"google_search":{}}]`,
		`[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}],"code_execution":{}}]`,
		`[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}],"url_context":{}}]`,
		`[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}],"retrieval":{}}]`,
		`[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}],"codeExecution":{}}]`,
	}
	for _, tools := range mixed {
		if err := ValidateRequest("gemini", base(tools)); err == nil {
			t.Fatalf("mixed tool entry accepted: %s", tools)
		}
	}
	allowed := []string{
		`[{"functionDeclarations":[{"name":"f","parameters":{"type":"object"}}]}]`,
		`[{"google_search":{}}]`,
		`[{"code_execution":{}}]`,
	}
	for _, tools := range allowed {
		if err := ValidateRequest("gemini", base(tools)); err != nil {
			t.Fatalf("valid tool entry rejected (%s): %v", tools, err)
		}
	}
	// Both spellings must be visible to the paid-tool gate.
	for _, key := range []string{"google_search", "code_execution", "url_context", "googleSearch", "codeExecution"} {
		if keys := GeminiPaidToolKeys(map[string]any{key: map[string]any{}}); len(keys) != 1 {
			t.Fatalf("%s not gated: %v", key, keys)
		}
	}
}
