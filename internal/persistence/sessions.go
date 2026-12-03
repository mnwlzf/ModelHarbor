package persistence

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type AccountSession struct {
	HasRefreshToken bool   `json:"hasRefreshToken"`
	TokenExpiresAt  *int64 `json:"tokenExpiresAt"`
	UpstreamUserID  *int64 `json:"upstreamUserId"`
	RefreshToken    string `json:"-"`
}

func (s *Store) migrateSessions() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS account_sessions(account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,refresh TEXT NOT NULL DEFAULT '',expires_at INTEGER,upstream_user_id INTEGER)`); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) AccountSession(ctx context.Context, id int64) (AccountSession, error) {
	var v AccountSession
	var cipher string
	var expiry, user sql.NullInt64
	var exists int
	if err := s.DB.QueryRowContext(ctx, "SELECT 1 FROM accounts WHERE id=?", id).Scan(&exists); err != nil {
		return v, err
	}
	err := s.DB.QueryRowContext(ctx, "SELECT refresh,expires_at,upstream_user_id FROM account_sessions WHERE account_id=?", id).Scan(&cipher, &expiry, &user)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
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
	res, err := tx.ExecContext(ctx, "INSERT INTO accounts(site_id,name,enabled) VALUES(?,?,1)", siteID, name)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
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
	if _, err = tx.ExecContext(ctx, "INSERT INTO account_sessions(account_id,refresh,expires_at,upstream_user_id) VALUES(?,?,?,?)", id, refreshCipher, expiry, userID); err != nil {
		return 0, err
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
	if _, err = tx.ExecContext(ctx, "UPDATE account_sessions SET refresh=?,expires_at=? WHERE account_id=?", r, expiry, id); err != nil {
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
	_, err = tx.ExecContext(ctx, `INSERT INTO account_sessions(account_id,upstream_user_id) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET upstream_user_id=excluded.upstream_user_id`, id, userID)
	if err != nil {
		return err
	}
	return tx.Commit()
}
