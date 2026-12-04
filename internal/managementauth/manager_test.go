package managementauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedManagerSingleRefreshAndBudgetDeferred(t *testing.T) {
	var refreshes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/refresh":
			refreshes.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"access_token": "new-access", "refresh_token": "new-refresh", "expires_in": 3600, "token_type": "Bearer"}})
		case "/api/v1/auth/me":
			json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 7, "username": "user", "balance": 1, "status": "active"}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "test.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	ctx := context.Background()
	siteID, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: srv.URL, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	uid := int64(7)
	accountID, err := store.CreateSessionAccount(ctx, siteID, "account", "old-access", "old-refresh", nil, &uid)
	if err != nil {
		t.Fatal(err)
	}
	manager := New(store)
	var diagnosticLogs bytes.Buffer
	manager.Logger = slog.New(slog.NewJSONHandler(&diagnosticLogs, nil))
	var calls atomic.Int32
	call := func(_ domain.Site, access string) error {
		calls.Add(1)
		if access == "old-access" {
			return platform.ErrManagementUnauthorized
		}
		if access != "new-access" {
			t.Error("wrong access")
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			selected := manager
			if index == 1 {
				selected = New(store)
				selected.Logger = manager.Logger
			}
			errs <- selected.Do(ctx, accountID, call)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if refreshes.Load() != 1 || calls.Load() != 2 {
		t.Fatal("refresh not shared", refreshes.Load(), calls.Load())
	}
	if !strings.Contains(diagnosticLogs.String(), "management.refresh_started") || !strings.Contains(diagnosticLogs.String(), "management.refresh_finished") {
		t.Fatal("missing session lifecycle diagnostics", diagnosticLogs.String())
	}
	for _, secret := range []string{"old-access", "old-refresh", "new-access", "new-refresh", srv.URL} {
		if strings.Contains(diagnosticLogs.String(), secret) {
			t.Fatal("management secret logged", secret)
		}
	}
	// A separate fresh account proves DoOnce does not consume a second read slot.
	uid2 := int64(8)
	future := time.Now().Add(time.Hour).UnixMilli()
	second, err := store.CreateSessionAccount(ctx, siteID, "second", "second-access", "second-refresh", &future, &uid2)
	if err != nil {
		t.Fatal(err)
	}
	// The mock identity is 7: refresh must reject identity drift, not overwrite.
	n := 0
	err = manager.DoOnce(ctx, second, func(domain.Site, string) error { n++; return platform.ErrManagementUnauthorized })
	if !errors.Is(err, ErrReauthRequired) || n != 1 {
		t.Fatal("identity mismatch accepted", err, n)
	}
	deadline, cancel := context.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	unlock, _ := manager.lock(ctx, accountID)
	defer unlock()
	if err = manager.Do(deadline, accountID, call); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("lock ignored cancellation", err)
	}
}
