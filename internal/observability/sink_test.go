package observability

// 这里只测事件底座本身（投递、丢弃、失败计数、Flush 语义）。
// 落库链路的端到端测试在 internal/httpapi/observability_sink_test.go：
// Sink 的存储实现必须放在 httpapi（否则 persistence → observability →
// persistence 形成 import 循环）。

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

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
func TestSinkErrorsAreCountedNotPropagated(t *testing.T) {
	Register(errorSink{})
	before := Failures()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	Emit(ctx, Event{Kind: KindProbeResult, TokenID: 1, Outcome: "healthy"})
	require.NoError(t, Flush(ctx))
	require.Greater(t, Failures(), before, "a failing batch must be counted")
}

// 未注册 Sink 时 Emit 是空操作，不 panic、不阻塞。
func TestEmitWithoutSinkIsANoOp(t *testing.T) {
	Close()
	require.NotPanics(t, func() {
		Emit(context.Background(), Event{Kind: KindProbeResult})
	})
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
