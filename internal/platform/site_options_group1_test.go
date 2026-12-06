package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"modelharbor/internal/domain"
)

// P0-1: a client can put `generationConfig: null` in any body. The chat path
// must not be diverted into the Gemini branch, and a real Gemini body with a
// null config must not panic on a nil map.
func TestParamOverrideNullGenerationConfigDoesNotPanic(t *testing.T) {
	chat := map[string]json.RawMessage{
		"messages":         json.RawMessage(`[{"role":"user","content":"hi"}]`),
		"generationConfig": json.RawMessage(`null`),
	}
	out := ApplyParamOverrideFor("chat", chat, domain.SiteOptions{ParamOverride: map[string]any{"temperature": 0.1}})
	if string(out["temperature"]) != "0.1" {
		t.Fatalf("chat override missing: %v", out)
	}
	if string(out["generationConfig"]) != "null" {
		t.Fatalf("chat body rewritten: %v", out["generationConfig"])
	}
	gemini := map[string]json.RawMessage{
		"contents":         json.RawMessage(`[{"role":"user","parts":[{"text":"hi"}]}]`),
		"generationConfig": json.RawMessage(`null`),
	}
	out = ApplyParamOverrideFor("gemini", gemini, domain.SiteOptions{ParamOverride: map[string]any{"temperature": 0.2}})
	var config map[string]any
	if err := json.Unmarshal(out["generationConfig"], &config); err != nil {
		t.Fatal(err)
	}
	if config["temperature"] != 0.2 {
		t.Fatalf("gemini config not rebuilt: %v", config)
	}
}

// P1-8: each protocol accepts a different parameter subset, and Gemini uses
// camelCase names inside generationConfig.
func TestParamOverrideUsesProtocolNamesAndSubset(t *testing.T) {
	options := domain.SiteOptions{ParamOverride: map[string]any{
		"temperature": 0.3, "top_p": 0.9, "top_k": 20, "frequency_penalty": 0.1, "presence_penalty": 0.1,
	}}
	chat := ApplyParamOverrideFor("chat", map[string]json.RawMessage{"messages": json.RawMessage(`[]`)}, options)
	for _, key := range []string{"temperature", "top_p", "frequency_penalty", "presence_penalty"} {
		if chat[key] == nil {
			t.Fatalf("chat lost %s: %v", key, chat)
		}
	}
	// Chat Completions has no top_k in its schema: injecting one made strict
	// upstreams reject an otherwise valid request.
	if chat["top_k"] != nil {
		t.Fatalf("chat received unsupported top_k: %v", chat)
	}
	messages := ApplyParamOverrideFor("messages", map[string]json.RawMessage{"messages": json.RawMessage(`[]`)}, options)
	if messages["temperature"] == nil || messages["top_p"] == nil || messages["top_k"] == nil {
		t.Fatalf("messages sampling params missing: %v", messages)
	}
	if messages["frequency_penalty"] != nil || messages["presence_penalty"] != nil {
		t.Fatalf("messages received unsupported penalties: %v", messages)
	}
	responses := ApplyParamOverrideFor("responses", map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}, options)
	if responses["temperature"] == nil || responses["top_p"] == nil {
		t.Fatalf("responses sampling params missing: %v", responses)
	}
	if responses["top_k"] != nil || responses["frequency_penalty"] != nil || responses["presence_penalty"] != nil {
		t.Fatalf("responses received unsupported params: %v", responses)
	}
	gemini := ApplyParamOverrideFor("gemini", map[string]json.RawMessage{"contents": json.RawMessage(`[]`), "generationConfig": json.RawMessage(`{"maxOutputTokens":64}`)}, options)
	var config map[string]any
	if err := json.Unmarshal(gemini["generationConfig"], &config); err != nil {
		t.Fatal(err)
	}
	if config["temperature"] != 0.3 || config["topP"] != 0.9 || config["topK"] != float64(20) {
		t.Fatalf("gemini camelCase config: %v", config)
	}
	if config["maxOutputTokens"] != float64(64) {
		t.Fatalf("gemini config lost existing keys: %v", config)
	}
	if gemini["top_p"] != nil || gemini["top_k"] != nil {
		t.Fatalf("openai names leaked into gemini: %v", gemini)
	}
}

// P2: options persisted before the header guard existed must not replace the
// credential or correlation headers at send time.
func TestRuntimeCustomHeaderGuard(t *testing.T) {
	seen := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	site := domain.Site{SiteOptions: domain.SiteOptions{CustomHeaders: []domain.CustomHeader{
		{Key: "Authorization", Value: "Bearer injected"},
		{Key: "X-Request-Id", Value: "forged"},
		{Key: "X-Vendor-Trace", Value: "kept"},
	}}}
	request, err := http.NewRequest("GET", server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer real")
	response, err := SiteClient(site, nil).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	header := <-seen
	if got := header.Get("Authorization"); got != "Bearer real" {
		t.Fatalf("custom header replaced credentials: %q", got)
	}
	if header.Get("X-Request-Id") != "" {
		t.Fatalf("custom header forged a correlation id: %q", header.Get("X-Request-Id"))
	}
	if header.Get("X-Vendor-Trace") != "kept" {
		t.Fatal("benign custom header dropped")
	}
}
