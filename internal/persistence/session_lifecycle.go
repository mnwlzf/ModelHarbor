package persistence

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// lifecycleCAS verifies both rotating credentials within the same transaction.
func (s *Store) lifecycleCAS(ctx context.Context, id int64, expectedAccess, expectedRefresh string, apply func(*sql.Tx, string) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var accessCipher string
	if err = tx.QueryRowContext(ctx, "SELECT credential FROM accounts WHERE id=?", id).Scan(&accessCipher); err != nil {
		return err
	}
	access := ""
	if accessCipher != "" {
		access, err = s.Vault.Open(accessCipher, fmt.Sprintf("account:%d", id))
		if err != nil {
			return err
		}
	}
	var refreshCipher, metadata string
	err = tx.QueryRowContext(ctx, "SELECT refresh,metadata FROM account_sessions WHERE account_id=?", id).Scan(&refreshCipher, &metadata)
	if err != nil && !(err == sql.ErrNoRows) {
		return err
	}
	if err == sql.ErrNoRows {
		metadata = "{}"
	}
	refresh := ""
	if refreshCipher != "" {
		refresh, err = s.Vault.Open(refreshCipher, fmt.Sprintf("account-refresh:%d", id))
		if err != nil {
			return err
		}
	}
	if subtle.ConstantTimeCompare([]byte(access), []byte(expectedAccess)) != 1 || subtle.ConstantTimeCompare([]byte(refresh), []byte(expectedRefresh)) != 1 {
		return ErrManagementChanged
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO account_sessions(account_id,site_id) SELECT a.id,a.site_id FROM accounts a WHERE a.id=? ON CONFLICT(account_id) DO NOTHING", id); err != nil {
		return err
	}
	if err = apply(tx, metadata); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SaveSessionLifecycleCAS(ctx context.Context, id int64, access, refresh string, state SessionLifecycle) error {
	// Persist only a fixed, non-secret error vocabulary.
	switch state.LastRefreshError {
	case "", "refresh_failed", "refresh_identity_changed", "reauth_required":
	default:
		state.LastRefreshError = "refresh_failed"
	}
	switch state.AccessState {
	case "unknown", "usable", "rejected":
	default:
		state.AccessState = "unknown"
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.lifecycleCAS(ctx, id, access, refresh, func(tx *sql.Tx, _ string) error {
		_, e := tx.ExecContext(ctx, "UPDATE account_sessions SET metadata=? WHERE account_id=?", string(raw), id)
		return e
	})
}

func (s *Store) PatchSessionCAS(ctx context.Context, id int64, access, oldRefresh string, userID int64, refresh *string, expiry *int64, clear bool) error {
	if userID <= 0 {
		return ErrManagementIdentity
	}
	return s.lifecycleCAS(ctx, id, access, oldRefresh, func(tx *sql.Tx, metadata string) error {
		var state SessionLifecycle
		if err := json.Unmarshal([]byte(metadata), &state); err != nil {
			return err
		}
		if state.RefreshRecoveryRequired && !clear && (refresh == nil || *refresh == "" || *refresh == oldRefresh) {
			return ErrManagementChanged
		}
		var bound sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT upstream_user_id FROM account_sessions WHERE account_id=?", id).Scan(&bound); err != nil {
			return err
		}
		if bound.Valid && bound.Int64 != userID {
			return ErrManagementIdentity
		}
		if err := ensureUniqueBinding(ctx, tx, id, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE account_sessions SET upstream_user_id=?,site_id=(SELECT a.site_id FROM accounts a WHERE a.id=account_sessions.account_id) WHERE account_id=?", userID, id); err != nil {
			return sessionWriteError(err)
		}
		if clear {
			if _, err := tx.ExecContext(ctx, "UPDATE account_sessions SET refresh='' WHERE account_id=?", id); err != nil {
				return err
			}
		} else if refresh != nil && *refresh != "" {
			cipher, err := s.Vault.Seal(*refresh, fmt.Sprintf("account-refresh:%d", id))
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE account_sessions SET refresh=? WHERE account_id=?", cipher, id); err != nil {
				return err
			}
		}
		if expiry != nil {
			if _, err := tx.ExecContext(ctx, "UPDATE account_sessions SET expires_at=? WHERE account_id=?", *expiry, id); err != nil {
				return err
			}
		}
		raw, _ := json.Marshal(SessionLifecycle{AccessState: "usable"})
		_, err := tx.ExecContext(ctx, "UPDATE account_sessions SET metadata=? WHERE account_id=?", string(raw), id)
		return err
	})
}

func sessionSuccessMetadata() string {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	raw, _ := json.Marshal(SessionLifecycle{LastRefreshAt: now, LastRefreshAttemptAt: now, AccessState: "usable"})
	return string(raw)
}
