package modelpool

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

// 首探独立队列与按模型流量延迟的回归测试（FR-POOL-038/039；DEC-014）。
// 这里自带最小 harness，避免与 worker_test.go 的夹具互相影响。

type firstTestAdapter struct {
	client *http.Client
	calls  atomic.Int64
	mu     sync.Mutex
	paths  []string
}

func (a *firstTestAdapter) ListModels(context.Context, domain.Site, string) ([]string, error) {
	return nil, errors.New("list models is not used by first probe tests")
}

func (a *firstTestAdapter) Forward(ctx context.Context, site domain.Site, credential string, req platform.Request) (*http.Response, error) {
	a.calls.Add(1)
	a.mu.Lock()
	a.paths = append(a.paths, req.Path)
	a.mu.Unlock()
	target, err := platform.JoinURL(site.BaseURL, req.Path)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, target, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	for name, values := range req.Header {
		for _, v := range values {
			httpReq.Header.Add(name, v)
		}
	}
	httpReq.Header.Set("Authorization", "Bearer "+credential)
	return a.client.Do(httpReq)
}

func (a *firstTestAdapter) callCount() int { return int(a.calls.Load()) }

type firstHarness struct {
	store   *persistence.Store
	clock   *bizclock.Clock
	adapter *firstTestAdapter
	worker  *Worker
	first   *FirstWorker
	site    domain.Site
	account domain.Account
	token   domain.UpstreamToken
}

