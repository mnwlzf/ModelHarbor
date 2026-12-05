package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestManagementSyncRoutesAndAtomicFailure(t *testing.T) {
	var fail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer management-secret" && r.Header.Get("Authorization") != "Bearer replacement-secret" {
			t.Error("wrong credential")
		}
		w.Header().Set("Content-Type", "application/json")
		if fail.Load() {
			w.WriteHeader(401)
			w.Write([]byte(`{"message":"management-secret"}`))
			return
		}
		var data any
		switch r.URL.Path {
		case "/api/v1/auth/me":
			data = map[string]any{"id": 7, "username": "test", "status": "active", "balance": 12.5, "concurrency": 4, "rpm_limit": 20}
		case "/api/v1/groups/available":
			data = []any{map[string]any{"id": 2, "name": "standard", "platform": "openai", "status": "active", "rate_multiplier": 0.5, "subscription_type": "standard"}}
		case "/api/v1/groups/rates":
			data = map[string]any{"2": 0.3}
		case "/api/v1/usage/dashboard/stats":
			data = map[string]any{"today_actual_cost": 1.2, "total_actual_cost": 5.2, "today_cost": 2.4, "total_cost": 10.4, "today_requests": 2, "total_requests": 10, "today_tokens": 100, "total_tokens": 500}
		case "/api/v1/keys":
			data = map[string]any{"items": []any{map[string]any{"id": 9, "user_id": 7, "name": "synced", "key": "sk-secret-upstream", "status": "active", "group_id": 2, "quota": 0, "quota_used": 3}}, "total": 1, "page": 1, "page_size": 100, "pages": 1}
		default:
			t.Error("unexpected path", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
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
	base := "/api/v1/admin/accounts/1"
	for _, sample := range []struct{ method, path string }{{"GET", base + "/management"}, {"PUT", base + "/management"}, {"POST", base + "/sync"}, {"PUT", base}} {
		if w := request(h, sample.method, sample.path, `{}`, false); w.Code != 401 {
			require.EqualValues(t, 401, w.Code, w.Code)
		}
	}
	if w := post(h, base+"/sync", ""); w.Code != 200 || strings.Contains(w.Body.String(), "sk-secret") || !strings.Contains(w.Body.String(), `"balance":12.5`) {
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
		require.False(t, strings.Contains(w.Body.String(), "sk-secret"), "%v %v", w.Code, w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), `"balance":12.5`), "%v %v", w.Code, w.Body.String())
	}
	if w := request(h, "GET", base+"/tokens", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":true`) {
		require.EqualValues(t, 200, w.Code, w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), `"enabled":true`), w.Body.String())
	}
	fail.Store(true)
	if w := post(h, base+"/sync", ""); w.Code != 502 || strings.Contains(w.Body.String(), "management-secret") {
		require.EqualValues(t, 502, w.Code, "%v %v", w.Code, w.Body.String())
		require.False(t, strings.Contains(w.Body.String(), "management-secret"), "%v %v", w.Code, w.Body.String())
	}
	if w := request(h, "GET", base+"/management", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"balance":12.5`) || !strings.Contains(w.Body.String(), `"lastError":"sync_failed"`) {
		require.EqualValues(t, 200, w.Code, w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), `"balance":12.5`), w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), `"lastError":"sync_failed"`), w.Body.String())
	}
	if w := request(h, "PUT", base+"/management", `{"autoSync":true,"intervalMinutes":1,"notes":""}`, true); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, w.Code)
	}
	if w := request(h, "PUT", base+"/management", `{"autoSync":true,"intervalMinutes":30,"notes":"local"}`, true); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	}
	// The upstream recovers; replacing the credential with one that verifies as
	// the same upstream user is a renewal, not a new identity.
	fail.Store(false)
	if w := request(h, "PUT", base, `{"name":"renamed","accessToken":"replacement-secret"}`, true); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	}
	// The replacement credential verifies as the same upstream user, so this is a
	// renewal: the snapshot (and the synced balance it carries) must survive.
	if w := request(h, "GET", base+"/management", "", true); strings.Contains(w.Body.String(), `"snapshot":null`) || !strings.Contains(w.Body.String(), `"balance":12.5`) {
		require.False(t, strings.Contains(w.Body.String(), `"snapshot":null`), "same-user renewal dropped the snapshot %v", w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), `"balance":12.5`), "same-user renewal dropped the snapshot %v", w.Body.String())
	}
}
