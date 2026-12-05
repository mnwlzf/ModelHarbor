package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Rotating an account's management credential onto a different upstream user
// must be refused after the account is bound; otherwise two upstream users'
// keys, balances and cooldowns end up inside one local account.
func TestCredentialRotationRejectsDifferentUpstreamIdentity(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		id := 7
		if credential == "other-user-secret" {
			id = 8
		}
		w.Header().Set("Content-Type", "application/json")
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
			data = map[string]any{"items": []any{}, "total": 0, "page": 1, "page_size": 100, "pages": 1}
		default:
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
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
		require.EqualValues(t, 200, w.Code, "first sync=%d %s", w.Code, w.Body.String())
	}
	// Same identity (verification succeeds, id 7) is an ordinary re-login.
	if w := request(h, "PUT", "/api/v1/admin/accounts/1", `{"name":"account","accessToken":"management-secret-2"}`, true); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "same-identity rotation=%d %s", w.Code, w.Body.String())
	}
	// A verifiably different upstream user must be refused.
	w := request(h, "PUT", "/api/v1/admin/accounts/1", `{"name":"account","accessToken":"other-user-secret"}`, true)
	require.EqualValues(t, http.StatusConflict, w.Code, "identity change accepted: %d %s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "management_identity_mismatch"), "identity change accepted: %d %s", w.Code, w.Body.String())
	// The credential endpoint enforces the same rule.
	w = request(h, "PUT", "/api/v1/admin/accounts/1/credential", `{"accessToken":"other-user-secret"}`, true)
	require.EqualValues(t, http.StatusConflict, w.Code, "credential endpoint accepted identity change: %d %s", w.Code, w.Body.String())
}
