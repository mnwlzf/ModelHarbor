package persistence

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"
)

type AccountSession struct {
	HasRefreshToken bool   `json:"hasRefreshToken"`
	TokenExpiresAt  *int64 `json:"tokenExpiresAt"`
	UpstreamUserID  *int64 `json:"upstreamUserId"`
	RefreshToken    string `json:"-"`
	SessionLifecycle
	Status        string `json:"status"`
	StatusMessage string `json:"statusMessage"`
}

type SessionLifecycle struct {
	RefreshRecoveryRequired bool   `json:"refreshRecoveryRequired"`
	LastRefreshAt           string `json:"lastRefreshAt"`
	LastRefreshAttemptAt    string `json:"lastRefreshAttemptAt"`
	LastRefreshError        string `json:"lastRefreshError"`
	RefreshRetryAt          *int64 `json:"refreshRetryAt"`
	RefreshFailCount        int    `json:"refreshFailCount"`
	AccessState             string `json:"accessState"`
}

func (v *AccountSession) Describe(now time.Time) {
	if v.AccessState == "" {
		v.AccessState = "unknown"
	}
	switch {
	case v.RefreshRecoveryRequired:
		v.Status = "reauth_required"
		v.StatusMessage = "续期结果未能安全保存，请重新验证并补录会话；不会重复使用可能已轮换的 Refresh Token"
	case v.AccessState == "rejected":
		v.Status = "reauth_required"
		v.StatusMessage = "当前管理请求被拒绝，请检查会话或重新验证凭证"
	case !v.HasRefreshToken:
		v.Status = "unmanaged"
		v.StatusMessage = "未托管 Refresh Token；将继续尝试当前 Access Token，过期后需重新认证"
	case v.UpstreamUserID == nil:
		v.Status = "unbound"
		v.StatusMessage = "尚未验证上游用户身份，请先验证管理凭证"
	case v.RefreshRetryAt != nil && *v.RefreshRetryAt > now.UnixMilli():
		v.Status = "refresh_backoff"
		v.StatusMessage = "续期失败，正在退避；仍会尝试使用当前 Access Token"
	case v.TokenExpiresAt == nil || *v.TokenExpiresAt <= now.Add(120*time.Second).UnixMilli():
		v.Status = "refresh_due"
		v.StatusMessage = "会话已到续期窗口，后台将尝试续期"
	default:
		v.Status = "ready"
		v.StatusMessage = "会话托管已就绪"
	}
}

func (s *Store) migrateSessions() error {
	if _, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS account_sessions(account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,site_id INTEGER NOT NULL DEFAULT 0,refresh TEXT NOT NULL DEFAULT '',expires_at INTEGER,upstream_user_id INTEGER)`); err != nil {
		return err
	}
	if err := s.requireColumns("account_sessions", map[string]string{
		"metadata": `TEXT NOT NULL DEFAULT '{}'`,
		"site_id":  `INTEGER NOT NULL DEFAULT 0`,
	}); err != nil {
		return err
	}
	// The owning site is denormalized so the database itself can enforce one
	// upstream user per site. Accounts never move between sites, so this only
	// fills rows written before the column existed.
	if _, err := s.DB.Exec(`UPDATE account_sessions SET site_id=COALESCE((SELECT a.site_id FROM accounts a WHERE a.id=account_sessions.account_id),0) WHERE site_id=0`); err != nil {
		return err
	}
	if err := s.backfillSessionIdentities(); err != nil {
		return err
	}
	return s.ensureSessionIdentityIndex()
}

// backfillSessionIdentities learns the upstream owner of an account from the last
// management snapshot. Rows written before the identity column existed have no
// upstream user id, which used to disable both the uniqueness guard and the
// credential-identity check for session-bound accounts. A snapshot that would
// duplicate an identity another account of the same site already owns is left
// unbound rather than making startup fail: the next sync of the owning account
// reports the conflict.
func (s *Store) backfillSessionIdentities() error {
	// The scan starts from the accounts instead of joining account_sessions: a
	// management-only account has no session row yet, so an inner join kept it out
	// of both this backfill and the unique index for good. json_type guards the
	// scan (a string id would fail sql.NullInt64) and keeps a non-integer id from
	// silently disabling the uniqueness guard.
	rows, err := s.DB.Query(`SELECT a.id,COALESCE(a.site_id,0),json_extract(m.snapshot,'$.profile.id')
 FROM accounts a JOIN account_management m ON m.account_id=a.id
 LEFT JOIN account_sessions se ON se.account_id=a.id
 WHERE COALESCE(se.upstream_user_id,0)<=0 AND m.snapshot<>'' AND json_valid(m.snapshot)
   AND json_type(m.snapshot,'$.profile.id')='integer'`)
	if err != nil {
		return err
	}
	type pending struct {
		account, site, user int64
	}
	items := []pending{}
	for rows.Next() {
		var v pending
		var user sql.NullInt64
		if err = rows.Scan(&v.account, &v.site, &user); err != nil {
			rows.Close()
			return err
		}
		if user.Valid && user.Int64 > 0 {
			v.user = user.Int64
			items = append(items, v)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, v := range items {
		var bound int
		if err = s.DB.QueryRow(`SELECT COUNT(*) FROM account_sessions se JOIN accounts a ON a.id=se.account_id WHERE se.account_id<>? AND se.upstream_user_id=? AND a.site_id=?`, v.account, v.user, v.site).Scan(&bound); err != nil {
			return err
		}
		if bound > 0 {
			continue
		}
		// Insert the row for a snapshot-only account and fill the identity of an
		// existing one in the same statement. The upsert keeps a binding another
		// writer committed first.
		if _, err = s.DB.Exec(`INSERT INTO account_sessions(account_id,site_id,upstream_user_id)
 SELECT a.id,a.site_id,? FROM accounts a WHERE a.id=?
 ON CONFLICT(account_id) DO UPDATE SET upstream_user_id=excluded.upstream_user_id,site_id=excluded.site_id
 WHERE account_sessions.upstream_user_id IS NULL OR account_sessions.upstream_user_id<=0`, v.user, v.account); err != nil {
			return sessionWriteError(err)
		}
	}
	return nil
}

// ensureSessionIdentityIndex makes "one upstream user per site" a database
// invariant instead of a code convention. The explicit checks in
// CreateSessionAccount/BindSessionIdentity/PatchSessionCAS can still interleave,
// and a duplicate binding would split one credential across two accounts and
// therefore across two concurrency, cooldown and balance domains.
func (s *Store) ensureSessionIdentityIndex() error {
	rows, err := s.DB.Query(`SELECT site_id,upstream_user_id FROM account_sessions WHERE upstream_user_id IS NOT NULL GROUP BY site_id,upstream_user_id HAVING COUNT(*)>1 ORDER BY site_id,upstream_user_id LIMIT 5`)
	if err != nil {
		return err
	}
	conflicts := []string{}
	for rows.Next() {
		var site, user int64
		if err = rows.Scan(&site, &user); err != nil {
			rows.Close()
			return err
		}
		conflicts = append(conflicts, fmt.Sprintf("site %d / upstream user %d", site, user))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return fmt.Errorf("account_sessions already binds one upstream user to several accounts of a site (%s); resolve the duplicates before starting", strings.Join(conflicts, ", "))
	}
	_, err = s.DB.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS account_sessions_site_user_idx ON account_sessions(site_id,upstream_user_id)`)
	return err
}

