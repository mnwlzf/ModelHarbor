package domain

import (
	"math/big"
	"strings"
)

// The provider publishes one usage row per upstream call with a price split per
// token class. Those components are the only place the split exists: the total is
// their sum and the actual charge is the total times the row's rate multiplier.
// Keeping the identity checkable lets the log say why a local number and the
// provider ledger disagree instead of leaving the operator to guess.
const (
	// CostCheckOK means every identity the provider gave enough fields to verify
	// held within the provider's own rounding.
	CostCheckOK = "ok"
	// CostCheckIncomplete means at least one side of an identity was absent, so
	// nothing could be verified. It is not a failure.
	CostCheckIncomplete = "incomplete"
	// CostCheckComponentsMismatch means the cost components do not add up to the
	// listed (pre-multiplier) total the provider reported.
	CostCheckComponentsMismatch = "components_mismatch"
	// CostCheckRateMismatch means listed total times rate multiplier does not
	// reproduce the actual charge the provider reported.
	CostCheckRateMismatch = "rate_mismatch"
)

// costEpsilon is the absolute slack for one identity check. The provider prints
// each cost component with fewer decimals than the total, so an exact comparison
// would flag every row: components of 0.0005153039 are published as
// 0.0003271929 + 0.0001881109, which is 1e-10 short.
var costEpsilon = new(big.Rat).SetFrac64(1, 1000000000)

func parseCost(v *string) (*big.Rat, bool) {
	if v == nil {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(strings.TrimSpace(*v))
	if !ok || r.Sign() < 0 {
		return nil, false
	}
	return r, true
}

// costText keeps provider precision and trims the padding FloatString adds.
func costText(r *big.Rat) string {
	s := strings.TrimRight(strings.TrimRight(r.FloatString(18), "0"), ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

func sumCosts(parts ...*string) (*string, bool) {
	total := new(big.Rat)
	for _, part := range parts {
		v, ok := parseCost(part)
		if !ok {
			return nil, false
		}
		total.Add(total, v)
	}
	s := costText(total)
	return &s, true
}

func mulCosts(a *string, b *string) (*string, bool) {
	x, ok := parseCost(a)
	if !ok {
		return nil, false
	}
	y, ok := parseCost(b)
	if !ok {
		return nil, false
	}
	s := costText(new(big.Rat).Mul(x, y))
	return &s, true
}

func sameCost(want, got *big.Rat) bool {
	diff := new(big.Rat).Sub(want, got)
	if diff.Sign() < 0 {
		diff.Neg(diff)
	}
	limit := new(big.Rat).Set(costEpsilon)
	if want.Sign() != 0 {
		scaled := new(big.Rat).Mul(want, costEpsilon)
		if scaled.Sign() < 0 {
			scaled.Neg(scaled)
		}
		if scaled.Cmp(limit) > 0 {
			limit = scaled
		}
	}
	return diff.Cmp(limit) <= 0
}

// DeriveBillingCost completes a provider bill from the fields the provider did
// send, then classifies how well those fields agree:
//
//	inputCostUsd + outputCostUsd + cacheReadCostUsd + cacheCreationCostUsd
//	    = listedCostUsd
//	listedCostUsd × rateMultiplier = actualCostUsd
//
// A missing component stays missing: a partial split never produces a total.
// Amounts the provider reported are never overwritten, so the check is what
// exposes a disagreement instead of silently replacing it.
func DeriveBillingCost(b *UpstreamBilling) {
	if b == nil {
		return
	}
	components := []*string{b.InputCostUSD, b.OutputCostUSD, b.CacheReadCostUSD, b.CacheCreationCostUSD}
	if b.ListedCostUSD == nil {
		if sum, ok := sumCosts(components...); ok {
			b.ListedCostUSD = sum
		}
	}
	if b.ActualCostUSD == nil && b.ListedCostUSD != nil && b.RateMultiplier != nil {
		if v, ok := mulCosts(b.ListedCostUSD, b.RateMultiplier); ok {
			b.ActualCostUSD, b.CostSource = v, "rate_derived"
		}
	}
	b.CostCheck = billingCostCheck(b, components)
}

func billingCostCheck(b *UpstreamBilling, components []*string) string {
	checked := false
	if sum, ok := sumCosts(components...); ok && b.ListedCostUSD != nil {
		listed, ok := parseCost(b.ListedCostUSD)
		if !ok {
			return CostCheckIncomplete
		}
		checked = true
		got, _ := parseCost(sum)
		if !sameCost(listed, got) {
			return CostCheckComponentsMismatch
		}
	}
	if b.ListedCostUSD != nil && b.RateMultiplier != nil && b.ActualCostUSD != nil {
		derived, ok := mulCosts(b.ListedCostUSD, b.RateMultiplier)
		if !ok {
			return CostCheckIncomplete
		}
		actual, ok := parseCost(b.ActualCostUSD)
		if !ok {
			return CostCheckIncomplete
		}
		checked = true
		want, _ := parseCost(derived)
		if !sameCost(actual, want) {
			return CostCheckRateMismatch
		}
	}
	if !checked {
		return CostCheckIncomplete
	}
	return CostCheckOK
}
