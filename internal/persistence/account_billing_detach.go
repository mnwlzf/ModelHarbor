package persistence

import (
	"context"
	"database/sql"
	"fmt"
)

// Keep immutable matched bills and request snapshots for audit. Unmatched work
// becomes terminal; it must never be reconciled with a replacement identity.
func detachAccountBilling(ctx context.Context, tx *sql.Tx, id int64, reason string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE billing_pending SET status='detached',billing=json_set(billing,'$.status','detached','$.reconcileError',?) WHERE account_id=? AND status IN ('pending','paused')`, reason, id); err != nil {
		return err
	}
	for _, table := range []string{"billing_ledger", "billing_tasks"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE account_id=?`, id); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM billing_gates WHERE scope=?`, fmt.Sprintf("account:%d", id))
	return err
}

func checkBillingEpoch(ctx context.Context, db queryRower, t BillingTask) error {
	var epoch int64
	if err := db.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, t.AccountID).Scan(&epoch); err != nil {
		return err
	}
	if epoch != t.AccountEpoch {
		return ErrManagementChanged
	}
	return nil
}

func (s *Store) CheckBillingIdentity(ctx context.Context, t BillingTask) error {
	return checkBillingEpoch(ctx, s.DB, t)
}

func (s *Store) AccountEpoch(ctx context.Context, id int64) (int64, error) {
	var epoch int64
	err := s.DB.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, id).Scan(&epoch)
	return epoch, err
}
