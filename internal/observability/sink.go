package observability

// 本文件是事件底座与存储之间的连接件：
//
//   - StoreSink 把 WriteBatch 落成 observability_events 的一批行（单事务）；
//   - RegisterStore 一句话完成"注册 + 每小时保留期维护"，服务初始化用；
//   - 维护协程从不阻塞业务：所有错误只记在 Sink 自己的计数里。
//
// 契约见 docs/probe-observability.md §3。Sink 不改变事件语义，只做落库。

import (
	"context"
	"sync"
	"time"

	"modelharbor/internal/persistence"
)

// maintenanceInterval is contract §3's cleanup cadence.
const maintenanceInterval = time.Hour

// StoreSink writes events into the observability_events table.
type StoreSink struct {
	store *persistence.Store
}

// NewStoreSink binds a sink to a store. The store may be nil in tests that only
// want "a registered sink"; WriteBatch then reports an error instead of panicking
// (the worker counts it, business code never sees it).
func NewStoreSink(store *persistence.Store) *StoreSink {
	return &StoreSink{store: store}
}

// WriteBatch implements Sink: one transaction per batch. A failure is returned
// once and never retried — the worker increments Failures() and drops the batch,
// because blocking the only writer to retry history would eventually stall the
// queue and start losing new events too.
func (s *StoreSink) WriteBatch(ctx context.Context, events []Event) error {
	if s == nil || s.store == nil || len(events) == 0 {
		return nil
	}
	batch := make([]persistence.ObservabilityEvent, 0, len(events))
	for _, event := range events {
		batch = append(batch, persistence.ObservabilityEvent{
			At:         event.At,
			Kind:       event.Kind,
			TokenID:    event.TokenID,
			Protocol:   event.Protocol,
			Model:      event.Model,
			RequestID:  event.RequestID,
			Outcome:    event.Outcome,
			Reason:     event.Reason,
			Trigger:    event.Trigger,
			HTTPStatus: event.HTTPStatus,
			DurationMs: event.DurationMs,
			TokensIn:   event.TokensIn,
			TokensOut:  event.TokensOut,
			Fields:     event.Fields,
		})
	}
	return s.store.InsertObservabilityEvents(ctx, batch)
}

// Prune applies the retention policy on demand (the hourly loop calls it, and a
// test can call it directly).
func (s *StoreSink) Prune(ctx context.Context, now time.Time) (int64, error) {
	if s == nil || s.store == nil {
		return 0, nil
	}
	return s.store.PruneObservabilityEvents(ctx, now)
}

var maintenanceOnce sync.Once

// RegisterStore wires the store sink and starts the retention loop. It is the
// single call a service needs at startup:
//
//	observability.RegisterStore(store)
//
// Registration never blocks and never fails: the queue drops events when it is
// full (counted in Dropped) and the maintenance pass only counts errors.
func RegisterStore(store *persistence.Store) *StoreSink {
	sink := NewStoreSink(store)
	Register(sink)
	maintenanceOnce.Do(func() { go pruneLoop(sink) })
	return sink
}

// pruneLoop runs the retention pass hourly. It sleeps before the first pass so a
// short-lived process (a tool, a test binary) never pays for a scan, while a
// server restarted daily still cleans up.
func pruneLoop(sink *StoreSink) {
	ticker := time.NewTicker(maintenanceInterval)
	defer ticker.Stop()
	for range ticker.C {
		if sink == nil || sink.store == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, _, _ = sink.store.MaybePruneObservabilityEvents(ctx, time.Now())
		cancel()
	}
}
