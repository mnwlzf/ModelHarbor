package modelpool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 本文件覆盖独立首探队列的"结论与毕业"语义（FR-POOL-038 / DEC-014），走 worker_test.go 的共享夹具：
//   - 从未验证的组合（owner=first）只由 FirstWorker 探测，主动探测不再处理 pending；
//   - 通过 → 写证据、维护路由/渠道并毕业；模型类明确失败 → 立即毕业；
//     账号类 → 在首探队列内按 firstRetryDelayMinutes 重试，次数用尽后毕业；
//   - 首探只花自己的预算表，不写主动探测的账号退避与站点门；
//   - 探测事件与决策的档位是 TierFirst；过期队列行由 Maintain 重新入队。
//
// 首探队列自身的速率闸门、每 Key 日上限、租约、关闭开关与传输类重试见 first_test.go（自带最小夹具）。

// TestActiveWorkerLeavesPendingRowsToFirstQueue 验证归属：Maintain 只建 pending（owner=first）
// 并入队，主动探测本轮不发任何上游请求、不花同源预算。
func TestActiveWorkerLeavesPendingRowsToFirstQueue(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-a", "gpt-b")

	ctx := context.Background()
	now := h.clock.Now()

	h.run(t)

	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("主动探测不得处理 pending 行，got %d upstream calls", got)
	}
	probes := mustProbes(t, h)
	if len(probes) != 2 {
		t.Fatalf("probes = %d, want 2 pending rows", len(probes))
	}
	for _, p := range probes {
		if p.Status != domain.ProbePending || p.Owner != domain.ProbeOwnerFirst {
			t.Fatalf("probe %s = %s/%s, want pending/first", p.Model, p.Status, p.Owner)
		}
	}
	items := h.firstQueueItems(t)
	if len(items) != 2 {
		t.Fatalf("first queue = %d items, want 2", len(items))
	}
	for _, item := range items {
		if item.Status != domain.FirstQueuePending || item.Attempts != 0 {
			t.Fatalf("first queue item = %+v, want fresh pending", item)
		}
	}
	// 主动探测没有花同源预算。
	used, err := h.store.CountOriginReads(ctx, siteOriginKey(h.site.ID), kindProbe, now.Add(-time.Minute))
	if err != nil || used != 0 {
		t.Fatalf("active worker must not spend origin budget on pending rows: used=%d err=%v", used, err)
	}
	decisions := h.decisionsSince(t, now.Add(-time.Minute))
	if len(decisions) == 0 || decisions[0].Decision != decisionSkipped || decisions[0].Reason != reasonQueueEmpty {
		t.Fatalf("decisions = %+v, want newest skipped/%s", decisions, reasonQueueEmpty)
	}

	// 首探队列接手：每 Key 每轮 1 件。
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("首探每 Key 每轮只探 1 件，got %d upstream calls", got)
	}
}

// 账号类失败（401）：在首探队列内重试，不写主动探测的账号退避与站点门，不写证据、不建路由。
func TestFirstProbeAccountFailureRetriesWithoutActiveBackoff(t *testing.T) {
	server := jsonServer(t, func(string) (int, string) {
		return http.StatusUnauthorized, `{"error":{"message":"invalid token"}}`
	})
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	h.run(t)
	h.runFirst(t)

	ctx := context.Background()
	now := h.clock.Now()
	probe, err := h.store.GetProbe(ctx, h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbeFailed || probe.FailureClass != failureAccount {
		t.Fatalf("probe = %s/%s, want failed/account", probe.Status, probe.FailureClass)
	}
	if probe.ErrorCode != errUpstreamUnauthorized || probe.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("probe error = %q/%d, want %q/401", probe.ErrorCode, probe.HTTPStatus, errUpstreamUnauthorized)
	}
	// 账号类失败不毕业：仍在首探队列里等重试。
	if probe.Owner != domain.ProbeOwnerFirst {
		t.Fatalf("account-class first failure must stay in the first queue, owner = %q", probe.Owner)
	}
	if probe.NextAt == nil {
		t.Fatal("first probe row must have next_at")
	}
	if d := probe.NextAt.Sub(now); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("first retry delay = %s, want ~10m (firstRetryDelayMinutes)", d)
	}
	item := h.firstQueueItem(t, "gpt-test", domain.ProtocolChat)
	if item.Status != domain.FirstQueueFailed || item.Attempts != 1 || item.LastError != errUpstreamUnauthorized {
		t.Fatalf("first queue item = %+v, want failed/1/%s", item, errUpstreamUnauthorized)
	}
	if d := item.NextAt.Sub(now); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("queue next_at in %s, want ~10m", d)
	}

	// 首探不写主动探测的账号退避与站点门。
	if next, _, err := h.store.GetAccountBackoff(ctx, h.account.ID); err != nil || next != nil {
		t.Fatalf("first probe must not back off the account: next=%v err=%v", next, err)
	}
	if gate, err := h.store.GetGate(ctx, siteOriginKey(h.site.ID)); err != nil || gate != nil {
		t.Fatalf("first probe must not set the site gate: gate=%v err=%v", gate, err)
	}
	if len(mustEvidence(t, h)) != 0 {
		t.Fatal("account failure must not write protocol evidence")
	}
	if _, err := h.store.GetRouteByName(ctx, "gpt-test"); err == nil {
		t.Fatal("account failure must not create a route")
	}

	events, err := h.store.ListProbeEvents(ctx, h.token.ID, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %+v err=%v, want 1", events, err)
	}
	if events[0].Tier != TierFirst || events[0].Status != domain.ProbeFailed ||
		events[0].FailureClass != failureAccount || events[0].HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("first probe event = %+v", events[0])
	}
	decisions := h.decisionsSince(t, now.Add(-time.Minute))
	if len(decisions) == 0 || decisions[0].Decision != decisionProbed ||
		decisions[0].Reason != domain.ProbeFailed || decisions[0].Tier != TierFirst {
		t.Fatalf("decisions = %+v, want newest probed/failed/first", decisions)
	}
}

