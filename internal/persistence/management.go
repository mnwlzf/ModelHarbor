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

	"modelharbor/internal/domain"
)

var ErrManagementChanged = errors.New("management credential changed during synchronization")
var ErrManagementIdentity = errors.New("management identity differs from the bound account")
var ErrSiteAddressBound = errors.New("cannot change site address while accounts are bound")
var ErrAccountHasKeys = errors.New("account has upstream keys")

// DeleteEmptyAccount removes a local account only when it has no upstream Key.
// Existing session and management rows are cleared by their ON DELETE CASCADE;
// no upstream API is called and no route or sibling account is modified.
func (s *Store) DeleteEmptyAccount(ctx context.Context, id int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err = tx.QueryRowContext(ctx, "SELECT 1 FROM accounts WHERE id=?", id).Scan(&exists); err != nil {
		return err
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM account_tokens WHERE account_id=?", id).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return ErrAccountHasKeys
	}
	// billing_options references accounts without ON DELETE CASCADE.
	if _, err = tx.ExecContext(ctx, "DELETE FROM billing_options WHERE account_id=?", id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM accounts WHERE id=?", id)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

func (s *Store) migrateManagement() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS account_management(account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,settings TEXT NOT NULL DEFAULT '{"intervalMinutes":15,"notes":""}',snapshot TEXT NOT NULL DEFAULT '',last_attempt_at TEXT NOT NULL DEFAULT '',last_error TEXT NOT NULL DEFAULT '')`); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateManagementInterval 把存量账号的同步间隔统一到默认值（15 分钟），并清掉已废弃的
// autoSync 字段。
//
// 为什么需要它：自动同步从「可选」变成「始终开启」之后，旧数据里 autoSync=false 的账号
// 从来没有被后台刷新过，余额、Key 状态与倍率都停在旧快照上；而 30 天的人工窗口又让它们
// 看起来仍然可信。这里一次性把它们拉回默认间隔，并按新间隔重算计费窗口（锚点仍是快照
// 时间，不会凭空续期）。
//
// 只处理「还带着 autoSync 字段」的行：那正是旧版本写下的形状。新版本写出的 settings 没有
// 这个字段，所以即使标记行缺失，操作员后来改过的间隔也不会被覆盖。标记行只在表里真的有
// 行时才写入——空库先写标记，会让「先建库、后导入旧数据」的场景永远错过迁移。
func (s *Store) migrateManagementInterval() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='management_interval_v1'`).Scan(&applied); err != nil {
		return err
	}
	if applied > 0 {
		return nil
	}
	rows, err := tx.Query(`SELECT account_id,settings FROM account_management`)
	if err != nil {
		return err
	}
	type accountPolicy struct {
		accountID int64
		raw       string
	}
	items := []accountPolicy{}
	for rows.Next() {
		var item accountPolicy
		if err = rows.Scan(&item.accountID, &item.raw); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	now := time.Now()
	for _, item := range items {
		// 用 map 而不是结构体：未知字段原样保留，只删 autoSync、只改 intervalMinutes。
		payload := map[string]any{}
		if json.Unmarshal([]byte(item.raw), &payload) != nil || payload == nil {
			continue
		}
		if _, legacy := payload["autoSync"]; !legacy {
			continue
		}
		delete(payload, "autoSync")
		payload["intervalMinutes"] = domain.DefaultManagementIntervalMinutes
		encoded, encodeErr := json.Marshal(payload)
		if encodeErr != nil {
			return encodeErr
		}
		if _, err = tx.Exec(`UPDATE account_management SET settings=? WHERE account_id=?`, string(encoded), item.accountID); err != nil {
			return err
		}
		if err = rescheduleAccountBillingWindows(context.Background(), tx, item.accountID, domain.DefaultManagementIntervalMinutes, now); err != nil {
			return err
		}
	}
	// 空表不写标记：先建库、后导入旧数据时，下一次打开还要能迁移这些行。
	if len(items) > 0 {
		if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('management_interval_v1')`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) AccountConnection(ctx context.Context, id int64) (domain.Site, domain.Account, string, error) {
	var site domain.Site
	var account domain.Account
	var credential string
	err := s.DB.QueryRowContext(ctx, `SELECT s.id,s.name,s.platform,s.base_url,s.enabled,s.created_at,a.id,a.site_id,a.name,a.enabled,a.credential<>'',a.created_at,a.credential FROM accounts a JOIN sites s ON s.id=a.site_id WHERE a.id=?`, id).Scan(&site.ID, &site.Name, &site.Platform, &site.BaseURL, &site.Enabled, &site.CreatedAt, &account.ID, &account.SiteID, &account.Name, &account.Enabled, &account.HasManagementToken, &account.CreatedAt, &credential)
	if err != nil {
		return site, account, "", err
	}
	// Every caller that talks to the upstream needs the site's own transport
	// configuration. Loading it here keeps identity verification, /auth/me and
	// management sync on the same proxy and custom headers the gateway uses;
	// without them a proxied or WAF-protected site looks unreachable, which used
	// to make the identity check silently pass.
	options, err := s.SiteOptions(ctx, site.ID)
	if err != nil {
		return site, account, "", err
	}
	site.SiteOptions = options
	if credential == "" {
		return site, account, "", nil
	}
	plain, err := s.Vault.Open(credential, fmt.Sprintf("account:%d", id))
	return site, account, plain, err
}

func (s *Store) ManagementState(ctx context.Context, id int64) (domain.ManagementState, error) {
	state := domain.ManagementState{Settings: domain.ManagementSettings{IntervalMinutes: domain.DefaultManagementIntervalMinutes}}
	var exists int
	if err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id=?`, id).Scan(&exists); err != nil {
		return state, err
	}
	var settings, snapshot string
	err := s.DB.QueryRowContext(ctx, `SELECT settings,snapshot,last_attempt_at,last_error FROM account_management WHERE account_id=?`, id).Scan(&settings, &snapshot, &state.LastAttemptAt, &state.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err = json.Unmarshal([]byte(settings), &state.Settings); err != nil {
		return state, err
	}
	if snapshot != "" {
		state.Snapshot = &domain.ManagementSnapshot{}
		if err = json.Unmarshal([]byte(snapshot), state.Snapshot); err != nil {
			return state, err
		}
	}
	return state, nil
}

func (s *Store) SetManagementSettings(ctx context.Context, id int64, settings domain.ManagementSettings) error {
	// 间隔范围与接口层保持一致（5–1440）：两处各写一套范围时，界面能存、存储层却拒绝，
	// 或者反过来，都会变成「保存成功但没生效」。
	if settings.IntervalMinutes < 5 || settings.IntervalMinutes > 1440 || len(settings.Notes) > 10000 {
		return errors.New("invalid management settings")
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The previous value decides whether the sync policy actually changed. A policy
	// edit needs the billing windows rewritten; saving notes alone must not extend a
	// confirmation the operator never re-verified.
	previous := domain.ManagementSettings{IntervalMinutes: domain.DefaultManagementIntervalMinutes}
	var previousRaw string
	switch err = tx.QueryRowContext(ctx, `SELECT settings FROM account_management WHERE account_id=?`, id).Scan(&previousRaw); {
	case err == nil:
		if json.Unmarshal([]byte(previousRaw), &previous) != nil {
			previous = domain.ManagementSettings{IntervalMinutes: domain.DefaultManagementIntervalMinutes}
		}
	case errors.Is(err, sql.ErrNoRows):
	default:
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO account_management(account_id,settings) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET settings=excluded.settings`, id, string(raw)); err != nil {
		return err
	}
	// 自动同步始终开启，所以只有间隔是策略：改了间隔就要重算由同步推导出的计费有效期，
	// 否则一把 Key 会继续按旧间隔的窗口被信任。
	if previous.IntervalMinutes != settings.IntervalMinutes {
		if err = rescheduleAccountBillingWindows(ctx, tx, id, settings.IntervalMinutes, time.Now()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpdateSiteDetails(ctx context.Context, id int64, name, base string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current string
	var hasAccounts bool
	if err = tx.QueryRowContext(ctx, `SELECT base_url,EXISTS(SELECT 1 FROM accounts WHERE site_id=sites.id) FROM sites WHERE id=?`, id).Scan(&current, &hasAccounts); err != nil {
		return err
	}
	if current != base && hasAccounts {
		return ErrSiteAddressBound
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sites SET name=?,base_url=? WHERE id=?`, name, base, id); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateAccountDetails renames an account and, when a replacement credential is
// supplied, applies it only when nothing of the old identity would be inherited.
func (s *Store) UpdateAccountDetails(ctx context.Context, id int64, name string, management *string) error {
	return s.setAccountCredential(ctx, id, name, management, true)
}

// SetAccountManagementCredential replaces the management credential as a *new*
// upstream identity: snapshot, sessions, upstream key ids and the billing epoch
// are reset so nothing from the old user survives. Operator endpoints only reach
// this reset for accounts without keys (and verify same-user renewals through
// RenewAccountCredential), so callers of this method state that intent
// explicitly.
func (s *Store) SetAccountManagementCredential(ctx context.Context, id int64, plain string) error {
	return s.setAccountCredential(ctx, id, "", &plain, false)
}

// ResetAccountCredential renames an account and replaces its credential as a new
// identity in one transaction, without the key guard. Only callers that own the
// identity decision (and have already refused a keyed account) may use it.
func (s *Store) ResetAccountCredential(ctx context.Context, id int64, name, credential string) error {
	return s.setAccountCredential(ctx, id, name, &credential, false)
}

func (s *Store) setAccountCredential(ctx context.Context, id int64, name string, management *string, guardKeys bool) error {
	unlock, err := s.LockAccount(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var encrypted string
	if err = tx.QueryRowContext(ctx, `SELECT credential FROM accounts WHERE id=?`, id).Scan(&encrypted); err != nil {
		return err
	}
	if name == "" {
		if err = tx.QueryRowContext(ctx, `SELECT name FROM accounts WHERE id=?`, id).Scan(&name); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE accounts SET name=? WHERE id=?`, name, id); err != nil {
		return err
	}
	if management != nil && *management != "" {
		plain := ""
		if encrypted != "" {
			plain, err = s.Vault.Open(encrypted, fmt.Sprintf("account:%d", id))
			if err != nil {
				return err
			}
		}
		if subtle.ConstantTimeCompare([]byte(plain), []byte(*management)) != 1 {
			// A credential string alone never proves which upstream user it
			// belongs to. Keys, sessions and bills of an account carry the old
			// identity, so an unproven replacement may only be applied when
			// there is nothing to inherit. A verified same-user renewal goes
			// through RenewAccountCredential instead.
			if guardKeys {
				var keys int
				if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_tokens WHERE account_id=?`, id).Scan(&keys); err != nil {
					return err
				}
				if keys > 0 {
					return ErrAccountHasKeys
				}
			}
			encrypted, err = s.Vault.Seal(*management, fmt.Sprintf("account:%d", id))
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE accounts SET credential=?,management_epoch=management_epoch+1 WHERE id=?`, encrypted, id); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE account_management SET snapshot='',last_attempt_at='',last_error='' WHERE account_id=?`, id); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM account_sessions WHERE account_id=?`, id); err != nil {
				return err
			}
			// A new management identity must never inherit the old user's key IDs.
			if _, err = tx.ExecContext(ctx, `UPDATE account_tokens SET upstream_id=0 WHERE account_id=?`, id); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE token_gateway_settings SET settings=json_set(settings,'$.billingMode','unknown','$.billingSource','management_identity_changed') WHERE token_id IN (SELECT id FROM account_tokens WHERE account_id=?)`, id); err != nil {
				return err
			}
			if err = detachAccountBilling(ctx, tx, id, "management_identity_changed"); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// RenewedSession is the refresh half of a renewed credential set. Upstream
// issues an access token and its refresh token together, so an operator who
// replaces one of them holds both: writing only the access token would leave a
// refresh token that belongs to the previous credential (the next background
// refresh would overwrite the fresh access token with an older session), while
// a refresh token stored without a verified identity could never be used.
type RenewedSession struct {
	// UpstreamUserID is the identity the renewed access token verified as. A
	// refresh token is only stored together with it, because the background
	// refresh refuses to run on an unbound session.
	UpstreamUserID int64
	// RefreshToken belongs to the new access token. Empty drops the stored one
	// whenever the access token itself rotates.
	RefreshToken string
	// ExpiresAt is the expiry proven for the new access token; nil clears it.
	ExpiresAt *int64
}

// RenewAccountCredential replaces the management credential of an account whose
// upstream user is already verified as unchanged (a re-issued JWT, for example)
// and drops the refresh token that belonged to the previous credential.
// Callers that hold the whole credential set use RenewAccountCredentialSet.
func (s *Store) RenewAccountCredential(ctx context.Context, id int64, name, credential, verified string, expiresAt *int64) error {
	return s.RenewAccountCredentialSet(ctx, id, name, credential, verified, RenewedSession{ExpiresAt: expiresAt})
}

// RenewAccountCredentialSet replaces the management credential of an account
// whose upstream user is already verified as unchanged (a re-issued JWT, for
// example) and writes the refresh token that belongs to it in the same
// transaction. Only the secrets and the name move: the management snapshot, the
// upstream ids stored on keys and every billing association stay attached to
// the same identity. The management epoch is deliberately not bumped, so
// reconciliation queued under this identity is not detached by a renewal.
//
// verified is the credential the caller verified against the upstream before
// calling. It is used as the CAS condition inside the transaction: a renewal
// decided on a secret that another writer already replaced must fail instead of
// overwriting that write.
func (s *Store) RenewAccountCredentialSet(ctx context.Context, id int64, name, credential, verified string, session RenewedSession) error {
	if credential == "" || len(credential) > 8192 || strings.ContainsAny(credential, "\r\n\x00") {
		return errors.New("invalid management credential")
	}
	if session.RefreshToken != "" && (session.UpstreamUserID <= 0 || len(session.RefreshToken) > 8192 || strings.TrimSpace(session.RefreshToken) != session.RefreshToken || strings.ContainsAny(session.RefreshToken, "\r\n\x00")) {
		return errors.New("invalid refresh credential")
	}
	unlock, err := s.LockAccount(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var encrypted, currentName string
	if err = tx.QueryRowContext(ctx, `SELECT credential,name FROM accounts WHERE id=?`, id).Scan(&encrypted, &currentName); err != nil {
		return err
	}
	if name == "" {
		name = currentName
	}
	plain := ""
	if encrypted != "" {
		if plain, err = s.Vault.Open(encrypted, fmt.Sprintf("account:%d", id)); err != nil {
			return err
		}
	}
	// The upstream check happened before this lock, so the stored secret may have
	// moved on. Comparing the verified version here keeps two concurrent renewals
	// from being last-writer-wins, which silently dropped a rename or a fresher
	// credential.
	if subtle.ConstantTimeCompare([]byte(plain), []byte(verified)) != 1 {
		return ErrManagementChanged
	}
	rotated := false
	if subtle.ConstantTimeCompare([]byte(plain), []byte(credential)) != 1 {
		sealed, sealErr := s.Vault.Seal(credential, fmt.Sprintf("account:%d", id))
		if sealErr != nil {
			return sealErr
		}
		if _, err = tx.ExecContext(ctx, `UPDATE accounts SET credential=? WHERE id=?`, sealed, id); err != nil {
			return err
		}
		rotated = true
	}
	switch {
	case session.RefreshToken != "":
		// The whole set arrives together, so the new refresh token is bound to the
		// identity the new access token just proved. A management-only account has
		// no session row yet; it gets one here, because a refresh token that is not
		// bound to an upstream user is never used.
		if _, err = tx.ExecContext(ctx, `INSERT INTO account_sessions(account_id,site_id) SELECT a.id,a.site_id FROM accounts a WHERE a.id=? ON CONFLICT(account_id) DO NOTHING`, id); err != nil {
			return err
		}
		var bound sql.NullInt64
		if err = tx.QueryRowContext(ctx, `SELECT upstream_user_id FROM account_sessions WHERE account_id=?`, id).Scan(&bound); err != nil {
			return err
		}
		if bound.Valid && bound.Int64 != session.UpstreamUserID {
			return ErrManagementIdentity
		}
		if err = ensureUniqueBinding(ctx, tx, id, session.UpstreamUserID); err != nil {
			return err
		}
		refreshCipher, sealErr := s.Vault.Seal(session.RefreshToken, fmt.Sprintf("account-refresh:%d", id))
		if sealErr != nil {
			return sealErr
		}
		if _, err = tx.ExecContext(ctx, `UPDATE account_sessions SET refresh=?,upstream_user_id=?,site_id=(SELECT a.site_id FROM accounts a WHERE a.id=account_sessions.account_id) WHERE account_id=?`, refreshCipher, session.UpstreamUserID, id); err != nil {
			return sessionWriteError(err)
		}
	case rotated:
		// The stored refresh token belongs to the previous credential. Keeping it
		// would let the next refresh overwrite the fresh access token.
		if _, err = tx.ExecContext(ctx, `UPDATE account_sessions SET refresh='' WHERE account_id=?`, id); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE accounts SET name=? WHERE id=?`, name, id); err != nil {
		return err
	}
	// Describe() reads accessState/refreshRecoveryRequired before anything else, so
	// a credential that just proved usable still reported reauth_required until an
	// operator re-verified by hand. Rewrite the session metadata (only rows that
	// exist; a management-only account has nothing to repair) as the success state.
	if _, err = tx.ExecContext(ctx, `UPDATE account_sessions SET metadata=? WHERE account_id=?`, sessionSuccessMetadata(), id); err != nil {
		return err
	}
	if session.ExpiresAt != nil {
		if _, err = tx.ExecContext(ctx, `UPDATE account_sessions SET expires_at=? WHERE account_id=?`, *session.ExpiresAt, id); err != nil {
			return err
		}
	} else {
		// No expiry was proven by this renewal. Keeping the previous one would leave
		// a token that Describe() reads as already expired, i.e. permanently
		// refresh_due with a timestamp nobody refreshed.
		if _, err = tx.ExecContext(ctx, `UPDATE account_sessions SET expires_at=NULL WHERE account_id=?`, id); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if rotated {
		// A working credential must lift the reconciliation pause that the rejected
		// one caused, otherwise billing stays frozen until an operator resumes it.
		if resumeErr := s.ResumeBillingAuthentication(ctx, id); resumeErr != nil {
			return resumeErr
		}
	}
	return nil
}

// SaveManagementSnapshot imports only secret-bearing keys into the token vault.
// The calling sync must pass the exact management credential used for its fetch.
func (s *Store) SaveManagementSnapshot(ctx context.Context, id int64, snapshot domain.ManagementSnapshot, management string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var encrypted string
	if err = tx.QueryRowContext(ctx, `SELECT credential FROM accounts WHERE id=?`, id).Scan(&encrypted); err != nil {
		return err
	}
	plain := ""
	if encrypted != "" {
		plain, err = s.Vault.Open(encrypted, fmt.Sprintf("account:%d", id))
		if err != nil {
			return err
		}
	}
	if plain == "" || subtle.ConstantTimeCompare([]byte(plain), []byte(management)) != 1 {
		return ErrManagementChanged
	}
	var oldRaw string
	err = tx.QueryRowContext(ctx, `SELECT snapshot FROM account_management WHERE account_id=?`, id).Scan(&oldRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if snapshot.Profile.ID <= 0 {
		return ErrManagementIdentity
	}
	if oldRaw != "" {
		var old domain.ManagementSnapshot
		if err = json.Unmarshal([]byte(oldRaw), &old); err != nil {
			return err
		}
		if old.Profile.ID != snapshot.Profile.ID {
			return ErrManagementIdentity
		}
	}
	type localKey struct {
		id           int64
		name, secret string
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,credential FROM account_tokens WHERE account_id=? ORDER BY id`, id)
	if err != nil {
		return err
	}
	locals := []localKey{}
	names := map[string]bool{}
	for rows.Next() {
		var key localKey
		var cipher string
		if err = rows.Scan(&key.id, &key.name, &cipher); err != nil {
			rows.Close()
			return err
		}
		names[key.name] = true
		if cipher != "" {
			key.secret, err = s.Vault.Open(cipher, fmt.Sprintf("token:%d", key.id))
			if err != nil {
				rows.Close()
				return err
			}
		}
		locals = append(locals, key)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// Copy the slice: assigning LocalTokenID must not mutate caller-owned secret data.
	snapshot.Keys = append([]domain.ManagementKey(nil), snapshot.Keys...)
	for i := range snapshot.Keys {
		key := &snapshot.Keys[i]
		key.LocalTokenID = 0
		if key.Secret == "" {
			continue
		}
		if len(key.Secret) > 8192 || strings.ContainsAny(key.Secret, "\r\n") {
			return errors.New("invalid synchronized key")
		}
		for _, local := range locals {
			if subtle.ConstantTimeCompare([]byte(local.secret), []byte(key.Secret)) == 1 {
				key.LocalTokenID = local.id
				break
			}
		}
		if key.LocalTokenID == 0 {
			name := strings.TrimSpace(key.Name)
			if name == "" {
				name = fmt.Sprintf("同步 Key %d", key.ID)
			}
			if len(name) > 180 {
				name = fmt.Sprintf("同步 Key %d", key.ID)
			}
			base := name
			for suffix := 1; names[name]; suffix++ {
				name = fmt.Sprintf("%s (同步 %d)", base, suffix)
			}
			tokenID, e := nextIdentity(ctx, tx, "account_tokens")
			if e != nil {
				return e
			}
			if _, e = tx.ExecContext(ctx, `INSERT INTO account_tokens(id,account_id,name,credential,enabled,is_default,upstream_id) VALUES(?,?,?,'',1,0,?)`, tokenID, id, name, key.ID); e != nil {
				return e
			}
			cipher, e := s.Vault.Seal(key.Secret, fmt.Sprintf("token:%d", tokenID))
			if e != nil {
				return e
			}
			if _, e = tx.ExecContext(ctx, `UPDATE account_tokens SET credential=? WHERE id=?`, cipher, tokenID); e != nil {
				return e
			}
			if e = initializeImportedKeyDefaults(ctx, tx, tokenID, *key, snapshot, time.Now()); e != nil {
				return e
			}
			key.LocalTokenID = tokenID
			names[name] = true
			locals = append(locals, localKey{tokenID, name, key.Secret})
		} else {
			if _, e := tx.ExecContext(ctx, `UPDATE account_tokens SET upstream_id=? WHERE id=? AND upstream_id<>?`, key.ID, key.LocalTokenID, key.ID); e != nil {
				return e
			}
			// Keep auto-managed billing metadata fresh on every sync; otherwise
			// the one-hour import validity silently expires the key.
			if e := refreshImportedKeyBilling(ctx, tx, key.LocalTokenID, *key, snapshot, time.Now()); e != nil {
				return e
			}
			// A key that moved into (or already sits in) a non-text group must stop
			// paying for probes.
			if e := enforceProbeExclusion(ctx, tx, key.LocalTokenID, *key, snapshot); e != nil {
				return e
			}
		}
		key.Secret = ""
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	snapshot.SyncedAt = now
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO account_management(account_id,snapshot,last_attempt_at,last_error) VALUES(?,?,?,'') ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot,last_attempt_at=excluded.last_attempt_at,last_error=''`, id, string(raw), now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RecordManagementFailure(ctx context.Context, id int64, code string) error {
	// Do not persist arbitrary upstream errors, URLs, response bodies or secrets.
	switch code {
	case "unsupported_platform", "management_unconfigured", "management_unauthorized", "management_unavailable", "management_invalid_response", "management_changed", "management_identity", "sync_failed", "sync_timeout", "upstream_error", "unauthorized", "unsupported":
	default:
		code = "sync_failed"
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO account_management(account_id,last_attempt_at,last_error) VALUES(?,?,?) ON CONFLICT(account_id) DO UPDATE SET last_attempt_at=excluded.last_attempt_at,last_error=excluded.last_error`, id, time.Now().UTC().Format(time.RFC3339Nano), code)
	return err
}
