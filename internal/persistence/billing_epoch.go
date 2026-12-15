package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// 计费代次隔离（FR-UP-012 / FR-BILL-009；docs/plan-m4.md §5.5）。
//
// 管理代次（accounts.management_epoch）标识"当前管理凭证对应的上游身份"。
// 换绑后旧代次的迟到尝试/任务不得写入新代次的账目；未完成补账成为终态 detached，
// 已匹配费用与历史请求保留供审计。

// checkBillingEpoch 在事务内校验任务所属账号的管理代次仍与任务一致。
// 账号不存在或代次不符都返回 ErrManagementChanged：旧任务的任何写入都必须停止。
func checkBillingEpoch(ctx context.Context, q queryRower, t BillingTask) error {
	var epoch int64
	err := q.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, t.AccountID).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrManagementChanged
	}
	if err != nil {
		return wrap("check billing epoch", err)
	}
	if epoch != t.AccountEpoch {
		return ErrManagementChanged
	}
	return nil
}

// AccountEpoch 返回账号当前的管理代次（供核验基线/诊断使用）；账号不存在 → ErrNotFound。
func (s *Store) AccountEpoch(ctx context.Context, accountID int64) (int64, error) {
	var epoch int64
	if err := s.db.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, accountID).Scan(&epoch); err != nil {
		return 0, wrap("read account epoch", err)
	}
	return epoch, nil
}

// DetachAccountBilling 隔离某账号尚未完成的补账（FR-BILL-009）：
//   - billing_pending 的 pending/paused 行 → detached，billing.status=detached、
//     billing.reconcileError=reason；
//   - 删除该账号的 billing_ledger、billing_tasks 与 account:<id> 门；
//   - 已匹配的 billing_pending 与历史 billing_matches 保留供审计。
//
// 由 RotateAccountCredential 在换绑事务内调用；也可单独调用（自带事务）。
func (s *Store) DetachAccountBilling(ctx context.Context, accountID int64, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin detach billing", err)
	}
	defer tx.Rollback()
	if err := detachAccountBillingTx(ctx, tx, accountID, reason); err != nil {
		return err
	}
	return wrap("commit detach billing", tx.Commit())
}

// detachAccountBillingTx 是 DetachAccountBilling 的事务内实现（供换绑复用）。
func detachAccountBillingTx(ctx context.Context, tx *sql.Tx, accountID int64, reason string) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE billing_pending SET status='detached',
			billing=json_set(billing,'$.status','detached','$.reconcileError',?)
		WHERE account_id=? AND status IN ('pending','paused')`, reason, accountID); err != nil {
		return wrap("detach billing pending", err)
	}
	for _, table := range []string{"billing_ledger", "billing_tasks"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE account_id=?`, accountID); err != nil {
			return wrap("clear detached billing "+table, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM billing_gates WHERE scope=?`, fmt.Sprintf("account:%d", accountID)); err != nil {
		return wrap("clear detached billing gate", err)
	}
	return nil
}