// 模型类明确失败（400）：首探立即毕业，交回主动探测。
func TestFirstProbeModelFailureGraduatesImmediately(t *testing.T) {
	server := jsonServer(t, func(string) (int, string) {
		return http.StatusBadRequest, `{"error":{"message":"bad request"}}`
	})
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	h.run(t)
	h.runFirst(t)

	ctx := context.Background()
	now := h.clock.Now()
	probe, err := h.store.GetProbe(ctx, h.token.ID, "gpt-test", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbeFailed || probe.FailureClass != failureModel {
		t.Fatalf("probe = %s/%s, want failed/model", probe.Status, probe.FailureClass)
	}
	if probe.Owner != domain.ProbeOwnerActive {
		t.Fatalf("model-class first failure must graduate, owner = %q", probe.Owner)
	}
	if d := probe.NextAt.Sub(now); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("graduated row next_at in %s, want ~10m (firstRetryDelayMinutes)", d)
	}
	item := h.firstQueueItem(t, "gpt-test", domain.ProtocolChat)
	if item.Status != domain.FirstQueueFailed || item.Attempts != 1 {
		t.Fatalf("first queue item = %+v, want failed/1", item)
	}
	if len(mustEvidence(t, h)) != 0 {
		t.Fatal("400 must not write protocol evidence")
	}
	if _, err := h.store.GetRouteByName(ctx, "gpt-test"); err == nil {
		t.Fatal("failed first probe must not create a route")
	}
}

// 账号类失败连续 firstMaxAttempts 次后毕业；毕业后的行归主动探测，首探队列不再碰它。
func TestFirstProbeGraduatesAfterMaxAttempts(t *testing.T) {
	server := jsonServer(t, func(string) (int, string) {
		return http.StatusUnauthorized, `{"error":{"message":"invalid token"}}`
	})
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	ctx := context.Background()
	settings, err := h.store.GetProbeSettings(ctx)
	if err != nil {
		t.Fatalf("get probe settings: %v", err)
	}
	if settings.FirstMaxAttempts != 3 {
		t.Fatalf("firstMaxAttempts = %d, want default 3", settings.FirstMaxAttempts)
	}

	h.run(t)
	for attempt := 1; attempt <= settings.FirstMaxAttempts; attempt++ {
		if attempt > 1 {
			h.makeFirstItemDue(t, "gpt-test", domain.ProtocolChat)
		}
		h.runFirst(t)

		probe, err := h.store.GetProbe(ctx, h.token.ID, "gpt-test", domain.ProtocolChat)
		if err != nil {
			t.Fatalf("probe missing: %v", err)
		}
		item := h.firstQueueItem(t, "gpt-test", domain.ProtocolChat)
		if item.Attempts != attempt {
			t.Fatalf("queue attempts = %d, want %d", item.Attempts, attempt)
		}
		if attempt < settings.FirstMaxAttempts {
			if probe.Owner != domain.ProbeOwnerFirst {
				t.Fatalf("attempt %d must stay in the first queue, owner = %q", attempt, probe.Owner)
			}
		} else if probe.Owner != domain.ProbeOwnerActive {
			t.Fatalf("attempts exhausted must graduate, owner = %q", probe.Owner)
		}
	}
	if got := h.adapter.callCount(); got != settings.FirstMaxAttempts {
		t.Fatalf("upstream calls = %d, want %d", got, settings.FirstMaxAttempts)
	}

	// 毕业后的行归主动探测：首探队列不再碰它；next_at 未到期，主动探测本轮也不探。
	h.runFirst(t)
	h.run(t)
	if got := h.adapter.callCount(); got != settings.FirstMaxAttempts {
		t.Fatalf("graduated row must not be probed again, got %d calls", got)
	}
}

