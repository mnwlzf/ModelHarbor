package gateway

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
	require.NoError(t, err)
	o := domain.SiteOptions{GlobalWeight: 2, APIEndpoints: []domain.APIEndpoint{{URL: endpoint.URL, Enabled: true}}, CustomHeaders: []domain.CustomHeader{{Key: "X-Site", Value: "yes"}}, ParamOverride: map[string]any{"temperature": 0}}
	err = e.Store.UpdateSiteConfiguration(context.Background(), sites[0].ID, sites[0].Name, sites[0].BaseURL, o)
	require.NoError(t, err)
	// An endpoint change voids catalog availability and probe evidence; a real
	// maintenance tick would re-read the catalog and re-probe. Simulate that.
	_, err = e.Store.RefreshTokenModels(context.Background(), tokens[0], []string{"actual"})
	require.NoError(t, err)
	// Changing endpoint/settings invalidates prior probe evidence: re-probe.
	snapshot, err := e.Store.ProtocolSnapshot(context.Background(), tokens[0])
	require.NoError(t, err)
	err = e.Store.SaveProtocolEvidence(context.Background(), tokens[0], "actual", "chat", "chat", "basic", "passed", "", "test", snapshot, time.Now(), time.Hour)
	require.NoError(t, err)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}],"max_tokens":2,"temperature":1}`)
	require.EqualValues(t, 200, w.Code, "%v %v %v", w.Code, w.Body.String(), called)
	require.EqualValues(t, 1, called, "%v %v %v", w.Code, w.Body.String(), called)
	o.APIEndpoints[0].Enabled = false
	err = e.Store.UpdateSiteConfiguration(context.Background(), sites[0].ID, sites[0].Name, sites[0].BaseURL, o)
	require.NoError(t, err)
	w = invoke(e, key, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}],"max_tokens":2}`)
	require.NotEqualValues(t, 200, w.Code, "disabled endpoint was used %v %v", w.Code, called)
	require.EqualValues(t, 1, called, "disabled endpoint was used %v %v", w.Code, called)
}
