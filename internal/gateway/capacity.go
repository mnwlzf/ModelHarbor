// Package gateway 实现转发主链路：鉴权 → 规划 → 预占 → 尝试 → SSE 中继 → 结算 → 落库。
//
// 需求编号：MH-SPEC-05 §3、§4.1–§4.5（FR-RT-015~040）、MH-SPEC-06 §2–§3.5。
// 不变量：不可知结果不重放（FR-RT-021/R4）；未知费用保留预留（FR-RT-028/FR-DK-030）；
// 金额只用 int64 微单位（FR-DK-027）；日志与响应不含上游错误原文/凭证/请求正文（NFR-SEC-010）。
package gateway

import (
	"sync"
	"time"
)

// rpmWindow 是 Key 级 RPM 的滑动窗口长度（MH-SPEC-03 FR-DK-024）。
const rpmWindow = time.Minute

// Capacity 是进程内的并发与 RPM 计数：
//   - 分发 Key 并发（KeyPolicy.MaxInflight）；
//   - 上游 Key（account_tokens）并发（TokenGatewaySettings.Concurrency）；
//   - 分发 Key 每分钟请求数（KeyPolicy.MaxRPM）。
//
// 所有上限 0 都表示"无限制"（FR-DK-024）；计数只用于运行时限流，
// 不参与模型可见性判定（FR-DK-031）。并发安全。
type Capacity struct {
	mu sync.Mutex

	keyInflight map[int64]int
	keyRPM      map[int64][]time.Time
	tokenflight map[int64]int
	tokenLimits map[int64]int

	now func() time.Time
}

// NewCapacity 返回空的容量计数器。
func NewCapacity() *Capacity {
	return &Capacity{
		keyInflight: make(map[int64]int),
		keyRPM:      make(map[int64][]time.Time),
		tokenflight: make(map[int64]int),
		tokenLimits: make(map[int64]int),
		now:         time.Now,
	}
}

// AcquireKey 尝试占用一个分发 Key 的并发名额；maxInflight<=0 表示不限制。
// 返回 false 表示已满，调用方应返回 429 key_limit_or_budget_exceeded。
func (c *Capacity) AcquireKey(keyID int64, maxInflight int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if maxInflight > 0 && c.keyInflight[keyID] >= maxInflight {
		return false
	}
	c.keyInflight[keyID]++
	return true
}

// ReleaseKey 归还分发 Key 的并发名额。
func (c *Capacity) ReleaseKey(keyID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.keyInflight[keyID]; n > 1 {
		c.keyInflight[keyID] = n - 1
	} else {
		delete(c.keyInflight, keyID)
	}
}

// KeyInflight 返回当前分发 Key 并发数（诊断/测试用）。
func (c *Capacity) KeyInflight(keyID int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.keyInflight[keyID]
}

// AllowRPM 判断并记录一次分发 Key 的请求（1 分钟滑动窗口）。
// maxRPM<=0 表示不限制；返回 false 表示超限，调用方应返回 429。
func (c *Capacity) AllowRPM(keyID int64, maxRPM int) bool {
	if maxRPM <= 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	cutoff := now.Add(-rpmWindow)
	window := c.keyRPM[keyID]
	// 丢弃窗口外的旧记录（切片按时间递增，找到第一个仍在窗口内的位置）。
	drop := 0
	for drop < len(window) && !window[drop].After(cutoff) {
		drop++
	}
	if drop > 0 {
		window = append(window[:0], window[drop:]...)
	}
	if len(window) >= maxRPM {
		c.keyRPM[keyID] = window
		return false
	}
	window = append(window, now)
	c.keyRPM[keyID] = window
	return true
}

// RPMUsed 返回分发 Key 在当前 1 分钟窗口内的请求数（诊断/测试用）。
func (c *Capacity) RPMUsed(keyID int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	cutoff := now.Add(-rpmWindow)
	window := c.keyRPM[keyID]
	n := 0
	for _, at := range window {
		if at.After(cutoff) {
			n++
		}
	}
	return n
}

// AcquireToken 尝试占用一个上游 Key 的并发名额；limit<=0 表示不限制（FR-DK-024）。
// 返回 false 表示已满：本次不转发，按 upstream_concurrency_full 记录尝试并换候选。
func (c *Capacity) AcquireToken(tokenID int64, limit int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if limit > 0 && c.tokenflight[tokenID] >= limit {
		// 记住上限，供 BusyTokens 判断"并发已满"（FR-DK-024 / FR-RT-029）。
		c.tokenLimits[tokenID] = limit
		return false
	}
	c.tokenflight[tokenID]++
	if limit > 0 {
		c.tokenLimits[tokenID] = limit
	}
	return true
}

// ReleaseToken 归还上游 Key 的并发名额。
func (c *Capacity) ReleaseToken(tokenID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.tokenflight[tokenID]; n > 1 {
		c.tokenflight[tokenID] = n - 1
		return
	}
	// 没有在途请求时不再保留计数与上限，BusyTokens 自然为 false。
	delete(c.tokenflight, tokenID)
	delete(c.tokenLimits, tokenID)
}

// TokenInflight 返回当前上游 Key 并发数（诊断/测试用）。
func (c *Capacity) TokenInflight(tokenID int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tokenflight[tokenID]
}

// TokenLoads 返回每个上游 Key 的当前在途数，传给 routing.Input.TokenInflight
// 作为 balanced 策略的负载项（plan-m3 §4.3 / FR-RT-011）。
//
// 包含并发上限 >0 与 =0（不限并发）的 token：只要当前 inflight>0 就出现；
// 没有在途请求的 token 不出现（规划器按 0 处理）。返回独立副本，调用方可安全读取。
func (c *Capacity) TokenLoads() map[int64]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[int64]int, len(c.tokenflight))
	for tokenID, inflight := range c.tokenflight {
		if inflight > 0 {
			out[tokenID] = inflight
		}
	}
	return out
}

// BusyTokens 返回"并发已满"的上游 Key 集合，传给 routing.Input.BusyTokens
// 让规划器以 upstream_concurrency_full 排除（FR-RT-029 / FR-DK-024）。
func (c *Capacity) BusyTokens() map[int64]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[int64]bool, len(c.tokenLimits))
	for tokenID, limit := range c.tokenLimits {
		if limit > 0 && c.tokenflight[tokenID] >= limit {
			out[tokenID] = true
		}
	}
	return out
}
