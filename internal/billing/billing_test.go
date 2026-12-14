package billing

import (
	"errors"
	"math"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// now 固定一个时间点，避免测试依赖墙钟。
var now = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

func ptr(v int64) *int64 { return &v }

func prices(input, output int64) Prices {
	return Prices{
		InputPerMillionMicro:  ptr(input),
		OutputPerMillionMicro: ptr(output),
		PriceSource:           "manual",
	}
}

func costOf(t *testing.T, cost *int64, err error) int64 {
	t.Helper()
	if err != nil {
		t.Fatalf("想要费用，得到错误 %v", err)
	}
	if cost == nil {
		t.Fatalf("想要费用，得到 nil")
	}
	return *cost
}

// TestReady 校验价格可用性：未知/过期/负价不可用；0 是有效价格（免费）。
func TestReady(t *testing.T) {
	future := now.Add(24 * time.Hour)
	past := now.Add(-time.Second)
	cases := []struct {
		name string
		p    Prices
		want bool
	}{
		{"完整价格", prices(2_000_000, 3_000_000), true},
		{"零价是有效价格", prices(0, 0), true},
		{"缺输入价", Prices{OutputPerMillionMicro: ptr(3_000_000)}, false},
		{"缺输出价", Prices{InputPerMillionMicro: ptr(3_000_000)}, false},
		{"负价非法", prices(-1, 1_000_000), false},
		{"未过期", Prices{InputPerMillionMicro: ptr(1), OutputPerMillionMicro: ptr(1), ValidUntil: &future}, true},
		{"已过期", Prices{InputPerMillionMicro: ptr(1), OutputPerMillionMicro: ptr(1), ValidUntil: &past}, false},
		{"恰好到期视为过期", Prices{InputPerMillionMicro: ptr(1), OutputPerMillionMicro: ptr(1), ValidUntil: &now}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Ready(c.p, now); got != c.want {
				t.Errorf("Ready() = %v，想要 %v", got, c.want)
			}
		})
	}
}

// TestEstimateExact 用可整除的例子钉住公式：
// cost = input×inputPrice/1e6 + output×outputPrice/1e6（单位：微单位）。
func TestEstimateExact(t *testing.T) {
	p := prices(2_000_000, 3_000_000) // $2 / $3 每百万 token
	cases := []struct {
		name          string
		input, output int64
		want          int64
	}{
		{"1M 输入 token × $2", 1_000_000, 0, 2_000_000},
		{"1M 输出 token × $3", 0, 1_000_000, 3_000_000},
		{"输入输出相加", 1_000_000, 1_000_000, 5_000_000},
		{"零用量零费用", 0, 0, 0},
		{"1 token × $2（每 token 2 微单位）", 1, 0, 2},
		{"1000 token × $2", 1000, 0, 2_000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cost, err := Estimate(c.input, c.output, p, now)
			if got := costOf(t, cost, err); got != c.want {
				t.Errorf("Estimate(%d,%d) = %d，想要 %d", c.input, c.output, got, c.want)
			}
		})
	}
}

// TestEstimateCeil 验证向上取整：不足 1 微单位的费用也必须收 1 微单位，
// 否则大量小额请求会被算成免费（金额不浮点，但也不能被截断吃掉）。
func TestEstimateCeil(t *testing.T) {
	cases := []struct {
		name          string
		input, output int64
		inputPrice    int64
		outputPrice   int64
		want          int64
	}{
		{"1 token × 1.5 微单位/百万 → 1 微单位", 1, 0, 1_500_000, 0, 2},
		{"1 token × 1 微单位/百万 → 1", 1, 0, 1, 0, 1},
		{"3 token × 1 微单位/百万 → 1", 3, 0, 1, 0, 1},
		{"7 token × $3 → 21", 7, 0, 3_000_000, 0, 21},
		{"两段都取整", 1, 1, 1, 1, 2},
		{"刚好整除不额外 +1", 10, 0, 1_000_000, 0, 10},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cost, err := Estimate(c.input, c.output, prices(c.inputPrice, c.outputPrice), now)
			if got := costOf(t, cost, err); got != c.want {
				t.Errorf("Estimate = %d，想要 %d", got, c.want)
			}
		})
	}
}

// TestEstimateFreePrice 真实免费（价格 0）必须是 0，而不是"未知"。
func TestEstimateFreePrice(t *testing.T) {
	cost, err := Estimate(1_000_000, 1_000_000, prices(0, 0), now)
	if err != nil {
		t.Fatalf("免费价格不应报错: %v", err)
	}
	if cost == nil || *cost != 0 {
		t.Fatalf("免费价格费用应为 0，得到 %v", cost)
	}
	if !Ready(prices(0, 0), now) {
		t.Errorf("0 价渠道应可用（真实免费）")
	}
}

// TestEstimateUnknownPrice 未知价格 ≠ 0：非零用量必须返回 ErrPriceUnknown 与 nil。
func TestEstimateUnknownPrice(t *testing.T) {
	unknown := []Prices{
		{},                                      // 两个价都缺
		{InputPerMillionMicro: ptr(2_000_000)},  // 缺输出价
		{OutputPerMillionMicro: ptr(3_000_000)}, // 缺输入价
		{InputPerMillionMicro: ptr(-1), OutputPerMillionMicro: ptr(1)},
	}
	for _, p := range unknown {
		cost, err := Estimate(10, 20, p, now)
		if !errors.Is(err, ErrPriceUnknown) {
			t.Errorf("Prices%v: err = %v，想要 ErrPriceUnknown", p, err)
		}
		if cost != nil {
			t.Errorf("Prices%v: 未知价格必须返回 nil 费用，得到 %d", p, *cost)
		}
	}
	// 缺输入价但输入 token 为 0：输出段仍可算，不因为另一段缺失而全废。
	partial := Prices{OutputPerMillionMicro: ptr(3_000_000)}
	cost, err := Estimate(0, 10, partial, now)
	if got := costOf(t, cost, err); got != 30 {
		t.Errorf("Estimate(0,10) = %d，想要 30（10 token × $3）", got)
	}
	// 非零用量 + 未知价 → 明确失败。
	if _, err := Estimate(1, 0, partial, now); !errors.Is(err, ErrPriceUnknown) {
		t.Errorf("未知输入价 + 非零输入 token 应 ErrPriceUnknown，得到 %v", err)
	}
}

