package persistence

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// 管理面闭环的持久层哨兵错误（docs/plan-m4.md §5）。
var (
	// ErrManagementChanged 表示同步/轮换使用的管理凭证已被其他写入替换（CAS 失败），
	// 或管理代次已经变化（旧代次的迟到数据不得写入新代次账目）。
	ErrManagementChanged = errors.New("management credential changed during synchronization")
	// ErrManagementIdentity 表示管理凭证对应的上游用户与已绑定身份不一致，或身份非法。
	ErrManagementIdentity = errors.New("management identity differs from the bound account")
	// ErrAccountHasKeys 表示账号仍有上游 Key，无法验证的新凭证不得替换旧身份。
	ErrAccountHasKeys = errors.New("account has upstream keys")
	// ErrCredentialSetUnverified 表示无法验证身份时不允许一并托管新的 Refresh Token。
	ErrCredentialSetUnverified = errors.New("credential set cannot host an unverified refresh token")
)

// snapshotSourceManagement 是管理快照落库时统一写入的来源标记（FR-UP-013）。
const snapshotSourceManagement = "sub2api-management"

// SnapshotSaveResult 是一次 SaveManagementSnapshot 的导入结果。
type SnapshotSaveResult struct {
	// ImportedTokenIDs 是本次新建的本地 Key。
	ImportedTokenIDs []int64
	// BoundTokenIDs 是本次绑定/续期的本地 Key（含新建）。
	BoundTokenIDs []int64
}

// CredentialRotation 是一次管理凭证轮换的输入（FR-UP-011/012/024）。
type CredentialRotation struct {
	Name      string
	Access    string // 新 Access Token（明文）；空=不变
	Refresh   string // 新 Refresh Token（明文）；空=清除
	ExpiresAt *int64
	UserID    int64  // >0：已校验为当前绑定上游用户；0：无法校验
	OldAccess string // CAS：当前 Access Token 明文
}

// CredentialOutcome 是一次凭证轮换的结果（响应只回报三态与代次，不回显凭证）。
type CredentialOutcome struct {
	RefreshToken string // stored | cleared | unchanged
	Epoch        int64
	HasKeys      bool
}

// ManagementState 读取账号的同步设置、最近快照与最近一次尝试（FR-UP-013/014）。
// 行不存在时返回默认设置（15 分钟）与空快照/空字段；账号不存在 → ErrNotFound。
func (s *Store) ManagementState(ctx context.Context, accountID int64) (domain.ManagementState, error) {
	state := domain.ManagementState{Settings: domain.DefaultManagementSettings()}
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM accounts WHERE id=?`, accountID).Scan(&exists); err != nil {
		return state, wrap("get management account", err)
	}
	if exists == 0 {
		return state, ErrNotFound
	}
	var settingsRaw, snapshotRaw string
	var lastAttempt, lastError sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT settings, snapshot, last_attempt_at, last_error FROM account_management WHERE account_id=?`, accountID).
		Scan(&settingsRaw, &snapshotRaw, &lastAttempt, &lastError)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, wrap("get management state", err)
	}
	if err := decodeJSON(settingsRaw, &state.Settings); err != nil {
		return state, wrap("decode management settings", err)
	}
	state.Settings = state.Settings.Normalize()
	if raw := strings.TrimSpace(snapshotRaw); raw != "" && raw != "{}" {
		snapshot := &domain.ManagementSnapshot{}
		if err := decodeJSON(raw, snapshot); err != nil {
			return state, wrap("decode management snapshot", err)
		}
		state.Snapshot = snapshot
	}
	state.LastAttemptAt = lastAttempt.String
	state.LastError = lastError.String
	return state, nil
}

