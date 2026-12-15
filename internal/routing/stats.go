package routing

import (
	"context"
	"math"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

const (
	// historyStatsLimit 是策略统计读取的最近尝试条数（FR-RT-011）。
	historyStatsLimit = 50
	// costReliabilityFloor 是 cost_first 的平滑成功率门槛（FR-RT-014）。
	costReliabilityFloor = 0.90
	// successPriorSuccess / successPriorTotal 是冷启动先验 19/20（FR-RT-011）。
	successPriorSuccess = 19
	successPriorTotal   = 20
)

// 尝试状态词（与 proxy_attempts.status 一致；只用于统计口径判定）。
const (
	attemptStatusSucceeded      = "succeeded"
	attemptStatusFailed         = "failed"
	attemptStatusOutcomeUnknown = "outcome_unknown"
)

// pathStats 是某渠道 (upstreamProtocol, upstreamModel) 的统计口径（FR-RT-011）。
type pathStats struct {
	Samples       int
	SuccessRate   float64
	AverageTTFTMs float64
}

// historyLoader 按渠道缓存最近尝试记录；只有需要统计的策略才查库（每个渠道一次）。
type historyLoader struct {
	store *persistence.Store
	cache map[int64][]persistence.ChannelHistoryStat
}

// needsHistory 报告该策略是否需要历史统计：priority / round_robin / fair_share 不需要。
func needsHistory(strategy string) bool {
	switch strategy {
	case domain.StrategyCostFirst, domain.StrategyStable, domain.StrategyBalanced:
		return true
	default:
		return false
	}
}

func (l *historyLoader) rows(ctx context.Context, channelID int64) ([]persistence.ChannelHistoryStat, error) {
	if rows, ok := l.cache[channelID]; ok {
		return rows, nil
	}
	rows, err := l.store.ChannelHistoryStats(ctx, channelID, historyStatsLimit)
	if err != nil {
		return nil, err
	}
	l.cache[channelID] = rows
	return rows, nil
}

// applyStrategyFacts 按策略需要加载统计并写入候选的可解释字段
// （samples / successRate / averageTtftMs / score，FR-RT-011），
// 再应用 cost_first 准入门槛（FR-RT-014 在候选生成阶段判定）。
func (ec *evalContext) applyStrategyFacts(ctx context.Context, c *domain.Candidate, facts *tokenFacts, channel domain.RouteChannel) error {
	if !needsHistory(ec.strategy) {
		return nil
	}
	rows, err := ec.history.rows(ctx, channel.ID)
	if err != nil {
		return err
	}
	st := summarizeHistory(rows, c.UpstreamProtocol, c.UpstreamModel)
	c.Samples = st.Samples
	c.SuccessRate = st.SuccessRate
	c.AverageTTFTMs = st.AverageTTFTMs
	if ec.strategy == domain.StrategyCostFirst && c.Reason == domain.ReasonEligible {
		// FR-RT-014：无已知价格 / 平滑成功率 < 90% 时不可选（原因码可在预演与请求详情读到）。
		switch {
		case c.EstimatedMicro == nil:
			c.Reason = domain.ReasonCostRequiresKnownPrice
		case c.SuccessRate < costReliabilityFloor:
			c.Reason = domain.ReasonCostReliabilityBelowFloor
		}
	}
	if ec.strategy == domain.StrategyStable || ec.strategy == domain.StrategyBalanced {
		// FR-RT-011：balanced 用综合分排序；stable_first 把综合分作为末级排序依据。
		c.Score = balancedScore(c.SuccessRate, c.EstimatedMicro, c.AverageTTFTMs,
			ec.in.TokenInflight[c.TokenID], facts.settings.Concurrency)
	}
	return nil
}

// summarizeHistory 按候选的 (upstreamProtocol, upstreamModel) 过滤历史尝试并计算统计（FR-RT-011）：
//   - 计入：succeeded（成功）、outcome_unknown（失败）、failed 且 errorClass ∈
//     {network, timeout, upstream_error, invalid_response}；其中 HTTP 400/404/422 是上游明确拒绝，不计；
//   - 不计入：auth / rate_limit / protocol_unsupported / upstream_rejected / credential /
//     capacity / cancelled / storage 等渠道级或本地原因；
//   - SuccessRate = (success + 19) / (total + 20)；AverageTTFTMs 只取成功尝试的实报 ttftMs > 0
//     （失败/未知尝试的 TTFT 不进均值）；Samples = total。
//   - 统计只由需要样本的策略加载（见 needsHistory）；priority/round_robin/fair_share 不查库。
func summarizeHistory(rows []persistence.ChannelHistoryStat, upstreamProtocol, upstreamModel string) pathStats {
	success, total := 0, 0
	ttftSum := 0.0
	ttftCount := 0
	for _, row := range rows {
		if row.UpstreamProtocol != upstreamProtocol || row.UpstreamModel != upstreamModel {
			continue
		}
		switch row.Status {
		case attemptStatusSucceeded:
			success++
			total++
			if row.TTFTMS > 0 {
				ttftSum += float64(row.TTFTMS)
				ttftCount++
			}
		case attemptStatusOutcomeUnknown:
			total++
		case attemptStatusFailed:
			if row.HTTPStatus == 400 || row.HTTPStatus == 404 || row.HTTPStatus == 422 {
				continue
			}
			if countedErrorClass(row.ErrorClass) {
				total++
			}
		default:
			// cancelled 及其它状态不计入。
		}
	}
	st := pathStats{
		Samples:     total,
		SuccessRate: float64(success+successPriorSuccess) / float64(total+successPriorTotal),
	}
	if ttftCount > 0 {
		st.AverageTTFTMs = ttftSum / float64(ttftCount)
	}
	return st
}

// countedErrorClass 报告该错误分类是否计入成功率（渠道级/本地原因不计，plan-m3 §4.3）。
func countedErrorClass(class string) bool {
	switch class {
	case "network", "timeout", "upstream_error", "invalid_response":
		return true
	default:
		return false
	}
}

// balancedScore 是 FR-RT-011 的综合分公式：
//
//	Score = 0.5·SuccessRate³ + 0.25·costScore + 0.10·latency + 0.15·max(0, 1-load)
//
// costScore：未知价 0.4；否则 1/(1+EstimatedMicro/20000)。
// latency：无 TTFT 0.5；否则 1/(1+AverageTTFTMs/1000)。
// load：TokenInflight[token]/并发上限（上限<=0 时按 0）。
func balancedScore(successRate float64, estimatedMicro *int64, averageTTFTMs float64, inflight, concurrency int) float64 {
	costScore := 0.4
	if estimatedMicro != nil {
		costScore = 1 / (1 + float64(*estimatedMicro)/20000)
	}
	latency := 0.5
	if averageTTFTMs > 0 {
		latency = 1 / (1 + averageTTFTMs/1000)
	}
	load := 0.0
	if concurrency > 0 && inflight > 0 {
		load = float64(inflight) / float64(concurrency)
	}
	return 0.5*math.Pow(successRate, 3) + 0.25*costScore + 0.10*latency + 0.15*math.Max(0, 1-load)
}
