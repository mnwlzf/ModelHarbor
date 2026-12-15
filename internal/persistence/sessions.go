package persistence

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// ErrSessionAccountDuplicate 表示同一站点下同一上游用户已经绑定到另一个本地账号
// （FR-UP-011：同一上游用户只能绑定一个本地账号，避免一份凭证被拆到两个并发/冷却域）。
var ErrSessionAccountDuplicate = errors.New("upstream session account already connected")

// sessionWriteError 把 account_sessions 唯一索引冲突归一为 ErrSessionAccountDuplicate，
// 其余错误走通用包装（写入竞争失败不应表现为不透明错误）。
func sessionWriteError(err error) error {
	if err == nil {
		return nil
	}
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "unique constraint") && strings.Contains(low, "account_sessions") {
		return ErrSessionAccountDuplicate
	}
	return wrap("write session", err)
}

// identityBoundElsewhere 报告同站点其他账号是否已经绑定该上游用户：会话绑定
// （account_sessions.upstream_user_id）或最近一次成功快照（profile.id）任一命中即算。
// accountID<=0 表示"除自己以外"没有可排除的账号（新建账号场景）。
func identityBoundElsewhere(ctx context.Context, q queryRower, siteID, userID, accountID int64) (bool, error) {
	if userID <= 0 {
		return false, nil
	}
	var bound int
	err := q.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM accounts a
		WHERE a.site_id=? AND a.id<>? AND (
			EXISTS(SELECT 1 FROM account_sessions se WHERE se.account_id=a.id AND se.upstream_user_id=?)
			OR EXISTS(SELECT 1 FROM account_management m
				WHERE m.account_id=a.id AND m.snapshot<>'' AND json_valid(m.snapshot)
				  AND json_type(m.snapshot,'$.profile.id')='integer'
				  AND json_extract(m.snapshot,'$.profile.id')=?)
		)`, siteID, accountID, userID, userID).Scan(&bound)
	if err != nil {
		return false, wrap("check identity binding", err)
	}
	return bound > 0, nil
}

// snapshotIdentity 返回账号最近成功快照绑定的上游用户 ID（无快照/无 profile → 0）。
// 用于身份变更校验：快照属于旧上游用户时，不得把会话改绑到另一个用户。
func snapshotIdentity(ctx context.Context, q queryRower, accountID int64) (int64, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(snapshot,'') FROM account_management WHERE account_id=?`, accountID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, wrap("load management snapshot", err)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return 0, nil
	}
	var snap domain.ManagementSnapshot
	if err := decodeJSON(raw, &snap); err != nil {
		return 0, wrap("decode management snapshot", err)
	}
	return snap.Profile.ID, nil
}

