package modelpool

import (
	"context"
	"io"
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

func firstFixture(t *testing.T, handler http.HandlerFunc) (*Worker, int64) {
	t.Helper()
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "first.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "first", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "first", Enabled: true}, "management")
	if err != nil {
		t.Fatal(err)
	}
	group := int64(1)
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 1, Status: "active"}, Groups: []domain.ManagementGroup{{ID: 1, Status: "active", SubscriptionType: "standard"}}, Keys: []domain.ManagementKey{{ID: 1, Name: "first", Secret: "upstream", GroupID: &group, Status: "active"}}}
	if err = store.SaveManagementSnapshot(ctx, account, snap, "management"); err != nil {
		t.Fatal(err)
	}
	tokens, err := store.AccountTokens(ctx, account)
	if err != nil || len(tokens) != 1 {
		t.Fatal(tokens, err)
	}
	return New(store), tokens[0].ID
}

func TestFirstAndRegularWorkersShareOneNetworkProbe(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	worker, _ := firstFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"fast"}]}`)
			return
		}
		calls.Add(1)
		close(entered)
		<-release
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	})
	ctx := context.Background()
	now := time.Now()
	if err := worker.TickFirst(ctx, now); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.TickFirst(ctx, now.Add(2*time.Second)) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first probe did not start promptly")
	}
	if err := worker.Tick(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := worker.TickFirst(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := worker.TickFirst(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := worker.Tick(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate probe", calls.Load())
	}
	routes, err := worker.Store.Routes(ctx)
	if err != nil || len(routes) != 1 || len(routes[0].Channels) != 1 {
		t.Fatal(routes, err)
	}
}

func TestFirstWorkerCancellationStopsNetwork(t *testing.T) {
	entered := make(chan struct{})
	stopped := make(chan struct{})
	worker, _ := firstFixture(t, func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done(); close(stopped) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.TickFirst(ctx, time.Now()) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("catalog did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not stop")
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream did not cancel")
	}
}
