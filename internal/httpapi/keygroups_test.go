package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// groupServer simulates Sub2API: two groups, one pre-existing key, and creation.
type groupServer struct {
	mu   sync.Mutex
	keys []map[string]any
	next int64
}

func (g *groupServer) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/auth/me":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 5, "username": "u", "status": "active", "balance": 1}})
		case r.URL.Path == "/api/v1/groups/available":
			writeJSON(w, map[string]any{"code": 0, "data": []any{
				map[string]any{"id": 1, "name": "workbuddy", "platform": "anthropic", "status": "active", "rate_multiplier": 0.2, "subscription_type": "standard"},
				map[string]any{"id": 2, "name": "deepseek", "platform": "deepseek", "status": "active", "rate_multiplier": 0.05, "subscription_type": "standard"},
			}})
		case r.URL.Path == "/api/v1/groups/rates":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{}})
		case r.URL.Path == "/api/v1/usage/dashboard/stats":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{
				"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0,
				"today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0,
			}})
		case r.URL.Path == "/api/v1/keys" && r.Method == "GET":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{
				"items": g.keys, "total": len(g.keys), "page": 1, "page_size": 100, "pages": 1,
			}})
		case r.URL.Path == "/api/v1/keys" && r.Method == "POST":
			var in struct {
				Name    string `json:"name"`
				GroupID int64  `json:"group_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			g.next++
			id := 100 + g.next
			secret := "sk-created-" + strconv.FormatInt(id, 10) + "-secret"
			g.keys = append(g.keys, map[string]any{
				"id": id, "user_id": 5, "name": in.Name, "key": secret, "status": "active",
				"group_id": in.GroupID, "quota": 0, "quota_used": 0,
			})
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": id, "key": secret, "name": in.Name, "group_id": in.GroupID}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// retryGroupServer fails one group's creation outright and answers the other with
// a 401 that forces the session refresh, so a second round of the callback is
// observable. attempts counts how often each group was created upstream.
func retryGroupServer(attempts map[int64]int) *httptest.Server {
	var mu sync.Mutex
	unauthorized := false
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/auth/me":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 5, "username": "u", "status": "active", "balance": 1}})
		case r.URL.Path == "/api/v1/auth/refresh":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"access_token": "refreshed-access", "refresh_token": "refreshed-refresh", "expires_in": 3600, "token_type": "Bearer"}})
		case r.URL.Path == "/api/v1/groups/available":
			writeJSON(w, map[string]any{"code": 0, "data": []any{
				map[string]any{"id": 1, "name": "broken", "platform": "anthropic", "status": "active", "rate_multiplier": 0.2, "subscription_type": "standard"},
				map[string]any{"id": 2, "name": "fresh", "platform": "deepseek", "status": "active", "rate_multiplier": 0.05, "subscription_type": "standard"},
			}})
		case r.URL.Path == "/api/v1/groups/rates":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{}})
		case r.URL.Path == "/api/v1/usage/dashboard/stats":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{
				"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0,
				"today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0,
			}})
		case r.URL.Path == "/api/v1/keys" && r.Method == http.MethodGet:
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"items": []any{}, "total": 0, "page": 1, "page_size": 100, "pages": 1}})
		case r.URL.Path == "/api/v1/keys" && r.Method == http.MethodPost:
			var in struct {
				Name    string `json:"name"`
				GroupID int64  `json:"group_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			attempts[in.GroupID]++
			if in.GroupID == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if !unauthorized {
				unauthorized = true
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 501, "key": "sk-created-501-secret", "name": in.Name, "group_id": in.GroupID}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// A 401 makes the callback run a second time. Repeating the group that already
// failed in the first round can create its key twice upstream, because a failed
// create has an unknown outcome.
func TestBulkCreateDoesNotRetryGroupsThatAlreadyFailed(t *testing.T) {
	attempts := map[int64]int{}
	upstream := retryGroupServer(attempts)
	defer upstream.Close()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	if w := post(h, "/api/v1/admin/accounts/"+itoa(account)+"/sync", ""); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "initial sync=%d %s", w.Code, w.Body.String())
	}
	// A managed session lets the 401 be refreshed instead of ending the request.
	refresh, err := store.Vault.Seal("refresh-secret", "account-refresh:"+itoa(account))
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT OR REPLACE INTO account_sessions(account_id,site_id,refresh,expires_at,upstream_user_id) VALUES(?,?,?,?,?)`,
		account, site, refresh, time.Now().Add(time.Hour).UnixMilli(), 5)
	require.NoError(t, err)

	w := post(h, "/api/v1/admin/accounts/"+itoa(account)+"/keys/bulk", `{"createMissing":true}`)
	require.EqualValues(t, 200, w.Code, "bulk=%d %s", w.Code, w.Body.String())
	var result struct {
		Created []map[string]any `json:"created"`
		Failed  []map[string]any `json:"failed"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.EqualValues(t, 1, len(result.Created), "bulk=%s", w.Body.String())
	require.EqualValues(t, 1, len(result.Failed), "bulk=%s", w.Body.String())
	require.EqualValues(t, 1, attempts[1], "group that failed in the first round was retried upstream: %d", attempts[1])
	require.EqualValues(t, 2, attempts[2], "the 401 did not trigger a retry: %d", attempts[2])
}

