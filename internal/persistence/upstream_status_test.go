package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

func TestUpstreamStatusFreshnessAndIndependentRestrictions(t *testing.T) {
	s, account, access, token := managementStore(t)
	ctx, now := context.Background(), time.Now()
	// These cases exercise the bounded-age rule of a background-refreshed
	// account; the manual-sync policy has its own test below.
	_, err := s.DB.Exec(`INSERT INTO account_management(account_id,settings) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET settings=excluded.settings`, account, `{"autoSync":true,"intervalMinutes":30,"notes":""}`)
	require.NoError(t, err)
	quota, used, balance := 2.0, 1.0, 10.0
	group := int64(8)
	base := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 7, Status: "active", Balance: &balance}, Groups: []domain.ManagementGroup{{ID: group, Status: "active", SubscriptionType: "standard"}}, Keys: []domain.ManagementKey{{ID: 17, Secret: "already-here", GroupID: &group, Status: "active", Quota: &quota, QuotaUsed: &used}}}
	err = s.SaveManagementSnapshot(ctx, account, base, access)
	require.NoError(t, err)
	state, err := s.ManagementState(ctx, account)
	require.NoError(t, err)
	base = *state.Snapshot
	cases := []struct {
		name, reason string
		change       func(*domain.ManagementSnapshot)
	}{
		{"healthy", "", func(*domain.ManagementSnapshot) {}},
		{"expired", "upstream_status_expired", func(v *domain.ManagementSnapshot) { v.SyncedAt = now.Add(-90 * time.Minute).Format(time.RFC3339) }},
		{"future", "upstream_status_expired", func(v *domain.ManagementSnapshot) { v.SyncedAt = now.Add(time.Hour).Format(time.RFC3339) }},
		{"disabled-account", "upstream_account_unavailable", func(v *domain.ManagementSnapshot) { v.Profile.Status = "disabled" }},
		{"balance", "upstream_balance_exhausted", func(v *domain.ManagementSnapshot) { zero := 0.0; v.Profile.Balance = &zero }},
		{"key-disabled", "upstream_key_unavailable", func(v *domain.ManagementSnapshot) { v.Keys[0].Status = "inactive" }},
		{"key-missing", "upstream_key_missing", func(v *domain.ManagementSnapshot) { v.Keys = nil }},
		{"key-expired", "upstream_key_expired", func(v *domain.ManagementSnapshot) { v.Keys[0].ExpiresAt = now.Add(-time.Second).Format(time.RFC3339) }},
		{"quota", "upstream_quota_exhausted", func(v *domain.ManagementSnapshot) { v.Keys[0].QuotaUsed = &quota }},
		{"unlimited", "", func(v *domain.ManagementSnapshot) { zero := 0.0; v.Keys[0].Quota = &zero }},
		{"subscription", "subscription_not_supported", func(v *domain.ManagementSnapshot) { v.Groups[0].SubscriptionType = "subscription" }},
		{"group-disabled", "upstream_group_unavailable", func(v *domain.ManagementSnapshot) { v.Groups[0].Status = "disabled" }},
		// A key removed from its group has no verifiable billing mode; the old
		// balance verdict must not survive as "healthy".
		{"key-without-group", "billing_mode_unverified", func(v *domain.ManagementSnapshot) { v.Keys[0].GroupID = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(base)
			var snap domain.ManagementSnapshot
			json.Unmarshal(raw, &snap)
			tc.change(&snap)
			raw, _ = json.Marshal(snap)
			_, err := s.DB.Exec(`UPDATE account_management SET snapshot=? WHERE account_id=?`, string(raw), account)
			require.NoError(t, err)
			reason, err := s.UpstreamStatusReason(ctx, token, now)
			if err != nil || reason != tc.reason {
				t.Fatal(reason, err, "want", tc.reason)
			}
		})
	}
}

// With background sync disabled nothing refreshes the snapshot. Applying the
// same one- or two-interval TTL would freeze every key on the site until the
// operator syncs by hand, which is how a healthy pool became a 503.
func TestUpstreamStatusKeepsManualSnapshotUsable(t *testing.T) {
	s, account, access, token := managementStore(t)
	ctx, now := context.Background(), time.Now()
	balance := 10.0
	group := int64(8)
	base := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 7, Status: "active", Balance: &balance}, Groups: []domain.ManagementGroup{{ID: group, Status: "active", SubscriptionType: "standard"}}, Keys: []domain.ManagementKey{{ID: 17, Secret: "already-here", GroupID: &group, Status: "active"}}}
	require.NoError(t, s.SaveManagementSnapshot(ctx, account, base, access))
	state, err := s.ManagementState(ctx, account)
	require.NoError(t, err)
	base = *state.Snapshot

	stale := now.Add(-6 * time.Hour)
	base.SyncedAt = stale.Format(time.RFC3339)
	raw, err := json.Marshal(base)
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE account_management SET snapshot=? WHERE account_id=?`, string(raw), account)
	require.NoError(t, err)
	reason, err := s.UpstreamStatusReason(ctx, token, now)
	require.NoError(t, err)
	require.Empty(t, reason, "manual sync must not expire after two intervals")

	// The manual window is still bounded: a snapshot nobody touched for longer
	// than the manual window must surface as stale.
	base.SyncedAt = now.Add(-manualBillingWindow - time.Hour).Format(time.RFC3339)
	raw, err = json.Marshal(base)
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE account_management SET snapshot=? WHERE account_id=?`, string(raw), account)
	require.NoError(t, err)
	reason, err = s.UpstreamStatusReason(ctx, token, now)
	require.NoError(t, err)
	require.Equal(t, "upstream_status_expired", reason)
}
