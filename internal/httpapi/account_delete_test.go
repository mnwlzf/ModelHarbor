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

	"github.com/stretchr/testify/require"
)

func TestDeleteAccountCascadesKeysAndRetiresRoutes(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "delete.db"), vault)
	require.NoError(t, err)
	defer store.DB.Close()
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	keyed, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "keyed", Enabled: true}, "management-a")
	require.NoError(t, err)
	peer, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "peer", Enabled: true}, "management-b")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, keyed, "key", "call-key", true)
	require.NoError(t, err)
	peerToken, err := store.CreateAccountToken(ctx, peer, "peer-key", "peer-call-key", true)
	require.NoError(t, err)
	routeID, err := store.CreateRoute(ctx, domain.Route{Name: "route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "model"}, {TokenID: peerToken, UpstreamModel: "model"}}})
	require.NoError(t, err)
	err = store.SetManagementSettings(ctx, keyed, domain.ManagementSettings{IntervalMinutes: 30, Notes: "settings"})
	require.NoError(t, err)
	uid := int64(99)
	empty, err := store.CreateSessionAccount(ctx, site, "empty", "empty-access", "empty-refresh", nil, &uid)
	require.NoError(t, err)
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
		require.EqualValues(t, 401, w.Code, "auth=%d", w.Code)
	}
	if w := callDelete("/api/v1/admin/accounts/abc", "admin-token"); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, "id=%d %s", w.Code, w.Body.String())
	}
	if w := callDelete("/api/v1/admin/accounts/999", "admin-token"); w.Code != 404 {
		require.EqualValues(t, 404, w.Code, "missing=%d", w.Code)
	}
	if w := callDelete("/api/v1/admin/accounts/3", "admin-token"); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "empty delete=%d %s", w.Code, w.Body.String())
	}
	_ = empty
	// Deleting an account with keys now cascades: keys go away and the route
	// keeps only the surviving candidate instead of being retired.
	w := callDelete("/api/v1/admin/accounts/"+itoa(keyed), "admin-token")
	require.EqualValues(t, 200, w.Code, "delete=%d %s", w.Code, w.Body.String())
	var result struct {
		Deleted persistence.DeletionSummary `json:"deleted"`
	}
	require.Nil(t, json.Unmarshal(w.Body.Bytes(), &result), "summary=%s", w.Body.String())
	require.EqualValues(t, 1, result.Deleted.Keys, "summary=%s", w.Body.String())
	require.EqualValues(t, 1, result.Deleted.Channels, "summary=%s", w.Body.String())
	var keys int
	err = store.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, keyed).Scan(&keys)
	require.NoError(t, err, "keys left=%d %v", keys, err)
	require.EqualValues(t, 0, keys, "keys left=%d %v", keys, err)
	var deletedAt string
	err = store.DB.QueryRow(`SELECT deleted_at FROM routes WHERE id=?`, routeID).Scan(&deletedAt)
	require.NoError(t, err, "route should stay active with one candidate: %q %v", deletedAt, err)
	require.EqualValues(t, "", deletedAt, "route should stay active with one candidate: %q %v", deletedAt, err)
	var channels int
	err = store.DB.QueryRow(`SELECT COUNT(*) FROM route_channels WHERE route_id=? AND retired=0`, routeID).Scan(&channels)
	require.NoError(t, err, "channels=%d %v", channels, err)
	require.EqualValues(t, 1, channels, "channels=%d %v", channels, err)
	for _, table := range []string{"account_management", "billing_options"} {
		var n int
		err = store.DB.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE account_id=?", keyed).Scan(&n)
		require.NoError(t, err, "cascade %s count=%d err=%v", table, n, err)
		require.EqualValues(t, 0, n, "cascade %s count=%d err=%v", table, n, err)
	}
	accounts, err := store.Accounts(ctx, site)
	require.NoError(t, err, "unrelated accounts modified %v %v", accounts, err)
	require.EqualValues(t, 1, len(accounts), "unrelated accounts modified %v %v", accounts, err)
	require.EqualValues(t, peer, accounts[0].ID, "unrelated accounts modified %v %v", accounts, err)
	if w := callDelete("/api/v1/admin/accounts/"+itoa(keyed), "admin-token"); w.Code != 404 {
		require.EqualValues(t, 404, w.Code, "repeat delete=%d", w.Code)
	}
}

