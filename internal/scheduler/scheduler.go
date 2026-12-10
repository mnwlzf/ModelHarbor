// Package scheduler 记录后台循环最近一次执行的状态。
//
// 项目里有 5 个进程内循环（账单对账、模型池维护、首批发现、凭证续期、管理端同步），
// 各自 time.NewTicker，外界看不到「它上次什么时候跑、跑成功没有」。这里只做观测：
// 不起 goroutine、不改间隔、不改变执行顺序，循环调用 Track 包住自己的一次 tick 即可。
//
// 为什么用包级注册表而不是给每个 worker 加字段：这些循环分散在 4 个包里，共享一张
// 注册表可以让管理端用一个接口回答「后台在跑什么」，而不必把 5 个实例都接到 Server 上。
// 记录的错误只保留分类（diagnostics.ErrorClass），不保留原文：错误文本可能含上游地址
// 或响应片段，管理端不需要它。
package scheduler

import (
	"sort"
	"sync"
	"time"

	"modelharbor/internal/diagnostics"
)

// Task 是一个循环的累计状态。LastRunAt 为零值表示从未执行过。
type Task struct {
	Name         string
	Every        time.Duration
	Runs         int64
	LastRunAt    time.Time
	LastError    string
	LastDuration time.Duration
}

var registry = struct {
	mu    sync.Mutex
	tasks map[string]*Task
}{tasks: map[string]*Task{}}

// Track 执行一次任务并记录结果，返回值就是 run 的错误。
// 调用方保留原有的日志与错误处理；这里只负责让管理端看得到。
func Track(name string, every time.Duration, run func() error) error {
	start := time.Now()
	err := run()
	elapsed := time.Since(start)

	registry.mu.Lock()
	defer registry.mu.Unlock()
	task := registry.tasks[name]
	if task == nil {
		task = &Task{Name: name}
		registry.tasks[name] = task
	}
	task.Every = every
	task.Runs++
	task.LastRunAt = start
	task.LastDuration = elapsed
	task.LastError = diagnostics.ErrorClass(err)
	return err
}

// Snapshot 返回按 Name 排序的副本；调用方修改返回值不会影响内部状态。
func Snapshot() []Task {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	out := make([]Task, 0, len(registry.tasks))
	for _, task := range registry.tasks {
		out = append(out, *task)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Reset 清空注册表，仅供测试使用：包级状态必须能在用例之间重置。
func Reset() {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	registry.tasks = map[string]*Task{}
}