// SQLITE_CONSTRAINT_UNIQUE from sqlite3.h. modernc.org/sqlite enables extended
// result codes, so Code() reports the specific constraint that failed.
const sqliteConstraintUnique = 2067

// sessionWriteError turns a duplicate upstream identity into the same error the
// explicit pre-checks return, so a lost race is never an opaque failure.
func sessionWriteError(err error) error {
	var e *sqlite.Error
	if errors.As(err, &e) && e.Code() == sqliteConstraintUnique {
		return ErrSessionAccountDuplicate
	}
	return err
}
func (s *Store) AccountSession(ctx context.Context, id int64) (v AccountSession, resultErr error) {
	var cipher, metadata string
	defer func() {
		if resultErr == nil {
			v.Describe(time.Now())
		}
	}()
	var expiry, user sql.NullInt64
	var exists int
	if err := s.DB.QueryRowContext(ctx, "SELECT 1 FROM accounts WHERE id=?", id).Scan(&exists); err != nil {
		return v, err
	}
	err := s.DB.QueryRowContext(ctx, "SELECT refresh,expires_at,upstream_user_id,metadata FROM account_sessions WHERE account_id=?", id).Scan(&cipher, &expiry, &user, &metadata)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	if metadata != "" {
		if err = json.Unmarshal([]byte(metadata), &v.SessionLifecycle); err != nil {
			return v, err
		}
	}
	if cipher != "" {
		v.RefreshToken, err = s.Vault.Open(cipher, fmt.Sprintf("account-refresh:%d", id))
		if err != nil {
			return v, err
		}
		v.HasRefreshToken = true
	}
	if expiry.Valid {
		v.TokenExpiresAt = &expiry.Int64
	}
	if user.Valid {
		v.UpstreamUserID = &user.Int64
	}
	return v, nil
}

var ErrSessionAccountDuplicate = errors.New("upstream session account already connected")

