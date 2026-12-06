package platform

import (
	"encoding/json"
	"testing"

	"modelharbor/internal/domain"
)

func decodeConfig(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("generation config is not an object: %v (%s)", err, raw)
	}
	return config
}

// A snake_case generation_config is the same field as generationConfig for
// ProtoJSON. The override used to be written into a second camelCase object, so
// the body carried two sampling configurations and the provider could pick
// either.
func TestParamOverrideMergesIntoSnakeCaseGenerationConfig(t *testing.T) {
	options := domain.SiteOptions{ParamOverride: map[string]any{"temperature": 0.3, "top_p": 0.9}}
	payload := map[string]json.RawMessage{
		"contents":          json.RawMessage(`[{"role":"user","parts":[{"text":"hi"}]}]`),
		"generation_config": json.RawMessage(`{"max_output_tokens":64,"top_p":0.1}`),
	}
	out := ApplyParamOverrideFor("gemini", payload, options)
	if raw := out["generationConfig"]; raw != nil {
		t.Fatalf("both spellings were emitted: generationConfig=%s generation_config=%s", raw, out["generation_config"])
	}
	config := decodeConfig(t, out["generation_config"])
	if config["temperature"] != 0.3 || config["top_p"] != 0.9 {
		t.Fatalf("override not applied in the client's spelling: %v", config)
	}
	if config["max_output_tokens"] != float64(64) {
		t.Fatalf("client output limit was lost: %v", config)
	}
	if _, ok := config["topP"]; ok {
		t.Fatalf("camelCase sibling written into a snake_case object: %v", config)
	}
}

// The documented camelCase spelling keeps its previous behaviour.
func TestParamOverrideKeepsCamelCaseGenerationConfig(t *testing.T) {
	options := domain.SiteOptions{ParamOverride: map[string]any{"temperature": 0.3, "top_p": 0.9}}
	payload := map[string]json.RawMessage{
		"contents":         json.RawMessage(`[{"role":"user","parts":[{"text":"hi"}]}]`),
		"generationConfig": json.RawMessage(`{"maxOutputTokens":64}`),
	}
	out := ApplyParamOverrideFor("gemini", payload, options)
	if raw := out["generation_config"]; raw != nil {
		t.Fatalf("snake_case sibling was emitted: %s", raw)
	}
	config := decodeConfig(t, out["generationConfig"])
	if config["temperature"] != 0.3 || config["topP"] != 0.9 {
		t.Fatalf("override not applied: %v", config)
	}
	if config["maxOutputTokens"] != float64(64) {
		t.Fatalf("client output limit was lost: %v", config)
	}
	if _, ok := config["top_p"]; ok {
		t.Fatalf("snake_case sibling written into a camelCase object: %v", config)
	}
}

// A body that carries both spellings must not reach the upstream with two values
// for one field.
func TestParamOverrideDropsTheDuplicateSpelling(t *testing.T) {
	options := domain.SiteOptions{ParamOverride: map[string]any{"temperature": 0.3}}
	payload := map[string]json.RawMessage{
		"contents":          json.RawMessage(`[{"role":"user","parts":[{"text":"hi"}]}]`),
		"generationConfig":  json.RawMessage(`{"maxOutputTokens":64}`),
		"generation_config": json.RawMessage(`{"max_output_tokens":128}`),
	}
	out := ApplyParamOverrideFor("gemini", payload, options)
	if raw := out["generation_config"]; raw != nil {
		t.Fatalf("duplicate snake_case spelling survived: %s", raw)
	}
	config := decodeConfig(t, out["generationConfig"])
	if config["maxOutputTokens"] != float64(64) || config["temperature"] != 0.3 {
		t.Fatalf("camelCase config was not the one merged: %v", config)
	}
}

// Without a param override the client's body is passed through untouched, in
// whichever spelling it used.
func TestParamOverrideLeavesSnakeCaseBodyUntouched(t *testing.T) {
	body := `{"max_output_tokens":64,"temperature":0.2}`
	out := ApplyParamOverrideFor("gemini", map[string]json.RawMessage{
		"contents":          json.RawMessage(`[]`),
		"generation_config": json.RawMessage(body),
	}, domain.SiteOptions{})
	if string(out["generation_config"]) != body {
		t.Fatalf("payload was rewritten: %s", out["generation_config"])
	}
	if out["generationConfig"] != nil {
		t.Fatalf("camelCase sibling appeared: %s", out["generationConfig"])
	}
}