// A 401 makes the callback run a second time. A group whose keys were already
// created in the first round must be reported once, under created: it used to be
// appended to skipped on the retry as well, so a single successful group looked
// like it had also been left alone.
func TestBulkCreateDoesNotReportCreatedGroupsAsSkipped(t *testing.T) {
	var mu sync.Mutex
	attempts := map[int64]int{}
	keys := []map[string]any{}
	unauthorized := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/auth/me":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 5, "username": "u", "status": "active", "balance": 1}})
		case r.URL.Path == "/api/v1/auth/refresh":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"access_token": "refreshed-access", "refresh_token": "refreshed-refresh", "expires_in": 3600, "token_type": "Bearer"}})
		case r.URL.Path == "/api/v1/groups/available":
			writeJSON(w, map[string]any{"code": 0, "data": []any{
				map[string]any{"id": 1, "name": "first", "platform": "anthropic", "status": "active", "rate_multiplier": 0.2, "subscription_type": "standard"},
				map[string]any{"id": 2, "name": "retry", "platform": "deepseek", "status": "active", "rate_multiplier": 0.05, "subscription_type": "standard"},
			}})
		case r.URL.Path == "/api/v1/groups/rates":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{}})
		case r.URL.Path == "/api/v1/usage/dashboard/stats":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{
				"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0,
				"today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0,
			}})
		case r.URL.Path == "/api/v1/keys" && r.Method == http.MethodGet:
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"items": keys, "total": len(keys), "page": 1, "page_size": 100, "pages": 1}})
		case r.URL.Path == "/api/v1/keys" && r.Method == http.MethodPost:
			var in struct {
				Name    string `json:"name"`
				GroupID int64  `json:"group_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			attempts[in.GroupID]++
			if in.GroupID == 2 && !unauthorized {
				unauthorized = true
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			id := int64(600) + in.GroupID
			secret := "sk-created-" + strconv.FormatInt(id, 10) + "-secret"
			keys = append(keys, map[string]any{"id": id, "user_id": 5, "name": in.Name, "key": secret, "status": "active", "group_id": in.GroupID, "quota": 0, "quota_used": 0})
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": id, "key": secret, "name": in.Name, "group_id": in.GroupID}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	if w := post(h, "/api/v1/admin/accounts/"+itoa(account)+"/sync", ""); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "initial sync=%d %s", w.Code, w.Body.String())
	}
	refresh, err := store.Vault.Seal("refresh-secret", "account-refresh:"+itoa(account))
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT OR REPLACE INTO account_sessions(account_id,site_id,refresh,expires_at,upstream_user_id) VALUES(?,?,?,?,?)`,
		account, site, refresh, time.Now().Add(time.Hour).UnixMilli(), 5)
	require.NoError(t, err)

	w := post(h, "/api/v1/admin/accounts/"+itoa(account)+"/keys/bulk", `{"createMissing":true}`)
	require.EqualValues(t, 200, w.Code, "bulk=%d %s", w.Code, w.Body.String())
	var result struct {
		Created []map[string]any `json:"created"`
		Failed  []map[string]any `json:"failed"`
		Skipped []string         `json:"skipped"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.EqualValues(t, 2, len(result.Created), "bulk=%s", w.Body.String())
	require.EqualValues(t, 0, len(result.Failed), "bulk=%s", w.Body.String())
	require.Empty(t, result.Skipped, "a group created in the first round was also reported as skipped: %s", w.Body.String())
	require.EqualValues(t, 1, attempts[1], "group created once: %d", attempts[1])
	require.EqualValues(t, 2, attempts[2], "the 401 did not trigger a retry: %d", attempts[2])
}

func TestKeyGroupCatalogAndBulkCreate(t *testing.T) {
	gs := &groupServer{keys: []map[string]any{{
		"id": 50, "user_id": 5, "name": "existing", "key": "sk-existing-secret",
		"status": "active", "group_id": 1, "quota": 0, "quota_used": 0,
	}}}
	upstream := httptest.NewServer(gs.handler())
	defer upstream.Close()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	if w := post(h, "/api/v1/admin/accounts/"+strconv.FormatInt(account, 10)+"/sync", ""); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "initial sync=%d %s", w.Code, w.Body.String())
	}

	// A synchronized key is enabled by default; an explicit local disable must
	// still survive later bulk creation and the follow-up synchronization.
	imported, err := store.AccountTokens(ctx, account)
	require.NoError(t, err, "%v %v", imported, err)
	require.EqualValues(t, 1, len(imported), "%v %v", imported, err)
	require.True(t, imported[0].Enabled, "%v %v", imported, err)
	err = store.ToggleAccountToken(ctx, imported[0].ID, false)
	require.NoError(t, err)
	w := request(h, "GET", "/api/v1/admin/accounts/"+strconv.FormatInt(account, 10)+"/key-groups", "", true)
	require.EqualValues(t, 200, w.Code, "catalog=%d %s", w.Code, w.Body.String())
	var catalog struct {
		Groups []struct {
			GroupID  int64  `json:"groupId"`
			Name     string `json:"name"`
			KeyCount int    `json:"keyCount"`
		} `json:"groups"`
		RequiresSync bool `json:"requiresSync"`
	}
	err = json.Unmarshal(w.Body.Bytes(), &catalog)
	require.NoError(t, err, "catalog=%s err=%v", w.Body.String(), err)
	require.False(t, catalog.RequiresSync, "catalog=%s err=%v", w.Body.String(), err)
	require.EqualValues(t, 2, len(catalog.Groups), "catalog=%s err=%v", w.Body.String(), err)
	require.EqualValues(t, 1, catalog.Groups[0].KeyCount, "coverage wrong: %+v", catalog.Groups)
	require.EqualValues(t, 0, catalog.Groups[1].KeyCount, "coverage wrong: %+v", catalog.Groups)

	// Explicit selection must still skip a group that already has a key.
	w = post(h, "/api/v1/admin/accounts/"+strconv.FormatInt(account, 10)+"/keys/bulk", `{"groupIds":[1,2]}`)
	require.EqualValues(t, 200, w.Code, "bulk=%d %s", w.Code, w.Body.String())
	var result struct {
		Created      []map[string]any `json:"created"`
		Skipped      []string         `json:"skipped"`
		EnabledLocal int              `json:"enabledLocal"`
	}
	err = json.Unmarshal(w.Body.Bytes(), &result)
	require.NoError(t, err)
	require.EqualValues(t, 1, len(result.Created), "bulk result=%s", w.Body.String())
	require.EqualValues(t, 1, len(result.Skipped), "bulk result=%s", w.Body.String())
	require.EqualValues(t, 1, result.EnabledLocal, "bulk result=%s", w.Body.String())

	// Creating again finds nothing missing and must not duplicate keys.
	w = post(h, "/api/v1/admin/accounts/"+strconv.FormatInt(account, 10)+"/keys/bulk", `{"createMissing":true}`)
	require.EqualValues(t, 200, w.Code, "second bulk=%d %s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), `"created":[]`), "duplicate creation: %s", w.Body.String())
	tokens, err := store.AccountTokens(ctx, account)
	require.NoError(t, err, "tokens=%+v err=%v", tokens, err)
	require.EqualValues(t, 2, len(tokens), "tokens=%+v err=%v", tokens, err)
	enabled := 0
	for _, token := range tokens {
		if token.Enabled {
			enabled++
		}
		require.NotEqualValues(t, 0, token.UpstreamID, "token missing upstream id: %+v", token)
	}
	require.EqualValues(t, 1, enabled, "only the newly created key may be enabled: %+v", tokens)
	for _, token := range tokens {
		require.NotEqualValues(t, 0, token.UpstreamID, "token missing upstream id: %+v", token)
		require.False(t, token.Enabled && token.UpstreamID != 101, "pre-existing import must stay disabled: %+v", token)
	}
}
