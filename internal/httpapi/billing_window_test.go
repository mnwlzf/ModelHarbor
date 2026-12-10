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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// The confirmation window must never outlive the upstream key itself. A manually
// synced account would otherwise trust the inspection for 30 days after the key
// already stopped working.
func TestBillingInspectionCapsWindowAtKeyExpiry(t *testing.T) {
	var inspected int64
	expires := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	upstream := billingUpstream(t, &inspected, expires.Format(time.RFC3339))
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"balance","apiKey":"sk-balance","isDefault":true}`).Code)
	// Import and bind the key first; the account has no background sync, so its
	// policy window alone would be the 30-day manual one.
	require.EqualValues(t, http.StatusOK, post(h, "/api/v1/admin/sites/1/sync", "").Code)

	w := post(h, "/api/v1/admin/tokens/1/inspect-billing", `{"upstreamId":11}`)
	require.EqualValues(t, http.StatusOK, w.Code, "inspect=%d %s", w.Code, w.Body.String())
	var settings domain.TokenGatewaySettings
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &settings))
	until, err := time.Parse(time.RFC3339, settings.ValidUntil)
	require.NoError(t, err)
	require.False(t, until.After(expires.Add(time.Second)), "the window outlived the upstream key: %s > %s", settings.ValidUntil, expires.Format(time.RFC3339))
	require.True(t, until.After(time.Now().Add(time.Hour)), "the window collapsed instead of following the key expiry: %s", settings.ValidUntil)
}

// An account whose policy cannot be read must fall back to the conservative hour.
// persistence.BillingConfirmWindow reports the 30-day manual window on a read
// failure, which would pin a key as "confirmed" for a month.
func TestBillingWindowForFailsSafeOnUnreadablePolicy(t *testing.T) {
	v, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "window.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	srv := &Server{Store: store}
	window, expires := srv.billingWindowFor(context.Background(), 999, 1, 0)
	require.Equal(t, time.Hour, window, "an unreadable policy produced a long trust window")
	require.True(t, expires.IsZero())
}

// The window follows the account policy, and the key expiry is read from the
// management snapshot rather than guessed.
func TestBillingWindowForUsesPolicyAndKeyExpiry(t *testing.T) {
	v, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "window.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "k", "sk-window", true)
	require.NoError(t, err)
	groupID := int64(2)
	expires := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	snapshot := domain.ManagementSnapshot{
		Source:  "sub2api-management",
		Profile: domain.ManagementProfile{ID: 7, Status: "active"},
		Groups:  []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard"}},
		Keys:    []domain.ManagementKey{{ID: 11, Name: "k", Secret: "sk-window", GroupID: &groupID, Status: "active", ExpiresAt: expires.Format(time.RFC3339)}},
	}
	require.NoError(t, store.SaveManagementSnapshot(ctx, account, snapshot, "management"))

	srv := &Server{Store: store}
	window, at := srv.billingWindowFor(ctx, account, token, 0)
	require.Equal(t, 30*24*time.Hour, window, "a manually synced account lost its long window")
	require.True(t, at.Equal(expires), "key expiry not read from the snapshot: %v != %v", at, expires)

	// The exported policy helper is the single source of truth, including its clamp.
	require.Equal(t, time.Hour, persistence.BillingWindowFor(30))
	require.Equal(t, 4*time.Hour, persistence.BillingWindowFor(120))
	// 自动同步始终开启：不存在 30 天的人工窗口，间隔 30 分钟就是 1 小时。
	require.Equal(t, time.Hour, persistence.BillingWindowFor(30))
	require.Equal(t, time.Hour, persistence.BillingWindowFor(-1))
}

// An expiry the snapshot reports but cannot be read is not "no expiry": dropping it
// removed the only cap on the confirmation and trusted the key for the whole manual
// month, so it collapses to the conservative hour instead.
func TestBillingWindowForFailsClosedOnUnreadableExpiry(t *testing.T) {
	v, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	store, err := persistence.Open(filepath.Join(t.TempDir(), "window.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "k", "sk-window", true)
	require.NoError(t, err)
	groupID := int64(2)
	require.NoError(t, store.SaveManagementSnapshot(ctx, account, domain.ManagementSnapshot{
		Source:  "sub2api-management",
		Profile: domain.ManagementProfile{ID: 7, Status: "active"},
		Groups:  []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard"}},
		Keys:    []domain.ManagementKey{{ID: 11, Name: "k", Secret: "sk-window", GroupID: &groupID, Status: "active", ExpiresAt: "not-a-timestamp"}},
	}, "management"))

	srv := &Server{Store: store}
	window, at := srv.billingWindowFor(ctx, account, token, 0)
	require.Equal(t, time.Hour, window, "an unreadable expiry fail-opened the window")
	require.True(t, at.IsZero())
}

// A management sync that commits while an inspection is in flight must win. The
// inspection used to take LockAccount only after its upstream call returned and then
// write whatever window it had computed, overwriting evidence the newer snapshot had
// just produced. The write is now refused with a retryable 409 instead.
func TestBillingInspectionRefusesEvidenceFromAnOlderSnapshot(t *testing.T) {
	var inspected int64
	h, store := handler(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 7, "username": "user", "status": "active", "balance": 5}})
		case "/api/v1/groups/available":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{map[string]any{"id": 2, "name": "standard", "platform": "openai", "status": "active", "rate_multiplier": 1.0, "subscription_type": "standard"}}})
		case "/api/v1/groups/rates":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"2": 1.0}})
		case "/api/v1/usage/dashboard/stats":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0, "today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0}})
		case "/api/v1/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{
				map[string]any{"id": 11, "user_id": 7, "name": "balance", "key": "sk-balance", "status": "active", "group_id": 2, "quota": 0, "quota_used": 0},
			}, "total": 1, "page": 1, "page_size": 100, "pages": 1}})
		case "/api/v1/keys/11":
			// Stand-in for a concurrent management sync: the snapshot the inspection
			// derived its window from is replaced while the upstream call is in flight.
			// The value is unique per call so a repeated call cannot look unchanged.
			n := atomic.AddInt64(&inspected, 1)
			if _, e := store.DB.Exec(`UPDATE account_management SET snapshot=? WHERE account_id=1`, fmt.Sprintf(`{"syncedAt":"2026-01-01T00:00:%02dZ","profile":{"id":7}}`, n)); e != nil {
				t.Logf("snapshot update failed: %v", e)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 11, "key": "sk-balance", "group_id": 2, "group": map[string]any{"id": 2, "subscription_type": "standard", "rate_multiplier": 1.0}}})
		case "/v1/sub2api/billing":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "group_rate_multiplier": 1.0, "effective_rate_multiplier": 1.0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	createSyncedSite(t, h, upstream.URL)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"balance","apiKey":"sk-balance"}`).Code)
	// The sync itself must not confirm billing: this test counts the one inspection
	// it issues below.
	require.EqualValues(t, http.StatusOK, post(h, "/api/v1/admin/sites/1/sync?billing=false", "").Code)

	w := post(h, "/api/v1/admin/tokens/1/inspect-billing", `{"upstreamId":11}`)
	require.EqualValues(t, http.StatusConflict, w.Code, "stale inspection=%d %s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "billing_inspection_stale"), "body=%s", w.Body.String())

	// Nothing was written: the import-derived settings are untouched.
	gateway := request(h, http.MethodGet, "/api/v1/admin/tokens/1/gateway", "", true)
	require.EqualValues(t, http.StatusOK, gateway.Code, "%s", gateway.Body.String())
	var stored domain.TokenGatewaySettings
	require.NoError(t, json.Unmarshal(gateway.Body.Bytes(), &stored))
	require.Equal(t, "sub2api_management_import", stored.BillingSource, "the refused write still changed the settings: %+v", stored)
	require.Nil(t, stored.EffectiveRate, "the refused write still stored a price: %+v", stored)
	require.EqualValues(t, 1, atomic.LoadInt64(&inspected))
}

