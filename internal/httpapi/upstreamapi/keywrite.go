// 上游 Key 写回、删除与快照富化辅助（M4 Wave C）：
// MH-SPEC-02 FR-UP-019/027/033/042；docs/plan-m4.md §7。
//
// 约定：
//   - 写上游前必须先用本地保存的完整调用密钥做身份校验（VerifySub2APIKeyIdentity）；
//   - 所有上游错误都归一为稳定码，不把上游正文/URL/凭证写进响应或日志（NFR-SEC-010）；
//   - 富化只读本地管理快照，不联网、不输出密钥。
package upstreamapi

import (
	"context"
	"errors"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/managementauth"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
)

// accountSnapshot 读取账号的管理状态（快照/设置/最近尝试）；读取失败返回 has=false，
// 调用方按"无快照"处理（未知不猜测）。
func (h *handler) accountSnapshot(ctx context.Context, accountID int64) (domain.ManagementState, bool) {
	state, err := h.deps.Store.ManagementState(ctx, accountID)
	if err != nil {
		return domain.ManagementState{}, false
	}
	return state, true
}

// matchSnapshotKey 在快照中找本地 Key 对应的上游项：优先 upstream_id，其次 localTokenId 回退。
func matchSnapshotKey(snapshot *domain.ManagementSnapshot, token domain.UpstreamToken) *domain.ManagementKey {
	if snapshot == nil {
		return nil
	}
	if token.UpstreamID > 0 {
		if key := snapshot.KeyByUpstreamID(token.UpstreamID); key != nil {
			return key
		}
	}
	for i := range snapshot.Keys {
		if snapshot.Keys[i].LocalTokenID == token.ID {
			return &snapshot.Keys[i]
		}
	}
	return nil
}

// enrichTokens 从本地快照计算只读展示字段（不联网）：
// upstreamId（快照 localTokenId 回退）、upstreamStatus、upstreamExpiresAt、quota、quotaUsed、
// groupId、groupName、groupRate（用户覆盖优先）、upstreamSyncedAt。
// 快照中没有对应项时保持未知（空/nil），不补 0（不变量 1）。
func enrichTokens(tokens []domain.UpstreamToken, state domain.ManagementState, hasState bool) []domain.UpstreamToken {
	out := make([]domain.UpstreamToken, len(tokens))
	for i, token := range tokens {
		enriched := token
		if hasState && state.Snapshot != nil {
			snapshot := state.Snapshot
			if key := matchSnapshotKey(snapshot, token); key != nil {
				if enriched.UpstreamID <= 0 {
					enriched.UpstreamID = key.ID
				}
				enriched.UpstreamStatus = key.Status
				enriched.UpstreamExpiresAt = key.ExpiresAt
				enriched.Quota = key.Quota
				enriched.QuotaUsed = key.QuotaUsed
				enriched.GroupID = key.GroupID
				if key.GroupID != nil {
					if group := snapshot.GroupByID(*key.GroupID); group != nil {
						enriched.GroupName = group.Name
						rate := group.Rate
						if group.UserRate != nil {
							rate = group.UserRate
						}
						enriched.GroupRate = rate
					}
				}
				enriched.UpstreamSyncedAt = snapshot.SyncedAt
			}
		}
		out[i] = enriched
	}
	return out
}

// pushTokenChange 在有效管理会话内校验调用密钥身份并有限写回上游 Key（FR-UP-027/033）：
//   - 写前重读本地绑定编号，绑定在会话等待期间变化 → persistence.ErrManagementChanged；
//   - VerifySub2APIKeyIdentity 用完整密钥比对；身份不符/Key 已消失 → 不写；
//   - 只发送 patch 中非 nil 字段（保留分组/IP/滚动窗口等未支持设置）。
func (h *handler) pushTokenChange(ctx context.Context, tokenID, accountID, upstreamID int64, patch platform.KeyPatch) error {
	auth := h.auth()
	if auth == nil {
		return errors.New("management auth is not configured")
	}
	return auth.Do(ctx, accountID, func(managementSite domain.Site, access string) error {
		currentID, err := h.deps.Store.TokenUpstreamID(ctx, tokenID)
		if err != nil {
			return err
		}
		if currentID != upstreamID {
			return persistence.ErrManagementChanged
		}
		secret, err := h.deps.Store.TokenSecret(ctx, tokenID)
		if err != nil {
			return err
		}
		if err := platform.VerifySub2APIKeyIdentity(ctx, managementSite, access, upstreamID, secret); err != nil {
			return err
		}
		return platform.UpdateSub2APIKey(ctx, managementSite, access, upstreamID, patch)
	})
}

// pushTokenDelete 在有效管理会话内校验调用密钥身份并删除上游 Key（FR-UP-027）：
// 上游 404/409 由平台层归一为 platform.ErrKeyGone（视为已删除）。
func (h *handler) pushTokenDelete(ctx context.Context, tokenID, accountID, upstreamID int64) error {
	auth := h.auth()
	if auth == nil {
		return errors.New("management auth is not configured")
	}
	return auth.Do(ctx, accountID, func(managementSite domain.Site, access string) error {
		currentID, err := h.deps.Store.TokenUpstreamID(ctx, tokenID)
		if err != nil {
			return err
		}
		if currentID != upstreamID {
			return persistence.ErrManagementChanged
		}
		secret, err := h.deps.Store.TokenSecret(ctx, tokenID)
		if err != nil {
			return err
		}
		if err := platform.VerifySub2APIKeyIdentity(ctx, managementSite, access, upstreamID, secret); err != nil {
			return err
		}
		return platform.DeleteSub2APIKey(ctx, managementSite, access, upstreamID)
	})
}

// refreshAccountSnapshot 在写回上游成功后尽力刷新管理快照（GAP-M4-08）：
// 失败不回滚上游已生效的写入，也不改变本次响应的 upstreamSynced。
func (h *handler) refreshAccountSnapshot(ctx context.Context, accountID int64) {
	mgmt := h.management()
	if mgmt == nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, snapshotRefreshTimeout)
	defer cancel()
	_, _ = mgmt.SyncAccount(syncCtx, accountID, false)
}

// localRenameAllowed 报告"仅改名"写回失败时是否允许本地生效：
// 只有上游写根本还没开始的状态（停用、需重认证、续期退避）才允许，且响应 upstreamSynced=false。
// 被上游明确拒绝（401/403/404/5xx）仍是错误，操作员需要先修复。
func localRenameAllowed(err error) bool {
	switch {
	case errors.Is(err, managementauth.ErrDisabled),
		errors.Is(err, managementauth.ErrReauthRequired),
		errors.Is(err, managementauth.ErrRefreshBackoff):
		return true
	default:
		return false
	}
}

// expiryEqual 比较两个上游到期时间文本是否表示同一时刻（空串 = 不限）。
func expiryEqual(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	ta, errA := time.Parse(time.RFC3339, a)
	tb, errB := time.Parse(time.RFC3339, b)
	if errA != nil || errB != nil {
		return false
	}
	return ta.Equal(tb)
}
