// Package billing 实现本地额度（整数微单位）的预占与结算算术。
//
// 不变量（MH-SPEC-07 FR-BILL-013、MH-SPEC-05 FR-RT-033/035/036）：
//   - 金额全程 int64 微单位，**禁止 float**；倍率不是金额，可以留在浮点侧。
//   - 未知不等于 0：价格缺失/过期或上游未报用量 → 返回 nil + ErrPriceUnknown，
//     调用方保留预留（FR-RT-028），不得结算成 0。
//   - 真实免费（价格=0）是有效价格，费用就是 0。
//
// 单价口径：每百万 token 的微单位数（Prices.InputPerMillionMicro /
// OutputPerMillionMicro），与 domain.ChannelGatewaySettings 的字段一致。
package billing

import (
	"errors"
	"math"
	"math/bits"
	"time"

	"modelharbor/internal/domain"
)

// 单价的单位是"微单位 / 百万 token"。
const microsPerMillionTokens = uint64(1_000_000)

var (
	// ErrPriceUnknown 表示价格未知/无效/已过期，或用量未上报：费用无法确定。
	ErrPriceUnknown = errors.New("price unknown")
	// ErrCostOverflow 表示费用超出 int64 微单位可表示范围（对应错误码 cost_overflow）。
	ErrCostOverflow = errors.New("cost overflow")
)

// Prices 是渠道的最终单价快照（MH-SPEC-05 FR-RT-009/035）。
//
// 两个单价都必须存在才能进入选路（Ready），因为预占要同时估输入与输出；
// ValidUntil 为 nil 表示长期有效；PriceSource 只作为费用来源标记透传
// （actual_cost / rate_derived / quota_derived 之外的本地价格来源）。
type Prices struct {
	InputPerMillionMicro  *int64
	OutputPerMillionMicro *int64
	ValidUntil            *time.Time
	PriceSource           string
}

// Ready 判断价格能否用于本请求（MH-SPEC-05 FR-RT-009）：
// 两个单价都存在、非负、且价格未过期。0 是有效价格（免费渠道）。
func Ready(p Prices, now time.Time) bool {
	if p.InputPerMillionMicro == nil || p.OutputPerMillionMicro == nil {
		return false
	}
	if *p.InputPerMillionMicro < 0 || *p.OutputPerMillionMicro < 0 {
		return false
	}
	if p.ValidUntil != nil && !p.ValidUntil.After(now) {
		return false
	}
	return true
}

// Estimate 计算单次请求/尝试的预留金额（FR-RT-033）。
//
// 公式：cost = ceil(input × inputPrice / 1e6) + ceil(output × outputPrice / 1e6)。
//
//	tokens 为 0 的那一段按 0 计（即使该段价格未知），与"未知不等于 0"不冲突：
//	用量确实为 0，费用就是 0。非 0 用量 + 价格未知/过期 → nil, ErrPriceUnknown。
//
// 乘法用 128 位中间值，避免 tokens×price 先溢出、而 /1e6 后本可表示的误判；
// 只有最终商超出 int64 才返回 ErrCostOverflow。
func Estimate(inputTokens, outputTokens int64, p Prices, now time.Time) (*int64, error) {
	if inputTokens < 0 || outputTokens < 0 {
		// 负 token 是调用方 bug；不能猜成 0（会把费用算少），按"无法确定"处理。
		return nil, ErrPriceUnknown
	}
	inputCost, err := componentMicro(inputTokens, p.InputPerMillionMicro, p.ValidUntil, now)
	if err != nil {
		return nil, err
	}
	outputCost, err := componentMicro(outputTokens, p.OutputPerMillionMicro, p.ValidUntil, now)
	if err != nil {
		return nil, err
	}
	total, ok := addInt64(inputCost, outputCost)
	if !ok {
		return nil, ErrCostOverflow
	}
	return &total, nil
}

// Settle 用上游实报用量结算（FR-RT-035/036）。
//
// usage 必须同时带 prompt 与 completion 两个实报值；缺任意一个说明上游没给全，
// 返回 nil + ErrPriceUnknown，由调用方保留预留而不是结算成 0（FR-RT-028）。
// 指向 0 的实报值是合法输入（例如无输出的失败请求，费用确实为 0）。
func Settle(usage domain.Usage, p Prices, now time.Time) (*int64, error) {
	if usage.PromptTokens == nil || usage.CompletionTokens == nil {
		return nil, ErrPriceUnknown
	}
	return Estimate(*usage.PromptTokens, *usage.CompletionTokens, p, now)
}

// componentMicro 计算单段费用：tokens × 每百万微单位价，向上取整。
func componentMicro(tokens int64, pricePerMillion *int64, validUntil *time.Time, now time.Time) (int64, error) {
	if tokens == 0 {
		// 用量为 0 时价格是否已知不影响结果：0 token 的费用就是 0。
		return 0, nil
	}
	if pricePerMillion == nil || *pricePerMillion < 0 {
		return 0, ErrPriceUnknown
	}
	if validUntil != nil && !validUntil.After(now) {
		return 0, ErrPriceUnknown
	}
	return ceilDivideByMillion(uint64(tokens), uint64(*pricePerMillion))
}

// ceilDivideByMillion 计算 ceil(tokens×price / 1e6)，全程无浮点。
func ceilDivideByMillion(tokens, price uint64) (int64, error) {
	hi, lo := bits.Mul64(tokens, price)
	// 商超出 uint64（hi >= 除数）时 bits.Div64 会 panic，必须先判溢出。
	if hi >= microsPerMillionTokens {
		return 0, ErrCostOverflow
	}
	quotient, remainder := bits.Div64(hi, lo, microsPerMillionTokens)
	if remainder != 0 {
		if quotient == math.MaxUint64 {
			return 0, ErrCostOverflow
		}
		quotient++
	}
	if quotient > math.MaxInt64 {
		return 0, ErrCostOverflow
	}
	return int64(quotient), nil
}

// addInt64 做带溢出的 int64 加法；本包两段费用都非负。
func addInt64(a, b int64) (int64, bool) {
	sum := a + b
	if sum < a {
		return 0, false
	}
	return sum, true
}
