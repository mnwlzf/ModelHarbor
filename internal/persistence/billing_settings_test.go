package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// An unreadable sync policy must fall back to the conservative hour, never to the
// month-long manual window. A transient database or JSON error used to look exactly
// like "the operator turned background sync off", which pinned a key as confirmed
// for 30 days after the evidence was gone.
func TestBillingPolicyFallsBackToConservativeHour(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()

	// No policy row at all is a policy ("manual, 30 minutes"), not a fault.
	require.Equal(t, manualBillingWindow, s.BillingConfirmWindow(ctx, token), "an account without a policy row lost its manual window")

	// Corrupt settings are unreadable: the answer must be the safe hour.
	_, err := s.DB.Exec(`INSERT INTO account_management(account_id,settings) VALUES(?,'not json') ON CONFLICT(account_id) DO UPDATE SET settings=excluded.settings`, account)
	require.NoError(t, err)
	require.Equal(t, time.Hour, s.BillingConfirmWindow(ctx, token), "an unreadable policy produced a month-long trust window")

	// A readable policy follows the cadence again.
	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{AutoSync: true, IntervalMinutes: 120}))
	require.Equal(t, 4*time.Hour, s.BillingConfirmWindow(ctx, token))
}

// An inspection result must not overwrite evidence from a newer snapshot or a newer
// credential. The guard carries the state the window was derived from, and the write
// re-reads it in its own transaction: a management sync that committed while the
// upstream call was in flight has to win, otherwise a window derived from the older
// snapshot silently replaced the fresher one.
func TestApplyBillingInspectionRejectsStaleEvidence(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	rate := 0.5
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "unverified", MaxAccountInflight: 5, MaxKeyInflight: 3}))
	guard, err := s.BillingInspectionGuard(ctx, account)
	require.NoError(t, err)
	next := domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "sub2api_key_group", EffectiveRate: &rate, GroupRate: &rate, GroupID: "80", ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2}

	stored, err := s.ApplyBillingInspection(ctx, token, next, guard)
	require.NoError(t, err)
	require.Equal(t, "balance", stored.BillingMode)
	// The operator's concurrency policy survives the merge.
	require.EqualValues(t, 5, stored.MaxAccountInflight)
	require.EqualValues(t, 3, stored.MaxKeyInflight)

	// A newer snapshot landed after the guard was read: the result derived from the
	// older one must be refused instead of written over it.
	_, err = s.DB.Exec(`INSERT INTO account_management(account_id,snapshot) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot`, account, `{"syncedAt":"2026-01-01T00:00:00Z","profile":{"id":77}}`)
	require.NoError(t, err)
	newer := next
	newer.EffectiveRate = ptrFloat(9)
	_, err = s.ApplyBillingInspection(ctx, token, newer, guard)
	require.True(t, errors.Is(err, ErrBillingInspectionStale), "stale evidence was stored: %v", err)
	got, err := s.TokenGatewaySettings(ctx, token)
	require.NoError(t, err)
	require.NotNil(t, got.EffectiveRate)
	require.Equal(t, rate, *got.EffectiveRate, "the stale write overwrote the stored price: %+v", got)

	// A replaced management credential invalidates the guard the same way.
	guard, err = s.BillingInspectionGuard(ctx, account)
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE accounts SET credential='rotated-ciphertext' WHERE id=?`, account)
	require.NoError(t, err)
	_, err = s.ApplyBillingInspection(ctx, token, newer, guard)
	require.True(t, errors.Is(err, ErrBillingInspectionStale), "evidence gathered with a replaced credential was stored: %v", err)

	// A guard read after the change is accepted again.
	fresh, err := s.BillingInspectionGuard(ctx, account)
	require.NoError(t, err)
	_, err = s.ApplyBillingInspection(ctx, token, newer, fresh)
	require.NoError(t, err)
}

// The trust window follows the account's sync policy, so a policy edit belongs to the
// guard too: switching autoSync while an inspection was in flight had already
// rescheduled every window, and the inspection then stored a window derived from the
// policy that no longer applied.
func TestApplyBillingInspectionRejectsChangedSyncPolicy(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	guard, err := s.BillingInspectionGuard(ctx, account)
	require.NoError(t, err)
	rate := 0.5
	next := domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "sub2api_key_group", EffectiveRate: &rate, GroupRate: &rate, GroupID: "80", ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}

	require.NoError(t, s.SetManagementSettings(ctx, account, domain.ManagementSettings{AutoSync: true, IntervalMinutes: 30}))
	_, err = s.ApplyBillingInspection(ctx, token, next, guard)
	require.True(t, errors.Is(err, ErrBillingInspectionStale), "evidence derived from the old sync policy was stored: %v", err)

	fresh, err := s.BillingInspectionGuard(ctx, account)
	require.NoError(t, err)
	_, err = s.ApplyBillingInspection(ctx, token, next, fresh)
	require.NoError(t, err)
}
