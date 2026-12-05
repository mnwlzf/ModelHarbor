package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
	snap, err := platform.SyncSub2APIForSite(ctx, domain.Site{ID: site, BaseURL: upstream.URL, Platform: "sub2api"}, "management-secret")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Keys) != 1 {
		t.Fatalf("snapshot not collected: %+v", snap.Keys)
	}
	if err = store.SaveManagementSnapshot(ctx, account, snap, "management-secret"); err != nil {
		t.Fatal(err)
	}
	w := request(h, "GET", "/api/v1/admin/accounts/"+itoa(account)+"/tokens", "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("list=%d %s", w.Code, w.Body.String())
	}
	var items []domain.AccountToken
	if err = json.Unmarshal(w.Body.Bytes(), &items); err != nil || len(items) != 1 {
		t.Fatalf("decode=%v %s", err, w.Body.String())
	}
	got := items[0]
	if got.ID != token || got.UpstreamStatus != "active" || got.UpstreamExpiresAt != "2026-12-20T00:00:00Z" {
		t.Fatalf("upstream status/expiry not exposed: %+v", got)
	}
	if got.Quota == nil || *got.Quota != 5.0 || got.QuotaUsed == nil || *got.QuotaUsed != 1.2 {
		t.Fatalf("quota not exposed: %+v", got)
	}
	if got.UpstreamSyncedAt == "" {
		t.Fatalf("snapshot time missing, upstream facts cannot be aged: %+v", got)
	}
}
