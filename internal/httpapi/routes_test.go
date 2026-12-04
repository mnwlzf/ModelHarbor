package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"modelharbor/internal/domain"
	"net/http"
	"testing"
)

func TestRouteLifecycleAPIAndCrossEditorConflicts(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := s.CreateAccountToken(ctx, account, "key", "secret", false)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"name":"public","strategy":"balanced","channels":[{"tokenId":%d,"upstreamModel":"actual","priority":10}]}`, key)
	if w := post(h, "/api/v1/admin/routes", body); w.Code != 405 {
		t.Fatal(w.Code, w.Body.String())
	}
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "balanced", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "actual", Priority: 10}}})
	if err != nil {
		t.Fatal(err)
	}
	legacyEndpoint := "/api/v1/admin/routes/" + fmt.Sprint(id)
	if w := request(h, "PATCH", legacyEndpoint, `{"version":1,"enabled":true}`, true); w.Code != 409 {
		t.Fatal("legacy route enabled", w.Code)
	}
	if w := request(h, "PUT", legacyEndpoint, `{"version":1,"enabled":true,"strategy":"priority","channels":[]}`, true); w.Code != 409 {
		t.Fatal("legacy route editable", w.Code)
	}
	if _, err = s.DB.Exec(`UPDATE routes SET managed=1 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	endpoint := "/api/v1/admin/routes/" + fmt.Sprint(id)
	if w := request(h, http.MethodPut, endpoint, `{"version":1}`, false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request(h, "PUT", endpoint, `{"version":1,"enabled":true,"name":"not allowed","strategy":"priority","channels":[]}`, true); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	routes, _ := s.Routes(ctx)
	channel := routes[0].Channels[0].ID
	updated := fmt.Sprintf(`{"version":1,"enabled":true,"strategy":"stable_first","channels":[{"channelId":%d,"priority":5,"disabled":true}]}`, channel)
	if w := request(h, "PUT", endpoint, updated, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request(h, "PUT", endpoint, updated, true); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	w := request(h, "GET", endpoint+"/gateway", "", true)
	var cfg domain.RouteGatewaySettings
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &cfg) != nil || cfg.Version != 2 || cfg.Strategy != "stable_first" {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg.Strategy = "fair_share"
	raw, _ := json.Marshal(cfg)
	if w = request(h, "PUT", endpoint+"/gateway", string(raw), true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = request(h, "PUT", endpoint+"/gateway", string(raw), true); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = request(h, "PATCH", endpoint, `{"version":2,"enabled":false}`, true); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if w = request(h, "PATCH", endpoint, `{"version":3,"enabled":false}`, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = request(h, "DELETE", endpoint, `{"version":4}`, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = request(h, "GET", endpoint+"/gateway", "", true); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w = request(h, "DELETE", endpoint, `{"version":5}`, true); w.Code != 404 {
		t.Fatal(w.Code)
	}
}
