package persistence

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// 本文件的职责是「真实流量怎么说」的反向作用：
//
//  1. trafficVetoPoolFailure —— 探针把一次访问判成失败时，如果同一链路在探针期间
//     仍被真实流量成功使用过，说明坏的是探针的合成请求（比如 reasoning 模型被
//     max_tokens 截断），不是通道。此时失败降级为 retry，通道不摘路由。
//  2. reserveTrafficRegression —— 最近一次真实尝试是失败、而且这次的失败晚于行上的
//     最后一次证据时，说明通道的状态可能已经变了，值得花一次探测去确认（真实失败
//     比「证据快过期」更值得一次检查）。用 tested_at < last_failure_at 做去重：
//     确认过之后 tested_at 就晚于那次失败，不会每个 tick 重复触发。
//
// 两个函数都由 modelpool.go 的调度/提交路径调用，实现放在这里以保持调度主文件可读。

// trafficVetoPoolFailure 返回最终应该落库的 (status, code)。
//
// status 为 failed 且同一 (token, model, protocol) 在探针开始之后有成功业务流量时，
// 降级为 retry 并清空错误码：路由与 UI 都按「未确认」处理，而不是把一条正在服务的
// 链路摘掉。鉴权类失败（401/403/404/402）不降级——那是真实的上游拒绝，流量成功也
// 不能解释。
//
// 读不到流量证据、或者这个访问根本没有探测窗口（StartedAt 未设置，例如首次探测
// 那条不是由 ReservePoolWork 构造的访问）时一律保持原判：否决权需要「成功发生在
// 探针期间」这个证明，没有证明就不否决。
func trafficVetoPoolFailure(ctx context.Context, tx *sql.Tx, w PoolWork, status, code string, now time.Time) (string, string) {
	if status != "failed" {
		// 只有 failed 会被摘出路由，其余状态本来就不需要否决。
		return status, code
	}
	// 鉴权 / 模型 / 目录级失败是真实的上游拒绝：业务流量成功也不能把它解释成
	// 「探针请求形状的问题」。分级表只有一处来源（见 trafficVetoKeepsFailure）。
	if trafficVetoKeepsFailure(code) {
		return status, code
	}
	if tx == nil || w.TokenID <= 0 || w.Model == "" || w.Protocol == "" {
		return status, code
	}
	var successAt int64
	err := tx.QueryRowContext(ctx, `SELECT last_success_at FROM model_pool_traffic WHERE token_id=? AND model=? AND protocol=?`, w.TokenID, w.Model, w.Protocol).Scan(&successAt)
	if errors.Is(err, sql.ErrNoRows) {
		// 这条链路从来没有成功业务流量：没有可以否决这次失败的证据。
		return status, code
	}
	if err != nil {
		// 函数签名不返回 error，但查询失败不能被当成「没有流量」以外的含义：
		// 保持原判，把这次失败按探针自己的结论落库。
		return status, code
	}
	if w.StartedAt <= 0 {
		// 没有探针开始时间就没有可比较的窗口：无法断言成功发生在探针期间。
		return status, code
	}
	// 成功必须落在 (探针开始, 现在] 之间。晚于 now 的时间戳只可能是时钟偏斜，
	// 不构成证据。严格大于 StartedAt：同一秒内的成功无法区分先后，按「未证明」处理。
	if successAt > w.StartedAt && successAt <= now.Unix() {
		return "retry", ""
	}
	return status, code
}

// trafficVetoKeepsFailure 判断一次失败是否属于「真实的上游拒绝」，这类失败不允许
// 被业务流量否决。
//
// 代码表不在这里另立：鉴权/模型级沿用 ClassifyProbeFailure（modelpool.go 里探针
// 事件的唯一分级来源），目录级沿用 catalogFailure（整个 Key 的目录都不可信）。
// 巧合的是探针路径把所有非 2xx 折叠成这几种码（见 internal/modelpool 的
// errorCodeForStatus：401/403→upstream_auth_rejected，402→billing_required，
// 400/404/415/422→upstream_request_rejected），所以这张表覆盖了 hard rejection
// 的全部形态。
func trafficVetoKeepsFailure(code string) bool {
	switch ClassifyProbeFailure(0, code) {
	case FailureAccount, FailureModel:
		return true
	}
	return catalogFailure(code)
}

// reserveTrafficRegression 是「真实流量刚失败」这一档：只有在上一次真实尝试是失败、
// 且失败时间晚于行上的 tested_at（还没被确认过）时才挑中一条候选。
//
// 它不消耗任何新的预算概念：它只是让一次探测提前发生，仍然经过 admitProbe 的站点
// 门与退避判断。没有候选时把 w.Model 留空。
//
// 这里只做只读查询：真正的 next_at 由 CommitPoolProbe 写（和所有探测一样），所以
// 这个档不会因为「提前排了一次」而腐蚀证据时间线。
func reserveTrafficRegression(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time, window time.Duration) error {
	if window <= 0 || tx == nil || w == nil || w.TokenID <= 0 {
		// window<=0 是闸关闭的约定（与 trafficWindow 的负数语义一致）。
		return nil
	}
	// ft.last_failure_at>ft.last_success_at 是「最近一次真实结论是失败」；再要求
	// 失败晚于 p.tested_at，这次失败才还没被任何探测确认过——确认之后 tested_at
	// 就跳到失败之后，天然去抖，不会每个 tick 重复触发。
	//
	// 404/405 是「上游不支持这个协议」的发现结论，不是通道坏了：真流量打 404 更
	// 可能是调用方打错了端点，提前探测只会白花钱，因此排除。
	rows, err := tx.QueryContext(ctx, `SELECT p.model,p.protocol FROM model_pool_probes p
 JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model
 JOIN model_pool_traffic ft ON ft.token_id=p.token_id AND ft.model=p.model AND ft.protocol=p.protocol
 WHERE p.token_id=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0
 AND p.status IN ('passed','retry')
 AND ft.last_failure_at>ft.last_success_at
 AND ft.last_failure_at>?
 AND ft.last_failure_at>p.tested_at
 AND ft.last_failure_http NOT IN (404,405)
 ORDER BY ft.last_failure_at DESC,p.model,p.protocol`, w.TokenID, now.Add(-window).Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	return scanProbeCandidate(rows, w)
}
