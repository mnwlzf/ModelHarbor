package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
)

// managementShell answers the handful of endpoints a management snapshot needs,
// with one key that has a real quota and expiry.
func managementShell(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/me":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 5, "username": "u", "status": "active", "balance": 10}})
		case "/api/v1/groups/available":
			writeJSON(w, map[string]any{"code": 0, "data": []any{map[string]any{"id": 2, "name": "g", "platform": "openai", "status": "active", "subscription_type": "standard", "rate_multiplier": 1}}})
		case "/api/v1/groups/rates":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{}})
		case "/api/v1/usage/dashboard/stats":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{"today_actual_cost": 0, "total_actual_cost": 0, "today_cost": 0, "total_cost": 0, "today_requests": 0, "total_requests": 0, "today_tokens": 0, "total_tokens": 0}})
		case "/api/v1/keys":
			writeJSON(w, map[string]any{"code": 0, "data": map[string]any{
				"items": []any{map[string]any{"id": 77, "user_id": 5, "name": "local-key", "key": "sk-local-secret", "status": "active", "group_id": 2, "quota": 5.0, "quota_used": 1.2, "expires_at": "2026-12-20T00:00:00Z"}},
				"total": 1, "page": 1, "page_size": 100, "pages": 1,
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// The key list is where an operator decides whether a key can serve. Local
// state alone cannot tell an exhausted or expired upstream key from a healthy
// one, so the upstream facts recorded by the last management snapshot are
// exposed alongside the local switch.
func TestAccountTokensExposeUpstreamKeyFacts(t *testing.T) {
	upstream := httptest.NewServer(managementShell(t))
	defer upstream.Close()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "local-key", "sk-local-secret", false)
	require.NoError(t, err)
	snap, err := platform.SyncSub2APIForSite(ctx, domain.Site{ID: site, BaseURL: upstream.URL, Platform: "sub2api"}, "management-secret")
	require.NoError(t, err)
	require.EqualValues(t, 1, len(snap.Keys), "snapshot not collected: %+v", snap.Keys)
	err = store.SaveManagementSnapshot(ctx, account, snap, "management-secret")
	require.NoError(t, err)
	w := request(h, "GET", "/api/v1/admin/accounts/"+itoa(account)+"/tokens", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "list=%d %s", w.Code, w.Body.String())
	var items []domain.AccountToken
	err = json.Unmarshal(w.Body.Bytes(), &items)
	require.NoError(t, err, "decode=%v %s", err, w.Body.String())
	require.EqualValues(t, 1, len(items), "decode=%v %s", err, w.Body.String())
	got := items[0]
	require.EqualValues(t, token, got.ID, "upstream status/expiry not exposed: %+v", got)
	require.EqualValues(t, "active", got.UpstreamStatus, "upstream status/expiry not exposed: %+v", got)
	require.EqualValues(t, "2026-12-20T00:00:00Z", got.UpstreamExpiresAt, "upstream status/expiry not exposed: %+v", got)
	require.NotNil(t, got.Quota, "quota not exposed: %+v", got)
	require.EqualValues(t, 5.0, *got.Quota, "quota not exposed: %+v", got)
	require.NotNil(t, got.QuotaUsed, "quota not exposed: %+v", got)
	require.EqualValues(t, 1.2, *got.QuotaUsed, "quota not exposed: %+v", got)
	require.NotEqualValues(t, "", got.UpstreamSyncedAt, "snapshot time missing, upstream facts cannot be aged: %+v", got)
}
