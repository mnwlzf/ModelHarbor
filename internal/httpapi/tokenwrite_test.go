package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

type keyWriteRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *keyWriteRecorder) add(v string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, v)
}

func (r *keyWriteRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func TestTokenWritesMirrorToUpstream(t *testing.T) {
	rec := &keyWriteRecorder{}
	upstream := httptest.NewServer(httpHandlerFor(rec))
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
	token, err := store.CreateAccountToken(ctx, account, "local-key", "sk-local-secret", false)
	if err != nil {
		t.Fatal(err)
	}
	groupID := int64(2)
	snap := domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 5},
		Groups:  []domain.ManagementGroup{{ID: groupID, Name: "g", Platform: "openai", Status: "active"}},
		Keys:    []domain.ManagementKey{{ID: 77, Name: "local-key", GroupID: &groupID, Status: "active", Secret: "sk-local-secret"}},
	}
	if err = store.SaveManagementSnapshot(ctx, account, snap, "management-secret"); err != nil {
		t.Fatal(err)
	}
	if upstreamID, _ := store.TokenUpstreamID(ctx, token); upstreamID != 77 {
		t.Fatalf("upstream id not bound: %d", upstreamID)
	}

	// Enable/disable stays local: no upstream request may be sent.
	w := request(h, "PATCH", "/api/v1/admin/tokens/"+itoa(token), `{"enabled":false}`, true)
	if w.Code != 200 {
		t.Fatalf("toggle=%d %s", w.Code, w.Body.String())
	}
	var toggle struct {
		LocalOnly bool `json:"localOnly"`
	}
	if json.Unmarshal(w.Body.Bytes(), &toggle) != nil || !toggle.LocalOnly {
		t.Fatalf("toggle should be local only: %s", w.Body.String())
	}
	if calls := strings.Join(rec.snapshot(), "|"); strings.Contains(calls, "PUT /api/v1/keys/77") {
		t.Fatalf("toggle must not touch upstream: %v", calls)
	}
	if items, _ := store.AccountTokens(ctx, account); len(items) != 1 || items[0].Enabled {
		t.Fatalf("local disable failed: %+v", items)
	}

	// Edit name and quota upstream, then locally.
	w = request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"name":"renamed","quota":25}`, true)
	if w.Code != 200 {
		t.Fatalf("edit=%d %s", w.Code, w.Body.String())
	}
	items, err := store.AccountTokens(ctx, account)
	if err != nil || items[0].Name != "renamed" {
		t.Fatalf("local name not updated: %+v %v", items, err)
	}

	// A key still referenced by a route must be refused before any upstream call.
	routeID, err := store.CreateRoute(ctx, domain.Route{Name: "r", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m", Priority: 1}}})
	if err != nil || routeID == 0 {
		t.Fatal(err)
	}
	w = request(h, "DELETE", "/api/v1/admin/tokens/"+itoa(token), "", true)
	if w.Code != 409 {
		t.Fatalf("routed delete=%d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "upstream_write_failed") {
		t.Fatal(w.Body.String())
	}
	if _, err = store.DB.Exec(`DELETE FROM routes`); err != nil {
		t.Fatal(err)
	}

	w = request(h, "DELETE", "/api/v1/admin/tokens/"+itoa(token), "", true)
	if w.Code != 200 {
		t.Fatalf("delete=%d %s", w.Code, w.Body.String())
	}
	if remaining, _ := store.AccountTokens(ctx, account); len(remaining) != 0 {
		t.Fatalf("local key not removed: %+v", remaining)
	}
	calls := rec.snapshot()
	joined := strings.Join(calls, "|")
	for _, want := range []string{"PUT /api/v1/keys/77", "DELETE /api/v1/keys/77"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing upstream call %q in %v", want, calls)
		}
	}
}

func TestTokenWriteRejectsUnsafeEditAndMissingAccount(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, _ := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	account, _ := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	token, _ := store.CreateAccountToken(ctx, account, "k", "sk-x", false)
	if w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"name":"  "}`, true); w.Code != 400 {
		t.Fatalf("blank name=%d", w.Code)
	}
	if w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"expiresAt":"tomorrow"}`, true); w.Code != 400 {
		t.Fatalf("bad expiry=%d", w.Code)
	}
	if w := request(h, "PUT", "/api/v1/admin/tokens/999", `{"name":"x"}`, true); w.Code != 404 {
		t.Fatalf("missing=%d", w.Code)
	}
	// No management credential: the local name still changes and the response says why.
	w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"name":"local-only"}`, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"upstreamSynced":false`) {
		t.Fatalf("local-only edit=%d %s", w.Code, w.Body.String())
	}
	// Quota and expiry exist only upstream. Without an upstream write the edit
	// must not report success.
	for _, body := range []string{`{"quota":25}`, `{"expiresAt":"2030-01-01T00:00:00Z"}`} {
		if w = request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), body, true); w.Code != 409 || !strings.Contains(w.Body.String(), "upstream_sync_required") {
			t.Fatalf("unsynced %s=%d %s", body, w.Code, w.Body.String())
		}
	}
	if err := store.DeleteAccountToken(ctx, token); err != nil {
		t.Fatal(err)
	}
}

var _ = persistence.ErrTokenRouted

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// httpHandlerFor answers the management endpoints so background snapshot
// refreshes do not race the assertions; every write is recorded instead.
func httpHandlerFor(rec *keyWriteRecorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/api/v1/auth/me":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 5, "username": "u", "status": "active", "balance": 1}})
		case path == "/api/v1/groups/available":
			writeJSON(w, map[string]any{"code": 0, "data": []any{}})
		case path == "/api/v1/groups/rates":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{}})
		case path == "/api/v1/usage/dashboard/stats":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{
				"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0,
				"today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0,
			}})
		case path == "/api/v1/keys":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{
				"items": []any{map[string]any{"id": 77, "user_id": 5, "name": "local-key", "key": "sk-local-secret", "status": "active", "quota": 0, "quota_used": 0}},
				"total": 1, "page": 1, "page_size": 100, "pages": 1,
			}})
		case strings.HasPrefix(path, "/api/v1/keys/"):
			if r.Method == http.MethodGet {
				writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 77, "key": "sk-local-secret"}})
				return
			}
			rec.add(r.Method + " " + path)
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}
