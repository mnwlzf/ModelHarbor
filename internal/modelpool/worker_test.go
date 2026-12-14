package modelpool

import (
	"bytes"
	"context"
	"encoding/json"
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

// testAdapter 是 platform.Adapter 的测试实现：真的发 HTTP 到 httptest 上游，
// 保证 URL 拼接、凭证注入与超时语义与生产适配器一致。
type testAdapter struct {
	client *http.Client
	calls  atomic.Int64
	mu     sync.Mutex
	paths  []string
}

func (a *testAdapter) ListModels(context.Context, domain.Site, string) ([]string, error) {
	return nil, errors.New("list models is not used by probe tests")
}

func (a *testAdapter) Forward(ctx context.Context, site domain.Site, credential string, req platform.Request) (*http.Response, error) {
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

func (a *testAdapter) callCount() int { return int(a.calls.Load()) }

func (a *testAdapter) requestedPaths() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.paths...)
}

type harness struct {
	store   *persistence.Store
	vault   *secure.Vault
	clock   *bizclock.Clock
	adapter *testAdapter
	worker  *Worker
	site    domain.Site
	account domain.Account
	token   domain.UpstreamToken
}

// newHarness 建库、建站/账号/Key，并把站点地址指向 mock 上游。
func newHarness(t *testing.T, baseURL string, opts Options) *harness {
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
		Name: "mock-site", Platform: domain.PlatformSub2API, BaseURL: baseURL, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	accountCipher, err := vault.Encrypt("account-secret")
	if err != nil {
		t.Fatalf("encrypt account credential: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "mock-account", Credential: accountCipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	tokenCipher, err := vault.Encrypt("sk-mock-token")
	if err != nil {
		t.Fatalf("encrypt token credential: %v", err)
	}
	token, err := store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "mock-key", Credential: tokenCipher, Enabled: true, IsDefault: true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if err := store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance}); err != nil {
		t.Fatalf("put token settings: %v", err)
	}

	adapter := &testAdapter{client: &http.Client{}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	worker := New(store, vault, clock, adapter, logger, opts)
	return &harness{
		store: store, vault: vault, clock: clock, adapter: adapter, worker: worker,
		site: site, account: account, token: token,
	}
}

func (h *harness) setPoolConfig(t *testing.T, mutate func(*domain.ModelPoolConfig)) {
	t.Helper()
	cfg := domain.DefaultModelPoolConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	if _, err := h.store.PutPoolState(context.Background(), h.token.ID, cfg, nil, 0); err != nil {
		t.Fatalf("put pool state: %v", err)
	}
}

func (h *harness) setModels(t *testing.T, names ...string) {
	t.Helper()
	if _, err := h.store.ReplaceTokenModels(context.Background(), h.token.ID, names); err != nil {
		t.Fatalf("replace token models: %v", err)
	}
}

func (h *harness) run(t *testing.T) {
	t.Helper()
	if err := h.worker.RunOnce(context.Background()); err != nil {
		t.Fatalf("run once: %v", err)
	}
}

// jsonServer 起一个按路径分发的 mock 上游。
func jsonServer(t *testing.T, handler func(path string) (int, string)) *httptest.Server {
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

func chatOK(string) (int, string) {
	return http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"42"}}]}`
}

func TestProbePassedCreatesRouteChannelAndEvidence(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) {
		cfg.Protocols = []string{domain.ProtocolChat}
	})
	h.setModels(t, "gpt-test")

	h.run(t)

	ctx := context.Background()
	route, err := h.store.GetRouteByName(ctx, "gpt-test")
	if err != nil {
		t.Fatalf("route not created: %v", err)
	}
	if len(route.Channels) != 1 {
		t.Fatalf("want 1 channel, got %d", len(route.Channels))
	}
	if route.Channels[0].TokenID != h.token.ID {
		t.Fatalf("channel token = %d, want %d", route.Channels[0].TokenID, h.token.ID)
	}
	if got := route.Channels[0].Settings.Protocols; len(got) != 1 || got[0] != domain.ProtocolChat {
		t.Fatalf("channel protocols = %v, want [chat]", got)
	}
	if route.Channels[0].Settings.Protocol != domain.ProtocolChat {
		t.Fatalf("channel protocol = %q, want chat", route.Channels[0].Settings.Protocol)
	}

	probe, err := h.store.GetProbe(ctx, h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbePassed {
		t.Fatalf("probe status = %q, want passed", probe.Status)
	}
	if probe.ValidUntil == nil || probe.DueAt == nil {
		t.Fatalf("passed probe must have valid_until and due_at: %+v", probe)
	}
	now := h.clock.Now()
	if d := probe.ValidUntil.Sub(now); d < 23*time.Hour || d > 25*time.Hour {
		t.Fatalf("valid_until in %s, want ~24h (FR-POOL-025)", d)
	}
	if d := probe.DueAt.Sub(now); d < 15*time.Hour || d > 17*time.Hour {
		t.Fatalf("due_at in %s, want ~16h (有效期 2/3 处)", d)
	}

	evidence, err := h.store.ListProtocolEvidence(ctx, h.token.ID)
	if err != nil {
		t.Fatalf("list evidence: %v", err)
	}
	if len(evidence) != 1 {
		t.Fatalf("want 1 evidence row, got %d", len(evidence))
	}
	ev := evidence[0]
	if ev.Status != domain.SupportSupported || ev.Source != evidenceSourceProbe || ev.SiteID != h.site.ID {
		t.Fatalf("unexpected evidence: %+v", ev)
	}
	if ev.ValidUntil.Year() != 2100 {
		t.Fatalf("supported evidence should be permanent, got %s (FR-POOL-030)", ev.ValidUntil)
	}
	if ev.ClientProtocol != domain.ProtocolChat || ev.UpstreamProtocol != domain.ProtocolChat {
		t.Fatalf("native evidence identity wrong: %+v", ev)
	}

	events, err := h.store.ListProbeEvents(ctx, h.token.ID, 10)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 1 || events[0].Status != domain.ProbePassed || events[0].Tier != TierDiscovery {
		t.Fatalf("unexpected probe events: %+v", events)
	}
}

func TestAccountFailureOnlyBacksOffAccount(t *testing.T) {
	server := jsonServer(t, func(string) (int, string) {
		return http.StatusUnauthorized, `{"error":{"message":"invalid token"}}`
	})
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	h.run(t)

	ctx := context.Background()
	probe, err := h.store.GetProbe(ctx, h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbeFailed || probe.FailureClass != failureAccount {
		t.Fatalf("probe = %s/%s, want failed/account", probe.Status, probe.FailureClass)
	}
	if probe.ErrorCode != errUpstreamUnauthorized {
		t.Fatalf("error code = %q, want %q", probe.ErrorCode, errUpstreamUnauthorized)
	}
	if probe.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("http status = %d, want 401", probe.HTTPStatus)
	}
	if probe.NextAt == nil {
		t.Fatal("failed probe must be scheduled for retry")
	}
	if d := probe.NextAt.Sub(h.clock.Now()); d < 14*time.Minute || d > 16*time.Minute {
		t.Fatalf("account backoff = %s, want ~15m (FR-POOL-010)", d)
	}
	next, reason, err := h.store.GetAccountBackoff(ctx, h.account.ID)
	if err != nil || next == nil {
		t.Fatalf("account backoff missing: %v", err)
	}
	if reason != errUpstreamUnauthorized {
		t.Fatalf("backoff reason = %q", reason)
	}
	// 账号级失败不写协议不支持，也不生成路由。
	evidence, err := h.store.ListProtocolEvidence(ctx, h.token.ID)
	if err != nil {
		t.Fatalf("list evidence: %v", err)
	}
	if len(evidence) != 0 {
		t.Fatalf("account failure must not write protocol evidence: %+v", evidence)
	}
	if _, err := h.store.GetRouteByName(ctx, "gpt-test"); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("route should not exist, err=%v", err)
	}
}

func TestMissingEndpointMarksProtocolUnsupported(t *testing.T) {
	server := jsonServer(t, func(path string) (int, string) {
		if path == "/v1/chat/completions" {
			return chatOK(path)
		}
		return http.StatusNotFound, `{"error":{"message":"not found"}}`
	})
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) {
		cfg.Protocols = []string{domain.ProtocolChat, domain.ProtocolMessages}
	})
	h.setModels(t, "gpt-test")

	h.run(t) // chat 通过
	h.run(t) // messages 命中 404

	ctx := context.Background()
	probe, err := h.store.GetProbe(ctx, h.token.ID, "gpt-test", domain.ProtocolMessages)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbeFailed || probe.FailureClass != failureModel {
		t.Fatalf("probe = %s/%s, want failed/model", probe.Status, probe.FailureClass)
	}
	if probe.NextAt == nil || probe.NextAt.Sub(h.clock.Now()) < 29*24*time.Hour {
		t.Fatalf("unsupported endpoint should retry in ~30d, got %v (FR-POOL-031)", probe.NextAt)
	}

	evidence, err := h.store.ListProtocolEvidence(ctx, h.token.ID)
	if err != nil {
		t.Fatalf("list evidence: %v", err)
	}
	var byProtocol = map[string]domain.ProtocolEvidence{}
	for _, e := range evidence {
		byProtocol[e.ClientProtocol] = e
	}
	if got := byProtocol[domain.ProtocolMessages]; got.Status != domain.SupportUnsupported {
		t.Fatalf("messages evidence = %q, want unsupported (FR-POOL-031)", got.Status)
	}
	if got := byProtocol[domain.ProtocolMessages]; got.ValidUntil.Sub(h.clock.Now()) < 29*24*time.Hour {
		t.Fatalf("unsupported evidence validity = %s, want ~30d", got.ValidUntil)
	}
	if got := byProtocol[domain.ProtocolChat]; got.Status != domain.SupportSupported {
		t.Fatalf("chat evidence = %q, want supported", got.Status)
	}
	// 路由仍然存在：chat 是可用协议。
	route, err := h.store.GetRouteByName(ctx, "gpt-test")
	if err != nil {
		t.Fatalf("route missing: %v", err)
	}
	if len(route.Channels) != 1 {
		t.Fatalf("want 1 channel, got %d", len(route.Channels))
	}
}

func TestTransportFailureRetriesAndSetsSiteGate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"42"}}]}`)
	}))
	t.Cleanup(server.Close)

	h := newHarness(t, server.URL, Options{Timeout: 60 * time.Millisecond})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	h.run(t)

	ctx := context.Background()
	probe, err := h.store.GetProbe(ctx, h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbeRetry || probe.FailureClass != failureTransport {
		t.Fatalf("probe = %s/%s, want retry/transport", probe.Status, probe.FailureClass)
	}
	// 传输类失败不摘除已有证据，也不能伪造证据。
	if len(mustEvidence(t, h)) != 0 {
		t.Fatal("transport failure must not write protocol evidence")
	}
	if probe.NextAt == nil {
		t.Fatal("retry probe must have next_at")
	}
	if d := probe.NextAt.Sub(h.clock.Now()); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("first retry backoff = %s, want ~10m (FR-POOL-017)", d)
	}
	gate, err := h.store.GetGate(ctx, siteOriginKey(h.site.ID))
	if err != nil {
		t.Fatalf("get gate: %v", err)
	}
	if gate == nil || !gate.After(h.clock.Now().Add(-time.Second)) {
		t.Fatalf("site gate not set after transport failure: %v", gate)
	}
}

