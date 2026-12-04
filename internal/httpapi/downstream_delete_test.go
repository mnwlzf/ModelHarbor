package httpapi

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"modelharbor/internal/domain"
)

func TestDeleteDownstreamKeyHidesAndBlocksIt(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "m")
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateAccountToken(ctx, account, "key", "sk-call", true)
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := store.CreateRoute(ctx, domain.Route{Name: "route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m"}}})
	if err != nil {
		t.Fatal(err)
	}
	w := post(h, "/api/v1/admin/downstream-keys", `{"name":"tool","routeIds":[`+strconv.FormatInt(routeID, 10)+`],"maxRpm":10,"maxInflight":2}`)
	if w.Code != 201 {
		t.Fatalf("create=%d %s", w.Code, w.Body.String())
	}
	var created struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.Secret == "" {
		t.Fatal(err, w.Body.String())
	}
	if _, err = store.AuthenticateDownstream(ctx, created.Secret); err != nil {
		t.Fatalf("fresh key rejected: %v", err)
	}
	path := "/api/v1/admin/downstream-keys/" + strconv.FormatInt(created.Key.ID, 10)
	if w = request(h, "DELETE", path, "", false); w.Code != 401 {
		t.Fatalf("unauthorized delete=%d", w.Code)
	}
	if w = request(h, "DELETE", path, "", true); w.Code != 200 {
		t.Fatalf("delete=%d %s", w.Code, w.Body.String())
	}
	// Hidden from the list and no longer authenticates.
	w = request(h, "GET", "/api/v1/admin/downstream-keys", "", true)
	if w.Code != 200 || w.Body.String() != "[]\n" {
		t.Fatalf("list after delete=%s", w.Body.String())
	}
	if _, err = store.AuthenticateDownstream(ctx, created.Secret); err == nil {
		t.Fatal("deleted key still authenticates")
	}
	// History rows still reference the key id, so the row must survive.
	var rows int
	if err = store.DB.QueryRow(`SELECT COUNT(*) FROM downstream_keys WHERE id=?`, created.Key.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("soft delete removed the row: %d %v", rows, err)
	}
	if w = request(h, "DELETE", path, "", true); w.Code != 404 {
		t.Fatalf("repeat delete=%d", w.Code)
	}
	if w = request(h, "PATCH", path, `{"enabled":true}`, true); w.Code == 200 {
		t.Fatalf("deleted key can be re-enabled: %s", w.Body.String())
	}
}
