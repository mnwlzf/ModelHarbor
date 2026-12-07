package observability

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

func sinkTestStore(t *testing.T) *persistence.Store {
	t.Helper()
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "sink.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	return store
}

// Emit → 队列 → WriteBatch → observability_events。这条链是"没有观测就无法验收"
// 的唯一出口，所以它必须有一个真实的端到端测试。
func TestStoreSinkPersistsEmittedEvents(t *testing.T) {
	store := sinkTestStore(t)
	Register(NewStoreSink(store))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	at := time.Date(2026, 12, 7, 11, 12, 3, 0, time.Local)
	Emit(ctx, Event{Kind: KindProbeResult, At: at, TokenID: 8, Protocol: "chat", Model: "deepseek-v4-pro",
		Outcome: "healthy", Trigger: "cold_warm", HTTPStatus: 200, DurationMs: 812, TokensIn: 72, TokensOut: 3})
	Emit(ctx, Event{Kind: KindGateDecision, At: at, TokenID: 8, RequestID: "req_1", Protocol: "chat",
		Outcome: "chosen", Fields: map[string]any{"routeId": 3, "candidates": []any{}}})
	require.NoError(t, Flush(ctx), "flush must hand every queued event to the sink")

	items, _, err := store.ObservabilityEventPage(ctx, persistence.ObservabilityEventFilter{Limit: 10})
	require.NoError(t, err)
	require.EqualValues(t, 2, len(items), "both events must be on disk")
	probes, _, err := store.ObservabilityEventPage(ctx, persistence.ObservabilityEventFilter{Kind: KindProbeResult, Limit: 10})
	require.NoError(t, err)
	require.EqualValues(t, 1, len(probes))
	require.EqualValues(t, 8, probes[0].TokenID)
	require.Equal(t, "cold_warm", probes[0].Trigger)
	require.Equal(t, at.Unix(), probes[0].At.Unix())
	decisions, _, err := store.ObservabilityEventPage(ctx, persistence.ObservabilityEventFilter{Kind: KindGateDecision, Limit: 10})
	require.NoError(t, err)
	require.EqualValues(t, 1, len(decisions))
	require.EqualValues(t, float64(3), decisions[0].Fields["routeId"])
}

// 队列满时事件被丢弃并计数，Emit 绝不阻塞业务：这是契约 §2.1 的硬约束，也是
// /summary 里 droppedEvents 的来源。
func TestEmitDropsInsteadOfBlockingWhenTheQueueIsFull(t *testing.T) {
	release := make(chan struct{})
	blocked := &gateSink{release: release}
	Register(blocked)
	before := Dropped()
	ctx := context.Background()
	// The writer is parked in its first WriteBatch, so the queue fills up and the
	// remaining emits must fall through to the drop counter instead of waiting.
	for i := 0; i < queueSize+batchSize+512; i++ {
		Emit(ctx, Event{Kind: KindProbeResult, TokenID: 1, Outcome: "healthy"})
	}
	require.Greater(t, Dropped(), before, "a full queue must be counted in Dropped()")
	close(release)
	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, Flush(flushCtx))
}

// Sink 的错误只计数、不上抛、不 panic：观测写失败不能变成业务失败。
func TestStoreSinkErrorsAreCountedNotPropagated(t *testing.T) {
	Register(errorSink{})
	before := Failures()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	Emit(ctx, Event{Kind: KindProbeResult, TokenID: 1, Outcome: "healthy"})
	require.NoError(t, Flush(ctx))
	require.Greater(t, Failures(), before, "a failing batch must be counted")
}

// 一个没有绑定的存储（测试 / 工具链）必须安静地什么都不做。
func TestStoreSinkWithoutStoreIsANoOp(t *testing.T) {
	sink := NewStoreSink(nil)
	require.NoError(t, sink.WriteBatch(context.Background(), []Event{{Kind: KindProbeResult}}))
	count, err := sink.Prune(context.Background(), time.Now())
	require.NoError(t, err)
	require.EqualValues(t, 0, count)
}

type gateSink struct {
	release chan struct{}
	once    sync.Once
}

func (g *gateSink) WriteBatch(ctx context.Context, events []Event) error {
	g.once.Do(func() { <-g.release })
	return nil
}

type errorSink struct{}

func (errorSink) WriteBatch(ctx context.Context, events []Event) error {
	return errors.New("injected sink failure")
}