// AccountSession 返回账号的会话托管视图（FR-UP-023）：不含明文 Refresh Token 时
// 只通过 json:"-" 的 RefreshToken 字段在进程内交给 platform 续期。
// 账号不存在 → ErrNotFound；没有会话行 → 零值 + Describe 得出的状态。
func (s *Store) AccountSession(ctx context.Context, accountID int64) (domain.AccountSession, error) {
	var out domain.AccountSession
	var epoch int64
	if err := s.db.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, accountID).Scan(&epoch); err != nil {
		return out, wrap("get account epoch", err)
	}
	out.ManagementEpoch = epoch

	var cipher, metadata string
	var expiry, user sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT refresh, expires_at, upstream_user_id, metadata FROM account_sessions WHERE account_id=?`, accountID).
		Scan(&cipher, &expiry, &user, &metadata)
	if errors.Is(err, sql.ErrNoRows) {
		out.Describe(time.Now())
		return out, nil
	}
	if err != nil {
		return out, wrap("get account session", err)
	}
	if err := decodeJSON(metadata, &out.SessionLifecycle); err != nil {
		return out, wrap("decode session lifecycle", err)
	}
	if cipher != "" {
		plain, err := s.decrypt(cipher)
		if err != nil {
			return out, err
		}
		out.RefreshToken = plain
		out.HasRefreshToken = true
	}
	if expiry.Valid {
		v := expiry.Int64
		out.TokenExpiresAt = &v
	}
	if user.Valid && user.Int64 > 0 {
		v := user.Int64
		out.UpstreamUserID = &v
	}
	out.Describe(time.Now())
	return out, nil
}

// CreateSessionAccount 单事务创建"会话式"账号（FR-UP-009）：加密 Access Token 写 accounts，
// 加密 Refresh Token、毫秒到期与上游用户写 account_sessions。
// 同站点同一上游用户重复 → ErrSessionAccountDuplicate；名称重复 → ErrDuplicate；
// profile.id<=0（或名称空白）→ ErrManagementIdentity。
func (s *Store) CreateSessionAccount(ctx context.Context, siteID int64, name, access, refresh string, expiresAt *int64, userID *int64, now time.Time) (int64, error) {
	name = strings.TrimSpace(name)
	if userID == nil || *userID <= 0 || name == "" {
		return 0, ErrManagementIdentity
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, wrap("begin session account", err)
	}
	defer tx.Rollback()

	var sites int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sites WHERE id=?`, siteID).Scan(&sites); err != nil {
		return 0, wrap("resolve session site", err)
	}
	if sites == 0 {
		return 0, ErrNotFound
	}
	// 同站点同上游用户唯一（会话绑定或已同步快照任一命中都算重复）。
	duplicate, err := identityBoundElsewhere(ctx, tx, siteID, *userID, 0)
	if err != nil {
		return 0, err
	}
	if duplicate {
		return 0, ErrSessionAccountDuplicate
	}

	accessCipher, err := s.encrypt(access)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO accounts(site_id, name, credential, enabled, created_at) VALUES(?,?,?,1,?)`,
		siteID, name, accessCipher, FormatTime(now))
	if err != nil {
		return 0, wrap("create session account", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, wrap("create session account id", err)
	}
	refreshCipher, err := s.encrypt(refresh)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_sessions(account_id, site_id, refresh, expires_at, upstream_user_id)
		VALUES(?,?,?,?,?)`, id, siteID, refreshCipher, nullInt64(expiresAt), *userID); err != nil {
		return 0, sessionWriteError(err)
	}
	if err := tx.Commit(); err != nil {
		return 0, wrap("commit session account", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return id, nil
}

// verifySessionCAS 在事务内校验轮换凭据：先解密比对旧 access；oldRefresh 非空时
// 再比对旧 refresh（"若提供"）。不匹配 → ErrManagementChanged（FR-UP-024）。
func (s *Store) verifySessionCAS(ctx context.Context, tx *sql.Tx, accountID int64, oldAccess, oldRefresh string) (access, refresh, metadata string, err error) {
	var accessCipher, refreshCipher string
	err = tx.QueryRowContext(ctx, `SELECT credential FROM accounts WHERE id=?`, accountID).Scan(&accessCipher)
	if err != nil {
		return "", "", "", wrap("load session access", err)
	}
	access, err = s.decrypt(accessCipher)
	if err != nil {
		return "", "", "", err
	}
	if subtle.ConstantTimeCompare([]byte(access), []byte(oldAccess)) != 1 {
		return "", "", "", ErrManagementChanged
	}
	err = tx.QueryRowContext(ctx, `SELECT refresh, metadata FROM account_sessions WHERE account_id=?`, accountID).
		Scan(&refreshCipher, &metadata)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", "", wrap("load session refresh", err)
	}
	refresh, err = s.decrypt(refreshCipher)
	if err != nil {
		return "", "", "", err
	}
	if oldRefresh != "" && subtle.ConstantTimeCompare([]byte(refresh), []byte(oldRefresh)) != 1 {
		return "", "", "", ErrManagementChanged
	}
	return access, refresh, metadata, nil
}