func newFirstHarness(t *testing.T, baseURL string) *firstHarness {
	t.Helper()
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "harbor.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	vault, err := secure.Open(filepath.Join(dir, "vault"))
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	clock := bizclock.New(time.UTC)
	ctx := context.Background()

	site, err := store.CreateSite(ctx, domain.Site{
		Name: "first-site", Platform: domain.PlatformSub2API, BaseURL: baseURL, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	accountCipher, err := vault.Encrypt("account-secret")
	if err != nil {
		t.Fatalf("encrypt account: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "first-account", Credential: accountCipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	tokenCipher, err := vault.Encrypt("sk-first-token")
	if err != nil {
		t.Fatalf("encrypt token: %v", err)
	}
	token, err := store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "first-key", Credential: tokenCipher, Enabled: true, IsDefault: true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if err := store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance}); err != nil {
		t.Fatalf("put token settings: %v", err)
	}
	cfg := domain.DefaultModelPoolConfig()
	cfg.Protocols = []string{domain.ProtocolChat}
	if _, err := store.PutPoolState(ctx, token.ID, cfg, nil, 0); err != nil {
		t.Fatalf("put pool state: %v", err)
	}

	adapter := &firstTestAdapter{client: &http.Client{}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &firstHarness{
		store: store, clock: clock, adapter: adapter,
		worker: New(store, vault, clock, adapter, logger, Options{}),
		first:  NewFirst(store, vault, clock, adapter, logger),
		site:   site, account: account, token: token,
	}
}

func (h *firstHarness) setModels(t *testing.T, names ...string) {
	t.Helper()
	if _, err := h.store.ReplaceTokenModels(context.Background(), h.token.ID, names); err != nil {
		t.Fatalf("replace token models: %v", err)
	}
}

func (h *firstHarness) setProbeSettings(t *testing.T, mutate func(*domain.ProbeSettings)) {
	t.Helper()
	settings := domain.DefaultProbeSettings()
	if mutate != nil {
		mutate(&settings)
	}
	if err := h.store.PutProbeSettings(context.Background(), settings); err != nil {
		t.Fatalf("put probe settings: %v", err)
	}
}

// maintain 跑一轮主动探测（只做补建/入队，不探测 pending）。
func (h *firstHarness) maintain(t *testing.T) {
	t.Helper()
	if err := h.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("worker run once: %v", err)
	}
}

func (h *firstHarness) runFirst(t *testing.T) {
	t.Helper()
	if err := h.first.RunOnce(context.Background()); err != nil {
		t.Fatalf("first run once: %v", err)
	}
}

func firstChatOK(string) (int, string) {
	return http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"42"}}]}`
}

func firstJSONServer(t *testing.T, handler func(path string) (int, string)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, body := handler(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

func firstDecisions(t *testing.T, h *firstHarness) []domain.ProbeDecision {
	t.Helper()
	out, err := h.store.ListProbeDecisions(context.Background(), h.clock.Now().Add(-time.Hour), 50)
	if err != nil {
		t.Fatalf("list decisions: %v", err)
	}
	return out
}

func TestFirstQueueProbesPendingAndGraduates(t *testing.T) {
	server := firstJSONServer(t, firstChatOK)
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "gpt-test")

	h.maintain(t)
	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("maintain must not probe pending rows, got %d calls", got)
	}
	probe, err := h.store.GetProbe(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe row missing: %v", err)
	}
	if probe.Status != domain.ProbePending || probe.Owner != domain.ProbeOwnerFirst {
		t.Fatalf("probe = %s/%s, want pending/first", probe.Status, probe.Owner)
	}
	items, err := h.store.ListFirstQueueByToken(context.Background(), h.token.ID)
	if err != nil || len(items) != 1 || items[0].Status != domain.FirstQueuePending {
		t.Fatalf("first queue = %+v err=%v, want one pending item", items, err)
	}

	h.runFirst(t)

	probe, err = h.store.GetProbe(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe row missing: %v", err)
	}
	if probe.Status != domain.ProbePassed {
		t.Fatalf("probe status = %q, want passed", probe.Status)
	}
	if probe.Owner != domain.ProbeOwnerActive {
		t.Fatalf("passed first probe must graduate to active, owner=%q", probe.Owner)
	}
	items, err = h.store.ListFirstQueueByToken(context.Background(), h.token.ID)
	if err != nil || len(items) != 1 || items[0].Status != domain.FirstQueueDone {
		t.Fatalf("first queue = %+v err=%v, want done", items, err)
	}
	events, err := h.store.ListProbeEvents(context.Background(), h.token.ID, 10)
	if err != nil || len(events) != 1 || events[0].Tier != TierFirst {
		t.Fatalf("probe events = %+v err=%v, want one event with tier first", events, err)
	}
	if _, err := h.store.GetRouteByName(context.Background(), "gpt-test"); err != nil {
		t.Fatalf("first probe pass must maintain route: %v", err)
	}
}

func TestFirstQueueOneItemPerRound(t *testing.T) {
	server := firstJSONServer(t, firstChatOK)
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "a-model", "b-model")

	h.maintain(t)
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("first queue must take one item per key per round, got %d calls", got)
	}
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 2 {
		t.Fatalf("second round should probe the remaining item, got %d calls", got)
	}
}

func TestFirstQueueBudgetIsIndependentFromActive(t *testing.T) {
	server := firstJSONServer(t, firstChatOK)
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "gpt-test")
	h.maintain(t)

	// 主动探测的同源预算已满：首探有自己的预算表，不受影响。
	if err := h.store.AddOriginRead(context.Background(), siteOriginKey(h.site.ID), kindProbe, h.clock.Now(), 10); err != nil {
		t.Fatalf("add origin read: %v", err)
	}
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("active budget must not block the first queue, got %d calls", got)
	}

	// 首探自己的每分钟上限：预扣满额后不再探测。
	h.setModels(t, "gpt-test", "other-model")
	h.maintain(t)
	if err := h.store.AddFirstRead(context.Background(), siteOriginKey(h.site.ID), firstKindProbe, h.clock.Now(), 10); err != nil {
		t.Fatalf("add first read: %v", err)
	}
	before := h.adapter.callCount()
	h.runFirst(t)
	if got := h.adapter.callCount(); got != before {
		t.Fatalf("first rate gate must block probing, got %d extra calls", got-before)
	}
	found := false
	for _, d := range firstDecisions(t, h) {
		if d.Reason == reasonFirstRateLimited {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a first_rate_limited decision, got %+v", firstDecisions(t, h))
	}
}

func TestFirstQueueDisabledAndDailyLimit(t *testing.T) {
	server := firstJSONServer(t, firstChatOK)
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "gpt-test")
	h.maintain(t)

	h.setProbeSettings(t, func(s *domain.ProbeSettings) { s.FirstEnabled = false })
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("disabled first queue must not probe, got %d calls", got)
	}

	h.setProbeSettings(t, func(s *domain.ProbeSettings) { s.FirstKeyDailyLimit = 1 })
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("first probe should run once, got %d calls", got)
	}
	h.setModels(t, "gpt-test", "other-model")
	h.maintain(t)
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("daily limit must block the second pair, got %d calls", got)
	}
	found := false
	for _, d := range firstDecisions(t, h) {
		if d.Reason == reasonFirstDailyLimit {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a first_daily_limit decision, got %+v", firstDecisions(t, h))
	}
}

func TestFirstQueueLeaseIsIndependent(t *testing.T) {
	server := firstJSONServer(t, firstChatOK)
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "gpt-test")
	h.maintain(t)

	acquired, err := h.store.AcquireFirstLease(context.Background(), h.token.ID, h.clock.Now().Add(5*time.Minute))
	if err != nil || !acquired {
		t.Fatalf("pre-acquire first lease: acquired=%v err=%v", acquired, err)
	}
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("first lease must block another first round, got %d calls", got)
	}
}

func TestFirstQueueRetriesThenGraduates(t *testing.T) {
	server := firstJSONServer(t, func(string) (int, string) {
		return http.StatusInternalServerError, `{"error":{"message":"boom"}}`
	})
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "gpt-test")
	h.setProbeSettings(t, func(s *domain.ProbeSettings) { s.FirstMaxAttempts = 1 })
	h.maintain(t)
	h.runFirst(t)

	probe, err := h.store.GetProbe(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe row missing: %v", err)
	}
	if probe.Status != domain.ProbeRetry || probe.FailureClass != failureTransport {
		t.Fatalf("probe = %s/%s, want retry/transport", probe.Status, probe.FailureClass)
	}
	if probe.Owner != domain.ProbeOwnerActive {
		t.Fatalf("attempts exhausted must graduate to active, owner=%q", probe.Owner)
	}
	if probe.NextAt == nil {
		t.Fatal("first probe retry must schedule next_at")
	}
	if d := probe.NextAt.Sub(h.clock.Now()); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("first retry delay = %s, want ~10m (firstRetryDelayMinutes)", d)
	}
	// 首探不写主动探测的站点门与账号退避。
	if gate, err := h.store.GetGate(context.Background(), siteOriginKey(h.site.ID)); err != nil || gate != nil {
		t.Fatalf("first queue must not write the active site gate, gate=%v err=%v", gate, err)
	}
	if next, _, err := h.store.GetAccountBackoff(context.Background(), h.account.ID); err != nil || next != nil {
		t.Fatalf("first queue must not write account backoff, next=%v err=%v", next, err)
	}
}

func TestFirstQueueKeepsRetryingBeforeMaxAttempts(t *testing.T) {
	server := firstJSONServer(t, func(string) (int, string) {
		return http.StatusServiceUnavailable, `{"error":{"message":"boom"}}`
	})
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "gpt-test")
	h.maintain(t)
	h.runFirst(t)

	items, err := h.store.ListFirstQueueByToken(context.Background(), h.token.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("first queue = %+v err=%v", items, err)
	}
	if items[0].Status != domain.FirstQueueFailed || items[0].Attempts != 1 {
		t.Fatalf("queue item = %s/%d, want failed/1", items[0].Status, items[0].Attempts)
	}
	probe, err := h.store.GetProbe(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe row missing: %v", err)
	}
	if probe.Owner != domain.ProbeOwnerFirst {
		t.Fatalf("pair must stay in the first queue before max attempts, owner=%q", probe.Owner)
	}
}

func TestActiveProbeIgnoresFirstOwnedRows(t *testing.T) {
	server := firstJSONServer(t, firstChatOK)
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "gpt-test")
	h.maintain(t)
	h.maintain(t)
	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("active probing must not touch first-owned pending rows, got %d calls", got)
	}
}

func TestPerModelTrafficDelay(t *testing.T) {
	server := firstJSONServer(t, firstChatOK)
	h := newFirstHarness(t, server.URL)
	h.setModels(t, "busy-model", "idle-model")
	h.maintain(t)

	ctx := context.Background()
	past := h.clock.Now().Add(-time.Minute)
	for _, model := range []string{"busy-model", "idle-model"} {
		if err := h.store.UpsertProbe(ctx, domain.Probe{
			TokenID: h.token.ID, Model: model, Protocol: domain.ProtocolChat,
			Status: domain.ProbeFailed, Owner: domain.ProbeOwnerActive, NextAt: &past,
		}); err != nil {
			t.Fatalf("seed active probe: %v", err)
		}
	}
	if err := h.store.TouchTraffic(ctx, h.token.ID, "busy-model", domain.ProtocolChat, h.clock.Now()); err != nil {
		t.Fatalf("touch traffic: %v", err)
	}

	h.maintain(t)
	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("only the model without traffic may be probed, got %d calls", got)
	}
	busy, err := h.store.GetProbe(ctx, h.token.ID, "busy-model", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe row missing: %v", err)
	}
	if busy.Status != domain.ProbeFailed {
		t.Fatalf("delayed model must stay untouched, status=%q", busy.Status)
	}
	// 只剩被延迟的候选时，本轮不探测并落 traffic_fresh 决策。
	h.maintain(t)
	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("delayed model must not be probed, got %d calls", got)
	}
	found := false
	for _, d := range firstDecisions(t, h) {
		if d.Reason == reasonTrafficFresh {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a traffic_fresh decision for the delayed model, got %+v", firstDecisions(t, h))
	}

	// 关闭延迟后，两个模型都应可被探测。
	h.setProbeSettings(t, func(s *domain.ProbeSettings) { s.TrafficDelayMinutes = 0 })
	h.maintain(t)
	if got := h.adapter.callCount(); got != 2 {
		t.Fatalf("trafficDelayMinutes=0 must disable the delay, got %d calls", got)
	}
}
