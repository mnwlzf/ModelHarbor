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

func TestDeleteAccountEndpointAuthAndKeyGuard(t *testing.T) {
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
	_, err = store.CreateRoute(ctx, domain.Route{Name: "route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "model"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetManagementSettings(ctx, keyed, domain.ManagementSettings{IntervalMinutes: 30, Notes: "settings"}); err != nil {
		t.Fatal(err)
	}
	uid := int64(99)
	if _, err = store.CreateSessionAccount(ctx, site, "empty", "empty-access", "empty-refresh", nil, &uid); err != nil {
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
	if w := callDelete("/api/v1/admin/accounts/1", "admin-token"); w.Code != 409 {
		t.Fatalf("keys=%d %s", w.Code, w.Body.String())
	} else {
		var body map[string]map[string]string
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || body["error"]["code"] != "account_has_keys" {
			t.Fatal(w.Body.String())
		}
	}
	s.syncing.Store(int64(3), true)
	if w := callDelete("/api/v1/admin/accounts/3", "admin-token"); w.Code != 409 {
		t.Fatalf("busy=%d %s", w.Code, w.Body.String())
	} else {
		var body map[string]map[string]string
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || body["error"]["code"] != "busy" {
			t.Fatal(w.Body.String())
		}
	}
	s.syncing.Delete(int64(3))
	if w := callDelete("/api/v1/admin/accounts/3", "admin-token"); w.Code != 200 {
		t.Fatalf("delete=%d %s", w.Code, w.Body.String())
	}
	for _, table := range []string{"accounts", "account_sessions", "account_management", "billing_options"} {
		column := "account_id"
		if table == "accounts" {
			column = "id"
		}
		var n int
		if err = store.DB.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE " + column + "=3").Scan(&n); err != nil || n != 0 {
			t.Fatalf("cascade %s count=%d err=%v", table, n, err)
		}
	}
	accounts, err := store.Accounts(ctx, site)
	if err != nil || len(accounts) != 2 || accounts[0].ID != keyed || accounts[1].ID != peer {
		t.Fatal("unrelated accounts modified", accounts, err)
	}
	if w := callDelete("/api/v1/admin/accounts/3", "admin-token"); w.Code != 404 {
		t.Fatalf("repeat delete=%d", w.Code)
	}
}
