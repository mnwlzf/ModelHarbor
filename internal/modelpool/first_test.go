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

	"github.com/stretchr/testify/require"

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
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "first", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "first", Enabled: true}, "management")
	require.NoError(t, err)
	group := int64(1)
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 1, Status: "active"}, Groups: []domain.ManagementGroup{{ID: 1, Status: "active", SubscriptionType: "standard"}}, Keys: []domain.ManagementKey{{ID: 1, Name: "first", Secret: "upstream", GroupID: &group, Status: "active"}}}
	err = store.SaveManagementSnapshot(ctx, account, snap, "management")
	require.NoError(t, err)
	tokens, err := store.AccountTokens(ctx, account)
	require.NoError(t, err, "%v %v", tokens, err)
	require.EqualValues(t, 1, len(tokens), "%v %v", tokens, err)
	id := tokens[0].ID
	// 默认配置不设任何上限（0 = 不限），首检车道与常规维护各发各的；这个用例要测的是
	// 显式写了频率之后，两条车道共用同一个站点闸门、只发一次网络探测。
	cfg, err := store.PoolConfig(ctx, id)
	require.NoError(t, err)
	cfg.ProbeRatePerMinute = 2
	require.NoError(t, store.SetPoolConfig(ctx, id, cfg))
	return New(store), id
}

func TestFirstAndRegularWorkersShareOneNetworkProbe(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	worker, _ := firstFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":[{"id":"fast"}]}`)
			return
		}
		calls.Add(1)
		close(entered)
		<-release
		raw, _ := io.ReadAll(r.Body)
		answer, challenge := challengeExpectedAnswer(raw)
		if challenge {
			writeChallengeStream(w, "chat", answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	})
	ctx := context.Background()
	now := time.Now()
	require.NoError(t, worker.TickFirst(ctx, now))
	done := make(chan error, 1)
	go func() { done <- worker.TickFirst(ctx, now.Add(2*time.Second)) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "first probe did not start promptly")
	}
	require.NoError(t, worker.Tick(ctx, now.Add(2*time.Second)))
	require.NoError(t, worker.TickFirst(ctx, now.Add(2*time.Second)))
	close(release)
	require.NoError(t, <-done)
	require.NoError(t, worker.TickFirst(ctx, now.Add(3*time.Second)))
	require.NoError(t, worker.Tick(ctx, now.Add(3*time.Second)))
	require.EqualValues(t, 1, calls.Load(), "duplicate probe %v", calls.Load())
	routes, err := worker.Store.Routes(ctx)
	require.NoError(t, err, "%v %v", routes, err)
	require.EqualValues(t, 1, len(routes), "%v %v", routes, err)
	require.EqualValues(t, 1, len(routes[0].Channels), "%v %v", routes, err)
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
		require.FailNow(t, "catalog did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "worker did not stop")
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		require.FailNow(t, "upstream did not cancel")
	}
}
