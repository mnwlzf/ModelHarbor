package domain

import (
	"math"
	"time"
)

// 倍率窗口取值（MH-SPEC-01 §4.2、MH-SPEC-03 FR-DK-023、MH-SPEC-02 FR-UP-018）。
//
// 取值顺序：24 小时内日志倍率 → 人工锁定倍率 → 快照倍率 → 实际有效倍率。
// 全无证据时返回 nil：设了窗口的分发 Key 视作超范围（未知不等于 0，不变量 1）。
// 基础倍率（groupRate）永远不直接参与窗口判定。

// LogRateFreshWindow 限制"实测日志倍率"的权威时长（24 小时）。
const LogRateFreshWindow = 24 * time.Hour

// 倍率来源（TokenGatewaySettings.WindowRate 的第二个返回值；API 只读展示用）。
const (
	RateSourceLog       = "log"
	RateSourceManual    = "manual"
	RateSourceSnapshot  = "snapshot"
	RateSourceEffective = "effective"
)

// rateEpsilon 是倍率比较的绝对容差：上游倍率是短十进制，只需吸收浮点误差。
const rateEpsilon = 1e-9

// SameRate 报告两个上游倍率是否表示同一价格（吸收浮点噪声，不放过真实步进）。
func SameRate(a, b float64) bool {
	return math.Abs(a-b) <= rateEpsilon
}

// LogRateFresh 报告实测日志倍率是否仍在信任窗口内。
// LogRateAt 是上游调用发生时间（不是匹配时间）；缺失/不可解析视为不新鲜（未知不放行）。
func LogRateFresh(logRateAt string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, logRateAt)
	if err != nil {
		return false
	}
	return now.Sub(at) <= LogRateFreshWindow
}

// WindowRate 返回倍率窗口判定应使用的倍率与来源（FR-DK-023）。
//   - 24h 内日志倍率（上游实际扣费依据）最权威；
//   - 人工锁定倍率 `manualRate` 次之（操作员明确决策）；
//   - 快照倍率 `snapshotRate`（最近一次管理同步，含用户覆盖/高峰）；
//   - 实际有效倍率 `effectiveRate`（现场核验）；
//   - 均无 → (nil, "")。
func (s TokenGatewaySettings) WindowRate(now time.Time) (*float64, string) {
	if s.LogRate != nil && LogRateFresh(s.LogRateAt, now) {
		v := *s.LogRate
		return &v, RateSourceLog
	}
	if s.ManualRate != nil {
		v := *s.ManualRate
		return &v, RateSourceManual
	}
	if s.SnapshotRate != nil {
		v := *s.SnapshotRate
		return &v, RateSourceSnapshot
	}
	if s.EffectiveRate != nil {
		v := *s.EffectiveRate
		return &v, RateSourceEffective
	}
	return nil, ""
}

// SnapshotWindowRate 从分组计算快照倍率（FR-UP-018）：
// 用户覆盖倍率优先，否则分组基础倍率；开启高峰时取更大的高峰倍率（窗口在高峰段也必须成立）。
// 分组无可用倍率 → nil。
func SnapshotWindowRate(group ManagementGroup) *float64 {
	price := group.Rate
	if group.UserRate != nil {
		price = group.UserRate
	}
	if price == nil || math.IsNaN(*price) || math.IsInf(*price, 0) || *price < 0 {
		return nil
	}
	out := *price
	if group.PeakEnabled && group.PeakRate != nil && *group.PeakRate > out &&
		!math.IsNaN(*group.PeakRate) && !math.IsInf(*group.PeakRate, 0) {
		out = *group.PeakRate
	}
	return &out
}

// BillingConfirmed 报告某 Key 的计费设置是否构成"已确认可计费证据"
// （FR-UP-032；用于同步后自动核验统计与"是否跳过再次核验"）：
//   - 人工来源（manual）恒为已确认（操作员权威，不是证据）；
//   - balance 需要实际有效倍率（只有模式没有价格不算确认）；
//   - subscription 按订阅计费，无需单价；
//   - 其余模式未知 → 未确认；
//   - 计费窗口必须存在且未过期。
func BillingConfirmed(settings TokenGatewaySettings, now time.Time) bool {
	if settings.BillingSource == BillingSourceManual {
		return true
	}
	switch settings.BillingMode {
	case BillingBalance:
		if settings.EffectiveRate == nil {
			return false
		}
	case BillingSubscription:
	default:
		return false
	}
	if settings.BillingValidUntil == nil || !settings.BillingValidUntil.After(now) {
		return false
	}
	return true
}
