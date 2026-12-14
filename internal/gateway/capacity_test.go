package gateway

import (
	"testing"
	"time"
)

// TestCapacityKeyInflight 覆盖 FR-DK-024：分发 Key 并发上限，0 = 无限制。
func TestCapacityKeyInflight(t *testing.T) {
	capacity := NewCapacity()
	for i := 0; i < 5; i++ {
		if !capacity.AcquireKey(1, 0) {
			t.Fatalf("0 应表示无限制")
		}
	}
	for i := 0; i < 5; i++ {
		capacity.ReleaseKey(1)
	}
	if got := capacity.KeyInflight(1); got != 0 {
		t.Fatalf("KeyInflight = %d, want 0", got)
	}

	if !capacity.AcquireKey(2, 2) || !capacity.AcquireKey(2, 2) {
		t.Fatalf("前两个请求应被允许")
	}
	if capacity.AcquireKey(2, 2) {
		t.Fatalf("超过 maxInflight 仍被允许")
	}
	capacity.ReleaseKey(2)
	if !capacity.AcquireKey(2, 2) {
		t.Fatalf("释放后应重新可用")
	}
	if got := capacity.KeyInflight(2); got != 2 {
		t.Fatalf("KeyInflight = %d, want 2", got)
	}
}

// TestCapacityTokenAndBusyTokens 覆盖 FR-DK-024/FR-RT-029：上游 Key 并发与
// BusyTokens 传给规划器以 upstream_concurrency_full 排除。
func TestCapacityTokenAndBusyTokens(t *testing.T) {
	capacity := NewCapacity()
	if busy := capacity.BusyTokens(); len(busy) != 0 {
		t.Fatalf("初始不应有 busy token: %+v", busy)
	}
	if !capacity.AcquireToken(7, 2) {
		t.Fatalf("第一个请求应被允许")
	}
	if busy := capacity.BusyTokens(); busy[7] {
		t.Fatalf("未达上限却被标记 busy")
	}
	if !capacity.AcquireToken(7, 2) {
		t.Fatalf("第二个请求应被允许")
	}
	if busy := capacity.BusyTokens(); !busy[7] {
		t.Fatalf("达到上限未标记 busy")
	}
	if capacity.AcquireToken(7, 2) {
		t.Fatalf("超过并发上限仍被允许")
	}
	capacity.ReleaseToken(7)
	if busy := capacity.BusyTokens(); busy[7] {
		t.Fatalf("释放一个名额后不应再 busy")
	}
	capacity.ReleaseToken(7)
	if got := capacity.TokenInflight(7); got != 0 {
		t.Fatalf("TokenInflight = %d, want 0", got)
	}
	if busy := capacity.BusyTokens(); busy[7] {
		t.Fatalf("没有在途请求时不应 busy")
	}

	// 0 表示无限制。
	for i := 0; i < 10; i++ {
		if !capacity.AcquireToken(8, 0) {
			t.Fatalf("0 应表示无限制")
		}
	}
}

// TestCapacityRPMWindow 覆盖 FR-DK-024：分发 Key 的 1 分钟滑动窗口。
func TestCapacityRPMWindow(t *testing.T) {
	capacity := NewCapacity()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	capacity.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if !capacity.AllowRPM(1, 3) {
			t.Fatalf("第 %d 个请求应被允许", i+1)
		}
	}
	if capacity.AllowRPM(1, 3) {
		t.Fatalf("超出 RPM 仍被允许")
	}
	if got := capacity.RPMUsed(1); got != 3 {
		t.Fatalf("RPMUsed = %d, want 3", got)
	}

	// 窗口滑过后旧记录失效。
	now = now.Add(61 * time.Second)
	if !capacity.AllowRPM(1, 3) {
		t.Fatalf("窗口滑过后应重新允许")
	}
	if got := capacity.RPMUsed(1); got != 1 {
		t.Fatalf("窗口滑过后 RPMUsed = %d, want 1", got)
	}

	// 0 = 无限制，不记录窗口。
	if !capacity.AllowRPM(2, 0) {
		t.Fatalf("0 应表示无限制")
	}
	if got := capacity.RPMUsed(2); got != 0 {
		t.Fatalf("无限制时不应记录窗口: %d", got)
	}
}

// TestCapacityConcurrentSafety 用并发压测确认计数不丢（-race 下也能跑）。
func TestCapacityConcurrentSafety(t *testing.T) {
	capacity := NewCapacity()
	const workers = 32
	done := make(chan struct{}, workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			if capacity.AcquireKey(1, 8) {
				defer capacity.ReleaseKey(1)
			}
			if capacity.AcquireToken(2, 4) {
				defer capacity.ReleaseToken(2)
			}
			capacity.AllowRPM(1, 1000)
			capacity.BusyTokens()
		}()
	}
	for i := 0; i < workers; i++ {
		<-done
	}
	if got := capacity.KeyInflight(1); got != 0 {
		t.Fatalf("KeyInflight 泄漏 = %d", got)
	}
	if got := capacity.TokenInflight(2); got != 0 {
		t.Fatalf("TokenInflight 泄漏 = %d", got)
	}
}
