package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// A route is only listed when some key can still serve its model: stale routes
// whose catalog rows are gone, routes with no live candidate, and non-text models
// must all stay hidden.
func TestRoutesListHidesUnservableRoutes(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "http://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "key", "sk-call", true)
	require.NoError(t, err)
	// The catalog must contain the models, otherwise no key can serve them.
	_, err = store.RefreshTokenModels(ctx, token, []string{"alive", "empty", "stale", "gpt-image-2"}, true)
	require.NoError(t, err)
	for _, name := range []string{"alive", "empty", "stale", "gpt-image-2"} {
		_, err = store.CreateRoute(ctx, domain.Route{Name: name, Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: name}}})
		require.NoError(t, err)
	}
	// "empty": every candidate retired. "stale": the catalog row disappears after
	// the route was built. "gpt-image-2": non-text model, never routable.
	_, err = store.DB.ExecContext(ctx, `UPDATE route_channels SET retired=1 WHERE upstream_model='empty'`)
	require.NoError(t, err)
	_, err = store.DB.ExecContext(ctx, `DELETE FROM token_models WHERE token_id=? AND name='stale'`, token)
	require.NoError(t, err)
	w := request(h, "GET", "/api/v1/admin/routes", "", true)
	require.EqualValues(t, 200, w.Code, "status=%d %s", w.Code, w.Body.String())
	var routes []domain.Route
	err = json.Unmarshal(w.Body.Bytes(), &routes)
	require.NoError(t, err)
	names := map[string]bool{}
	for _, r := range routes {
		names[r.Name] = true
	}
	require.True(t, names["alive"], "servable route hidden: %+v", names)
	// A route whose model is still held but whose candidates are all retired stays
	// visible: that is what the operator has to inspect and repair.
	require.True(t, names["empty"], "manageable empty route hidden: %+v", names)
	for _, hidden := range []string{"stale", "gpt-image-2"} {
		require.False(t, names[hidden], "%s listed although no key can serve it: %+v", hidden, names)
	}
}