// PatchSession 由操作员补录/更新会话（FR-UP-023）：先做凭证 CAS（旧 access，及提供的旧
// refresh），再在 userID>0 且与已绑定身份一致时写入 Refresh Token / 到期，并绑定上游身份。
// 已验证的 access 让会话恢复 usable（清 recovery/退避/失败计数）。
func (s *Store) PatchSession(ctx context.Context, accountID int64, oldAccess, oldRefresh string, refresh *string, expiresAt *int64, clearRefresh bool, userID int64, now time.Time) error {
	if userID <= 0 {
		return ErrManagementIdentity
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin patch session", err)
	}
	defer tx.Rollback()

	_, _, metadata, err := s.verifySessionCAS(ctx, tx, accountID, oldAccess, oldRefresh)
	if err != nil {
		return err
	}
	var siteID int64
	var bound sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT site_id FROM accounts WHERE id=?`, accountID).Scan(&siteID); err != nil {
		return wrap("load session site", err)
	}
	err = tx.QueryRowContext(ctx, `SELECT upstream_user_id FROM account_sessions WHERE account_id=?`, accountID).Scan(&bound)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wrap("load session identity", err)
	}
	if bound.Valid && bound.Int64 > 0 && bound.Int64 != userID {
		return ErrManagementIdentity
	}
	// 最近快照属于其他上游用户时同样拒绝：会话身份与快照身份不得指向两个人。
	snapUser, err := snapshotIdentity(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if snapUser != 0 && snapUser != userID {
		return ErrManagementIdentity
	}
	duplicate, err := identityBoundElsewhere(ctx, tx, siteID, userID, accountID)
	if err != nil {
		return err
	}
	if duplicate {
		return ErrSessionAccountDuplicate
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_sessions(account_id, site_id)
		SELECT a.id, a.site_id FROM accounts a WHERE a.id=?
		ON CONFLICT(account_id) DO NOTHING`, accountID); err != nil {
		return wrap("ensure session row", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE account_sessions SET upstream_user_id=?, site_id=(SELECT a.site_id FROM accounts a WHERE a.id=?)
		WHERE account_id=?`, userID, accountID, accountID); err != nil {
		return sessionWriteError(err)
	}

	storedRefresh := false
	switch {
	case clearRefresh:
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET refresh='' WHERE account_id=?`, accountID); err != nil {
			return wrap("clear session refresh", err)
		}
	case refresh != nil && *refresh != "":
		sealed, err := s.encrypt(*refresh)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET refresh=? WHERE account_id=?`, sealed, accountID); err != nil {
			return wrap("store session refresh", err)
		}
		storedRefresh = true
	}
	if expiresAt != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET expires_at=? WHERE account_id=?`, *expiresAt, accountID); err != nil {
			return wrap("store session expiry", err)
		}
	}

	// 已验证的 access 代表会话当前可用：清掉 rejected/recovery/退避状态，保留历史时间戳。
	var state domain.SessionLifecycle
	if err := decodeJSON(metadata, &state); err != nil {
		return wrap("decode session lifecycle", err)
	}
	state.RefreshRecoveryRequired = false
	state.RefreshRetryAt = nil
	state.RefreshFailCount = 0
	state.LastRefreshError = ""
	state.AccessState = "usable"
	if storedRefresh {
		state.LastRefreshAt = FormatTime(now)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET metadata=? WHERE account_id=?`, jsonString(state), accountID); err != nil {
		return wrap("store session lifecycle", err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("commit patch session", err)
	}
	return nil
}

// SaveSessionLifecycle 只写 account_sessions.metadata（SessionLifecycle JSON，FR-UP-022/023）。
// 写入前做凭证 CAS；错误原因与 AccessState 归一为固定词表，避免把任意上游错误落库。
func (s *Store) SaveSessionLifecycle(ctx context.Context, accountID int64, oldAccess, oldRefresh string, lifecycle domain.SessionLifecycle) error {
	switch lifecycle.LastRefreshError {
	case "", "refresh_failed", "refresh_identity_changed", "reauth_required":
	default:
		lifecycle.LastRefreshError = "refresh_failed"
	}
	switch lifecycle.AccessState {
	case "unknown", "usable", "rejected":
	default:
		lifecycle.AccessState = "unknown"
	}
	if lifecycle.RefreshFailCount < 0 {
		lifecycle.RefreshFailCount = 0
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin session lifecycle", err)
	}
	defer tx.Rollback()
	if _, _, _, err := s.verifySessionCAS(ctx, tx, accountID, oldAccess, oldRefresh); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_sessions(account_id, site_id)
		SELECT a.id, a.site_id FROM accounts a WHERE a.id=?
		ON CONFLICT(account_id) DO NOTHING`, accountID); err != nil {
		return wrap("ensure session row", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE account_sessions SET metadata=? WHERE account_id=?`,
		jsonString(lifecycle), accountID); err != nil {
		return wrap("store session lifecycle", err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("commit session lifecycle", err)
	}
	return nil
}

// RefreshSessionCAS 是托管续期的落库入口（FR-UP-022）：严格比对旧 access 与旧 refresh，
// 要求会话已绑定到 userID，随后写入新 access/refresh/到期并清空 recovery、重置失败计数、
// 写 lastRefreshAt、AccessState=usable。续期不改变归属，也不清快照或代次。
func (s *Store) RefreshSessionCAS(ctx context.Context, accountID int64, oldAccess, oldRefresh, newAccess, newRefresh string, expiresAtMs int64, userID int64, now time.Time) error {
	if userID <= 0 {
		return ErrManagementIdentity
	}
	if newAccess == "" {
		return errors.New("new access token is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin refresh session", err)
	}
	defer tx.Rollback()

	var accessCipher, refreshCipher, metadata string
	var bound sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT a.credential, COALESCE(se.refresh,''), COALESCE(se.metadata,'{}'), se.upstream_user_id
		FROM accounts a LEFT JOIN account_sessions se ON se.account_id = a.id
		WHERE a.id=?`, accountID).Scan(&accessCipher, &refreshCipher, &metadata, &bound)
	if err != nil {
		return wrap("load refresh session", err)
	}
	access, err := s.decrypt(accessCipher)
	if err != nil {
		return err
	}
	refresh, err := s.decrypt(refreshCipher)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(access), []byte(oldAccess)) != 1 ||
		subtle.ConstantTimeCompare([]byte(refresh), []byte(oldRefresh)) != 1 {
		return ErrManagementChanged
	}
	if !bound.Valid || bound.Int64 != userID {
		return ErrManagementIdentity
	}

	sealedAccess, err := s.encrypt(newAccess)
	if err != nil {
		return err
	}
	sealedRefresh := refreshCipher
	if newRefresh != "" {
		if sealedRefresh, err = s.encrypt(newRefresh); err != nil {
			return err
		}
	}
	var expires any
	if expiresAtMs > 0 {
		expires = expiresAtMs
	}

	var state domain.SessionLifecycle
	if err := decodeJSON(metadata, &state); err != nil {
		return wrap("decode session lifecycle", err)
	}
	state.RefreshRecoveryRequired = false
	state.RefreshRetryAt = nil
	state.RefreshFailCount = 0
	state.LastRefreshError = ""
	state.LastRefreshAt = FormatTime(now)
	if state.LastRefreshAttemptAt == "" {
		state.LastRefreshAttemptAt = FormatTime(now)
	}
	state.AccessState = "usable"

	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET credential=? WHERE id=?`, sealedAccess, accountID); err != nil {
		return wrap("store refreshed access", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE account_sessions SET refresh=?, expires_at=?, metadata=? WHERE account_id=?`,
		sealedRefresh, expires, jsonString(state), accountID); err != nil {
		return wrap("store refreshed session", err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("commit refresh session", err)
	}
	return nil
}

