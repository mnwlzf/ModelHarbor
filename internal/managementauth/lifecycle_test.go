package managementauth

import (
	"context"
	"errors"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestLifecycleFallbackBackoffAndSuccess(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	var refreshes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			refreshes.Add(1)
			if fail.Load() {
				w.WriteHeader(503)
				return
			}
			w.Write([]byte(`{"code":0,"data":{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600,"token_type":"Bearer"}}`))
			return
		}
		w.Write([]byte(`{"code":0,"data":{"id":7,"username":"u","balance":1,"status":"active"}}`))
	}))
	defer srv.Close()
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "test.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	ctx := context.Background()
	site, _ := store.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: srv.URL, Enabled: true})
	uid := int64(7)
	id, err := store.CreateSessionAccount(ctx, site, "a", "access", "refresh", nil, &uid)
	if err != nil {
		t.Fatal(err)
	}
	m := New(store)
	call := func(domain.Site, string) error { return nil }
	if err = m.Do(ctx, id, call); err != nil {
		t.Fatal("preventive refresh blocked usable access", err)
	}
	state, _ := store.AccountSession(ctx, id)
	if state.RefreshFailCount != 1 || state.Status != "refresh_backoff" || state.AccessState != "usable" || refreshes.Load() != 1 {
		t.Fatal(state, refreshes.Load())
	}
	if err = m.Do(ctx, id, call); err != nil || refreshes.Load() != 1 {
		t.Fatal("backoff not respected", err)
	}
	if err = m.Refresh(ctx, id); !errors.Is(err, ErrRefreshBackoff) {
		t.Fatal(err)
	}
	fail.Store(false)
	past := time.Now().Add(-time.Second).UnixMilli()
	state.RefreshRetryAt = &past
	if err = store.SaveSessionLifecycleCAS(ctx, id, "access", "refresh", state.SessionLifecycle); err != nil {
		t.Fatal(err)
	}
	if err = m.Refresh(ctx, id); err != nil {
		t.Fatal(err)
	}
	state, _ = store.AccountSession(ctx, id)
	if state.RefreshFailCount != 0 || state.RefreshRetryAt != nil || state.LastRefreshError != "" || state.LastRefreshAt == "" || state.Status != "ready" {
		t.Fatal(state)
	}
	// No refresh token must never be synthesized and 401 requires reauthentication.
	uid2 := int64(8)
	id2, _ := store.CreateSessionAccount(ctx, site, "b", "another-access", "", nil, &uid2)
	before := refreshes.Load()
	err = m.Do(ctx, id2, func(domain.Site, string) error { return platform.ErrManagementUnauthorized })
	if !errors.Is(err, ErrReauthRequired) || refreshes.Load() != before {
		t.Fatal(err, refreshes.Load())
	}
	state, _ = store.AccountSession(ctx, id2)
	if state.Status != "reauth_required" || state.HasRefreshToken {
		t.Fatal(state)
	}
}
