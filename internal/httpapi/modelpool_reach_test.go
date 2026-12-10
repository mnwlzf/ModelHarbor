package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// The routing page shows reachable models on its main tab and moves everything
// else to an unreachable tab, so the overview API has to split the two and
// reject a reach it does not know instead of falling back to "all".
func TestModelPoolOverviewAPIReachSplit(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "source", Platform: "sub2api", BaseURL: "http://localhost:1", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "catalog-key", "private-invocation-secret", true)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, token, []string{"alpha"}, true)
	require.NoError(t, err)
	path := "/api/v1/admin/model-pools"
	for _, query := range []string{"?reach=bogus", "?reach=READY", "?reach="} {
		w := request(h, "GET", path+query, "", true)
		if query == "?reach=" {
			// An empty reach is "not asked", so it must behave like the default.
			require.EqualValues(t, 200, w.Code, "%s %v", query, w.Body.String())
			continue
		}
		require.EqualValues(t, 400, w.Code, "unknown reach accepted: %s %v", query, w.Body.String())
	}
	// The pool is not configured, so the only model is listed but unreachable.
	for _, test := range []struct {
		query                              string
		total, reachable, unreachable, len int
	}{
		{query: "", total: 1, reachable: 0, unreachable: 1, len: 1},
		{query: "?reach=ready", total: 0, reachable: 0, unreachable: 1, len: 0},
		{query: "?reach=unreachable", total: 1, reachable: 0, unreachable: 1, len: 1},
		{query: "?reach=all", total: 1, reachable: 0, unreachable: 1, len: 1},
	} {
		w := request(h, "GET", path+test.query, "", true)
		require.EqualValues(t, 200, w.Code, "%s %v", test.query, w.Body.String())
		var result struct {
			Total       int `json:"total"`
			Reachable   int `json:"reachable"`
			Unreachable int `json:"unreachable"`
			Models      []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result), w.Body.String())
		require.EqualValues(t, test.total, result.Total, "%s %v", test.query, w.Body.String())
		require.EqualValues(t, test.reachable, result.Reachable, "%s %v", test.query, w.Body.String())
		require.EqualValues(t, test.unreachable, result.Unreachable, "%s %v", test.query, w.Body.String())
		require.EqualValues(t, test.len, len(result.Models), "%s %v", test.query, w.Body.String())
	}
}
