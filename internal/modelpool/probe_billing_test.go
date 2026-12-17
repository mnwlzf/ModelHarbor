package modelpool

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// probeBillingServer 起一个带 X-Client-Request-ID 与 usage 的探测上游（MH-SPEC-07 FR-BILL-016）。
func probeBillingServer(t *testing.T, clientID string, usageJSON string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if clientID != "" {
			w.Header().Set("X-Client-Request-ID", clientID)
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"42"}}]`+usageJSON+`}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// 探测响应拿到 X-Client-Request-ID 与 usage：事件写入关联列与 token，
// 并为 (账号, 小写模型, 业务日) 建探测对账任务（active_until=+24h、next_at=+首读延迟）。
func TestProbeBillingEventCapturesAssociationAndCreatesTask(t *testing.T) {
	// 首读延迟设为 0，便于断言 next_at=now（可配，FR-BILL-003）。
	oldDelay := persistence.BillingFirstReadDelay()
	persistence.SetBillingFirstReadDelay(0)
	t.Cleanup(func() { persistence.SetBillingFirstReadDelay(oldDelay) })

	// 上游目录里模型名保留大小写；任务里必须统一小写。
	srv := probeBillingServer(t, "probe-client-1", `,"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}`)
	h := newHarness(t, srv.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) {
		cfg.Protocols = []string{domain.ProtocolChat}
	})
	h.setModels(t, "GPT-Test")

	h.run(t)      // 入队（pending 归首探队列）
	h.runFirst(t) // 首探执行：探测事件档位是 TierFirst

	ctx := context.Background()
	events, err := h.store.ListProbeBillingEvents(ctx, h.token.ID, 10)
	if err != nil {
		t.Fatalf("list probe billing events: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Tier != TierFirst {
		t.Fatalf("probe event tier = %q, want %q", ev.Tier, TierFirst)
	}
	if ev.AccountID != h.account.ID {
		t.Fatalf("account_id = %d, want %d", ev.AccountID, h.account.ID)
	}
	if ev.ExternalID != "probe-client-1" {
		t.Fatalf("external_id = %q, want raw client id without client: prefix", ev.ExternalID)
	}
	if ev.Model != "GPT-Test" {
		t.Fatalf("event model = %q, want original upstream model", ev.Model)
	}
	if ev.InputTokens == nil || *ev.InputTokens != 3 || ev.OutputTokens == nil || *ev.OutputTokens != 5 {
		t.Fatalf("usage tokens = %v/%v, want 3/5", ev.InputTokens, ev.OutputTokens)
	}
	// 账本未命中：只计 token 不计金额，cost_source 保持空，不写 0。
	if ev.CostSource != "" || ev.CostUSD != nil || ev.RateMultiplier != nil {
		t.Fatalf("unmatched probe must stay unpriced: costSource=%q cost=%v rate=%v", ev.CostSource, ev.CostUSD, ev.RateMultiplier)
	}

	now := h.clock.Now()
	day := persistence.BillingDay(now)
	task, err := h.store.GetBillingTask(ctx, h.account.ID, "gpt-test", day)
	if err != nil {
		t.Fatalf("probe billing task missing (want lowercased model): %v", err)
	}
	if task.AccountID != h.account.ID || task.Model != "gpt-test" || task.Day != day {
		t.Fatalf("task = %+v", task)
	}
	if task.Page != 1 || task.Total != -1 || task.PageSize != 20 {
		t.Fatalf("new task cursor = page %d total %d size %d", task.Page, task.Total, task.PageSize)
	}
	if d := task.NextAt.Sub(now); d < -5*time.Second || d > 5*time.Second {
		t.Fatalf("next_at = %s, want ~now with zero first-read delay", d)
	}
	if d := task.ActiveUntil.Sub(now); d < 23*time.Hour || d > 25*time.Hour {
		t.Fatalf("active_until = %s, want ~24h", d)
	}
}