// The site-wide sync must not inspect a key that has no upstream identity: there is
// nothing to verify, and spending management quota on it cannot confirm anything.
func TestSiteSyncSkipsKeysWithoutUpstreamIdentity(t *testing.T) {
	upstream, inspected := syncUpstream(t)
	h := testHandler(t)
	createSyncedSite(t, h, upstream.URL)
	// The upstream reports no keys, so this local key can never be bound to one.
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"orphan","apiKey":"sk-orphan"}`).Code)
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
	require.EqualValues(t, 0, body.Results[0].BillingConfirmed, "%s", w.Body.String())
	require.EqualValues(t, 1, body.Results[0].BillingFailed, "%s", w.Body.String())
	require.EqualValues(t, 0, atomic.LoadInt64(inspected), "a key without an upstream id was inspected")
}

// billingInspectionUpstream answers the endpoints one billing inspection touches.
// deleteOnInspect, when non-nil, removes the local key while the upstream metadata
// call is in flight, which is what a concurrent "delete key" looks like from here.
func billingInspectionUpstream(t *testing.T, refreshes *int64, deleteOnInspect func()) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/refresh":
			if refreshes != nil {
				atomic.AddInt64(refreshes, 1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"access_token": "fresh-access", "refresh_token": "fresh-refresh", "expires_in": 3600, "token_type": "Bearer"}})
		case "/api/v1/auth/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 7, "username": "user", "status": "active", "balance": 5}})
		case "/api/v1/groups/available":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{map[string]any{"id": 2, "name": "standard", "platform": "openai", "status": "active", "rate_multiplier": 1.0, "subscription_type": "standard"}}})
		case "/api/v1/groups/rates":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"2": 1.0}})
		case "/api/v1/usage/dashboard/stats":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0, "today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0}})
		case "/api/v1/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{
				map[string]any{"id": 11, "user_id": 7, "name": "balance", "key": "sk-balance", "status": "active", "group_id": 2, "quota": 0, "quota_used": 0},
			}, "total": 1, "page": 1, "page_size": 100, "pages": 1}})
		case "/api/v1/keys/11":
			if deleteOnInspect != nil {
				deleteOnInspect()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 11, "key": "sk-balance", "group_id": 2, "group": map[string]any{"id": 2, "subscription_type": "standard", "rate_multiplier": 1.0}}})
		case "/v1/sub2api/billing":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "group_rate_multiplier": 1.0, "effective_rate_multiplier": 0.5})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// A preventive (or 401) refresh rotates the management credential inside Auth.Do. The
// inspection guard used to be read before that call, so it carried the ciphertext the
// refresh had just replaced and every inspection of a refreshable account was refused
// as 409 billing_inspection_stale — the site-wide sync then counted healthy keys as
// billingFailed. Reading the guard inside the callback keeps the guard on the
// credential the inspection actually used, while a snapshot that really moved in
// between is still rejected (see TestBillingInspectionRefusesEvidenceFromAnOlderSnapshot).
func TestBillingInspectionSurvivesCredentialRotation(t *testing.T) {
	var refreshes int64
	upstream := billingInspectionUpstream(t, &refreshes, nil)
	h, store := handler(t)
	createSyncedSite(t, h, upstream.URL)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"balance","apiKey":"sk-balance"}`).Code)
	require.EqualValues(t, http.StatusOK, post(h, "/api/v1/admin/sites/1/sync?billing=false", "").Code)

	// A session that is due for renewal: the next management call refreshes it and
	// replaces accounts.credential before the inspection callback runs.
	refreshCipher, err := store.Vault.Seal("old-refresh", "account-refresh:1")
	require.NoError(t, err)
	_, err = store.DB.Exec(`UPDATE account_sessions SET refresh=?,expires_at=? WHERE account_id=1`, refreshCipher, time.Now().Add(-time.Minute).UnixMilli())
	require.NoError(t, err)
	var before string
	require.NoError(t, store.DB.QueryRow(`SELECT credential FROM accounts WHERE id=1`).Scan(&before))

	w := post(h, "/api/v1/admin/tokens/1/inspect-billing", `{"upstreamId":11}`)
	require.EqualValues(t, http.StatusOK, w.Code, "inspection after a credential rotation=%d %s", w.Code, w.Body.String())
	require.EqualValues(t, 1, atomic.LoadInt64(&refreshes), "the test did not exercise a credential rotation")
	var after string
	require.NoError(t, store.DB.QueryRow(`SELECT credential FROM accounts WHERE id=1`).Scan(&after))
	require.NotEqual(t, before, after, "the management credential was not rotated")

	var settings domain.TokenGatewaySettings
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &settings))
	require.Equal(t, "balance", settings.BillingMode, "%+v", settings)
	require.NotNil(t, settings.EffectiveRate, "the confirmed price was dropped: %+v", settings)
}

// Deleting the key while its inspection is in flight used to answer 502 with the raw
// SQLite foreign-key violation. The write target is simply gone, which is a 404 the
// operator can act on.
func TestBillingInspectionReportsDeletedKey(t *testing.T) {
	h, store := handler(t)
	var deleteOnce sync.Once
	upstream := billingInspectionUpstream(t, nil, func() {
		deleteOnce.Do(func() { _, _ = store.DB.Exec(`DELETE FROM account_tokens WHERE id=1`) })
	})
	createSyncedSite(t, h, upstream.URL)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"balance","apiKey":"sk-balance"}`).Code)
	require.EqualValues(t, http.StatusOK, post(h, "/api/v1/admin/sites/1/sync?billing=false", "").Code)

	w := post(h, "/api/v1/admin/tokens/1/inspect-billing", `{"upstreamId":11}`)
	require.EqualValues(t, http.StatusNotFound, w.Code, "deleted key inspection=%d %s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "key_not_found"), "body=%s", w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "FOREIGN KEY"), "raw constraint leaked: %s", w.Body.String())
}
