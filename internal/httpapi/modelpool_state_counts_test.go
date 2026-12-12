package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// The overview counts the three model buckets from stateCounts, so the API has
// to pass the raw state counts through and answer an empty pool with {} rather
// than null.
func TestModelPoolOverviewAPIPublishesStateCounts(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "source", Platform: "sub2api", BaseURL: "http://localhost:1", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "catalog-key", "private-invocation-secret", true)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, token, []string{"alpha", "beta"}, true)
	require.NoError(t, err)

	// One model per page: the counts still cover both models of the result.
	w := request(h, "GET", "/api/v1/admin/model-pools?pageSize=1", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var result struct {
		Total       int            `json:"total"`
		StateCounts map[string]int `json:"stateCounts"`
		Models      []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result), w.Body.String())
	require.EqualValues(t, 2, result.Total)
	require.Len(t, result.Models, 1)
	require.NotNil(t, result.StateCounts)
	total := 0
	for _, n := range result.StateCounts {
		total += n
	}
	require.EqualValues(t, result.Total, total, "stateCounts must cover the whole result, not the page: %v", w.Body.String())
	// Both models share one state here, so the count of the listed model's state
	// is 2 — which is exactly what a per-page count would have got wrong.
	require.Contains(t, result.StateCounts, result.Models[0].State)
	require.EqualValues(t, 2, result.StateCounts[result.Models[0].State], "both models of the result share this state: %v", w.Body.String())

	// A search that matches nothing answers with an empty object.
	w = request(h, "GET", "/api/v1/admin/model-pools?search=no-such-model", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"stateCounts":{}`)
}
