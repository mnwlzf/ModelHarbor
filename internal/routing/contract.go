package routing

import (
	"context"
	"time"

	"modelharbor/internal/domain"
)

// Input 是一次规划所需的全部请求侧事实（docs/plan-m3.md §4.1）。
type Input struct {
	Key            domain.KeyPolicy
	KeyID          int64
	Model          string
	ClientProtocol string
	InputTokens    int64
	OutputTokens   int64
	// RequestBody 是真实请求体（预演可缺省）；非空时用于转换可行性判定，
	// 缺省时转换候选只按协议对与证据判定（FR-PROTO-013 / FR-RT-013）。
	RequestBody []byte
	// Attempted 记录本次请求已经尝试过的链路，key = domain.CandidateKey(channelID, upstreamProtocol)；
	// 同一渠道的不同协议路径互不阻塞（FR-RT-016 / FR-POOL-032）。
	Attempted map[string]bool
	// BusyTokens 标记并发已满的上游 Key（FR-RT-029）。
	BusyTokens map[int64]bool
	// TokenInflight 是上游 Key 的在途数（balanced 的负载项；预演可缺省）。
	TokenInflight map[int64]int
	// Preview 表示这是一次预演（FR-RT-010）：与真实请求共用同一套判定与排序，
	// 但不推进轮转游标与 balanced 站点信用（不占轮询位置）。
	// 零值 false 为真实请求——网关调用方不传该字段即保持真实请求语义。
	Preview bool
	Now     time.Time
}

// Plan 是规划结果：全部候选（含排除原因）+ 是否降级兜底。
type Plan struct {
	Route      domain.Route
	Candidates []domain.Candidate
	Degraded   bool
	Settings   domain.RouteGatewaySettings
}

// Eligible 返回第一个可执行候选（若无则 ErrNoEligible）。
var ErrNoEligible = &NoEligibleError{}

type NoEligibleError struct{}

func (*NoEligibleError) Error() string { return "no eligible candidate" }

func (p Plan) First() (domain.Candidate, bool) {
	for _, c := range p.Candidates {
		if c.Reason == domain.ReasonEligible {
			return c, true
		}
	}
	return domain.Candidate{}, false
}

// Engine 是规划器契约；实现见 internal/routing/planner.go。
type Engine interface {
	Plan(ctx context.Context, in Input) (Plan, error)
}
