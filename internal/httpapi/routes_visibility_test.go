package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"modelharbor/internal/domain"
)

// A route is only listed when some key can still serve its model: stale routes
// whose catalog rows are gone, routes with no live candidate, and non-text models
// must all stay hidden.
func TestRoutesListHidesUnservableRoutes(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "http://example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateAccountToken(ctx, account, "key", "sk-call", true)
	if err != nil {
		t.Fatal(err)
	}
	// The catalog must contain the models, otherwise no key can serve them.
	if _, err = store.RefreshTokenModels(ctx, token, []string{"alive", "empty", "stale", "gpt-image-2"}, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alive", "empty", "stale", "gpt-image-2"} {
		if _, err = store.CreateRoute(ctx, domain.Route{Name: name, Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: name}}}); err != nil {
			t.Fatal(err)
		}
	}
	// "empty": every candidate retired. "stale": the catalog row disappears after
	// the route was built. "gpt-image-2": non-text model, never routable.
	if _, err = store.DB.ExecContext(ctx, `UPDATE route_channels SET retired=1 WHERE upstream_model='empty'`); err != nil {
		t.Fatal(err)
	}
	if _, err = store.DB.ExecContext(ctx, `DELETE FROM token_models WHERE token_id=? AND name='stale'`, token); err != nil {
		t.Fatal(err)
	}
	w := request(h, "GET", "/api/v1/admin/routes", "", true)
	if w.Code != 200 {
		t.Fatalf("status=%d %s", w.Code, w.Body.String())
	}
	var routes []domain.Route
	if err = json.Unmarshal(w.Body.Bytes(), &routes); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, r := range routes {
		names[r.Name] = true
	}
	if !names["alive"] {
		t.Fatalf("servable route hidden: %+v", names)
	}
	// A route whose model is still held but whose candidates are all retired stays
	// visible: that is what the operator has to inspect and repair.
	if !names["empty"] {
		t.Fatalf("manageable empty route hidden: %+v", names)
	}
	for _, hidden := range []string{"stale", "gpt-image-2"} {
		if names[hidden] {
			t.Fatalf("%s listed although no key can serve it: %+v", hidden, names)
		}
	}
}