// BindSessionIdentity 把已校验的上游用户绑定到账号（FR-UP-011）：旧绑定非零且不同 →
// ErrManagementIdentity；同站点他账号已绑定 → ErrSessionAccountDuplicate。
func (s *Store) BindSessionIdentity(ctx context.Context, accountID, userID int64) error {
	if userID <= 0 {
		return ErrManagementIdentity
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin bind session identity", err)
	}
	defer tx.Rollback()

	var siteID int64
	if err := tx.QueryRowContext(ctx, `SELECT site_id FROM accounts WHERE id=?`, accountID).Scan(&siteID); err != nil {
		return wrap("load bind account", err)
	}
	var bound sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT upstream_user_id FROM account_sessions WHERE account_id=?`, accountID).Scan(&bound)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wrap("load session identity", err)
	}
	if bound.Valid && bound.Int64 > 0 && bound.Int64 != userID {
		return ErrManagementIdentity
	}
	// 最近快照属于其他上游用户时同样拒绝：会话身份与快照身份不得指向两个人。
	snapUser, err := snapshotIdentity(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if snapUser != 0 && snapUser != userID {
		return ErrManagementIdentity
	}
	duplicate, err := identityBoundElsewhere(ctx, tx, siteID, userID, accountID)
	if err != nil {
		return err
	}
	if duplicate {
		return ErrSessionAccountDuplicate
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO account_sessions(account_id, site_id, upstream_user_id)
		SELECT a.id, a.site_id, ? FROM accounts a WHERE a.id=?
		ON CONFLICT(account_id) DO UPDATE SET
			upstream_user_id=excluded.upstream_user_id, site_id=excluded.site_id`,
		userID, accountID); err != nil {
		return sessionWriteError(err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("commit bind session identity", err)
	}
	return nil
}

// IdentityBoundElsewhere 报告同站点其他账号是否已绑定该上游用户：检查
// account_sessions.upstream_user_id 与最近成功快照的 profile.id（FR-UP-011）。
func (s *Store) IdentityBoundElsewhere(ctx context.Context, siteID, userID, accountID int64) (bool, error) {
	return identityBoundElsewhere(ctx, s.db, siteID, userID, accountID)
}