// 首探只花自己的预算表（model_pool_first_reads），不写主动探测的同源预算与发现额度。
func TestFirstProbeSpendsOnlyItsOwnBudget(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	ctx := context.Background()
	now := h.clock.Now()

	h.run(t)
	h.runFirst(t)

	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("first probe calls = %d, want 1", got)
	}
	siteFirst, err := h.store.CountFirstReads(ctx, siteOriginKey(h.site.ID), firstKindProbe, now.Add(-time.Minute))
	if err != nil || siteFirst != 1 {
		t.Fatalf("first site reads = %d err=%v, want 1", siteFirst, err)
	}
	tokenDaily, err := h.store.CountFirstReads(ctx, tokenOriginKey(h.token.ID), firstKindDaily, h.clock.StartOfToday())
	if err != nil || tokenDaily != 1 {
		t.Fatalf("first token daily reads = %d err=%v, want 1", tokenDaily, err)
	}
	siteProbe, err := h.store.CountOriginReads(ctx, siteOriginKey(h.site.ID), kindProbe, now.Add(-time.Minute))
	if err != nil || siteProbe != 0 {
		t.Fatalf("active origin probe reads = %d err=%v, want 0", siteProbe, err)
	}
	discovery, err := h.store.CountOriginReads(ctx, tokenOriginKey(h.token.ID), kindDiscovery, h.clock.StartOfToday())
	if err != nil || discovery != 0 {
		t.Fatalf("active discovery reads = %d err=%v, want 0", discovery, err)
	}
}

// 首探挑战请求的输出上限取 probe_settings.firstMaxOutputTokens。
func TestFirstProbeUsesConfiguredMaxOutputTokens(t *testing.T) {
	var (
		mu   sync.Mutex
		body []byte
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		body = append([]byte(nil), raw...)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"42"}}]}`)
	}))
	t.Cleanup(server.Close)

	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setProbeSettings(t, func(s *domain.ProbeSettings) { s.FirstMaxOutputTokens = 64 })
	h.setModels(t, "gpt-test")

	h.run(t)
	h.runFirst(t)

	mu.Lock()
	sent := body
	mu.Unlock()
	var payload map[string]any
	if err := json.Unmarshal(sent, &payload); err != nil {
		t.Fatalf("upstream body is not JSON: %v (%s)", err, string(sent))
	}
	if got := payload["max_tokens"]; got != float64(64) {
		t.Fatalf("first probe max_tokens = %v, want 64", got)
	}
}

// 过期的队列行不探测（记 first_expired），随后由 Maintain 重新入队。
func TestFirstQueueExpiredItemIsNotProbedAndIsRequeuedByMaintain(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	ctx := context.Background()
	now := h.clock.Now()
	h.run(t)
	item := h.firstQueueItem(t, "gpt-test", domain.ProtocolChat)
	item.ExpiresAt = now.Add(-time.Minute)
	if err := h.store.SaveFirstQueueItem(ctx, item); err != nil {
		t.Fatalf("expire first item: %v", err)
	}

	h.runFirst(t)

	if got := h.adapter.callCount(); got != 0 {
		t.Fatalf("expired first item must not be probed, got %d calls", got)
	}
	expired := h.firstQueueItem(t, "gpt-test", domain.ProtocolChat)
	if expired.Status != domain.FirstQueueExpired || expired.LastError != reasonFirstExpired {
		t.Fatalf("expired item = %+v, want expired/%s", expired, reasonFirstExpired)
	}
	decisions := h.decisionsSince(t, now.Add(-time.Minute))
	if len(decisions) == 0 || decisions[0].Decision != decisionSkipped || decisions[0].Reason != reasonFirstExpired {
		t.Fatalf("decisions = %+v, want newest skipped/%s", decisions, reasonFirstExpired)
	}

	// Maintain 重新入队过期行（重置尝试次数与有效期），下一轮首探可以执行。
	h.run(t)
	requeued := h.firstQueueItem(t, "gpt-test", domain.ProtocolChat)
	if requeued.Status != domain.FirstQueuePending || requeued.Attempts != 0 || !requeued.ExpiresAt.After(now) {
		t.Fatalf("requeued item = %+v, want fresh pending", requeued)
	}
	h.runFirst(t)
	if got := h.adapter.callCount(); got != 1 {
		t.Fatalf("requeued item must be probed, got %d calls", got)
	}
}
