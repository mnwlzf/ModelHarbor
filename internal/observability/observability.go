// Package observability 是探测与准入流程的统一观测底座。
//
// 设计意图：业务代码只负责"发生了什么"，不关心"存在哪里、怎么查"。
// 调用方通过 Emit 投递一条事件，写入由注册的 Sink 在后台批量完成。
//
// 三条硬约束（都是为了避免观测反过来影响业务）：
//  1. Emit 永不阻塞：队列满时直接丢弃并计数，不等待、不重试；
//  2. Emit 永不 panic：Sink 的错误在 worker 里被吞掉并计数；
//  3. 未注册 Sink 时 Emit 是纯空操作 —— 单测、工具、CLI 不需要初始化存储。
//
// 事件契约（Kind/Outcome/Reason/Trigger 的取值）见 docs/probe-observability.md。
package observability

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Event 是一条观测记录。零值字段由写入方忽略，不影响事件本身。
type Event struct {
	Kind       string
	At         time.Time
	TokenID    int64
	Protocol   string
	Model      string
	RequestID  string
	Outcome    string
	Reason     string
	Trigger    string
	HTTPStatus int
	DurationMs int64
	TokensIn   int64
	TokensOut  int64
	Fields     map[string]any
}

// 事件类型常量。新增类型必须同时更新 docs/probe-observability.md。
const (
	KindProbeResult     = "probe.result"
	KindChannelState    = "channel.state"
	KindGateDecision    = "gate.decision"
	KindDegradeRetry    = "degrade.retry"
	KindCapabilityBlock = "capability.block"
	KindBudgetReject    = "budget.reject"
	KindBudgetPause     = "budget.pause"
	KindBudgetResume    = "budget.resume"
	// KindBillingRateDrift reports that a matched provider usage row charged a
	// rate the management snapshot does not report for that key.
	KindBillingRateDrift = "billing.rate_drift"
)

// Sink 负责把一批事件落到存储。实现方自己保证幂等与错误容忍。
type Sink interface {
	WriteBatch(ctx context.Context, events []Event) error
}

const (
	queueSize  = 2048
	batchSize  = 100
	flushEvery = 200 * time.Millisecond
)

var (
	mu      sync.Mutex
	sink    Sink
	queue   chan Event
	flushCh chan chan struct{}
	stopped chan struct{}
	wg      sync.WaitGroup
	running bool

	dropped atomic.Int64
	failed  atomic.Int64
)

// Register 绑定 Sink 并启动后台写入协程；重复调用会替换 Sink。
func Register(s Sink) {
	mu.Lock()
	sink = s
	if running {
		mu.Unlock()
		return
	}
	queue = make(chan Event, queueSize)
	flushCh = make(chan chan struct{}, 1)
	stopped = make(chan struct{})
	running = true
	q, f, st := queue, flushCh, stopped
	wg.Add(1)
	mu.Unlock()
	go run(q, f, st)
}

// Emit 投递一条事件，永不阻塞调用方。
func Emit(ctx context.Context, e Event) {
	mu.Lock()
	q := queue
	mu.Unlock()
	if q == nil {
		// 未注册 Sink：空操作。单测与一次性工具走这条路径。
		return
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	select {
	case q <- e:
	default:
		dropped.Add(1)
	}
}

// Flush 等后台把已入队的事件全部交给 Sink。仅供测试与优雅退出使用。
func Flush(ctx context.Context) error {
	mu.Lock()
	f := flushCh
	mu.Unlock()
	if f == nil {
		return nil
	}
	done := make(chan struct{})
	select {
	case f <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Dropped 返回因队列满被丢弃的事件数；summary 用它暴露"观测自身是否健康"。
func Dropped() int64 { return dropped.Load() }

// Failures 返回写入失败的批次数。
func Failures() int64 { return failed.Load() }

// Close 停止后台协程并把剩余事件刷出去；仅用于进程退出与测试。
func Close() {
	mu.Lock()
	if !running {
		mu.Unlock()
		return
	}
	running = false
	st := stopped
	close(st)
	queue = nil
	flushCh = nil
	mu.Unlock()
	wg.Wait()
}

func run(q <-chan Event, flushCh <-chan chan struct{}, stop <-chan struct{}) {
	defer wg.Done()
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	batch := make([]Event, 0, batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		mu.Lock()
		s := sink
		mu.Unlock()
		if s != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := s.WriteBatch(ctx, batch); err != nil {
				failed.Add(1)
			}
			cancel()
		}
		batch = batch[:0]
	}
	for {
		select {
		case e := <-q:
			batch = append(batch, e)
			if len(batch) >= batchSize {
				flush()
			}
		case done := <-flushCh:
			// 先把队列里剩下的都取干净，避免 Flush 返回后还有残留。
			for {
				select {
				case e := <-q:
					batch = append(batch, e)
					continue
				default:
				}
				break
			}
			flush()
			close(done)
		case <-ticker.C:
			flush()
		case <-stop:
			for {
				select {
				case e := <-q:
					batch = append(batch, e)
					continue
				default:
				}
				break
			}
			flush()
			return
		}
	}
}
