package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// syncUpstream answers the endpoints a manual sync touches and counts how often
// each key's metadata was inspected.
func syncUpstream(t *testing.T) (*httptest.Server, *int64) {
	t.Helper()
	var inspected int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/auth/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 7, "username": "user", "status": "active", "balance": 5}})
		case r.URL.Path == "/api/v1/groups/available":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{map[string]any{"id": 2, "name": "standard", "platform": "openai", "status": "active", "rate_multiplier": 0.5, "subscription_type": "standard"}}})
		case r.URL.Path == "/api/v1/groups/rates":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"2": 0.3}})
		case r.URL.Path == "/api/v1/usage/dashboard/stats":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0, "today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0}})
		case r.URL.Path == "/api/v1/keys":
			// No upstream keys: the sync then has exactly the two local keys under
			// test, so the inspection counter isolates what the sync did with them.
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}, "total": 0, "page": 1, "page_size": 100, "pages": 0}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/keys/"):
			atomic.AddInt64(&inspected, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 9, "key": "sk-upstream-secret", "group_id": 2, "group": map[string]any{"id": 2, "subscription_type": "standard", "rate_multiplier": 0.5}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, &inspected
}

func createSyncedSite(t *testing.T, h http.Handler, baseURL string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": baseURL})
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/sites", string(body)).Code)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/sites/1/accounts", `{"name":"account","accessToken":"management-secret"}`).Code)
}

// A site id that does not exist must be a 404. It used to answer 200 with
// "0 accounts synced", which reads as success.
func TestSiteSyncRejectsUnknownSite(t *testing.T) {
	upstream, _ := syncUpstream(t)
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	w := post(h, "/api/v1/admin/sites/99999/sync", "")
	require.EqualValues(t, http.StatusNotFound, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "site_not_found"), "body=%s", w.Body.String())
}

// A key the operator pinned by hand must keep its settings, and a locally disabled
// key must not be inspected upstream at all.
func TestSiteSyncKeepsManualBillingAndSkipsDisabledKeys(t *testing.T) {
	upstream, inspected := syncUpstream(t)
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"manual","apiKey":"sk-manual","isDefault":true}`).Code)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"disabled","apiKey":"sk-disabled"}`).Code)

	manual := fmt.Sprintf(`{"billingMode":"balance","billingSource":"manual","effectiveRate":1.5,"validUntil":%q,"maxAccountInflight":7,"maxKeyInflight":3}`, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))
	require.EqualValues(t, http.StatusOK, request(h, http.MethodPut, "/api/v1/admin/tokens/1/gateway", manual, true).Code)
	require.EqualValues(t, http.StatusOK, request(h, http.MethodPatch, "/api/v1/admin/tokens/2", `{"enabled":false}`, true).Code)

	w := post(h, "/api/v1/admin/sites/1/sync", "")
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())

	var settings struct {
		BillingSource      string   `json:"billingSource"`
		EffectiveRate      *float64 `json:"effectiveRate"`
		MaxAccountInflight int      `json:"maxAccountInflight"`
		MaxKeyInflight     int      `json:"maxKeyInflight"`
	}
	require.EqualValues(t, http.StatusOK, request(h, http.MethodGet, "/api/v1/admin/tokens/1/gateway", "", true).Code)
	require.NoError(t, json.Unmarshal(request(h, http.MethodGet, "/api/v1/admin/tokens/1/gateway", "", true).Body.Bytes(), &settings))
	require.Equal(t, "manual", settings.BillingSource, "manual billing was overwritten by the sync")
	require.NotNil(t, settings.EffectiveRate)
	require.EqualValues(t, 1.5, *settings.EffectiveRate)
	require.EqualValues(t, 7, settings.MaxAccountInflight)
	require.EqualValues(t, 3, settings.MaxKeyInflight)

	// The disabled key is the only reason the inspection counter would move twice.
	require.EqualValues(t, 0, atomic.LoadInt64(inspected), "a disabled or manual key was inspected upstream")
}
