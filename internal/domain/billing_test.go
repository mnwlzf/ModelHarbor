package domain

import "testing"

func TestDecimalHelpers(t *testing.T) {
	// 精确求和：0.0002663967 + 0.0000000001 = 0.0002663968（float 会丢精度）
	a, b := "0.0002663967", "0.0000000001"
	sum, ok := SumCosts(&a, &b)
	if !ok || sum == nil || *sum != "0.0002663968" {
		t.Fatalf("SumCosts = %v, %v; want 0.0002663968", sum, ok)
	}
	// 未知不补 0：任一缺失整段未知
	if got, ok := SumCosts(&a, nil); ok || got != nil {
		t.Fatalf("SumCosts with nil = %v, %v; want nil,false", got, ok)
	}
	// 真实 0 是有效值
	zero := "0"
	if got, ok := SumCosts(&zero, &zero); !ok || got == nil || *got != "0" {
		t.Fatalf("SumCosts zero = %v, %v; want 0", got, ok)
	}
}

func TestMulDivCosts(t *testing.T) {
	listed, rate := "0.0000334", "0.05"
	got, ok := MulCosts(&listed, &rate)
	if !ok || got == nil || *got != "0.00000167" {
		t.Fatalf("MulCosts = %v, %v; want 0.00000167", got, ok)
	}
	if _, ok := MulCosts(&listed, nil); ok {
		t.Fatal("MulCosts with nil should fail")
	}
	zero := "0"
	if _, ok := DivCosts(&listed, &zero); ok {
		t.Fatal("DivCosts by zero should fail")
	}
	ratio, ok := DivCosts(&rate, &listed)
	if !ok || ratio == nil || *ratio == "" {
		t.Fatalf("DivCosts = %v, %v", ratio, ok)
	}
}

func TestNormalizeDecimalString(t *testing.T) {
	got, err := NormalizeDecimalString("7.68e-7")
	if err != nil || got == nil || *got != "0.000000768" {
		t.Fatalf("NormalizeDecimalString = %v, %v", got, err)
	}
	if _, err := NormalizeDecimalString("-0.1"); err == nil {
		t.Fatal("negative decimal should be rejected")
	}
	if _, err := NormalizeDecimalString("abc"); err == nil {
		t.Fatal("invalid decimal should be rejected")
	}
}

func TestDeriveBillingCostIdentities(t *testing.T) {
	cost := func(s string) *string { return &s }
	// 四段之和 = 标准费用；标准费用 × 倍率 = 实际费用
	b := UpstreamBilling{
		InputCostUSD: cost("0.0003271929"), OutputCostUSD: cost("0.0001881109"),
		CacheReadCostUSD: cost("0.0000000000"), CacheCreationCostUSD: cost("0"),
		RateMultiplier: cost("0.05"),
	}
	DeriveBillingCost(&b)
	if b.ListedCostUSD == nil || *b.ListedCostUSD != "0.0005153038" {
		t.Fatalf("listed = %v, want derived 0.0005153038", b.ListedCostUSD)
	}
	if b.ActualCostUSD == nil || *b.ActualCostUSD != "0.00002576519" {
		t.Fatalf("actual = %v, want 0.00002576519", b.ActualCostUSD)
	}
	if b.CostSource != CostSourceRateDerived {
		t.Fatalf("costSource = %q, want %q", b.CostSource, CostSourceRateDerived)
	}
	if b.CostCheck != CostCheckOK {
		t.Fatalf("costCheck = %q, want ok", b.CostCheck)
	}

	// 上游报出的金额不被改写；不一致只标记
	b2 := UpstreamBilling{
		InputCostUSD: cost("0.5"), OutputCostUSD: cost("0.25"),
		CacheReadCostUSD: cost("0"), CacheCreationCostUSD: cost("0"),
		ListedCostUSD: cost("1.00"), RateMultiplier: cost("1"), ActualCostUSD: cost("1.00"),
	}
	DeriveBillingCost(&b2)
	if b2.CostCheck != CostCheckComponentsMismatch {
		t.Fatalf("costCheck = %q, want components_mismatch", b2.CostCheck)
	}
	if *b2.ListedCostUSD != "1.00" || *b2.ActualCostUSD != "1.00" {
		t.Fatalf("reported amounts must not be rewritten: %v %v", b2.ListedCostUSD, b2.ActualCostUSD)
	}

	// 缺段 → incomplete，不拼出总额
	b3 := UpstreamBilling{InputCostUSD: cost("0.5")}
	DeriveBillingCost(&b3)
	if b3.ListedCostUSD != nil || b3.CostCheck != CostCheckIncomplete {
		t.Fatalf("incomplete row: listed=%v check=%q", b3.ListedCostUSD, b3.CostCheck)
	}
}

func TestSub2APIBillingRequestID(t *testing.T) {
	if got := Sub2APIBillingRequestID(" abc "); got != "client:abc" {
		t.Fatalf("got %q", got)
	}
	if got := Sub2APIBillingRequestID("  "); got != "" {
		t.Fatalf("empty id must stay empty, got %q", got)
	}
}
