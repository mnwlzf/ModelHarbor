package billing

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBillingProxyHeadersAnd401RefreshDefersBudgetedRead(t *testing.T) {
	var usageCalls, refreshCalls int
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Site") != "required" {
			t.Error("site headers not applied")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/usage":
			usageCalls++
			if r.Header.Get("Authorization") == "Bearer management-secret" {
				w.WriteHeader(401)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{record(1, "client:target-id")}, "total": 1, "page": 1, "page_size": 200}})
		case "/api/v1/auth/refresh":
			refreshCalls++
			w.Write([]byte(`{"code":0,"data":{"access_token":"fresh-access","refresh_token":"fresh-refresh","expires_in":3600,"token_type":"Bearer"}}`))
		case "/api/v1/auth/me":
			w.Write([]byte(`{"code":0,"data":{"id":7,"username":"user","balance":1,"status":"active"}}`))
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer proxy.Close()
	store, worker, account, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("bypassed site proxy"); w.WriteHeader(500) })
	ctx := context.Background()
	sites, _ := store.Sites(ctx)
	if err := store.UpdateSiteConfiguration(ctx, sites[0].ID, sites[0].Name, sites[0].BaseURL, domain.SiteOptions{GlobalWeight: 1, ProxyURL: proxy.URL, CustomHeaders: []domain.CustomHeader{{Key: "X-Site", Value: "required"}}}); err != nil {
		t.Fatal(err)
	}
	refreshCipher, err := store.Vault.Seal("old-refresh", "account-refresh:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.DB.Exec("INSERT INTO account_sessions(account_id,refresh,upstream_user_id,expires_at) VALUES(?,?,7,?)", account, refreshCipher, time.Now().Add(time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err = worker.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err = worker.Tick(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if usageCalls != 1 || refreshCalls != 1 {
		t.Fatal("unbudgeted immediate reread or missing refresh", usageCalls, refreshCalls)
	}
	var paused int
	if err = store.DB.QueryRow("SELECT COALESCE(MAX(paused),0) FROM billing_gates").Scan(&paused); err != nil || paused != 0 {
		t.Fatal("refresh permanently paused billing", paused, err)
	}
	if err = worker.Tick(ctx, now.Add(8*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if usageCalls != 2 || refreshCalls != 1 {
		t.Fatal(usageCalls, refreshCalls)
	}
}
