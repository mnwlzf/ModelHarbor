package httpapi

import (
	"context"

	"modelharbor/internal/domain"
)

// maskSecret keeps only a short prefix/suffix so the operator can identify a key
// without exposing the full credential in list responses or logs.
func maskSecret(secret string) string {
	if secret == "" {
		return ""
	}
	if len(secret) <= 12 {
		return secret[:1] + "****"
	}
	return secret[:6] + "****" + secret[len(secret)-4:]
}

// enrichAccountTokens adds masked hints plus the upstream group recorded by the
// last management snapshot. Nothing here contacts the upstream service.
func (s *Server) enrichAccountTokens(ctx context.Context, accountID int64, items []domain.AccountToken) {
	if len(items) == 0 {
		return
	}
	for i := range items {
		if _, _, _, secret, err := s.Store.TokenCredential(ctx, items[i].ID); err == nil {
			items[i].SecretHint = maskSecret(secret)
		}
	}
	// The ledger rate and the snapshot rate decide whether a downstream key's
	// rate window admits a key, so they are listed beside the group rate. A
	// failed read only costs the column, never the list.
	if rateFacts, err := s.Store.TokenRateFacts(ctx, accountID); err == nil {
		for i := range items {
			facts, ok := rateFacts[items[i].ID]
			if !ok {
				continue
			}
			items[i].LogRate, items[i].LogRateAt, items[i].LogRateMatchedAt = facts.LogRate, facts.LogRateAt, facts.LogRateMatchedAt
			items[i].SnapshotRate, items[i].RateDrift = facts.SnapshotRate, facts.Drift
		}
	}
	state, err := s.Store.ManagementState(ctx, accountID)
	if err != nil || state.Snapshot == nil {
		return
	}
	groups := map[int64]domain.ManagementGroup{}
	for _, group := range state.Snapshot.Groups {
		groups[group.ID] = group
	}
	upstream := map[int64]domain.ManagementKey{}
	for _, key := range state.Snapshot.Keys {
		if key.LocalTokenID > 0 {
			upstream[key.LocalTokenID] = key
		}
	}
	for i := range items {
		key, ok := upstream[items[i].ID]
		if !ok {
			continue
		}
		if items[i].UpstreamID == 0 {
			items[i].UpstreamID = key.ID
		}
		// Upstream health, expiry and quota are what the operator needs to tell
		// an exhausted or disabled key from a merely untested one; they are
		// copied from the snapshot, never probed live.
		items[i].UpstreamStatus = key.Status
		items[i].UpstreamExpiresAt = key.ExpiresAt
		items[i].Quota = key.Quota
		items[i].QuotaUsed = key.QuotaUsed
		items[i].UpstreamSyncedAt = state.Snapshot.SyncedAt
		if key.GroupID == nil {
			continue
		}
		items[i].GroupID = key.GroupID
		if group, ok := groups[*key.GroupID]; ok {
			items[i].GroupName = group.Name
			items[i].GroupPlatform = group.Platform
			rate := group.Rate
			if group.UserRate != nil {
				rate = group.UserRate
			}
			items[i].GroupRate = rate
		}
	}
}
