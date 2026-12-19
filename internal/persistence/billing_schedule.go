package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"modelharbor/internal/domain"
)

// GetBillingSchedule reads the persisted override. A nil schedule means the
// caller should continue to use its startup configuration.
func (s *Store) GetBillingSchedule(ctx context.Context) (*domain.BillingSchedule, error) {
	return queryBillingSchedule(ctx, s.db)
}

func getBillingScheduleTx(ctx context.Context, tx *sql.Tx) (*domain.BillingSchedule, error) {
	return queryBillingSchedule(ctx, tx)
}

func queryBillingSchedule(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (*domain.BillingSchedule, error) {
	var v domain.BillingSchedule
	err := q.QueryRowContext(ctx, `SELECT first_read_delay_seconds, page_interval_seconds, jitter_seconds,
		round_interval_seconds, account_budget_per_hour, origin_budget_per_hour
		FROM billing_schedule WHERE id=1`).Scan(
		&v.FirstReadDelaySeconds, &v.PageIntervalSeconds, &v.JitterSeconds,
		&v.RoundIntervalSeconds, &v.AccountBudgetPerHour, &v.OriginBudgetPerHour,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read billing schedule: %w", err)
	}
	return &v, nil
}

// SetBillingSchedule atomically replaces all fields of the global override.
func (s *Store) SetBillingSchedule(ctx context.Context, v domain.BillingSchedule) error {
	if err := v.Validate(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO billing_schedule (id, first_read_delay_seconds,
		page_interval_seconds, jitter_seconds, round_interval_seconds, account_budget_per_hour, origin_budget_per_hour)
		VALUES (1, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET
		first_read_delay_seconds=excluded.first_read_delay_seconds,
		page_interval_seconds=excluded.page_interval_seconds,
		jitter_seconds=excluded.jitter_seconds,
		round_interval_seconds=excluded.round_interval_seconds,
		account_budget_per_hour=excluded.account_budget_per_hour,
		origin_budget_per_hour=excluded.origin_budget_per_hour`,
		v.FirstReadDelaySeconds, v.PageIntervalSeconds, v.JitterSeconds,
		v.RoundIntervalSeconds, v.AccountBudgetPerHour, v.OriginBudgetPerHour,
	)
	if err != nil {
		return fmt.Errorf("save billing schedule: %w", err)
	}
	return nil
}
