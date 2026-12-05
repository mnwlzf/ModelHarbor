package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"modelharbor/internal/domain"
)

// UpstreamStatusReason applies bounded-age management facts without replacing
// local switches or manually verified billing/price settings.
func (s *Store) UpstreamStatusReason(ctx context.Context, token int64, now time.Time) (string, error) {
	return upstreamStatusReason(ctx, s.DB, token, now)
}

func upstreamStatusReason(ctx context.Context, db queryRower, token int64, now time.Time) (string, error) {
	var raw, settings, platform string
	var upstream int64
	err := db.QueryRowContext(ctx, `SELECT t.upstream_id,s.platform,COALESCE(m.snapshot,''),COALESCE(m.settings,'{}') FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id LEFT JOIN account_management m ON m.account_id=a.id WHERE t.id=?`, token).Scan(&upstream, &platform, &raw, &settings)
	if err != nil {
		return "", err
	}
	if platform != "sub2api" {
		return "", nil
	}
	if raw == "" {
		if upstream > 0 {
			return "upstream_status_unverified", nil
		}
		return "", nil
	}
	var snap domain.ManagementSnapshot
	var cfg domain.ManagementSettings
	if json.Unmarshal([]byte(raw), &snap) != nil || json.Unmarshal([]byte(settings), &cfg) != nil {
		return "upstream_status_unverified", nil
	}
	// A background-refreshed account keeps a bounded-age snapshot: a stalled sync
	// must surface as stale instead of authorizing traffic forever. A manually
	// synced account has no refresh at all, so the same TTL would freeze the key
	// between two syncs; its snapshot stays authoritative until the operator
	// syncs again or a probe disproves it.
	ttl := manualBillingWindow
	if cfg.AutoSync {
		ttl = time.Duration(cfg.IntervalMinutes*2) * time.Minute
		if ttl < 15*time.Minute {
			ttl = 15 * time.Minute
		}
		if ttl > 24*time.Hour {
			ttl = 24 * time.Hour
		}
	}
	at, e := time.Parse(time.RFC3339Nano, snap.SyncedAt)
	if e != nil || at.After(now.Add(time.Minute)) || !now.Before(at.Add(ttl)) {
		return "upstream_status_expired", nil
	}
	if snap.Profile.Status != "active" {
		return "upstream_account_unavailable", nil
	}
	if snap.Profile.Balance != nil && *snap.Profile.Balance <= 0 {
		return "upstream_balance_exhausted", nil
	}
	for _, k := range snap.Keys {
		if k.LocalTokenID != token {
			continue
		}
		if upstream <= 0 || upstream != k.ID {
			return "upstream_key_identity_unverified", nil
		}
		if k.Status != "active" {
			return "upstream_key_unavailable", nil
		}
		if k.ExpiresAt != "" {
			expiry, e := time.Parse(time.RFC3339, k.ExpiresAt)
			if e != nil || !now.Before(expiry) {
				return "upstream_key_expired", nil
			}
		}
		if k.Quota != nil && *k.Quota > 0 && k.QuotaUsed != nil && *k.QuotaUsed >= *k.Quota {
			return "upstream_quota_exhausted", nil
		}
		if k.GroupID != nil {
			for _, g := range snap.Groups {
				if g.ID == *k.GroupID {
					if g.Status != "active" {
						return "upstream_group_unavailable", nil
					}
					if g.SubscriptionType == "subscription" {
						return "subscription_not_supported", nil
					}
					if g.SubscriptionType != "standard" {
						return "billing_mode_unverified", nil
					}
					return "", nil
				}
			}
			return "upstream_group_unavailable", nil
		}
		// A key that was moved out of its group no longer has a verifiable
		// billing mode. The locally cached balance verdict and its price must
		// not keep admitting traffic just because the upstream now reports no
		// group at all.
		return "billing_mode_unverified", nil
	}
	if upstream > 0 {
		return "upstream_key_missing", nil
	}
	// A locally entered, unbound invocation key still requires its independent
	// verified billing settings; a management snapshot cannot assert ownership.
	return "", nil
}

var _ queryRower = (*sql.Tx)(nil)
