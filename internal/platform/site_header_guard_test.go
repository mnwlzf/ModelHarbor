package platform

import (
	"encoding/json"
	"testing"

	"modelharbor/internal/domain"
)

// A site custom header must not be able to replace the credential headers the
// gateway injects (x-goog-api-key for Gemini) or our billing correlation IDs.
func TestSiteOptionsRejectCredentialAndCorrelationHeaders(t *testing.T) {
	blocked := []string{"x-goog-api-key", "X-Goog-Api-Key", "x-request-id", "x-client-request-id", "authorization", "x-api-key"}
	for _, name := range blocked {
		_, err := ValidateSiteOptions(domain.SiteOptions{CustomHeaders: []domain.CustomHeader{{Key: name, Value: "x"}}})
		if err == nil {
			t.Fatalf("%s accepted as a custom header", name)
		}
	}
	if _, err := ValidateSiteOptions(domain.SiteOptions{CustomHeaders: []domain.CustomHeader{{Key: "X-Vendor-Trace", Value: "abc"}}}); err != nil {
		t.Fatalf("benign header rejected: %v", err)
	}
}

// Gemini carries sampling parameters inside generationConfig; overrides must be
// nested there instead of being added as unknown top-level fields.
func TestParamOverrideNestsIntoGeminiConfig(t *testing.T) {
	payload := map[string]json.RawMessage{
		"contents":         json.RawMessage(`[{"role":"user","parts":[{"text":"hi"}]}]`),
		"generationConfig": json.RawMessage(`{"maxOutputTokens":64}`),
	}
	out := ApplyParamOverride(payload, domain.SiteOptions{ParamOverride: map[string]any{"temperature": 0.2, "reasoning_effort": "high"}})
	if out["temperature"] != nil || out["reasoning_effort"] != nil {
		t.Fatalf("openai-style keys leaked into gemini body: %v", out)
	}
	var config map[string]any
	if err := json.Unmarshal(out["generationConfig"], &config); err != nil {
		t.Fatal(err)
	}
	if config["temperature"] != 0.2 || config["maxOutputTokens"] != float64(64) {
		t.Fatalf("generationConfig not merged: %v", config)
	}
	chat := ApplyParamOverride(map[string]json.RawMessage{"messages": json.RawMessage(`[]`)}, domain.SiteOptions{ParamOverride: map[string]any{"temperature": 0.5}})
	if string(chat["temperature"]) != "0.5" {
		t.Fatalf("chat override lost: %v", chat)
	}
}
