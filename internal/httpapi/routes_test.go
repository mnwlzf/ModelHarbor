package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"modelharbor/internal/domain"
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
	if w := post(h, "/api/v1/admin/routes", body); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	endpoint := "/api/v1/admin/routes/1"
	if w := request(h, http.MethodPut, endpoint, `{"version":1}`, false); w.Code != 401 {
		t.Fatal("missing admin authentication", w.Code)
	}
	for _, method := range []string{"PUT", "PATCH", "DELETE"} {
		if w := request(h, method, endpoint, `{}`, true); w.Code != 400 {
			t.Fatal("missing version accepted", method, w.Code, w.Body.String())
		}
	}
	updated := fmt.Sprintf(`{"version":1,"enabled":true,"name":"renamed","strategy":"stable_first","channels":[{"tokenId":%d,"upstreamModel":"actual","priority":5,"disabled":true}]}`, key)
	if w := request(h, "PUT", endpoint, updated, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request(h, "PUT", endpoint, updated, true); w.Code != 409 {
		t.Fatal("stale write accepted", w.Code, w.Body.String())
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
		t.Fatal("stale gateway write accepted", w.Code, w.Body.String())
	}
	if w = request(h, "PATCH", endpoint, `{"version":2,"enabled":false}`, true); w.Code != 409 {
		t.Fatal("state write ignored settings version", w.Code)
	}
	if w = request(h, "PATCH", endpoint, `{"version":3,"enabled":false}`, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = request(h, "DELETE", endpoint, `{"version":4}`, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = request(h, "GET", endpoint+"/gateway", "", true); w.Code != 404 {
		t.Fatal("archived configuration visible", w.Code)
	}
	if w = request(h, "DELETE", endpoint, `{"version":5}`, true); w.Code != 404 {
		t.Fatal("repeat delete", w.Code)
	}
	if w = post(h, "/api/v1/admin/routes", fmt.Sprintf(`{"name":"renamed","strategy":"priority","channels":[{"tokenId":%d,"upstreamModel":"actual","priority":10}]}`, key)); w.Code != 409 {
		t.Fatal("archived name reused", w.Code, w.Body.String())
	}
}