func (s *Store) CreateSessionAccount(ctx context.Context, siteID int64, name, access, refresh string, expiry *int64, userID *int64) (int64, error) {
	unlock, err := s.LockAccount(ctx, -siteID)
	if err != nil {
		return 0, err
	}
	defer unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if userID == nil || *userID <= 0 || strings.TrimSpace(name) == "" {
		return 0, ErrManagementIdentity
	}
	var duplicate int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_sessions se JOIN accounts a ON a.id=se.account_id WHERE a.site_id=? AND se.upstream_user_id=?`, siteID, *userID).Scan(&duplicate); err != nil {
		return 0, err
	}
	if duplicate > 0 {
		return 0, ErrSessionAccountDuplicate
	}
	id, err := nextIdentity(ctx, tx, "accounts")
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO accounts(id,site_id,name,enabled) VALUES(?,?,?,1)", id, siteID, name); err != nil {
		return 0, err
	}
	accessCipher, err := s.Vault.Seal(access, fmt.Sprintf("account:%d", id))
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE accounts SET credential=? WHERE id=?", accessCipher, id); err != nil {
		return 0, err
	}
	refreshCipher := ""
	if refresh != "" {
		refreshCipher, err = s.Vault.Seal(refresh, fmt.Sprintf("account-refresh:%d", id))
		if err != nil {
			return 0, err
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO account_sessions(account_id,site_id,refresh,expires_at,upstream_user_id) VALUES(?,?,?,?,?)", id, siteID, refreshCipher, expiry, userID); err != nil {
		return 0, sessionWriteError(err)
	}
	return id, tx.Commit()
}

// RefreshSessionCAS never clears the management snapshot. Both credential and
// rotating refresh secret are compared inside the same write transaction.
func (s *Store) RefreshSessionCAS(ctx context.Context, id int64, oldAccess, oldRefresh, newAccess, newRefresh string, expiry, userID int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var accessCipher, refreshCipher string
	var bound sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT a.credential,se.refresh,se.upstream_user_id FROM accounts a JOIN account_sessions se ON se.account_id=a.id WHERE a.id=?`, id).Scan(&accessCipher, &refreshCipher, &bound); err != nil {
		return err
	}
	access, err := s.Vault.Open(accessCipher, fmt.Sprintf("account:%d", id))
	if err != nil {
		return err
	}
	refresh, err := s.Vault.Open(refreshCipher, fmt.Sprintf("account-refresh:%d", id))
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(access), []byte(oldAccess)) != 1 || subtle.ConstantTimeCompare([]byte(refresh), []byte(oldRefresh)) != 1 {
		return ErrManagementChanged
	}
	if !bound.Valid || bound.Int64 != userID || userID <= 0 {
		return ErrManagementIdentity
	}
	a, err := s.Vault.Seal(newAccess, fmt.Sprintf("account:%d", id))
	if err != nil {
		return err
	}
	r, err := s.Vault.Seal(newRefresh, fmt.Sprintf("account-refresh:%d", id))
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE accounts SET credential=? WHERE id=?", a, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE account_sessions SET refresh=?,expires_at=?,metadata=? WHERE account_id=?", r, expiry, sessionSuccessMetadata(), id); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) BindSessionIdentity(ctx context.Context, id, userID int64) error {
	if userID <= 0 {
		return ErrManagementIdentity
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var bound sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT upstream_user_id FROM account_sessions WHERE account_id=?", id).Scan(&bound)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if bound.Valid && bound.Int64 != userID {
		return ErrManagementIdentity
	}
	// One upstream user must not be bound to two local accounts on the same
	// site: that would split one credential across two concurrency, cooldown and
	// balance domains.
	if err = ensureUniqueBinding(ctx, tx, id, userID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO account_sessions(account_id,site_id,upstream_user_id) SELECT a.id,a.site_id,? FROM accounts a WHERE a.id=? ON CONFLICT(account_id) DO UPDATE SET upstream_user_id=excluded.upstream_user_id,site_id=excluded.site_id`, userID, id)
	if err != nil {
		return sessionWriteError(err)
	}
	return tx.Commit()
}

// ensureUniqueBinding rejects binding an upstream user that another account of
// the same site already owns.
func ensureUniqueBinding(ctx context.Context, tx *sql.Tx, accountID, userID int64) error {
	var duplicates int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_sessions se
		JOIN accounts a ON a.id=se.account_id
		JOIN accounts me ON me.id=?
		WHERE se.upstream_user_id=? AND se.account_id<>? AND a.site_id=me.site_id`, accountID, userID, accountID).Scan(&duplicates)
	if err != nil {
		return err
	}
	if duplicates > 0 {
		return ErrSessionAccountDuplicate
	}
	return nil
}

// IdentityBoundElsewhere reports whether another account of the same site
// already owns an upstream user, through a session row or a management
// snapshot. A credential is only ever bound to one local account per site, so a
// verified identity that is already connected must not be attached again.
func (s *Store) IdentityBoundElsewhere(ctx context.Context, siteID, userID, accountID int64) (bool, error) {
	if userID <= 0 {
		return false, nil
	}
	var bound int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts a
 WHERE a.site_id=? AND a.id<>? AND (
   EXISTS(SELECT 1 FROM account_sessions se WHERE se.account_id=a.id AND se.upstream_user_id=?)
   OR EXISTS(SELECT 1 FROM account_management m WHERE m.account_id=a.id AND m.snapshot<>'' AND json_valid(m.snapshot) AND json_type(m.snapshot,'$.profile.id')='integer' AND json_extract(m.snapshot,'$.profile.id')=?)
 )`, siteID, accountID, userID, userID).Scan(&bound)
	return bound > 0, err
}
