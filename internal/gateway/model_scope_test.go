package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

func getModelIDs(t *testing.T, e *Engine, key string) []string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	ids := make([]string, 0, len(body.Data))
	for _, item := range body.Data {
		ids = append(ids, item.ID)
	}
	return ids
}

// A model-scoped key must see and call only its allow-list, while a key with an
// empty list keeps the pre-existing "all routes" behavior. This is the gateway
// side of the same policy the domain and admin API tests cover.
func TestKeyModelScopeControlsModelsAndRequests(t *testing.T) {
	e, unrestricted, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	_, err := e.Store.CreateRoute(ctx, domain.Route{
		Name:     "other",
		Strategy: "balanced",
		Enabled:  true,
		Channels: []domain.Channel{{TokenID: tokens[0], UpstreamModel: "actual", Priority: 0}},
	})
	require.NoError(t, err)

	require.ElementsMatch(t, []string{"public", "other"}, getModelIDs(t, e, unrestricted))

	_, publicOnly, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{
		Name: "public-only", Models: []string{"public"}, MaxRpm: 1000, MaxInflight: 10,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"public"}, getModelIDs(t, e, publicOnly))

	w := invoke(e, publicOnly, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	w = invoke(e, publicOnly, "/v1/chat/completions", `{"model":"other","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "model_not_allowed")

	_, otherOnly, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{
		Name: "other-only", Models: []string{"other"}, MaxRpm: 1000, MaxInflight: 10,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"other"}, getModelIDs(t, e, otherOnly))
	w = invoke(e, otherOnly, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "model_not_allowed")
}
