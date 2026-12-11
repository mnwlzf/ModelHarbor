package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

func ptrFloat64(v float64) *float64 { return &v }

// recordRate runs one matched ledger row through the rate recorder inside its own
// transaction, the way billing reconciliation does.
func recordRate(t *testing.T, s *Store, account, token int64, rate float64, occurred, matched time.Time) (RateDrift, bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	drift, written, err := recordTokenLogRate(ctx, tx, account, token, rate, occurred.Unix(), matched, "request-1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return drift, written
}

func TestRecordTokenLogRateReportsDriftOnceAndKeepsNewestRow(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	snapshot := 0.05
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: &snapshot,
		ValidUntil: now.Add(time.Hour).Format(time.RFC3339),
	}))

	drift, written := recordRate(t, s, account, token, 0.12, now.Add(-time.Minute), now)
	require.True(t, written)
	require.True(t, drift.Drift, "a ledger row the snapshot contradicts must be reported")
	require.True(t, drift.GateCreated, "the first disagreement schedules a snapshot refresh")
	require.True(t, drift.RateChanged)
	require.Equal(t, snapshot, drift.SnapshotRate)
	require.Equal(t, 0.12, drift.LogRate)

	// The same disagreement repeats on every matched row: neither the event nor
	// the schedule may be re-armed by it.
	drift, written = recordRate(t, s, account, token, 0.12, now.Add(-30*time.Second), now)
	require.True(t, written)
	require.True(t, drift.Drift)
	require.False(t, drift.GateCreated)
	require.False(t, drift.RateChanged)

	// An older row that matches later must not replace the newer rate.
	_, written = recordRate(t, s, account, token, 0.08, now.Add(-time.Hour), now)
	require.False(t, written)
	got, err := s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	require.NotNil(t, got.LogRate)
	require.Equal(t, 0.12, *got.LogRate)
	require.Equal(t, now.Add(-30*time.Second).UTC().Format(time.RFC3339Nano), got.LogRateAt)
	require.Equal(t, now.Format(time.RFC3339Nano), got.LogRateMatchedAt)

	due, err := s.DueRateDriftSyncs(ctx, now)
	require.NoError(t, err)
	require.Equal(t, []int64{account}, due)
	facts, err := s.TokenRateFacts(ctx, account)
	require.NoError(t, err)
	require.True(t, facts[token].Drift, "the key list must show the disagreement")
	resolved, err := s.RateDriftResolved(ctx, account)
	require.NoError(t, err)
	require.False(t, resolved)
}

func TestRecordTokenLogRateNeedsBothRatesToDrift(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// No settings row at all: the rate is recorded, and nothing can be said about
	// drift without a snapshot price to compare it with.
	drift, written := recordRate(t, s, account, token, 0.12, now, now)
	require.True(t, written)
	require.False(t, drift.Drift)
	due, err := s.DueRateDriftSyncs(ctx, now)
	require.NoError(t, err)
	require.Empty(t, due)

	// A snapshot that agrees is not drift either.
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: ptrFloat64(0.12),
		ValidUntil: now.Add(time.Hour).Format(time.RFC3339),
	}))
	drift, written = recordRate(t, s, account, token, 0.12, now.Add(time.Second), now)
	require.True(t, written)
	require.False(t, drift.Drift)
	resolved, err := s.RateDriftResolved(ctx, account)
	require.NoError(t, err)
	require.True(t, resolved)
}

func TestRateDriftGateCooldownAndBackoff(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: ptrFloat64(0.05),
		ValidUntil: now.Add(time.Hour).Format(time.RFC3339),
	}))

	_, written := recordRate(t, s, account, token, 0.12, now, now)
	require.True(t, written)
	requireDue := func(at time.Time, want bool) {
		t.Helper()
		due, err := s.DueRateDriftSyncs(ctx, at)
		require.NoError(t, err)
		require.Equal(t, want, len(due) == 1, "at %s", at)
	}
	requireDue(now, true)

	// The refresh ran and the snapshot still disagrees: back off for 30 minutes,
	// and a newer drift row must not pull that closer.
	require.NoError(t, s.BackoffRateDriftSync(ctx, account, now))
	requireDue(now.Add(29*time.Minute), false)
	_, written = recordRate(t, s, account, token, 0.12, now.Add(time.Minute), now.Add(time.Minute))
	require.True(t, written)
	requireDue(now.Add(29*time.Minute), false)
	requireDue(now.Add(30*time.Minute), true)

	// Still unresolved: an hour, then four hours for as long as it lasts.
	require.NoError(t, s.BackoffRateDriftSync(ctx, account, now.Add(30*time.Minute)))
	requireDue(now.Add(30*time.Minute+59*time.Minute), false)
	requireDue(now.Add(30*time.Minute+time.Hour), true)
	require.NoError(t, s.BackoffRateDriftSync(ctx, account, now.Add(90*time.Minute)))
	requireDue(now.Add(90*time.Minute+3*time.Hour+59*time.Minute), false)
	requireDue(now.Add(90*time.Minute+4*time.Hour), true)

	// A refresh that could not run retries on the cooldown alone.
	require.NoError(t, s.RetryRateDriftSync(ctx, account, now.Add(6*time.Hour)))
	requireDue(now.Add(6*time.Hour+14*time.Minute), false)
	requireDue(now.Add(6*time.Hour+15*time.Minute), true)

	// Once the snapshot agrees again the gate retires; the next disagreement
	// still waits out the cooldown since the last refresh.
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: ptrFloat64(0.12),
		ValidUntil: now.Add(time.Hour).Format(time.RFC3339),
	}))
	resolved, err := s.RateDriftResolved(ctx, account)
	require.NoError(t, err)
	require.True(t, resolved)
	require.NoError(t, s.ResolveRateDriftSync(ctx, account, now.Add(7*time.Hour)))
	requireDue(now.Add(7*time.Hour), false)

	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: ptrFloat64(0.05),
		ValidUntil: now.Add(time.Hour).Format(time.RFC3339),
	}))
	drift, written := recordRate(t, s, account, token, 0.2, now.Add(7*time.Hour), now.Add(7*time.Hour+time.Minute))
	require.True(t, written)
	require.True(t, drift.GateCreated)
	requireDue(now.Add(7*time.Hour+14*time.Minute), false)
	requireDue(now.Add(7*time.Hour+15*time.Minute), true)
}