// 探测任务的首读延迟沿用 persistence 的首读配置（默认 90s，可由 billing WorkerOptions 覆盖）。
func TestProbeBillingTaskHonorsFirstReadDelay(t *testing.T) {
	oldDelay := persistence.BillingFirstReadDelay()
	persistence.SetBillingFirstReadDelay(90 * time.Second)
	t.Cleanup(func() { persistence.SetBillingFirstReadDelay(oldDelay) })

	srv := probeBillingServer(t, "probe-client-delay", "")
	h := newHarness(t, srv.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")
	h.run(t)
	h.runFirst(t)

	now := h.clock.Now()
	events, err := h.store.ListProbeBillingEvents(context.Background(), h.token.ID, 10)
	if err != nil || len(events) != 1 || events[0].Tier != TierFirst {
		t.Fatalf("probe events = %+v err=%v, want 1 first-tier event", events, err)
	}
	task, err := h.store.GetBillingTask(context.Background(), h.account.ID, "gpt-test", persistence.BillingDay(now))
	if err != nil {
		t.Fatalf("probe billing task missing: %v", err)
	}
	if d := task.NextAt.Sub(now); d < 80*time.Second || d > 100*time.Second {
		t.Fatalf("next_at = %s, want ~90s first-read delay", d)
	}
}

// 没有 X-Client-Request-ID：事件仍记录账号与用量，但 external_id 为空、不建对账任务。
func TestProbeWithoutClientIDCreatesNoBillingTask(t *testing.T) {
	oldDelay := persistence.BillingFirstReadDelay()
	persistence.SetBillingFirstReadDelay(0)
	t.Cleanup(func() { persistence.SetBillingFirstReadDelay(oldDelay) })

	srv := probeBillingServer(t, "", `,"usage":{"prompt_tokens":7,"completion_tokens":2}`)
	h := newHarness(t, srv.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")

	h.run(t)
	h.runFirst(t)

	ctx := context.Background()
	events, err := h.store.ListProbeBillingEvents(ctx, h.token.ID, 10)
	if err != nil {
		t.Fatalf("list probe billing events: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Tier != TierFirst {
		t.Fatalf("probe event tier = %q, want %q", ev.Tier, TierFirst)
	}
	if ev.ExternalID != "" {
		t.Fatalf("external_id = %q, want empty", ev.ExternalID)
	}
	if ev.AccountID != h.account.ID {
		t.Fatalf("account_id = %d, want %d", ev.AccountID, h.account.ID)
	}
	if ev.InputTokens == nil || *ev.InputTokens != 7 || ev.OutputTokens == nil || *ev.OutputTokens != 2 {
		t.Fatalf("usage tokens = %v/%v, want 7/2", ev.InputTokens, ev.OutputTokens)
	}
	if _, err := h.store.GetBillingTask(ctx, h.account.ID, "gpt-test", persistence.BillingDay(h.clock.Now())); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("probe without client id must not create a billing task, err=%v", err)
	}
}

// 非法/多值 X-Client-Request-ID 不被采纳（避免建出永远对不上的任务）。
func TestProbeInvalidClientIDIsIgnored(t *testing.T) {
	oldDelay := persistence.BillingFirstReadDelay()
	persistence.SetBillingFirstReadDelay(0)
	t.Cleanup(func() { persistence.SetBillingFirstReadDelay(oldDelay) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("X-Client-Request-ID", "a")
		w.Header().Add("X-Client-Request-ID", "b")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"42"}}]}`)
	}))
	t.Cleanup(srv.Close)
	h := newHarness(t, srv.URL, Options{})
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	h.setModels(t, "gpt-test")
	h.run(t)
	h.runFirst(t)

	events, err := h.store.ListProbeBillingEvents(context.Background(), h.token.ID, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %d err=%v, want 1", len(events), err)
	}
	if events[0].ExternalID != "" {
		t.Fatalf("multi-value header must be ignored, got external_id %q", events[0].ExternalID)
	}
	if events[0].Tier != TierFirst {
		t.Fatalf("probe event tier = %q, want %q", events[0].Tier, TierFirst)
	}
	if _, err := h.store.GetBillingTask(context.Background(), h.account.ID, "gpt-test", persistence.BillingDay(h.clock.Now())); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("invalid client id must not create a billing task, err=%v", err)
	}
}
