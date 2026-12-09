package domain

import "testing"

func cost(v string) *string { return &v }

// The numbers below are one real Sub2API usage row: the provider publishes each
// token class price, the listed total and the charge after the group rate.
func realRow() UpstreamBilling {
	return UpstreamBilling{
		InputCostUSD:         cost("0.0003271929"),
		OutputCostUSD:        cost("0.0001881109"),
		CacheReadCostUSD:     cost("0"),
		CacheCreationCostUSD: cost("0"),
		ListedCostUSD:        cost("0.0005153039"),
		ActualCostUSD:        cost("0.0000412243"),
		RateMultiplier:       cost("0.08"),
	}
}

func TestDeriveBillingCostVerifiesProviderArithmetic(t *testing.T) {
	b := realRow()
	DeriveBillingCost(&b)
	if b.CostCheck != CostCheckOK {
		t.Fatalf("check=%q billing=%+v", b.CostCheck, b)
	}
	// A reported charge is never replaced by the derived one.
	if *b.ActualCostUSD != "0.0000412243" {
		t.Fatalf("actual=%v", *b.ActualCostUSD)
	}
}

func TestDeriveBillingCostFillsMissingTotalAndCharge(t *testing.T) {
	b := realRow()
	b.ListedCostUSD = nil
	b.ActualCostUSD = nil
	DeriveBillingCost(&b)
	if b.ListedCostUSD == nil || *b.ListedCostUSD != "0.0005153038" {
		t.Fatalf("listed=%v", b.ListedCostUSD)
	}
	if b.ActualCostUSD == nil || *b.ActualCostUSD != "0.000041224304" {
		t.Fatalf("actual=%v", b.ActualCostUSD)
	}
	if b.CostSource != "rate_derived" || b.CostCheck != CostCheckOK {
		t.Fatalf("source=%q check=%q", b.CostSource, b.CostCheck)
	}
}

// A partial split must not produce a total: the missing class may carry the bulk
// of the charge.
func TestDeriveBillingCostRefusesPartialSplit(t *testing.T) {
	b := UpstreamBilling{InputCostUSD: cost("0.5"), OutputCostUSD: cost("0.25"), RateMultiplier: cost("0.05")}
	DeriveBillingCost(&b)
	if b.ListedCostUSD != nil || b.ActualCostUSD != nil {
		t.Fatalf("partial split invented an amount: %+v", b)
	}
	if b.CostCheck != CostCheckIncomplete {
		t.Fatalf("check=%q", b.CostCheck)
	}
}

func TestDeriveBillingCostReportsMismatches(t *testing.T) {
	components := UpstreamBilling{
		InputCostUSD: cost("0.0003271929"), OutputCostUSD: cost("0.0001881109"),
		CacheReadCostUSD: cost("0"), CacheCreationCostUSD: cost("0"),
		ListedCostUSD: cost("0.0005153039"),
	}
	DeriveBillingCost(&components)
	if components.CostCheck != CostCheckOK {
		t.Fatalf("check=%q", components.CostCheck)
	}
	components.ListedCostUSD = cost("0.0006000000")
	DeriveBillingCost(&components)
	if components.CostCheck != CostCheckComponentsMismatch {
		t.Fatalf("check=%q", components.CostCheck)
	}

	rate := realRow()
	rate.ActualCostUSD = cost("0.0000515304") // a 0.10 rate, not the reported 0.08
	DeriveBillingCost(&rate)
	if rate.CostCheck != CostCheckRateMismatch {
		t.Fatalf("check=%q", rate.CostCheck)
	}
}

// The provider prints components with fewer decimals than the total, so the
// identity has to tolerate its own rounding instead of flagging every row.
func TestDeriveBillingCostToleratesProviderRounding(t *testing.T) {
	b := UpstreamBilling{
		InputCostUSD: cost("0.0000318"), OutputCostUSD: cost("0.0022812"),
		CacheReadCostUSD: cost("0.000000768"), CacheCreationCostUSD: cost("0"),
		ListedCostUSD:  cost("0.002313768"),
		ActualCostUSD:  cost("0.0001156884"),
		RateMultiplier: cost("0.05"),
	}
	DeriveBillingCost(&b)
	if b.CostCheck != CostCheckOK {
		t.Fatalf("check=%q", b.CostCheck)
	}
}

func TestDeriveBillingCostIgnoresEmptyBilling(t *testing.T) {
	b := UpstreamBilling{Status: "pending"}
	DeriveBillingCost(&b)
	if b.CostCheck != CostCheckIncomplete || b.ListedCostUSD != nil || b.ActualCostUSD != nil {
		t.Fatalf("pending row gained an amount: %+v", b)
	}
	DeriveBillingCost(nil)
}