// TestEstimateExpiredPrice 过期价格不能再用（FR-RT-009）；但 0 用量与价格无关。
func TestEstimateExpiredPrice(t *testing.T) {
	past := now.Add(-time.Hour)
	p := Prices{InputPerMillionMicro: ptr(2_000_000), OutputPerMillionMicro: ptr(3_000_000), ValidUntil: &past}
	if _, err := Estimate(1, 1, p, now); !errors.Is(err, ErrPriceUnknown) {
		t.Errorf("过期价格应 ErrPriceUnknown，得到 %v", err)
	}
	if cost, err := Estimate(0, 0, p, now); err != nil || cost == nil || *cost != 0 {
		t.Errorf("0 用量 + 过期价格应得 0，得到 %v / %v", cost, err)
	}
}

// TestEstimateNegativeTokens 负 token 是调用方 bug，不能猜成 0（会少收费）。
func TestEstimateNegativeTokens(t *testing.T) {
	for _, in := range []int64{-1, -1_000_000} {
		if _, err := Estimate(in, 0, prices(1, 1), now); !errors.Is(err, ErrPriceUnknown) {
			t.Errorf("负输入 token 应 ErrPriceUnknown，得到 %v", err)
		}
		if _, err := Estimate(0, in, prices(1, 1), now); !errors.Is(err, ErrPriceUnknown) {
			t.Errorf("负输出 token 应 ErrPriceUnknown，得到 %v", err)
		}
	}
}

// TestEstimateOverflow 溢出必须报 ErrCostOverflow（网关映射 cost_overflow 原因码）。
func TestEstimateOverflow(t *testing.T) {
	// tokens × price 的 128 位中间值超出 uint64 商范围：9e18 × 2e6 / 1e6 = 1.8e19 > MaxInt64。
	if _, err := Estimate(math.MaxInt64, 0, prices(2_000_000, 0), now); !errors.Is(err, ErrCostOverflow) {
		t.Errorf("超大输入应 ErrCostOverflow，得到 %v", err)
	}
	// 两段各自合法、相加溢出。
	if _, err := Estimate(5_000_000_000_000_000_000, 5_000_000_000_000_000_000, prices(1_000_000, 1_000_000), now); !errors.Is(err, ErrCostOverflow) {
		t.Errorf("两段相加溢出应 ErrCostOverflow，得到 %v", err)
	}
	// 乘积超出 int64 但 /1e6 后仍可表示：必须成功，不能被误判为溢出。
	cost, err := Estimate(1_000_000_000_000_000, 0, prices(2_000_000, 0), now)
	if err != nil {
		t.Fatalf("乘积 2e21 但商 2e15 可表示，不该报错: %v", err)
	}
	if cost == nil || *cost != 2_000_000_000_000_000 {
		t.Errorf("Estimate = %v，想要 2000000000000000", cost)
	}
}

// TestSettle 验证结算（FR-RT-028/035）：无实报用量不能结算成 0。
func TestSettle(t *testing.T) {
	p := prices(2_000_000, 3_000_000)

	// 实报用量：input 100 / output 50 → 200 + 150 = 350 微单位。
	usage := domain.Usage{PromptTokens: ptr(100), CompletionTokens: ptr(50), Source: "upstream_reported"}
	cost, err := Settle(usage, p, now)
	if got := costOf(t, cost, err); got != 350 {
		t.Errorf("Settle = %d，想要 350", got)
	}

	// 实报 0 用量是有效输入（例如未产出内容的失败请求）。
	zero := domain.Usage{PromptTokens: ptr(0), CompletionTokens: ptr(0)}
	cost, err = Settle(zero, p, now)
	if got := costOf(t, cost, err); got != 0 {
		t.Errorf("零用量结算 = %d，想要 0", got)
	}

	// 无 usage / 只有一半：保留预留，返回 nil + ErrPriceUnknown。
	unknownUsages := []domain.Usage{
		{},
		{PromptTokens: ptr(100)},
		{CompletionTokens: ptr(50)},
		{TotalTokens: ptr(150)},
	}
	for _, u := range unknownUsages {
		cost, err := Settle(u, p, now)
		if !errors.Is(err, ErrPriceUnknown) {
			t.Errorf("Settle(%+v) err = %v，想要 ErrPriceUnknown", u, err)
		}
		if cost != nil {
			t.Errorf("Settle(%+v) 必须返回 nil（FR-RT-028），得到 %d", u, *cost)
		}
	}

	// 有 usage 但价格未知 → 同样 nil + ErrPriceUnknown。
	cost, err = Settle(usage, Prices{}, now)
	if !errors.Is(err, ErrPriceUnknown) || cost != nil {
		t.Errorf("未知价格结算 = (%v,%v)，想要 (nil, ErrPriceUnknown)", cost, err)
	}
}
