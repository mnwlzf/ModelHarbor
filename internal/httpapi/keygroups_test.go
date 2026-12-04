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
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	if err != nil {
		t.Fatal(err)
	}
	if w := post(h, "/api/v1/admin/accounts/"+strconv.FormatInt(account, 10)+"/sync", ""); w.Code != 200 {
		t.Fatalf("initial sync=%d %s", w.Code, w.Body.String())
	}

	// A synchronized key is enabled by default; an explicit local disable must
	// still survive later bulk creation and the follow-up synchronization.
	imported, err := store.AccountTokens(ctx, account)
	if err != nil || len(imported) != 1 || !imported[0].Enabled {
		t.Fatal(imported, err)
	}
	if err = store.ToggleAccountToken(ctx, imported[0].ID, false); err != nil {
		t.Fatal(err)
	}
	w := request(h, "GET", "/api/v1/admin/accounts/"+strconv.FormatInt(account, 10)+"/key-groups", "", true)
	if w.Code != 200 {
		t.Fatalf("catalog=%d %s", w.Code, w.Body.String())
	}
	var catalog struct {
		Groups []struct {
			GroupID  int64  `json:"groupId"`
			Name     string `json:"name"`
			KeyCount int    `json:"keyCount"`
		} `json:"groups"`
		RequiresSync bool `json:"requiresSync"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &catalog); err != nil || catalog.RequiresSync || len(catalog.Groups) != 2 {
		t.Fatalf("catalog=%s err=%v", w.Body.String(), err)
	}
	if catalog.Groups[0].KeyCount != 1 || catalog.Groups[1].KeyCount != 0 {
		t.Fatalf("coverage wrong: %+v", catalog.Groups)
	}

	// Explicit selection must still skip a group that already has a key.
	w = post(h, "/api/v1/admin/accounts/"+strconv.FormatInt(account, 10)+"/keys/bulk", `{"groupIds":[1,2]}`)
	if w.Code != 200 {
		t.Fatalf("bulk=%d %s", w.Code, w.Body.String())
	}
	var result struct {
		Created      []map[string]any `json:"created"`
		Skipped      []string         `json:"skipped"`
		EnabledLocal int              `json:"enabledLocal"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Created) != 1 || len(result.Skipped) != 1 || result.EnabledLocal != 1 {
		t.Fatalf("bulk result=%s", w.Body.String())
	}

	// Creating again finds nothing missing and must not duplicate keys.
	w = post(h, "/api/v1/admin/accounts/"+strconv.FormatInt(account, 10)+"/keys/bulk", `{"createMissing":true}`)
	if w.Code != 200 {
		t.Fatalf("second bulk=%d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"created":[]`) {
		t.Fatalf("duplicate creation: %s", w.Body.String())
	}
	tokens, err := store.AccountTokens(ctx, account)
	if err != nil || len(tokens) != 2 {
		t.Fatalf("tokens=%+v err=%v", tokens, err)
	}
	enabled := 0
	for _, token := range tokens {
		if token.Enabled {
			enabled++
		}
		if token.UpstreamID == 0 {
			t.Fatalf("token missing upstream id: %+v", token)
		}
	}
	if enabled != 1 {
		t.Fatalf("only the newly created key may be enabled: %+v", tokens)
	}
	for _, token := range tokens {
		if token.UpstreamID == 0 {
			t.Fatalf("token missing upstream id: %+v", token)
		}
		if token.Enabled && token.UpstreamID != 101 {
			t.Fatalf("pre-existing import must stay disabled: %+v", token)
		}
	}
}
