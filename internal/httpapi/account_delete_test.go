package httpapi

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestDeleteAccountCascadesKeysAndRetiresRoutes(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "delete.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	keyed, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "keyed", Enabled: true}, "management-a")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "peer", Enabled: true}, "management-b")
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateAccountToken(ctx, keyed, "key", "call-key", true)
	if err != nil {
		t.Fatal(err)
	}
	peerToken, err := store.CreateAccountToken(ctx, peer, "peer-key", "peer-call-key", true)
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := store.CreateRoute(ctx, domain.Route{Name: "route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "model"}, {TokenID: peerToken, UpstreamModel: "model"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetManagementSettings(ctx, keyed, domain.ManagementSettings{IntervalMinutes: 30, Notes: "settings"}); err != nil {
		t.Fatal(err)
	}
	uid := int64(99)
	empty, err := store.CreateSessionAccount(ctx, site, "empty", "empty-access", "empty-refresh", nil, &uid)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: store, TokenHash: secure.Hash("admin-token")}
	h := s.Handler()
	callDelete := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("DELETE", path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := callDelete("/api/v1/admin/accounts/2", ""); w.Code != 401 {
		t.Fatalf("auth=%d", w.Code)
	}
	if w := callDelete("/api/v1/admin/accounts/abc", "admin-token"); w.Code != 400 {
		t.Fatalf("id=%d %s", w.Code, w.Body.String())
	}
	if w := callDelete("/api/v1/admin/accounts/999", "admin-token"); w.Code != 404 {
		t.Fatalf("missing=%d", w.Code)
	}
	if w := callDelete("/api/v1/admin/accounts/3", "admin-token"); w.Code != 200 {
		t.Fatalf("empty delete=%d %s", w.Code, w.Body.String())
	}
	_ = empty
	// Deleting an account with keys now cascades: keys go away and the route
	// keeps only the surviving candidate instead of being retired.
	w := callDelete("/api/v1/admin/accounts/"+itoa(keyed), "admin-token")
	if w.Code != 200 {
		t.Fatalf("delete=%d %s", w.Code, w.Body.String())
	}
	var result struct {
		Deleted persistence.DeletionSummary `json:"deleted"`
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Deleted.Keys != 1 || result.Deleted.Channels != 1 {
		t.Fatalf("summary=%s", w.Body.String())
	}
	var keys int
	if err = store.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, keyed).Scan(&keys); err != nil || keys != 0 {
		t.Fatalf("keys left=%d %v", keys, err)
	}
	var deletedAt string
	if err = store.DB.QueryRow(`SELECT deleted_at FROM routes WHERE id=?`, routeID).Scan(&deletedAt); err != nil || deletedAt != "" {
		t.Fatalf("route should stay active with one candidate: %q %v", deletedAt, err)
	}
	var channels int
	if err = store.DB.QueryRow(`SELECT COUNT(*) FROM route_channels WHERE route_id=? AND retired=0`, routeID).Scan(&channels); err != nil || channels != 1 {
		t.Fatalf("channels=%d %v", channels, err)
	}
	for _, table := range []string{"account_management", "billing_options"} {
		var n int
		if err = store.DB.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE account_id=?", keyed).Scan(&n); err != nil || n != 0 {
			t.Fatalf("cascade %s count=%d err=%v", table, n, err)
		}
	}
	accounts, err := store.Accounts(ctx, site)
	if err != nil || len(accounts) != 1 || accounts[0].ID != peer {
		t.Fatal("unrelated accounts modified", accounts, err)
	}
	if w := callDelete("/api/v1/admin/accounts/"+itoa(keyed), "admin-token"); w.Code != 404 {
		t.Fatalf("repeat delete=%d", w.Code)
	}
}

func TestDeleteSiteCascadesAccountsKeysAndRetiresEmptyRoute(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "doomed", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	otherSite, err := store.CreateSite(ctx, domain.Site{Name: "kept", Platform: "sub2api", BaseURL: "https://keep.example", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "m")
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateAccountToken(ctx, account, "k", "sk-key", true)
	if err != nil {
		t.Fatal(err)
	}
	keptAccount, err := store.CreateAccount(ctx, domain.Account{SiteID: otherSite, Name: "b", Enabled: true}, "m2")
	if err != nil {
		t.Fatal(err)
	}
	keptToken, err := store.CreateAccountToken(ctx, keptAccount, "k2", "sk-key2", true)
	if err != nil {
		t.Fatal(err)
	}
	doomedRoute, err := store.CreateRoute(ctx, domain.Route{Name: "doomed-route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m"}}})
	if err != nil {
		t.Fatal(err)
	}
	keptRoute, err := store.CreateRoute(ctx, domain.Route{Name: "kept-route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: keptToken, UpstreamModel: "m"}}})
	if err != nil {
		t.Fatal(err)
	}
	w := request(h, "DELETE", "/api/v1/admin/sites/"+itoa(site), "", true)
	if w.Code != 200 {
		t.Fatalf("site delete=%d %s", w.Code, w.Body.String())
	}
	var result struct {
		Deleted persistence.DeletionSummary `json:"deleted"`
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Deleted.Accounts != 1 || result.Deleted.Keys != 1 || result.Deleted.RoutesRetired != 1 {
		t.Fatalf("summary=%s", w.Body.String())
	}
	var n int
	if err = store.DB.QueryRow(`SELECT COUNT(*) FROM sites WHERE id=?`, site).Scan(&n); err != nil || n != 0 {
		t.Fatal("site left behind")
	}
	if err = store.DB.QueryRow(`SELECT COUNT(*) FROM accounts WHERE site_id=?`, site).Scan(&n); err != nil || n != 0 {
		t.Fatal("accounts left behind")
	}
	if err = store.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, account).Scan(&n); err != nil || n != 0 {
		t.Fatal("keys left behind")
	}
	var deletedAt string
	if err = store.DB.QueryRow(`SELECT deleted_at FROM routes WHERE id=?`, doomedRoute).Scan(&deletedAt); err != nil || deletedAt == "" {
		t.Fatalf("emptied route must be retired: %q %v", deletedAt, err)
	}
	if err = store.DB.QueryRow(`SELECT deleted_at FROM routes WHERE id=?`, keptRoute).Scan(&deletedAt); err != nil || deletedAt != "" {
		t.Fatalf("unrelated route must stay: %q %v", deletedAt, err)
	}
	routes, err := store.Routes(ctx)
	if err != nil || len(routes) != 1 || routes[0].ID != keptRoute {
		t.Fatalf("active routes=%+v err=%v", routes, err)
	}
	if w := request(h, "DELETE", "/api/v1/admin/sites/"+itoa(site), "", true); w.Code != 404 {
		t.Fatalf("repeat site delete=%d", w.Code)
	}
}
