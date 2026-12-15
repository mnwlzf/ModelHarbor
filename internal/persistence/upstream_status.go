package persistence

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// UpstreamStatusReason 按"有时效的管理证据"解释某把本地 Key 当前是否可参与选路
// （FR-UP-016/038；docs/plan-m4.md §5.4）。语义与参考实现 upstream_status.go 一致：
//
//	非 sub2api                                         → ""
//	无快照且 upstream_id>0                             → upstream_status_unverified
//	快照过期（2×interval，clamp [15m,24h]）            → upstream_status_expired
//	账号非 active                                      → upstream_account_unavailable
//	余额 ≤0                                            → upstream_balance_exhausted
//	找不到本地 Key 对应快照项且 upstream_id>0          → upstream_key_missing
//	upstream_id<=0 或与快照 Key ID 不符                → upstream_key_identity_unverified
//	Key 非 active                                      → upstream_key_unavailable
//	Key 已到期                                         → upstream_key_expired
//	配额用尽                                           → upstream_quota_exhausted
//	分组缺失/非 active                                 → upstream_group_unavailable
//	分组 subscription / 未知订阅类型                   → subscription_not_supported / billing_mode_unverified
//	本地手工录入未绑定（upstream_id<=0 且无快照项）    → ""（沿用独立计费证据）
//
// 只读本地库，不联网；Token 不存在 → ErrNotFound。
func (s *Store) UpstreamStatusReason(ctx context.Context, tokenID int64, now time.Time) (string, error) {
	return upstreamStatusReason(ctx, s.db, tokenID, now)
}

func upstreamStatusReason(ctx context.Context, q queryRower, tokenID int64, now time.Time) (string, error) {
	var raw, settings, platform string
	var upstream int64
	err := q.QueryRowContext(ctx, `
		SELECT t.upstream_id, s.platform, COALESCE(m.snapshot,''), COALESCE(m.settings,'{}')
		FROM account_tokens t
		JOIN accounts a ON a.id = t.account_id
		JOIN sites s ON s.id = a.site_id
		LEFT JOIN account_management m ON m.account_id = a.id
		WHERE t.id=?`, tokenID).Scan(&upstream, &platform, &raw, &settings)
	if err != nil {
		return "", wrap("read upstream status", err)
	}
	if platform != domain.PlatformSub2API {
		return "", nil
	}
	if raw = strings.TrimSpace(raw); raw == "" || raw == "{}" {
		if upstream > 0 {
			return domain.ReasonUpstreamStatusUnverified, nil
		}
		return "", nil
	}
	var snap domain.ManagementSnapshot
	var cfg domain.ManagementSettings
	if decodeJSON(raw, &snap) != nil || decodeJSON(settings, &cfg) != nil {
		return domain.ReasonUpstreamStatusUnverified, nil
	}
	// 快照有效期 = 2×同步间隔（clamp [15m,24h]）；同步停摆必须表现为过期，而不是让
	// 旧余额/旧倍率继续放行（FR-UP-016）。
	ttl := domain.SnapshotTTLForInterval(cfg.Normalize().IntervalMinutes)
	at := parseTime(snap.SyncedAt)
	if at.IsZero() || at.After(now.Add(time.Minute)) || !now.Before(at.Add(ttl)) {
		return domain.ReasonUpstreamStatusExpired, nil
	}
	if snap.Profile.Status != domain.ManagementStatusActive {
		return domain.ReasonUpstreamAccountUnavailable, nil
	}
	if snap.Profile.Balance != nil && *snap.Profile.Balance <= 0 {
		return domain.ReasonUpstreamBalanceExhausted, nil
	}
	for _, key := range snap.Keys {
		if key.LocalTokenID != tokenID {
			continue
		}
		if upstream <= 0 || upstream != key.ID {
			return domain.ReasonUpstreamKeyIdentityUnverified, nil
		}
		if key.Status != domain.ManagementStatusActive {
			return domain.ReasonUpstreamKeyUnavailable, nil
		}
		if key.ExpiresAt != "" {
			expiry, err := time.Parse(time.RFC3339, key.ExpiresAt)
			if err != nil || !now.Before(expiry) {
				return domain.ReasonUpstreamKeyExpired, nil
			}
		}
		if key.Quota != nil && *key.Quota > 0 && key.QuotaUsed != nil && *key.QuotaUsed >= *key.Quota {
			return domain.ReasonUpstreamQuotaExhausted, nil
		}
		if key.GroupID != nil {
			for _, group := range snap.Groups {
				if group.ID != *key.GroupID {
					continue
				}
				if group.Status != domain.ManagementStatusActive {
					return domain.ReasonUpstreamGroupUnavailable, nil
				}
				switch group.SubscriptionType {
				case domain.ManagementSubscriptionSubscription:
					return domain.ReasonSubscriptionNotSupported, nil
				case domain.ManagementSubscriptionStandard:
					return "", nil
				default:
					return domain.ReasonBillingUnverified, nil
				}
			}
			return domain.ReasonUpstreamGroupUnavailable, nil
		}
		// 已移出分组的 Key 没有可验证的计费模式：本地缓存的余额结论与倍率不得继续放行。
		return domain.ReasonBillingUnverified, nil
	}
	if upstream > 0 {
		return domain.ReasonUpstreamKeyMissing, nil
	}
	return "", nil
}

var _ queryRower = (*sql.Tx)(nil)