// SetManagementSettings 保存账号同步设置（间隔 5–1440 分钟、备注 ≤2000 字节；FR-UP-014）。
// 非法设置返回 *domain.ValidationError（invalid_sync_settings），不落库。
func (s *Store) SetManagementSettings(ctx context.Context, accountID int64, settings domain.ManagementSettings, now time.Time) error {
	_ = now // 当前设置只改策略；由快照/核验推导的计费窗口仍在证据采集时按设置重算
	settings = settings.Normalize()
	if err := settings.Validate(); err != nil {
		return domain.Invalid(domain.CodeInvalidSyncSettings, "%s", err.Error())
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin management settings", err)
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM accounts WHERE id=?`, accountID).Scan(&exists); err != nil {
		return wrap("resolve management account", err)
	}
	if exists == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_management(account_id, settings) VALUES(?,?)
		ON CONFLICT(account_id) DO UPDATE SET settings=excluded.settings`, accountID, jsonString(settings)); err != nil {
		return wrap("save management settings", err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("commit management settings", err)
	}
	return nil
}

// managementFailureCodes 是允许落库的固定失败码集合（不写上游原文/URL/凭证）。
var managementFailureCodes = map[string]bool{
	"unsupported_platform":        true,
	"management_unconfigured":     true,
	"management_unauthorized":     true,
	"management_unavailable":      true,
	"management_invalid_response": true,
	"management_changed":          true,
	"management_identity":         true,
	"sync_failed":                 true,
	"sync_timeout":                true,
	"upstream_error":              true,
	"unauthorized":                true,
	"unsupported":                 true,
}

// RecordManagementFailure 记录一次失败的同步尝试（保留旧快照；FR-UP-015/016）。
// 非法失败码归一为 sync_failed；账号不存在 → ErrNotFound。
func (s *Store) RecordManagementFailure(ctx context.Context, accountID int64, code string, now time.Time) error {
	if !managementFailureCodes[code] {
		code = "sync_failed"
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO account_management(account_id, last_attempt_at, last_error)
		SELECT id, ?, ? FROM accounts WHERE id=?
		ON CONFLICT(account_id) DO UPDATE SET
			last_attempt_at=excluded.last_attempt_at, last_error=excluded.last_error`,
		FormatTime(now), code, accountID)
	if err != nil {
		return wrap("record management failure", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrap("management failure rows affected", err)
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AccountConnection 返回与上游通信所需的站点、账号（含管理代次/是否已配置凭证）与
// 解密后的管理凭证明文（FR-UP-021/025）。账号不存在 → ErrNotFound；未配置凭证时明文为空。
func (s *Store) AccountConnection(ctx context.Context, accountID int64) (domain.Site, domain.Account, string, error) {
	var site domain.Site
	var account domain.Account
	var options, siteCreated, accountCreated string
	var siteEnabled, accountEnabled int
	err := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.name, s.platform, s.base_url, s.enabled, s.options, s.created_at,
		       a.id, a.site_id, a.name, a.credential, a.enabled, a.created_at, a.management_epoch
		FROM accounts a JOIN sites s ON s.id = a.site_id WHERE a.id=?`, accountID).
		Scan(&site.ID, &site.Name, &site.Platform, &site.BaseURL, &siteEnabled, &options, &siteCreated,
			&account.ID, &account.SiteID, &account.Name, &account.Credential, &accountEnabled, &accountCreated, &account.ManagementEpoch)
	if err != nil {
		return site, account, "", wrap("load account connection", err)
	}
	site.Enabled = intBool(siteEnabled)
	site.CreatedAt = parseTime(siteCreated)
	if err := decodeJSON(options, &site.Options); err != nil {
		return site, account, "", wrap("decode site options", err)
	}
	account.Enabled = intBool(accountEnabled)
	account.CreatedAt = parseTime(accountCreated)
	account.HasManagementCredential = account.Credential != ""
	if account.Credential == "" {
		return site, account, "", nil
	}
	plain, err := s.decrypt(account.Credential)
	if err != nil {
		return site, account, "", err
	}
	return site, account, plain, nil
}

// ManagementDue 返回当前应做管理同步的账号（FR-UP-014）：sub2api 且启用站点、
// 启用账号且已配置管理凭证；从未尝试过，或 now 已达到
// last_attempt_at + interval + SyncJitter(accountID)。
func (s *Store) ManagementDue(ctx context.Context, now time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, COALESCE(m.last_attempt_at,''), COALESCE(m.settings,'')
		FROM accounts a JOIN sites s ON s.id = a.site_id
		LEFT JOIN account_management m ON m.account_id = a.id
		WHERE s.platform=? AND s.enabled=1 AND a.enabled=1 AND a.credential<>''
		ORDER BY a.id`, domain.PlatformSub2API)
	if err != nil {
		return nil, wrap("select management due accounts", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		var lastAttempt, settingsRaw string
		if err := rows.Scan(&id, &lastAttempt, &settingsRaw); err != nil {
			return nil, wrap("scan management due account", err)
		}
		interval := domain.DefaultManagementIntervalMinutes
		if strings.TrimSpace(settingsRaw) != "" {
			var cfg domain.ManagementSettings
			if decodeJSON(settingsRaw, &cfg) == nil {
				interval = cfg.Normalize().IntervalMinutes
			}
		}
		if interval <= 0 {
			interval = domain.DefaultManagementIntervalMinutes
		}
		last := parseTime(lastAttempt)
		if last.IsZero() {
			out = append(out, id)
			continue
		}
		dueAt := last.Add(time.Duration(interval)*time.Minute + domain.SyncJitter(id))
		if !now.Before(dueAt) {
			out = append(out, id)
		}
	}
	return out, wrap("iterate management due accounts", rows.Err())
}

// ---------------------------------------------------------------------------
// 快照保存：匹配导入 / 身份唯一 / 设置重算（FR-UP-013/017/018/019）
// ---------------------------------------------------------------------------

// SaveManagementSnapshot 在单事务内保存一次完整的管理快照并维护本地状态：
//
//  1. 解密 accounts.credential 与 management 常量时间比较（不匹配 → ErrManagementChanged）；
//     profile.id 必须 >0，且不得与旧快照/会话绑定的上游用户不同（→ ErrManagementIdentity）。
//  2. 绑定会话身份（account_sessions.upstream_user_id）；同站点他账号已绑定同一上游用户
//     （会话或快照）→ ErrSessionAccountDuplicate。
//  3. 本地 Key 按完整密钥常量时间匹配快照 Key：命中更新 upstream_id；未命中则加密导入新 Key
//     （enabled=1、is_default=0、名称冲突加 "(同步 N)"、默认 model_pool_config 行）。
//  4. 对非 manual 的 Key 重算计费设置：继承 BillingMode/BillingSource/BillingValidUntil/
//     GroupID/GroupRate/SnapshotRate；保留 Concurrency/RPMLimit/ManualRate；核验过的
//     effectiveRate 仅在分组与基础倍率未变时保留。
//  5. 写 account_management（syncedAt=now、source=sub2api-management、无密钥、回写 localTokenId）。
//
// 快照 Key 的密钥只在内存用于匹配，落库前清空；成功提交后递增目录版本。
func (s *Store) SaveManagementSnapshot(ctx context.Context, accountID int64, snapshot domain.ManagementSnapshot, management string, now time.Time) (SnapshotSaveResult, error) {
	result := SnapshotSaveResult{}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, wrap("begin management snapshot", err)
	}
	defer tx.Rollback()

	// 1) 凭证 CAS 与账号归属。
	var credentialCipher string
	var siteID int64
	if err := tx.QueryRowContext(ctx, `SELECT credential, site_id FROM accounts WHERE id=?`, accountID).
		Scan(&credentialCipher, &siteID); err != nil {
		return result, wrap("load management account", err)
	}
	stored, err := s.decrypt(credentialCipher)
	if err != nil {
		return result, err
	}
	if stored == "" || subtle.ConstantTimeCompare([]byte(stored), []byte(management)) != 1 {
		return result, ErrManagementChanged
	}
	if snapshot.Profile.ID <= 0 {
		return result, ErrManagementIdentity
	}

	var oldRaw, settingsRaw string
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(snapshot,''), COALESCE(settings,'') FROM account_management WHERE account_id=?`, accountID).
		Scan(&oldRaw, &settingsRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result, wrap("load management state", err)
	}
	if raw := strings.TrimSpace(oldRaw); raw != "" && raw != "{}" {
		var old domain.ManagementSnapshot
		if err := decodeJSON(raw, &old); err != nil {
			return result, wrap("decode previous snapshot", err)
		}
		if old.Profile.ID != 0 && old.Profile.ID != snapshot.Profile.ID {
			return result, ErrManagementIdentity
		}
	}
	var bound sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT upstream_user_id FROM account_sessions WHERE account_id=?`, accountID).Scan(&bound)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result, wrap("load session identity", err)
	}
	if bound.Valid && bound.Int64 > 0 && bound.Int64 != snapshot.Profile.ID {
		return result, ErrManagementIdentity
	}
	duplicate, err := identityBoundElsewhere(ctx, tx, siteID, snapshot.Profile.ID, accountID)
	if err != nil {
		return result, err
	}
	if duplicate {
		return result, ErrSessionAccountDuplicate
	}
	// 2) 绑定会话身份（空则绑定；已是同一用户则保留 site_id 一致）。
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_sessions(account_id, site_id, upstream_user_id)
		SELECT a.id, a.site_id, ? FROM accounts a WHERE a.id=?
		ON CONFLICT(account_id) DO UPDATE SET
			upstream_user_id=excluded.upstream_user_id, site_id=excluded.site_id
		WHERE account_sessions.upstream_user_id IS NULL OR account_sessions.upstream_user_id<=0`,
		snapshot.Profile.ID, accountID); err != nil {
		return result, sessionWriteError(err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE account_sessions SET site_id=(SELECT a.site_id FROM accounts a WHERE a.id=?) WHERE account_id=?`,
		accountID, accountID); err != nil {
		return result, wrap("bind session site", err)
	}

	intervalMinutes := domain.DefaultManagementIntervalMinutes
	if strings.TrimSpace(settingsRaw) != "" {
		var cfg domain.ManagementSettings
		if decodeJSON(settingsRaw, &cfg) == nil {
			intervalMinutes = cfg.Normalize().IntervalMinutes
		}
	}

	// 3) 读取本地 Key（解密用于完整密钥匹配）；名称集合用于新导入 Key 的冲突后缀。
	type localToken struct {
		id     int64
		name   string
		secret string
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name, credential FROM account_tokens WHERE account_id=? ORDER BY id`, accountID)
	if err != nil {
		return result, wrap("load local tokens", err)
	}
	locals := make([]localToken, 0, 8)
	names := map[string]bool{}
	for rows.Next() {
		var lt localToken
		var cipher string
		if err := rows.Scan(&lt.id, &lt.name, &cipher); err != nil {
			rows.Close()
			return result, wrap("scan local token", err)
		}
		names[lt.name] = true
		if cipher != "" {
			secret, err := s.decrypt(cipher)
			if err != nil {
				rows.Close()
				return result, err
			}
			lt.secret = secret
		}
		locals = append(locals, lt)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return result, wrap("iterate local tokens", err)
	}
	rows.Close()

	// 复制切片：回写 LocalTokenID / 清空 Secret 不得改动调用方传入的快照。
	keys := append([]domain.ManagementKey(nil), snapshot.Keys...)
	seenBound := map[int64]bool{}
	for i := range keys {
		key := &keys[i]
		key.LocalTokenID = 0
		if key.Secret == "" {
			continue
		}
		if len(key.Secret) > 8192 || strings.ContainsAny(key.Secret, "\r\n\x00") {
			return result, errors.New("invalid synchronized key")
		}
		for _, lt := range locals {
			if subtle.ConstantTimeCompare([]byte(lt.secret), []byte(key.Secret)) == 1 {
				key.LocalTokenID = lt.id
				break
			}
		}
		if key.LocalTokenID == 0 {
			// 新 Key：加密导入、默认启用、不设默认标记、默认探测配置行。
			name := strings.TrimSpace(key.Name)
			if name == "" || len(name) > 180 {
				name = fmt.Sprintf("同步 Key %d", key.ID)
			}
			base := name
			for suffix := 1; names[name]; suffix++ {
				name = fmt.Sprintf("%s (同步 %d)", base, suffix)
			}
			sealed, err := s.encrypt(key.Secret)
			if err != nil {
				return result, err
			}
			res, err := tx.ExecContext(ctx, `
				INSERT INTO account_tokens(account_id, name, credential, enabled, is_default, created_at, upstream_id)
				VALUES(?,?,?,1,0,?,?)`, accountID, name, sealed, FormatTime(now), key.ID)
			if err != nil {
				return result, wrap("import snapshot token", err)
			}
			tokenID, err := res.LastInsertId()
			if err != nil {
				return result, wrap("import snapshot token id", err)
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO model_pool_config(token_id, version, config) VALUES(?,1,?)`,
				tokenID, jsonString(domain.DefaultModelPoolConfig())); err != nil {
				return result, wrap("init imported token pool", err)
			}
			key.LocalTokenID = tokenID
			names[name] = true
			locals = append(locals, localToken{id: tokenID, name: name, secret: key.Secret})
			result.ImportedTokenIDs = append(result.ImportedTokenIDs, tokenID)
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE account_tokens SET upstream_id=? WHERE id=? AND upstream_id<>?`,
				key.ID, key.LocalTokenID, key.ID); err != nil {
				return result, wrap("bind token upstream id", err)
			}
		}
		// 4) 重算计费设置（manual 保留；其余按快照与当前分组重算）。
		if err := s.refreshSnapshotKeySettingsTx(ctx, tx, key.LocalTokenID, *key, snapshot, now, intervalMinutes); err != nil {
			return result, err
		}
		if !seenBound[key.LocalTokenID] {
			seenBound[key.LocalTokenID] = true
			result.BoundTokenIDs = append(result.BoundTokenIDs, key.LocalTokenID)
		}
		key.Secret = ""
	}

	// 5) 快照落库：syncedAt=now、source 固定、无密钥、回写 localTokenId。
	snapshot.Keys = keys
	snapshot.SyncedAt = FormatTime(now)
	snapshot.Source = snapshotSourceManagement
	raw, err := snapshot.MarshalSnapshotForStorage()
	if err != nil {
		return result, wrap("encode management snapshot", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_management(account_id, snapshot, last_attempt_at, last_error)
		VALUES(?,?,?,'')
		ON CONFLICT(account_id) DO UPDATE SET
			snapshot=excluded.snapshot, last_attempt_at=excluded.last_attempt_at, last_error=''`,
		accountID, string(raw), FormatTime(now)); err != nil {
		return result, wrap("save management snapshot", err)
	}
	if err := tx.Commit(); err != nil {
		return result, wrap("commit management snapshot", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return result, nil
}

// loadTokenSettingsTx 读取某本地 Key 的计费设置；不存在或不可读时返回 has=false
// （不可读的设置不保留不可信字段，由本次证据重建）。
func loadTokenSettingsTx(ctx context.Context, tx *sql.Tx, tokenID int64) (domain.TokenGatewaySettings, bool, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tokenID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.TokenGatewaySettings{}, false, nil
	}
	if err != nil {
		return domain.TokenGatewaySettings{}, false, wrap("load token settings", err)
	}
	var out domain.TokenGatewaySettings
	if err := decodeJSON(raw, &out); err != nil {
		return domain.TokenGatewaySettings{}, false, nil
	}
	if out.BillingMode == "" {
		out.BillingMode = domain.BillingUnknown
	}
	return out, true, nil
}

// saveTokenSettingsTx 落库计费设置（瞬时倍率字段不落库）。
func saveTokenSettingsTx(ctx context.Context, tx *sql.Tx, tokenID int64, settings domain.TokenGatewaySettings) error {
	encoded, err := marshalTokenSettings(settings)
	if err != nil {
		return wrap("encode token settings", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO token_gateway_settings(token_id, settings) VALUES(?,?)
		ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`, tokenID, encoded); err != nil {
		return wrap("save token settings", err)
	}
	return nil
}

// refreshSnapshotKeySettingsTx 重算单个 Key 的导入计费设置（FR-UP-017/018）：
// manual 不被覆盖；其余按本次快照重算并保留操作员配置与（未漂移的）核验实际倍率。
func (s *Store) refreshSnapshotKeySettingsTx(ctx context.Context, tx *sql.Tx, tokenID int64, key domain.ManagementKey, snapshot domain.ManagementSnapshot, now time.Time, intervalMinutes int) error {
	current, hasCurrent, err := loadTokenSettingsTx(ctx, tx, tokenID)
	if err != nil {
		return err
	}
	if hasCurrent && current.BillingSource == domain.BillingSourceManual {
		return nil
	}
	next := recomputeSnapshotSettings(current, hasCurrent, key, snapshot, now, intervalMinutes)
	return saveTokenSettingsTx(ctx, tx, tokenID, next)
}

// recomputeSnapshotSettings 按快照重算计费设置（docs/plan-m4.md §5.1 第 4 步）：
//
//   - BillingMode：分组 standard→balance、subscription→subscription、缺组/未知→unknown；
//   - BillingSource=sub2api_snapshot；BillingValidUntil=min(now+SnapshotTTLForInterval(interval), key.ExpiresAt)；
//   - GroupID/GroupRate/SnapshotRate 来自快照分组；
//   - 保留 Concurrency/RPMLimit/ManualRate/MaxAccountInflight；
//   - 原 BillingSource==sub2api_key_group 且仍同分组、仍 balance、基础倍率未变时，保留
//     BillingSource/EffectiveRate/GroupRate/GroupID；其余清 EffectiveRate。
func recomputeSnapshotSettings(current domain.TokenGatewaySettings, hasCurrent bool, key domain.ManagementKey, snapshot domain.ManagementSnapshot, now time.Time, intervalMinutes int) domain.TokenGatewaySettings {
	next := domain.TokenGatewaySettings{
		BillingMode:        domain.BillingUnknown,
		BillingSource:      domain.BillingSourceSnapshot,
		Concurrency:        current.Concurrency,
		RPMLimit:           current.RPMLimit,
		ManualRate:         current.ManualRate,
		MaxAccountInflight: current.MaxAccountInflight,
	}
	// 有效期 = 2×间隔（clamp [15m,24h]），并受 Key 自身到期时间封顶（FR-UP-016）。
	until := now.Add(domain.SnapshotTTLForInterval(intervalMinutes))
	if key.ExpiresAt != "" {
		if expiry, err := time.Parse(time.RFC3339, key.ExpiresAt); err == nil {
			if expiry.Before(until) {
				until = expiry
			}
		} else {
			// 无法解析的到期时间不构成有效证据：窗口当场失效，等待下一次同步或核验。
			until = now
		}
	}
	validUntil := until
	next.BillingValidUntil = &validUntil

	var group *domain.ManagementGroup
	if key.GroupID != nil {
		group = snapshot.GroupByID(*key.GroupID)
	}
	if group == nil {
		return next
	}
	next.GroupID = fmt.Sprintf("%d", group.ID)
	if group.Rate != nil && usableRateValue(*group.Rate) {
		base := *group.Rate
		next.GroupRate = &base
	}
	next.SnapshotRate = domain.SnapshotWindowRate(*group)
	switch group.SubscriptionType {
	case domain.ManagementSubscriptionStandard:
		next.BillingMode = domain.BillingBalance
	case domain.ManagementSubscriptionSubscription:
		next.BillingMode = domain.BillingSubscription
	default:
		next.BillingMode = domain.BillingUnknown
	}
	// 核验过的实际倍率只在"同分组、仍 balance、基础倍率未变"时保留（GAP-M4-06 简化版）。
	if hasCurrent && current.BillingSource == domain.BillingSourceInspection &&
		current.BillingMode == domain.BillingBalance && next.BillingMode == domain.BillingBalance &&
		key.GroupID != nil && current.GroupID == next.GroupID &&
		current.GroupRate != nil && next.GroupRate != nil &&
		domain.SameRate(*current.GroupRate, *next.GroupRate) {
		next.BillingSource = current.BillingSource
		next.GroupID = current.GroupID
		next.GroupRate = current.GroupRate
		if current.EffectiveRate != nil {
			rate := *current.EffectiveRate
			next.EffectiveRate = &rate
		}
	}
	return next
}

// usableRateValue 报告上游倍率是否可作为价格证据（有限、非负、不超过 100000）。
func usableRateValue(rate float64) bool {
	if rate != rate || rate < 0 || rate > 100000 {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// 凭证轮换与账号详情（FR-UP-011/012/024）
// ---------------------------------------------------------------------------

// sessionRecoveredMetadata 把会话生命周期改写为"已验证可用"：清 recovery/退避/失败计数，
// AccessState=usable；renewed 为真时记录 lastRefreshAt=now。
func sessionRecoveredMetadata(metadata string, now time.Time, renewed bool) string {
	var state domain.SessionLifecycle
	_ = decodeJSON(metadata, &state)
	state.RefreshRecoveryRequired = false
	state.RefreshRetryAt = nil
	state.RefreshFailCount = 0
	state.LastRefreshError = ""
	state.AccessState = "usable"
	if renewed {
		state.LastRefreshAt = FormatTime(now)
	}
	if state.LastRefreshAttemptAt == "" {
		state.LastRefreshAttemptAt = FormatTime(now)
	}
	return jsonString(state)
}

// RotateAccountCredential 处理管理凭证更新（FR-UP-011/012/024）：
//
//   - 先以 OldAccess 做常量时间 CAS（不匹配 → ErrManagementChanged）；
//   - UserID>0（已校验为当前绑定上游用户）：同用户续期，更新名称/凭据/到期/会话身份，
//     不清快照、Key 编号、计费与代次；换 Access 且未给新 Refresh 时清除旧 Refresh；
//     旧绑定身份（会话/快照）非零且不同 → ErrManagementIdentity，同站点他账号已绑定 →
//     ErrSessionAccountDuplicate；
//   - UserID==0（无法校验）：有 Key → ErrAccountHasKeys；带 Refresh → ErrCredentialSetUnverified；
//     否则代次 +1、清空快照/上游编号/Refresh/会话身份、重置非 manual 计费设置、隔离未完成补账
//     （已匹配费用与历史请求保留），返回 refreshToken=cleared。
//
// 全程不写明文到日志或响应。
func (s *Store) RotateAccountCredential(ctx context.Context, accountID int64, rot CredentialRotation, now time.Time) (CredentialOutcome, error) {
	outcome := CredentialOutcome{}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return outcome, wrap("begin credential rotation", err)
	}
	defer tx.Rollback()

	var currentName, credentialCipher string
	var epoch, siteID int64
	if err := tx.QueryRowContext(ctx, `
		SELECT name, credential, management_epoch, site_id FROM accounts WHERE id=?`, accountID).
		Scan(&currentName, &credentialCipher, &epoch, &siteID); err != nil {
		return outcome, wrap("load rotation account", err)
	}
	currentAccess, err := s.decrypt(credentialCipher)
	if err != nil {
		return outcome, err
	}
	if subtle.ConstantTimeCompare([]byte(currentAccess), []byte(rot.OldAccess)) != 1 {
		return outcome, ErrManagementChanged
	}
	var keyCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM account_tokens WHERE account_id=?`, accountID).Scan(&keyCount); err != nil {
		return outcome, wrap("count account keys", err)
	}
	hasKeys := keyCount > 0
	outcome.HasKeys = hasKeys
	accessChanged := rot.Access != "" && subtle.ConstantTimeCompare([]byte(currentAccess), []byte(rot.Access)) != 1

	name := currentName
	if rot.Name != "" {
		name = rot.Name
	}

	if rot.UserID > 0 {
		// 旧绑定身份（会话/快照）非零且不同 → 不是同一上游用户。
		var bound sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT upstream_user_id FROM account_sessions WHERE account_id=?`, accountID).Scan(&bound); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return outcome, wrap("load session identity", err)
		}
		if bound.Valid && bound.Int64 > 0 && bound.Int64 != rot.UserID {
			return outcome, ErrManagementIdentity
		}
		var snapRaw string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(snapshot,'') FROM account_management WHERE account_id=?`, accountID).Scan(&snapRaw); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return outcome, wrap("load management snapshot", err)
		}
		if raw := strings.TrimSpace(snapRaw); raw != "" && raw != "{}" {
			var snap domain.ManagementSnapshot
			if err := decodeJSON(raw, &snap); err != nil {
				return outcome, wrap("decode management snapshot", err)
			}
			if snap.Profile.ID != 0 && snap.Profile.ID != rot.UserID {
				return outcome, ErrManagementIdentity
			}
		}
		duplicate, err := identityBoundElsewhere(ctx, tx, siteID, rot.UserID, accountID)
		if err != nil {
			return outcome, err
		}
		if duplicate {
			return outcome, ErrSessionAccountDuplicate
		}

		// 同用户续期：只移动名称/凭据/到期/会话状态，不清快照、Key 编号、计费与代次。
		if name != currentName {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET name=? WHERE id=?`, name, accountID); err != nil {
				return outcome, wrap("rename account", err)
			}
		}
		if accessChanged {
			sealed, err := s.encrypt(rot.Access)
			if err != nil {
				return outcome, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET credential=? WHERE id=?`, sealed, accountID); err != nil {
				return outcome, wrap("replace account credential", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO account_sessions(account_id, site_id)
			SELECT a.id, a.site_id FROM accounts a WHERE a.id=?
			ON CONFLICT(account_id) DO NOTHING`, accountID); err != nil {
			return outcome, wrap("ensure session row", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE account_sessions SET upstream_user_id=?, site_id=(SELECT a.site_id FROM accounts a WHERE a.id=?)
			WHERE account_id=?`, rot.UserID, accountID, accountID); err != nil {
			return outcome, sessionWriteError(err)
		}
		switch {
		case rot.Refresh != "":
			sealed, err := s.encrypt(rot.Refresh)
			if err != nil {
				return outcome, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET refresh=? WHERE account_id=?`, sealed, accountID); err != nil {
				return outcome, wrap("store session refresh", err)
			}
			outcome.RefreshToken = "stored"
		case accessChanged:
			// 旧 Refresh 属于旧 Access；保留它会让下一次后台续期覆盖刚换上的新 Access。
			if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET refresh='' WHERE account_id=?`, accountID); err != nil {
				return outcome, wrap("clear session refresh", err)
			}
			outcome.RefreshToken = "cleared"
		default:
			outcome.RefreshToken = "unchanged"
		}
		switch {
		case rot.ExpiresAt != nil:
			if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET expires_at=? WHERE account_id=?`, *rot.ExpiresAt, accountID); err != nil {
				return outcome, wrap("store session expiry", err)
			}
		case accessChanged || rot.Refresh != "":
			// 新凭证未提供到期时间：旧到期不属于新凭证，清空避免假性 refresh_due。
			if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET expires_at=NULL WHERE account_id=?`, accountID); err != nil {
				return outcome, wrap("clear session expiry", err)
			}
		}
		var metadata string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(metadata,'{}') FROM account_sessions WHERE account_id=?`, accountID).Scan(&metadata); err != nil {
			return outcome, wrap("load session metadata", err)
		}
		meta := sessionRecoveredMetadata(metadata, now, accessChanged || rot.Refresh != "")
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET metadata=? WHERE account_id=?`, meta, accountID); err != nil {
			return outcome, wrap("store session lifecycle", err)
		}
		outcome.Epoch = epoch
		if err := tx.Commit(); err != nil {
			return outcome, wrap("commit credential rotation", err)
		}
		s.bumpCatalogFromWrite(ctx)
		return outcome, nil
	}

	// UserID == 0：新凭证无法验证归属。
	if hasKeys {
		return outcome, ErrAccountHasKeys
	}
	if rot.Refresh != "" {
		return outcome, ErrCredentialSetUnverified
	}

	if name != currentName {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET name=? WHERE id=?`, name, accountID); err != nil {
			return outcome, wrap("rename account", err)
		}
	}
	if rot.Access != "" {
		sealed, err := s.encrypt(rot.Access)
		if err != nil {
			return outcome, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET credential=? WHERE id=?`, sealed, accountID); err != nil {
			return outcome, wrap("replace account credential", err)
		}
	}
	newEpoch := epoch + 1
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET management_epoch=? WHERE id=?`, newEpoch, accountID); err != nil {
		return outcome, wrap("bump management epoch", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE account_management SET snapshot='{}', last_attempt_at='', last_error='' WHERE account_id=?`, accountID); err != nil {
		return outcome, wrap("clear management snapshot", err)
	}
	// 清 Refresh 与会话身份；操作员给出的新 Access 到期保留（未提供则清空）。
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_sessions(account_id, site_id, refresh, expires_at, upstream_user_id, metadata)
		SELECT a.id, a.site_id, '', ?, NULL, '{}' FROM accounts a WHERE a.id=?
		ON CONFLICT(account_id) DO UPDATE SET
			refresh='', expires_at=excluded.expires_at, upstream_user_id=NULL, metadata='{}'`,
		nullInt64(rot.ExpiresAt), accountID); err != nil {
		return outcome, wrap("reset account session", err)
	}
	// 旧身份的上游 Key 编号不得继承。
	if _, err := tx.ExecContext(ctx, `UPDATE account_tokens SET upstream_id=0 WHERE account_id=?`, accountID); err != nil {
		return outcome, wrap("clear token upstream ids", err)
	}
	if err := resetAccountTokenSettingsTx(ctx, tx, accountID); err != nil {
		return outcome, err
	}
	// 调账隔离：未完成补账成为终态 detached；已匹配费用与历史请求保留（FR-BILL-009）。
	if err := detachAccountBillingTx(ctx, tx, accountID, domain.BillingSourceIdentityChanged); err != nil {
		return outcome, err
	}
	if err := tx.Commit(); err != nil {
		return outcome, wrap("commit credential replacement", err)
	}
	s.bumpCatalogFromWrite(ctx)
	outcome.RefreshToken = "cleared"
	outcome.Epoch = newEpoch
	outcome.HasKeys = false
	return outcome, nil
}

// resetAccountTokenSettingsTx 把账号下非 manual 的计费设置重置为换绑占位：
// billingMode=unknown、billingSource=management_identity_changed；保留并发/RPM/人工倍率，
// 清空 validUntil/group/effective/snapshot。manual 设置保持原样（FR-UP-012/017）。
func resetAccountTokenSettingsTx(ctx context.Context, tx *sql.Tx, accountID int64) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT t.id, g.settings FROM account_tokens t
		JOIN token_gateway_settings g ON g.token_id = t.id
		WHERE t.account_id=? ORDER BY t.id`, accountID)
	if err != nil {
		return wrap("load account token settings", err)
	}
	type update struct {
		tokenID  int64
		settings domain.TokenGatewaySettings
	}
	updates := make([]update, 0, 4)
	for rows.Next() {
		var tokenID int64
		var raw string
		if err := rows.Scan(&tokenID, &raw); err != nil {
			rows.Close()
			return wrap("scan account token settings", err)
		}
		var current domain.TokenGatewaySettings
		_ = decodeJSON(raw, &current)
		if current.BillingSource == domain.BillingSourceManual {
			continue
		}
		updates = append(updates, update{tokenID: tokenID, settings: domain.TokenGatewaySettings{
			BillingMode:        domain.BillingUnknown,
			BillingSource:      domain.BillingSourceIdentityChanged,
			Concurrency:        current.Concurrency,
			RPMLimit:           current.RPMLimit,
			ManualRate:         current.ManualRate,
			MaxAccountInflight: current.MaxAccountInflight,
		}})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return wrap("iterate account token settings", err)
	}
	rows.Close()
	for _, u := range updates {
		if err := saveTokenSettingsTx(ctx, tx, u.tokenID, u.settings); err != nil {
			return err
		}
	}
	return nil
}

// UpdateAccountDetails 只改本地账号显示名称（FR-UP-010/024）：名称为空时保持当前名称；
// 同站点名称重复 → ErrDuplicate；账号不存在 → ErrNotFound。
func (s *Store) UpdateAccountDetails(ctx context.Context, accountID int64, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin account details", err)
	}
	defer tx.Rollback()
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM accounts WHERE id=?`, accountID).Scan(&current); err != nil {
		return wrap("load account name", err)
	}
	if name == "" {
		name = current
	}
	if name != current {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET name=? WHERE id=?`, name, accountID); err != nil {
			return wrap("rename account", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrap("commit account details", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}
