package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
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
			// pages must match max(1, ceil(total/page_size)) or the management
			// client rejects the page; with pages=0 the whole sync failed and these
			// tests were passing only because the handler still answers 200.
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}, "total": 0, "page": 1, "page_size": 100, "pages": 1}})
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

// The web button is disabled for a disabled site and for a platform without a
// management API, but the endpoint stayed callable: it answered 200 and wrote a
// last_error on every account instead of refusing the request.
func TestSiteSyncRefusesDisabledAndUnsupportedSites(t *testing.T) {
	upstream, inspected := syncUpstream(t)
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	require.EqualValues(t, http.StatusOK, request(h, http.MethodPatch, "/api/v1/admin/sites/1", `{"enabled":false}`, true).Code)
	w := post(h, "/api/v1/admin/sites/1/sync", "")
	require.EqualValues(t, http.StatusConflict, w.Code, "disabled site=%d %s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "sync_disabled"), "body=%s", w.Body.String())

	body, _ := json.Marshal(map[string]string{"name": "newapi", "platform": "new-api", "baseUrl": "https://newapi.example.test"})
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/sites", string(body)).Code)
	w = post(h, "/api/v1/admin/sites/2/sync", "")
	require.EqualValues(t, http.StatusBadRequest, w.Code, "new-api site=%d %s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "sync_unsupported"), "body=%s", w.Body.String())
	require.EqualValues(t, 0, atomic.LoadInt64(inspected), "a refused site still reached the upstream")
}

// The pair gate is process-wide: it used to keep one entry per account (and per test
// store) forever, so a long-lived process grew without bound and every closed test
// database stayed reachable. A released pair must leave nothing behind.
func TestSyncConfirmGateIsReleased(t *testing.T) {
	upstream, _ := syncUpstream(t)
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	syncConfirmGates.mu.Lock()
	before := len(syncConfirmGates.gates)
	syncConfirmGates.mu.Unlock()
	require.EqualValues(t, 0, before, "a previous run leaked %d gate entries", before)

	require.EqualValues(t, http.StatusOK, post(h, "/api/v1/admin/sites/1/sync", "").Code)
	syncConfirmGates.mu.Lock()
	after := len(syncConfirmGates.gates)
	syncConfirmGates.mu.Unlock()
	require.EqualValues(t, 0, after, "the pair gate kept %d entries after the run", after)
}

// The gate must still serialize two syncs of the same account, and a waiter that
// gives up (cancelled request) must not leave a reference behind.
func TestSyncConfirmGateSerializesAndReleases(t *testing.T) {
	v, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "gate.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()

	release, err := lockSyncConfirm(ctx, store, 7)
	require.NoError(t, err)
	waiting, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, e := lockSyncConfirm(waiting, store, 7)
		done <- e
	}()
	select {
	case e := <-done:
		t.Fatalf("two syncs of the same account ran concurrently (err=%v)", e)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	require.ErrorIs(t, <-done, context.Canceled, "a cancelled waiter did not give up")
	release()
	syncConfirmGates.mu.Lock()
	remaining := len(syncConfirmGates.gates)
	syncConfirmGates.mu.Unlock()
	require.EqualValues(t, 0, remaining, "the released gate was not removed from the map")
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

// billingUpstream simulates a Sub2API site with one token-billed key that carries a
// per-user discount and one subscription key. expiresAt, when set, becomes the
// upstream expiry of the token-billed key. inspected counts per-key metadata reads.
func billingUpstream(t *testing.T, inspected *int64, expiresAt string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/auth/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 7, "username": "user", "status": "active", "balance": 5}})
		case r.URL.Path == "/api/v1/groups/available":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{
				map[string]any{"id": 2, "name": "standard", "platform": "openai", "status": "active", "rate_multiplier": 1.0, "subscription_type": "standard"},
				map[string]any{"id": 3, "name": "plan", "platform": "openai", "status": "active", "rate_multiplier": 1.0, "subscription_type": "subscription"},
			}})
		case r.URL.Path == "/api/v1/groups/rates":
			// The token-billed key carries a per-user discount on its group.
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"2": 0.5}})
		case r.URL.Path == "/api/v1/usage/dashboard/stats":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0, "today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0}})
		case r.URL.Path == "/api/v1/keys":
			balance := map[string]any{"id": 11, "user_id": 7, "name": "balance", "key": "sk-balance", "status": "active", "group_id": 2, "quota": 0, "quota_used": 0}
			if expiresAt != "" {
				balance["expires_at"] = expiresAt
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{
				balance,
				map[string]any{"id": 12, "user_id": 7, "name": "plan", "key": "sk-subscription", "status": "active", "group_id": 3, "quota": 0, "quota_used": 0},
			}, "total": 2, "page": 1, "page_size": 100, "pages": 1}})
		case r.URL.Path == "/api/v1/keys/11":
			atomic.AddInt64(inspected, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 11, "key": "sk-balance", "group_id": 2, "group": map[string]any{"id": 2, "subscription_type": "standard", "rate_multiplier": 1.0}}})
		case r.URL.Path == "/v1/sub2api/billing":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "group_rate_multiplier": 1.0, "effective_rate_multiplier": 0.5})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// Only a balance key with an effective rate is a token-billing confirmation. A
// subscription key has no per-token price and a key without an upstream id cannot
// be verified at all; both used to disappear from the report (or, for the
// subscription key, be counted as confirmed).
func TestSiteSyncCountsOnlyTokenBilledConfirmations(t *testing.T) {
	var inspected int64
	upstream := billingUpstream(t, &inspected, "")
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	for _, name := range []string{"balance", "subscription", "orphan"} {
		require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", fmt.Sprintf(`{"name":%q,"apiKey":"sk-%s"}`, name, name)).Code)
	}

	w := post(h, "/api/v1/admin/sites/1/sync", "")
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	var body struct {
		Results []struct {
			BillingConfirmed int `json:"billingConfirmed"`
			BillingFailed    int `json:"billingFailed"`
		} `json:"results"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.EqualValues(t, 1, len(body.Results), "%s", w.Body.String())
	require.EqualValues(t, 1, body.Results[0].BillingConfirmed, "only the balance key is a token-billed confirmation: %s", w.Body.String())
	require.EqualValues(t, 2, body.Results[0].BillingFailed, "the subscription and unverifiable keys were not reported: %s", w.Body.String())
	require.EqualValues(t, 1, atomic.LoadInt64(&inspected), "only the key that can be token-billed was inspected upstream")
}
