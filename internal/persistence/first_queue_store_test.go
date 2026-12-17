package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 首探独立队列（表、预算、租约）的持久层回归测试（FR-POOL-038；DEC-014）。

func TestFirstQueueEnsureAndSave(t *testing.T) {
	store, token := openProbeSettingsStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	ttl := 24 * time.Hour

	if err := store.EnsureFirstProbe(ctx, token.ID, "m", domain.ProtocolChat, now, ttl); err != nil {
		t.Fatalf("ensure first probe: %v", err)
	}
	// 幂等：重复入队不重置已有行。
	if err := store.EnsureFirstProbe(ctx, token.ID, "m", domain.ProtocolChat, now.Add(time.Hour), ttl); err != nil {
		t.Fatalf("ensure first probe again: %v", err)
	}
	items, err := store.ListFirstQueueByToken(ctx, token.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("queue items = %+v err=%v", items, err)
	}
	item := items[0]
	if item.Status != domain.FirstQueuePending || item.Attempts != 0 {
		t.Fatalf("queue item = %s/%d, want pending/0", item.Status, item.Attempts)
	}
	if !item.EnqueuedAt.Equal(now) {
		t.Fatalf("enqueued_at = %s, want %s (重复入队不得重置)", item.EnqueuedAt, now)
	}
	if d := item.ExpiresAt.Sub(now); d < 23*time.Hour || d > 25*time.Hour {
		t.Fatalf("expires_at in %s, want ~24h", d)
	}
	probe, err := store.GetProbe(ctx, token.ID, "m", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe row missing: %v", err)
	}
	if probe.Status != domain.ProbePending || probe.Owner != domain.ProbeOwnerFirst {
		t.Fatalf("probe = %s/%s, want pending/first", probe.Status, probe.Owner)
	}

	item.Status = domain.FirstQueueFailed
	item.Attempts = 2
	item.NextAt = now.Add(10 * time.Minute)
	item.LastError = "upstream_server_error"
	if err := store.SaveFirstQueueItem(ctx, item); err != nil {
		t.Fatalf("save queue item: %v", err)
	}
	items, err = store.ListFirstQueueByToken(ctx, token.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("queue items = %+v err=%v", items, err)
	}
	if items[0].Status != domain.FirstQueueFailed || items[0].Attempts != 2 || items[0].LastError != "upstream_server_error" {
		t.Fatalf("saved item = %+v", items[0])
	}
}

func TestRequeueExpiredFirstProbeOnlyWhenExpired(t *testing.T) {
	store, token := openProbeSettingsStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	if err := store.EnsureFirstProbe(ctx, token.ID, "m", domain.ProtocolChat, now, time.Hour); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	// 未过期：重入队不得重置尝试次数。
	items, _ := store.ListFirstQueueByToken(ctx, token.ID)
	items[0].Status = domain.FirstQueueFailed
	items[0].Attempts = 2
	if err := store.SaveFirstQueueItem(ctx, items[0]); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := store.RequeueExpiredFirstProbe(ctx, token.ID, "m", domain.ProtocolChat, now, time.Hour); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	items, _ = store.ListFirstQueueByToken(ctx, token.ID)
	if items[0].Status != domain.FirstQueueFailed || items[0].Attempts != 2 {
		t.Fatalf("non-expired row must stay untouched, got %+v", items[0])
	}

	// 过期后重入队：状态与尝试次数复位，有效期重新计算。
	items[0].Status = domain.FirstQueueExpired
	if err := store.SaveFirstQueueItem(ctx, items[0]); err != nil {
		t.Fatalf("save expired: %v", err)
	}
	if err := store.RequeueExpiredFirstProbe(ctx, token.ID, "m", domain.ProtocolChat, now, 2*time.Hour); err != nil {
		t.Fatalf("requeue expired: %v", err)
	}
	items, _ = store.ListFirstQueueByToken(ctx, token.ID)
	if items[0].Status != domain.FirstQueuePending || items[0].Attempts != 0 {
		t.Fatalf("expired row must be requeued, got %+v", items[0])
	}
	if d := items[0].ExpiresAt.Sub(now); d < 90*time.Minute || d > 130*time.Minute {
		t.Fatalf("expires_at in %s, want ~2h", d)
	}
}

func TestFirstQueueDeleteAndBudgets(t *testing.T) {
	store, token := openProbeSettingsStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	if err := store.EnsureFirstProbe(ctx, token.ID, "m", domain.ProtocolChat, now, time.Hour); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := store.DeleteFirstQueueByToken(ctx, token.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	items, err := store.ListFirstQueueByToken(ctx, token.ID)
	if err != nil || len(items) != 0 {
		t.Fatalf("queue must be empty after delete, got %+v err=%v", items, err)
	}

	origin := "site:1"
	if n, err := store.CountFirstReads(ctx, origin, "probe", now.Add(-time.Minute)); err != nil || n != 0 {
		t.Fatalf("count first reads = %d err=%v, want 0", n, err)
	}
	if err := store.AddFirstRead(ctx, origin, "probe", now, 2); err != nil {
		t.Fatalf("add first read: %v", err)
	}
	if err := store.AddFirstRead(ctx, origin, "probe", now.Add(-2*time.Hour), 5); err != nil {
		t.Fatalf("add first read: %v", err)
	}
	if n, err := store.CountFirstReads(ctx, origin, "probe", now.Add(-time.Minute)); err != nil || n != 2 {
		t.Fatalf("count first reads = %d err=%v, want 2 (窗口外不计)", n, err)
	}

	acquired, err := store.AcquireFirstLease(ctx, token.ID, now.Add(5*time.Minute))
	if err != nil || !acquired {
		t.Fatalf("acquire first lease: acquired=%v err=%v", acquired, err)
	}
	acquired, err = store.AcquireFirstLease(ctx, token.ID, now.Add(5*time.Minute))
	if err != nil || acquired {
		t.Fatalf("second acquire must fail while lease is held: acquired=%v err=%v", acquired, err)
	}
	if err := store.ReleaseFirstLease(ctx, token.ID); err != nil {
		t.Fatalf("release first lease: %v", err)
	}
	acquired, err = store.AcquireFirstLease(ctx, token.ID, now.Add(5*time.Minute))
	if err != nil || !acquired {
		t.Fatalf("acquire after release: acquired=%v err=%v", acquired, err)
	}
}
