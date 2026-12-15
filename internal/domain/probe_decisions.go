package domain

import "time"

// ProbeDecision 是 model_pool_probe_decisions 的一行只读视图（MH-SPEC-04 FR-POOL-022/034）。
//
// 调度器每次 tick 只要看过某个上游 Key，就落一条决策：发起哪一档探测，或为什么跳过。
// 探测时间线把决策与探测事件按 at 合并展示，因此这里是"事件之外的另一半"。
type ProbeDecision struct {
	TokenID  int64     `json:"tokenId"`
	Decision string    `json:"decision"`
	Reason   string    `json:"reason,omitempty"`
	Tier     string    `json:"tier,omitempty"`
	At       time.Time `json:"at"`
}