func mustEvidence(t *testing.T, h *harness) []domain.ProtocolEvidence {
	t.Helper()
	out, err := h.store.ListProtocolEvidence(context.Background(), h.token.ID)
	if err != nil {
		t.Fatalf("list evidence: %v", err)
	}
	return out
}

func TestTrafficFreshSkipsSyntheticProbe(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	// 真实流量新鲜（FR-POOL-019）。
	if err := h.store.TouchTraffic(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat, h.clock.Now()); err != nil {
		t.Fatalf("touch traffic: %v", err)
	}
	h.run(t)

	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("traffic-fresh key must not be probed, got %d upstream calls", got)
	}
	probe, err := h.store.GetProbe(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbePending {
		t.Fatalf("probe status = %q, want pending", probe.Status)
	}
}

func TestTrafficFreshDisabledSkipsGate(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) {
		cfg.Protocols = []string{domain.ProtocolChat}
		cfg.TrafficFreshMinutes = -1 // 负数表示关闭流量闸门（MH-SPEC-04 §2.3）
	})
	h.setModels(t, "gpt-test")
	if err := h.store.TouchTraffic(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat, h.clock.Now()); err != nil {
		t.Fatalf("touch traffic: %v", err)
	}

	h.run(t)

	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("negative trafficFreshMinutes must disable the gate, got %d calls", got)
	}
}