func TestDeleteSiteCascadesAccountsKeysAndRetiresEmptyRoute(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "doomed", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	otherSite, err := store.CreateSite(ctx, domain.Site{Name: "kept", Platform: "sub2api", BaseURL: "https://keep.example", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "m")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "k", "sk-key", true)
	require.NoError(t, err)
	keptAccount, err := store.CreateAccount(ctx, domain.Account{SiteID: otherSite, Name: "b", Enabled: true}, "m2")
	require.NoError(t, err)
	keptToken, err := store.CreateAccountToken(ctx, keptAccount, "k2", "sk-key2", true)
	require.NoError(t, err)
	doomedRoute, err := store.CreateRoute(ctx, domain.Route{Name: "doomed-route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m"}}})
	require.NoError(t, err)
	keptRoute, err := store.CreateRoute(ctx, domain.Route{Name: "kept-route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: keptToken, UpstreamModel: "m"}}})
	require.NoError(t, err)
	w := request(h, "DELETE", "/api/v1/admin/sites/"+itoa(site), "", true)
	require.EqualValues(t, 200, w.Code, "site delete=%d %s", w.Code, w.Body.String())
	var result struct {
		Deleted persistence.DeletionSummary `json:"deleted"`
	}
	require.Nil(t, json.Unmarshal(w.Body.Bytes(), &result), "summary=%s", w.Body.String())
	require.EqualValues(t, 1, result.Deleted.Accounts, "summary=%s", w.Body.String())
	require.EqualValues(t, 1, result.Deleted.Keys, "summary=%s", w.Body.String())
	require.EqualValues(t, 1, result.Deleted.RoutesRetired, "summary=%s", w.Body.String())
	var n int
	err = store.DB.QueryRow(`SELECT COUNT(*) FROM sites WHERE id=?`, site).Scan(&n)
	require.NoError(t, err, "site left behind")
	require.EqualValues(t, 0, n, "site left behind")
	err = store.DB.QueryRow(`SELECT COUNT(*) FROM accounts WHERE site_id=?`, site).Scan(&n)
	require.NoError(t, err, "accounts left behind")
	require.EqualValues(t, 0, n, "accounts left behind")
	err = store.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, account).Scan(&n)
	require.NoError(t, err, "keys left behind")
	require.EqualValues(t, 0, n, "keys left behind")
	var deletedAt string
	err = store.DB.QueryRow(`SELECT deleted_at FROM routes WHERE id=?`, doomedRoute).Scan(&deletedAt)
	require.NoError(t, err, "emptied route must be retired: %q %v", deletedAt, err)
	require.NotEqualValues(t, "", deletedAt, "emptied route must be retired: %q %v", deletedAt, err)
	err = store.DB.QueryRow(`SELECT deleted_at FROM routes WHERE id=?`, keptRoute).Scan(&deletedAt)
	require.NoError(t, err, "unrelated route must stay: %q %v", deletedAt, err)
	require.EqualValues(t, "", deletedAt, "unrelated route must stay: %q %v", deletedAt, err)
	routes, err := store.Routes(ctx)
	require.NoError(t, err, "active routes=%+v err=%v", routes, err)
	require.EqualValues(t, 1, len(routes), "active routes=%+v err=%v", routes, err)
	require.EqualValues(t, keptRoute, routes[0].ID, "active routes=%+v err=%v", routes, err)
	if w := request(h, "DELETE", "/api/v1/admin/sites/"+itoa(site), "", true); w.Code != 404 {
		require.EqualValues(t, 404, w.Code, "repeat site delete=%d", w.Code)
	}
}
