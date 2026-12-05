package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"modelharbor/internal/domain"
)

// A route whose candidates are all gone cannot serve anyone and must not be
// listed; it stays in the database so a returning key revives it.
func TestRoutesListHidesRoutesWithoutCandidates(t *testing.T) {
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
	if _, err = store.CreateRoute(ctx, domain.Route{Name: "alive", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "alive"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateRoute(ctx, domain.Route{Name: "empty", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "empty"}}}); err != nil {
		t.Fatal(err)
	}
	// Simulate maintenance retiring every candidate of the second route.
	if _, err = store.DB.ExecContext(ctx, `UPDATE route_channels SET retired=1 WHERE upstream_model='empty'`); err != nil {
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
		t.Fatalf("route with candidates hidden: %+v", names)
	}
	if names["empty"] {
		t.Fatalf("empty route still listed: %+v", names)
	}
}
