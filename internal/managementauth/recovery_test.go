package managementauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func TestRotatingRefreshCommitFailureDoesNotReuseConsumedToken(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			calls.Add(1)
			w.Write([]byte(`{"code":0,"data":{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600,"token_type":"Bearer"}}`))
			return
		}
		w.Write([]byte(`{"code":0,"data":{"id":7,"username":"u","balance":1,"status":"active"}}`))
	}))
	defer up.Close()
	vault, _ := secure.New(make([]byte, 32))
	path := filepath.Join(t.TempDir(), "sessions.db")
	s, err := persistence.Open(path, vault)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	site, _ := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: up.URL, Enabled: true})
	uid := int64(7)
	account, err := s.CreateSessionAccount(ctx, site, "a", "old-access", "old-refresh", nil, &uid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`CREATE TRIGGER reject_rotated_credential BEFORE UPDATE OF credential ON accounts BEGIN SELECT RAISE(ABORT,'injected credential write failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err = New(s).Refresh(ctx, account); err == nil {
		t.Fatal("injected commit failure ignored")
	}
	s.DB.Close()
	s, err = persistence.Open(path, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	manager := New(s)
	state, err := s.AccountSession(ctx, account)
	if err != nil || !state.RefreshRecoveryRequired || state.Status != "reauth_required" {
		t.Fatal("lost durable uncertain-refresh intent", state, err)
	}
	if err = manager.Refresh(ctx, account); !errors.Is(err, ErrReauthRequired) || calls.Load() != 1 {
		t.Fatal("consumed refresh token was reused", err, calls.Load())
	}
	if err = manager.Do(ctx, account, func(_ domain.Site, access string) error {
		if access != "old-access" {
			t.Fatal("uncommitted access used")
		}
		return nil
	}); err != nil {
		t.Fatal("still-valid access blocked", err)
	}
	if err = manager.PatchSession(ctx, account, nil, nil, false); !errors.Is(err, persistence.ErrManagementChanged) {
		t.Fatal("empty patch cleared recovery guard", err)
	}
	next := "replacement-refresh"
	future := time.Now().Add(time.Hour).UnixMilli()
	if err = manager.PatchSession(ctx, account, &next, &future, false); err != nil {
		t.Fatal(err)
	}
	state, err = s.AccountSession(ctx, account)
	if err != nil || state.RefreshRecoveryRequired || state.Status != "ready" {
		t.Fatal("explicit verified recovery failed", state, err)
	}
}
