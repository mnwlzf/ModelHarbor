package domain

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func ratePtr(v float64) *float64 { return &v }

func TestWindowRatePrefersFreshLedgerRate(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	stale := now.Add(-LogRateFreshWindow - time.Hour).Format(time.RFC3339Nano)

	settings := TokenGatewaySettings{BillingSource: "sub2api_management_import", SnapshotRate: ratePtr(0.05), EffectiveRate: ratePtr(0.165)}
	settings.LogRate, settings.LogRateAt = ratePtr(0.12), fresh
	rate, source := settings.WindowRate(now)
	require.NotNil(t, rate)
	require.Equal(t, 0.12, *rate, "the ledger is the only source that reports what was charged")
	require.Equal(t, RateSourceLog, source)

	// A rate the provider applied longer ago than the trust window is no longer
	// evidence about today: the snapshot takes over.
	for _, at := range []string{stale, "not-a-time", ""} {
		settings.LogRateAt = at
		rate, source = settings.WindowRate(now)
		require.NotNil(t, rate, at)
		require.Equal(t, 0.05, *rate, at)
		require.Equal(t, RateSourceSnapshot, source, at)
	}

	// A ledger row without a rate says nothing and must not authorize.
	settings.LogRate, settings.LogRateAt = nil, ""
	settings.SnapshotRate = nil
	rate, source = settings.WindowRate(now)
	require.NotNil(t, rate)
	require.Equal(t, 0.165, *rate, "a confirmed per-key rate still speaks for keys the snapshot does not price")
	require.Equal(t, RateSourceEffective, source)

	settings.EffectiveRate = nil
	rate, source = settings.WindowRate(now)
	require.Nil(t, rate, "an unpriced key must never be admitted by a bound")
	require.Equal(t, "", source)
}

func TestWindowRateHonoursOperatorPinnedRate(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Minute).Format(time.RFC3339Nano)

	// A key the operator pinned keeps the pinned price: a snapshot that disagrees
	// must not silently overrule a decision the operator owns.
	manual := TokenGatewaySettings{BillingSource: "manual", SnapshotRate: ratePtr(0.1), EffectiveRate: ratePtr(0.5)}
	rate, source := manual.WindowRate(now)
	require.NotNil(t, rate)
	require.Equal(t, 0.5, *rate)
	require.Equal(t, RateSourceEffective, source)

	// What the provider actually charged still wins over a pinned expectation.
	manual.LogRate, manual.LogRateAt = ratePtr(0.2), fresh
	rate, source = manual.WindowRate(now)
	require.NotNil(t, rate)
	require.Equal(t, 0.2, *rate)
	require.Equal(t, RateSourceLog, source)

	// A manual key without a pinned rate is judged by the snapshot like any other.
	manual.LogRate, manual.LogRateAt, manual.EffectiveRate = nil, "", nil
	rate, source = manual.WindowRate(now)
	require.NotNil(t, rate)
	require.Equal(t, 0.1, *rate)
	require.Equal(t, RateSourceSnapshot, source)
}

func TestSnapshotWindowRateUsesOverrideAndPeak(t *testing.T) {
	base, override, peak := 1.0, 0.5, 2.0
	group := ManagementGroup{Rate: &base}
	require.Equal(t, 1.0, *SnapshotWindowRate(group))

	group.UserRate = &override
	require.Equal(t, 0.5, *SnapshotWindowRate(group), "a per-user override is the price this key pays")

	group.PeakEnabled, group.PeakRate = true, &peak
	require.Equal(t, 2.0, *SnapshotWindowRate(group), "a window must hold during peak hours too")

	group.PeakEnabled = false
	require.Equal(t, 0.5, *SnapshotWindowRate(group), "peak pricing that is off must not raise the basis")

	group.Rate, group.UserRate = nil, nil
	require.Nil(t, SnapshotWindowRate(group), "a group the snapshot does not price has no basis")

	broken := math.NaN()
	group.Rate, group.UserRate = &broken, nil
	require.Nil(t, SnapshotWindowRate(group), "an unusable number is missing evidence, not a price")
}

func TestSameRateAbsorbsFloatNoiseOnly(t *testing.T) {
	require.True(t, SameRate(0.1+0.2, 0.3))
	require.True(t, SameRate(0.05, 0.05))
	require.False(t, SameRate(0.05, 0.08), "a real price step must count as drift")
}
