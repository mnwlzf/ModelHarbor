package domain

import (
	"math"
	"time"
)

// LogRateFreshWindow bounds how long a rate proved by the provider's own usage
// ledger stays authoritative for a downstream key's rate window.
//
// The ledger rate is a point-in-time fact: it describes one upstream call. While
// the key keeps serving, new matched rows refresh it; once it stops, nothing
// does. A stale number must fall back to the snapshot instead of authorizing a
// key forever on a price the upstream may have changed since.
const LogRateFreshWindow = 24 * time.Hour

// Rate sources reported by TokenGatewaySettings.WindowRate, most authoritative
// first. They are part of the API surface: decision snapshots and the upstream
// key list carry them so an operator can see which number decided a request.
const (
	// RateSourceLog is the rate the provider actually applied to the latest
	// matched usage row of this key.
	RateSourceLog = "log"
	// RateSourceSnapshot is the rate the last management snapshot reports for the
	// key's group.
	RateSourceSnapshot = "snapshot"
	// RateSourceEffective is the per-key rate confirmed by an upstream billing
	// inspection. It only applies to keys whose snapshot rate is unknown.
	RateSourceEffective = "effective"
)

// rateEpsilon is the absolute slack for comparing two upstream rates. Upstream
// prints rates as short decimals (0.05, 0.165), so the comparison only has to
// absorb float rounding — never a real price step.
const rateEpsilon = 1e-9

// SameRate reports whether two upstream rates are the same price. A drift check
// must not fire on float noise, and a rate window must not admit a key whose
// price differs by a real step.
func SameRate(a, b float64) bool {
	return math.Abs(a-b) <= rateEpsilon
}

// WindowRate returns the rate a downstream key's min/max rate window is compared
// against, and where that number came from. A nil rate means "unknown", which a
// window treats as out of range: an unpriced key is never admitted by a bound.
//
// Order: the provider ledger wins while it is fresh, because it is the only
// source that reports what was actually charged. A key whose billing settings
// the operator pinned is then judged by that pinned price — the snapshot must
// not silently overrule a decision the operator owns. The management snapshot is
// the fallback an operator can always see, and a per-key inspection only speaks
// for keys the snapshot does not price.
func (s TokenGatewaySettings) WindowRate(now time.Time) (*float64, string) {
	if s.LogRate != nil && LogRateFresh(s.LogRateAt, now) {
		return s.LogRate, RateSourceLog
	}
	if s.BillingSource == "manual" && s.EffectiveRate != nil {
		return s.EffectiveRate, RateSourceEffective
	}
	if s.SnapshotRate != nil {
		return s.SnapshotRate, RateSourceSnapshot
	}
	if s.EffectiveRate != nil {
		return s.EffectiveRate, RateSourceEffective
	}
	return nil, ""
}

// LogRateFresh reports whether a ledger rate is still inside its trust window.
// LogRateAt is the time of the upstream call the rate was read from, not the
// time ModelHarbor matched it: a backlog row matched today still describes a
// price the upstream applied days ago. An unparsable or missing time is never
// fresh — unknown evidence must not authorize.
func LogRateFresh(logRateAt string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, logRateAt)
	if err != nil {
		return false
	}
	return now.Sub(at) <= LogRateFreshWindow
}

// SnapshotWindowRate is the rate a management snapshot reports for a group when
// that number is used as a rate-window basis: the per-user override when the
// upstream has one, otherwise the group rate, raised to the peak multiplier
// while peak pricing is enabled — a window must hold during peak hours too.
// Groups the snapshot does not price return nil.
func SnapshotWindowRate(group ManagementGroup) *float64 {
	price := group.Rate
	if group.UserRate != nil {
		price = group.UserRate
	}
	if price == nil || math.IsNaN(*price) || math.IsInf(*price, 0) || *price < 0 {
		return nil
	}
	out := *price
	if group.PeakEnabled && group.PeakRate != nil && *group.PeakRate > out && !math.IsNaN(*group.PeakRate) && !math.IsInf(*group.PeakRate, 0) {
		out = *group.PeakRate
	}
	return &out
}
