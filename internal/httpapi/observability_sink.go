package httpapi

// 本文件是观测事件底座与存储之间的连接件。
//
// 放在 httpapi 而不是 observability：`observability` 必须是叶子包（持久化层要
// 用它投递事件），而 Sink 的落库实现需要 `persistence`，两者放在同一个包里会
// 形成 import 循环（persistence → observability → persistence）。
//
// 方向因此固定为：httpapi → persistence → observability。

import (
	"context"
	"sync"
	"time"

	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
)

// maintenanceInterval 是契约 §3 的清理节拍。
const maintenanceInterval = time.Hour

// observabilitySink 把一批事件落成 observability_events 的一批行（单事务）。
type observabilitySink struct {
	store *persistence.Store
}

// WriteBatch 实现 observability.Sink。失败只返回一次、不重试：观测写入失败
// 不能反过来拖慢业务，worker 只会计入失败数。
func (s *observabilitySink) WriteBatch(ctx context.Context, events []observability.Event) error {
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

// Prune 立即执行一次保留期清理（小时循环会调用它，测试也可直接调用）。
func (s *observabilitySink) Prune(ctx context.Context, now time.Time) (int64, error) {
	if s == nil || s.store == nil {
		return 0, nil
	}
	return s.store.PruneObservabilityEvents(ctx, now)
}

var observabilityMaintenance sync.Once

// registerObservabilitySink 绑定 Sink 并启动保留期循环。注册永不阻塞、永不失败。
func registerObservabilitySink(store *persistence.Store) *observabilitySink {
	sink := &observabilitySink{store: store}
	observability.Register(sink)
	observabilityMaintenance.Do(func() { go observabilityPruneLoop(sink) })
	return sink
}

// observabilityPruneLoop 每小时清理一次；先睡后扫，短命进程（工具、测试二进制）
// 不会为此付出一次扫表，每天重启的服务仍能正常清理。
func observabilityPruneLoop(sink *observabilitySink) {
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
