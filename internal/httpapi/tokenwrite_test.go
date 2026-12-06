package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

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
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "local-key", "sk-local-secret", false)
	require.NoError(t, err)
	groupID := int64(2)
	snap := domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 5},
		Groups:  []domain.ManagementGroup{{ID: groupID, Name: "g", Platform: "openai", Status: "active"}},
		Keys:    []domain.ManagementKey{{ID: 77, Name: "local-key", GroupID: &groupID, Status: "active", Secret: "sk-local-secret"}},
	}
	err = store.SaveManagementSnapshot(ctx, account, snap, "management-secret")
	require.NoError(t, err)
	if upstreamID, _ := store.TokenUpstreamID(ctx, token); upstreamID != 77 {
		require.EqualValues(t, 77, upstreamID, "upstream id not bound: %d", upstreamID)
	}

	// Enable/disable stays local: no upstream request may be sent.
	w := request(h, "PATCH", "/api/v1/admin/tokens/"+itoa(token), `{"enabled":false}`, true)
	require.EqualValues(t, 200, w.Code, "toggle=%d %s", w.Code, w.Body.String())
	var toggle struct {
		LocalOnly bool `json:"localOnly"`
	}
	require.Nil(t, json.Unmarshal(w.Body.Bytes(), &toggle), "toggle should be local only: %s", w.Body.String())
	require.True(t, toggle.LocalOnly, "toggle should be local only: %s", w.Body.String())
	if calls := strings.Join(rec.snapshot(), "|"); strings.Contains(calls, "PUT /api/v1/keys/77") {
		require.False(t, strings.Contains(calls, "PUT /api/v1/keys/77"), "toggle must not touch upstream: %v", calls)
	}
	if items, _ := store.AccountTokens(ctx, account); len(items) != 1 || items[0].Enabled {
		require.EqualValues(t, 1, len(items), "local disable failed: %+v", items)
		require.False(t, items[0].Enabled, "local disable failed: %+v", items)
	}

	// Edit name and quota upstream, then locally.
	w = request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"name":"renamed","quota":25}`, true)
	require.EqualValues(t, 200, w.Code, "edit=%d %s", w.Code, w.Body.String())
	items, err := store.AccountTokens(ctx, account)
	require.NoError(t, err, "local name not updated: %+v %v", items, err)
	require.EqualValues(t, "renamed", items[0].Name, "local name not updated: %+v %v", items, err)

	// A key still referenced by a route must be refused before any upstream call.
	routeID, err := store.CreateRoute(ctx, domain.Route{Name: "r", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m", Priority: 1}}})
	require.NoError(t, err)
	require.NotEqualValues(t, 0, routeID, err)
	w = request(h, "DELETE", "/api/v1/admin/tokens/"+itoa(token), "", true)
	require.EqualValues(t, 409, w.Code, "routed delete=%d %s", w.Code, w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "upstream_write_failed"), w.Body.String())
	_, err = store.DB.Exec(`DELETE FROM routes`)
	require.NoError(t, err)

	w = request(h, "DELETE", "/api/v1/admin/tokens/"+itoa(token), "", true)
	require.EqualValues(t, 200, w.Code, "delete=%d %s", w.Code, w.Body.String())
	if remaining, _ := store.AccountTokens(ctx, account); len(remaining) != 0 {
		require.EqualValues(t, 0, len(remaining), "local key not removed: %+v", remaining)
	}
	calls := rec.snapshot()
	joined := strings.Join(calls, "|")
	for _, want := range []string{"PUT /api/v1/keys/77", "DELETE /api/v1/keys/77"} {
		require.True(t, strings.Contains(joined, want), "missing upstream call %q in %v", want, calls)
	}
}

func TestTokenWriteRejectsUnsafeEditAndMissingAccount(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, _ := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	account, _ := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	token, _ := store.CreateAccountToken(ctx, account, "k", "sk-x", false)
	if w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"name":"  "}`, true); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, "blank name=%d", w.Code)
	}
	if w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"expiresAt":"tomorrow"}`, true); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, "bad expiry=%d", w.Code)
	}
	// An edit that carries no field changed nothing; it used to answer 200
	// "上游与本地均已更新" (and spend an upstream write) for an empty request.
	if w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{}`, true); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, "empty edit=%d %s", w.Code, w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), "invalid_token_edit"), "empty edit=%d %s", w.Code, w.Body.String())
	}
	if w := request(h, "PUT", "/api/v1/admin/tokens/999", `{"name":"x"}`, true); w.Code != 404 {
		require.EqualValues(t, 404, w.Code, "missing=%d", w.Code)
	}
	// No management credential: the local name still changes and the response says why.
	w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"name":"local-only"}`, true)
	require.EqualValues(t, 200, w.Code, "local-only edit=%d %s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), `"upstreamSynced":false`), "local-only edit=%d %s", w.Code, w.Body.String())
	// Quota and expiry exist only upstream. Without an upstream write the edit
	// must not report success.
	for _, body := range []string{`{"quota":25}`, `{"expiresAt":"2030-01-01T00:00:00Z"}`} {
		w = request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), body, true)
		require.EqualValues(t, 409, w.Code, "unsynced %s=%d %s", body, w.Code, w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), "upstream_sync_required"), "unsynced %s=%d %s", body, w.Code, w.Body.String())
	}
	require.NoError(t, store.DeleteAccountToken(ctx, token))
}

var _ = persistence.ErrTokenRouted

// A rename is a local field. Refusing it because the site or account is disabled
// contradicted the key editor, which tells the operator that only quota and expiry
// need the upstream; the endpoint answered 409 "management session required" for a
// label that never had to leave the database.
func TestTokenRenameWorksOnDisabledSite(t *testing.T) {
	rec := &keyWriteRecorder{}
	upstream := httptest.NewServer(httpHandlerFor(rec))
	defer upstream.Close()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: false})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "local-key", "sk-local-secret", false)
	require.NoError(t, err)
	groupID := int64(2)
	// Bind the key to an upstream id, so the write path really tries to reach the
	// (disabled) upstream instead of short-circuiting on "no upstream key".
	require.NoError(t, store.SaveManagementSnapshot(ctx, account, domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 5},
		Groups:  []domain.ManagementGroup{{ID: groupID, Name: "g", Platform: "openai", Status: "active"}},
		Keys:    []domain.ManagementKey{{ID: 77, Name: "local-key", GroupID: &groupID, Status: "active", Secret: "sk-local-secret"}},
	}, "management-secret"))

	w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"name":"renamed"}`, true)
	require.EqualValues(t, 200, w.Code, "rename on a disabled site=%d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"upstreamSynced":false`)
	items, err := store.AccountTokens(ctx, account)
	require.NoError(t, err)
	require.EqualValues(t, "renamed", items[0].Name, "the local label was not updated: %+v", items)
	require.Empty(t, rec.snapshot(), "a disabled site was contacted for a rename")

	// Quota exists only upstream, so it is still refused while the site is disabled.
	w = request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"quota":25}`, true)
	require.EqualValues(t, 409, w.Code, "unsynced quota=%d %s", w.Code, w.Body.String())
	require.Empty(t, rec.snapshot(), "a disabled site was contacted for a quota change")
}

// An upstream 403 is a permission problem, not an expired credential: reporting it
// as "management session required" sent operators to re-authenticate an account
// that simply may not create or change keys.
func TestTokenWriteReportsUpstreamPermissionDenied(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/me" {
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 5, "username": "u", "status": "active", "balance": 1}})
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer upstream.Close()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "local-key", "sk-local-secret", false)
	require.NoError(t, err)
	groupID := int64(2)
	err = store.SaveManagementSnapshot(ctx, account, domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 5},
		Groups:  []domain.ManagementGroup{{ID: groupID, Name: "g", Platform: "openai", Status: "active"}},
		Keys:    []domain.ManagementKey{{ID: 77, Name: "local-key", GroupID: &groupID, Status: "active", Secret: "sk-local-secret"}},
	}, "management-secret")
	require.NoError(t, err)

	w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"quota":25}`, true)
	require.EqualValues(t, 409, w.Code, "forbidden write=%d %s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "upstream_forbidden"), "forbidden write=%d %s", w.Code, w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "management_session_required"), "403 reported as an expired credential: %s", w.Body.String())
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// A rename only changes a local column, so it must not start a snapshot refresh
// either. On an account whose management session needs renewal that refresh failed on
// its own and overwrote the real last_error with sync_failed, after spending one more
// upstream call for a label that never left the database.
func TestTokenLocalRenameDoesNotRefreshSnapshot(t *testing.T) {
	managementCalls := make(chan struct{}, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only the snapshot sync starts with /auth/me; the key identity check the
		// write itself performs reads /api/v1/keys/{id}.
		if r.URL.Path == "/api/v1/auth/me" {
			select {
			case managementCalls <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer upstream.Close()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "local-key", "sk-local-secret", false)
	require.NoError(t, err)
	groupID := int64(2)
	require.NoError(t, store.SaveManagementSnapshot(ctx, account, domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 5},
		Groups:  []domain.ManagementGroup{{ID: groupID, Name: "g", Platform: "openai", Status: "active"}},
		Keys:    []domain.ManagementKey{{ID: 77, Name: "local-key", GroupID: &groupID, Status: "active", Secret: "sk-local-secret"}},
	}, "management-secret"))

	w := request(h, "PUT", "/api/v1/admin/tokens/"+itoa(token), `{"name":"renamed"}`, true)
	require.EqualValues(t, 200, w.Code, "rename=%d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"upstreamSynced":false`)
	select {
	case <-managementCalls:
		t.Fatal("a local rename started an upstream snapshot refresh")
	case <-time.After(300 * time.Millisecond):
	}
	var lastError string
	require.NoError(t, store.DB.QueryRow(`SELECT COALESCE(last_error,'') FROM account_management WHERE account_id=?`, account).Scan(&lastError))
	require.Equal(t, "", lastError, "the refresh that should not have run overwrote the account error")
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