// The ledger rate is the only evidence no other writer produces, so every writer
// of the settings row must leave it — and its timestamps — exactly as recorded.
func TestSettingsWritersPreserveLedgerRate(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	_, written := recordRate(t, s, account, token, 0.12, now.Add(-time.Minute), now)
	require.True(t, written)

	// A sync rewrites the whole settings row from the snapshot.
	groupID := int64(4)
	base := 0.05
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Groups: []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard", Rate: &base}}}
	tx, err := s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, refreshImportedKeyBilling(ctx, tx, token, domain.ManagementKey{ID: 1, GroupID: &groupID, Status: "active"}, snap, now))
	require.NoError(t, tx.Commit())
	got, err := s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	require.NotNil(t, got.LogRate)
	require.Equal(t, 0.12, *got.LogRate)
	require.NotNil(t, got.SnapshotRate)
	require.Equal(t, base, *got.SnapshotRate)

	// A billing inspection.
	inspected, err := s.ApplyBillingInspection(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_key_group", EffectiveRate: ptrFloat64(0.165), GroupRate: ptrFloat64(0.05), GroupID: "4",
		ValidUntil: now.Add(time.Hour).Format(time.RFC3339),
	}, BillingInspectionGuard{})
	require.NoError(t, err)
	require.NotNil(t, inspected.LogRate)
	require.Equal(t, 0.12, *inspected.LogRate)
	require.NotNil(t, inspected.SnapshotRate, "an inspection knows nothing about the group price")
	require.Equal(t, base, *inspected.SnapshotRate)

	// An operator edit.
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "manual", EffectiveRate: ptrFloat64(0.2), ValidUntil: now.Add(time.Hour).Format(time.RFC3339),
	}))
	got, err = s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	require.NotNil(t, got.LogRate)
	require.Equal(t, 0.12, *got.LogRate)
	require.Equal(t, now.Format(time.RFC3339Nano), got.LogRateMatchedAt)
	require.Nil(t, got.SnapshotRate, "an operator assertion must not carry a snapshot price")

	// The stored JSON never carries a copy: it could only ever be a stale one.
	var raw string
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&raw))
	var stored map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &stored))
	require.NotContains(t, stored, "logRate")
	require.NotContains(t, stored, "logRateAt")
}

func TestImportedKeyBillingRecordsSnapshotRate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	groupID := int64(4)
	base, override, peak := 1.0, 0.5, 2.0
	key := domain.ManagementKey{ID: 2, GroupID: &groupID, Status: "active"}
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Groups: []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard", Rate: &base}}}

	v := importedKeyBilling(key, snap, now, 30)
	require.NotNil(t, v.SnapshotRate)
	require.Equal(t, base, *v.SnapshotRate)
	require.Nil(t, v.EffectiveRate, "a snapshot price must never be presented as a confirmed per-key rate")

	snap.Groups[0].UserRate = &override
	require.Equal(t, override, *importedKeyBilling(key, snap, now, 30).SnapshotRate)

	snap.Groups[0].PeakEnabled, snap.Groups[0].PeakRate = true, &peak
	require.Equal(t, peak, *importedKeyBilling(key, snap, now, 30).SnapshotRate)

	// A per-item group is not token-billed: comparing its number with a per-token
	// ledger rate would only ever produce false drift.
	snap.Groups[0].Name = "图像生成"
	require.Nil(t, importedKeyBilling(key, snap, now, 30).SnapshotRate)

	snap.Groups[0].Name, snap.Groups[0].SubscriptionType = "premium", "subscription"
	require.Nil(t, importedKeyBilling(key, snap, now, 30).SnapshotRate, "a subscription group has no per-token price")
}