func TestSiteRateGateBlocksProbing(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) {
		cfg.Protocols = []string{domain.ProtocolChat}
		cfg.ProbeRatePerMinute = 1
	})
	h.setModels(t, "gpt-test")
	if err := h.store.AddOriginRead(context.Background(), siteOriginKey(h.site.ID), kindProbe, h.clock.Now(), 1); err != nil {
		t.Fatalf("add origin read: %v", err)
	}

	h.run(t)

	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("site rate gate must block probing, got %d calls", got)
	}
	probe, err := h.store.GetProbe(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbePending {
		t.Fatalf("probe status = %q, want pending", probe.Status)
	}
}

func TestLeaseHeldSkipsProbing(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	acquired, err := h.store.AcquirePoolLease(context.Background(), h.token.ID, h.clock.Now().Add(5*time.Minute))
	if err != nil || !acquired {
		t.Fatalf("pre-acquire lease: acquired=%v err=%v", acquired, err)
	}
	h.run(t)
	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("lease holder must block other workers, got %d calls", got)
	}
}

func TestTransportFailureKeepsValidEvidence(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"42"}}]}`)
			return
		}
		time.Sleep(300 * time.Millisecond)
	}))
	t.Cleanup(server.Close)

	h := newHarness(t, server.URL, Options{Timeout: 60 * time.Millisecond})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	h.run(t) // 第一次通过
	before, err := h.store.GetProbe(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil || before.Status != domain.ProbePassed || before.ValidUntil == nil {
		t.Fatalf("first probe should pass: %+v err=%v", before, err)
	}

	h.worker.Trigger() // manual 档：跳过 due 窗口再探一次
	h.run(t)

	after, err := h.store.GetProbe(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if after.Status != domain.ProbeRetry || after.FailureClass != failureTransport {
		t.Fatalf("probe = %s/%s, want retry/transport", after.Status, after.FailureClass)
	}
	// 暂时性失败保留仍在有效期内的成功证据（FR-POOL-027）。
	if after.ValidUntil == nil {
		t.Fatal("transport failure must keep existing valid evidence (FR-POOL-027)")
	}
	// 路由与渠道不因传输类失败被摘除。
	if _, err := h.store.GetRouteByName(context.Background(), "gpt-test"); err != nil {
		t.Fatalf("route must survive transport failure: %v", err)
	}
	// 但状态是 retry，规划器不会把它当成可用证据。
	if after.EvidenceValid(h.clock.Now()) {
		t.Fatal("retry probe must not be treated as valid evidence")
	}
}

func TestTombstonedRouteIsNotRebuilt(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	h.run(t)
	route, err := h.store.GetRouteByName(context.Background(), "gpt-test")
	if err != nil {
		t.Fatalf("route missing: %v", err)
	}
	if err := h.store.DeleteRoute(context.Background(), route.ID); err != nil {
		t.Fatalf("delete route: %v", err)
	}
	h.store.TouchTraffic(context.Background(), h.token.ID, "gpt-test", domain.ProtocolChat, h.clock.Now())

	h.run(t)

	if _, err := h.store.GetRouteByName(context.Background(), "gpt-test"); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("deleted route must not be rebuilt (FR-POOL-004), err=%v", err)
	}
}

func TestModelFailureDoesNotRemoveOtherModels(t *testing.T) {
	server := jsonServer(t, func(path string) (int, string) {
		return http.StatusNotFound, `{"error":{"message":"model not found"}}`
	})
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "a-bad", "b-ok")

	h.run(t) // a-bad 失败（model 类）

	ctx := context.Background()
	bad, err := h.store.GetProbe(ctx, h.token.ID, "a-bad", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if bad.Status != domain.ProbeFailed || bad.FailureClass != failureModel {
		t.Fatalf("bad model probe = %s/%s, want failed/model", bad.Status, bad.FailureClass)
	}
	// 单模型失败不牵连整 Key：账号没有退避，Key 仍然启用（FR-POOL-006/019）。
	if next, _, err := h.store.GetAccountBackoff(ctx, h.account.ID); err != nil || next != nil {
		t.Fatalf("model failure must not back off the account, next=%v err=%v", next, err)
	}
	token, err := h.store.GetToken(ctx, h.token.ID)
	if err != nil || !token.Enabled {
		t.Fatalf("token must stay enabled: %v", err)
	}
	ok, err := h.store.GetProbe(ctx, h.token.ID, "b-ok", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if ok.Status != domain.ProbePending {
		t.Fatalf("other model should still be pending, got %q", ok.Status)
	}
}

func TestRevalidationTierRunsBeforeDiscovery(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	ctx := context.Background()
	past := h.clock.Now().Add(-time.Minute)
	// 复审到期（passed 且 due_at 已过）+ 另一条 pending，应优先复审。
	if err := h.store.UpsertProbe(ctx, domain.Probe{
		TokenID: h.token.ID, Model: "gpt-test", Protocol: domain.ProtocolChat,
		Status: domain.ProbePassed, TestedAt: &past, ValidUntil: ptrTime(h.clock.Now().Add(time.Hour)),
		DueAt: &past, NextAt: &past,
	}); err != nil {
		t.Fatalf("upsert probe: %v", err)
	}

	work, skip := chooseWork(mustProbes(t, h), h.clock.Now(), false, 24*time.Hour)
	if work == nil {
		t.Fatalf("expected work, got skip=%q", skip)
	}
	if work.tier != TierRevalidation {
		t.Fatalf("tier = %q, want revalidation (FR-POOL-016)", work.tier)
	}
}

func TestChooseWorkTiers(t *testing.T) {
	now := time.Now().UTC()
	validUntil := now.Add(20 * time.Hour)
	dueLater := now.Add(10 * time.Hour)
	past := now.Add(-time.Minute)

	cases := []struct {
		name   string
		probes []domain.Probe
		manual bool
		tier   string
		skip   string
	}{
		{
			name:   "empty queue",
			probes: nil,
			skip:   reasonQueueEmpty,
		},
		{
			name:   "discovery for pending",
			probes: []domain.Probe{{Status: domain.ProbePending, Model: "m", Protocol: domain.ProtocolChat}},
			tier:   TierDiscovery,
		},
		{
			name: "not due when passed and far from due",
			probes: []domain.Probe{{
				Status: domain.ProbePassed, Model: "m", Protocol: domain.ProtocolChat,
				ValidUntil: &validUntil, DueAt: &dueLater, NextAt: &dueLater,
			}},
			skip: reasonNotDue,
		},
		{
			name: "recovery beats discovery",
			probes: []domain.Probe{
				{Status: domain.ProbePending, Model: "m", Protocol: domain.ProtocolChat},
				{Status: domain.ProbeRetry, Model: "m", Protocol: domain.ProtocolMessages, NextAt: &past},
			},
			tier: TierRecovery,
		},
		{
			name: "manual overrides due windows",
			probes: []domain.Probe{{
				Status: domain.ProbePassed, Model: "m", Protocol: domain.ProtocolChat,
				ValidUntil: &validUntil, DueAt: &dueLater, NextAt: &dueLater,
			}},
			manual: true,
			tier:   TierManual,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			work, skip := chooseWork(tc.probes, now, tc.manual, 24*time.Hour)
			if tc.skip != "" {
				if work != nil || skip != tc.skip {
					t.Fatalf("want skip %q, got work=%v skip=%q", tc.skip, work, skip)
				}
				return
			}
			if work == nil {
				t.Fatalf("expected work, got skip=%q", skip)
			}
			if work.tier != tc.tier {
				t.Fatalf("tier = %q, want %q", work.tier, tc.tier)
			}
		})
	}
}

func TestTransportBackoffLadder(t *testing.T) {
	cases := map[int]time.Duration{0: 10 * time.Minute, 1: 20 * time.Minute, 2: 40 * time.Minute, 3: 60 * time.Minute, 9: 60 * time.Minute}
	for failCount, want := range cases {
		if got := transportBackoff(failCount); got != want {
			t.Fatalf("transportBackoff(%d) = %s, want %s", failCount, got, want)
		}
	}
}

func TestProbeRequestShapes(t *testing.T) {
	cases := []struct {
		protocol string
		path     string
		header   string
		keys     []string
	}{
		{domain.ProtocolChat, "/v1/chat/completions", "", []string{"model", "messages", "max_tokens"}},
		{domain.ProtocolMessages, "/v1/messages", "anthropic-version", []string{"model", "messages", "max_tokens"}},
		{domain.ProtocolResponses, "/v1/responses", "", []string{"model", "input", "max_output_tokens", "store"}},
		{domain.ProtocolGemini, "/v1beta/models/gemini-test:generateContent", "", []string{"contents", "generationConfig"}},
	}
	for _, tc := range cases {
		t.Run(tc.protocol, func(t *testing.T) {
			req, err := buildProbeRequest(tc.protocol, "gemini-test", "Reply with only the number: 1+2")
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			if req.Method != http.MethodPost {
				t.Fatalf("method = %s", req.Method)
			}
			if req.Path != tc.path {
				t.Fatalf("path = %q, want %q", req.Path, tc.path)
			}
			if tc.header != "" && req.Header.Get(tc.header) == "" {
				t.Fatalf("missing header %q", tc.header)
			}
			var body map[string]any
			if err := json.Unmarshal(req.Body, &body); err != nil {
				t.Fatalf("body is not JSON: %v", err)
			}
			for _, key := range tc.keys {
				if _, ok := body[key]; !ok {
					t.Fatalf("body missing %q: %s", key, string(req.Body))
				}
			}
		})
	}
	if _, err := buildProbeRequest("unknown", "m", "p"); err == nil {
		t.Fatal("unsupported protocol must return an error")
	}
}

func TestProbeBodyHasContent(t *testing.T) {
	cases := []struct {
		protocol string
		body     string
		want     bool
	}{
		{domain.ProtocolChat, `{"choices":[{"message":{"content":"42"}}]}`, true},
		{domain.ProtocolChat, `{"choices":[{"message":{"content":""}}]}`, false},
		{domain.ProtocolMessages, `{"content":[{"type":"text","text":"42"}]}`, true},
		{domain.ProtocolResponses, `{"output_text":"42"}`, true},
		{domain.ProtocolResponses, `{"output":[{"content":[{"text":"42"}]}]}`, true},
		{domain.ProtocolGemini, `{"candidates":[{"content":{"parts":[{"text":"42"}]}}]}`, true},
		{domain.ProtocolChat, `{}`, false},
	}
	for _, tc := range cases {
		if got := probeBodyHasContent(tc.protocol, []byte(tc.body)); got != tc.want {
			t.Fatalf("probeBodyHasContent(%s, %s) = %v, want %v", tc.protocol, tc.body, got, tc.want)
		}
	}
}

func mustProbes(t *testing.T, h *harness) []domain.Probe {
	t.Helper()
	out, err := h.store.ListProbesByToken(context.Background(), h.token.ID)
	if err != nil {
		t.Fatalf("list probes: %v", err)
	}
	return out
}

func ptrTime(t time.Time) *time.Time { return &t }
