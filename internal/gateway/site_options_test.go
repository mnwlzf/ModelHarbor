package gateway

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGatewayUsesSiteEndpointHeadersAndSampling(t *testing.T) {
	e, key, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("main panel used for inference")
		w.WriteHeader(500)
	}, 1)
	called := 0
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["temperature"] != float64(0) || body["model"] != "actual" || r.Header.Get("X-Site") != "yes" {
			t.Errorf("configuration not applied: %v %v", body, r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"model":"actual","usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer endpoint.Close()
	sites, err := e.Store.Sites(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	o := domain.SiteOptions{GlobalWeight: 2, APIEndpoints: []domain.APIEndpoint{{URL: endpoint.URL, Enabled: true}}, CustomHeaders: []domain.CustomHeader{{Key: "X-Site", Value: "yes"}}, ParamOverride: map[string]any{"temperature": 0}}
	if err = e.Store.UpdateSiteConfiguration(context.Background(), sites[0].ID, sites[0].Name, sites[0].BaseURL, o); err != nil {
		t.Fatal(err)
	}
	// An endpoint change voids catalog availability and probe evidence; a real
	// maintenance tick would re-read the catalog and re-probe. Simulate that.
	if _, err = e.Store.RefreshTokenModels(context.Background(), tokens[0], []string{"actual"}); err != nil {
		t.Fatal(err)
	}
	// Changing endpoint/settings invalidates prior probe evidence: re-probe.
	snapshot, err := e.Store.ProtocolSnapshot(context.Background(), tokens[0])
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Store.SaveProtocolEvidence(context.Background(), tokens[0], "actual", "chat", "chat", "basic", "passed", "", "test", snapshot, time.Now(), time.Hour); err != nil {
		t.Fatal(err)
	}
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}],"max_tokens":2,"temperature":1}`)
	if w.Code != 200 || called != 1 {
		t.Fatal(w.Code, w.Body.String(), called)
	}
	o.APIEndpoints[0].Enabled = false
	if err = e.Store.UpdateSiteConfiguration(context.Background(), sites[0].ID, sites[0].Name, sites[0].BaseURL, o); err != nil {
		t.Fatal(err)
	}
	w = invoke(e, key, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}],"max_tokens":2}`)
	if w.Code == 200 || called != 1 {
		t.Fatal("disabled endpoint was used", w.Code, called)
	}
}
