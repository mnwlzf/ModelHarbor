package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// identityUpstream answers /auth/me for two distinct upstream users plus one
// credential that cannot be verified at all, and exposes one secret-bearing key
// so an account that syncs owns real upstream keys.
func identityUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if credential == "unreachable-secret" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if credential == "rejected-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		id := 7
		switch credential {
		case "other-user-secret":
			id = 8
		case "second-management":
			id = 9
		}
		var data any
		switch r.URL.Path {
		case "/api/v1/auth/me":
			data = map[string]any{"id": id, "username": "user", "status": "active", "balance": 5, "concurrency": 4, "rpm_limit": 20}
		case "/api/v1/groups/available":
			data = []any{map[string]any{"id": 2, "name": "standard", "platform": "openai", "status": "active", "rate_multiplier": 0.5, "subscription_type": "standard"}}
		case "/api/v1/groups/rates":
			data = map[string]any{"2": 0.3}
		case "/api/v1/usage/dashboard/stats":
			data = map[string]any{"today_actual_cost": 1.2, "total_actual_cost": 5.2, "today_cost": 2.4, "total_cost": 10.4, "today_requests": 2, "total_requests": 10, "today_tokens": 100, "total_tokens": 500}
		case "/api/v1/keys":
			data = map[string]any{"items": []any{map[string]any{"id": 9, "user_id": id, "name": "synced", "key": "sk-upstream-secret", "status": "active", "group_id": 2, "quota": 0, "quota_used": 1}}, "total": 1, "page": 1, "page_size": 100, "pages": 1}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
}

// A whitespace-only credential used to pass validation, skip the identity check
// (its trimmed value was empty) and overwrite the stored secret with spaces.
func TestWhitespaceCredentialIsRejected(t *testing.T) {
	upstream := identityUpstream(t)
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	if w := post(h, "/api/v1/admin/sites", string(body)); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"account","accessToken":"management-secret"}`); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/accounts/1/sync", ""); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "sync=%d %s", w.Code, w.Body.String())
	}
	w := request(h, "PUT", "/api/v1/admin/accounts/1", `{"name":"account","accessToken":"   "}`, true)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "whitespace credential accepted: %d %s", w.Code, w.Body.String())
	// The original credential still works, so nothing was overwritten.
	if w := post(h, "/api/v1/admin/accounts/1/sync", ""); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "credential damaged by rejected update: %d %s", w.Code, w.Body.String())
	}
}

// An unverifiable replacement credential must not silently inherit the keys,
// sessions, upstream ids and bills of the account's bound upstream user.
func TestUnverifiableCredentialCannotAdoptKeyedAccount(t *testing.T) {
	upstream := identityUpstream(t)
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	if w := post(h, "/api/v1/admin/sites", string(body)); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"account","accessToken":"management-secret"}`); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/accounts/1/sync", ""); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "sync=%d %s", w.Code, w.Body.String())
	}
	w := request(h, "PUT", "/api/v1/admin/accounts/1", `{"name":"account","accessToken":"unreachable-secret"}`, true)
	require.EqualValues(t, http.StatusConflict, w.Code, "unverifiable credential adopted a keyed account: %d %s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "account_has_keys"), "unverifiable credential adopted a keyed account: %d %s", w.Code, w.Body.String())
	// The snapshot survived the refused write.
	if w := request(h, "GET", "/api/v1/admin/accounts/1/management", "", true); strings.Contains(w.Body.String(), `"snapshot":null`) {
		require.False(t, strings.Contains(w.Body.String(), `"snapshot":null`), "refused update damaged the snapshot: %s", w.Body.String())
	}
	// The credential endpoint owns the same rule.
	if w := request(h, "PUT", "/api/v1/admin/accounts/1/credential", `{"accessToken":"unreachable-secret"}`, true); w.Code != http.StatusConflict {
		require.EqualValues(t, http.StatusConflict, w.Code, "credential endpoint accepted an unproven identity: %d %s", w.Code, w.Body.String())
	}
}

// A verified credential that belongs to an upstream user already connected by a
// sibling account on the same site must be refused instead of splitting one
// upstream user across two balance/cooldown domains.
func TestVerifiedIdentityBoundElsewhereIsRejected(t *testing.T) {
	upstream := identityUpstream(t)
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	if w := post(h, "/api/v1/admin/sites", string(body)); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"bound","accessToken":"management-secret"}`); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/accounts/1/sync", ""); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "sync=%d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"second","accessToken":"second-management"}`); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	w := request(h, "PUT", "/api/v1/admin/accounts/2", `{"name":"second","accessToken":"management-secret"}`, true)
	require.EqualValues(t, http.StatusConflict, w.Code, "duplicate upstream identity accepted: %d %s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "duplicate_session_account"), "duplicate upstream identity accepted: %d %s", w.Code, w.Body.String())
}

// An account that owns no upstream key has nothing to inherit, so an unproven
// replacement is still allowed and simply starts a fresh identity.
func TestUnprovenCredentialAcceptedWithoutKeys(t *testing.T) {
	upstream := identityUpstream(t)
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	if w := post(h, "/api/v1/admin/sites", string(body)); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"fresh","accessToken":"management-secret"}`); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	if w := request(h, "PUT", "/api/v1/admin/accounts/1", `{"name":"fresh","accessToken":"unreachable-secret"}`, true); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "keyless replacement rejected: %d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/accounts/1/sync", ""); w.Code == 200 {
		require.NotEqualValues(t, 200, w.Code, "unverifiable credential unexpectedly synced")
	}
}
