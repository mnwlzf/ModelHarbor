package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"modelharbor/internal/domain"
)

// ErrBillingManual reports that the stored billing configuration belongs to the
// operator and must not be replaced by an inspection result.
var ErrBillingManual = errors.New("billing configuration is operator-owned")

// BillingConfirmWindow reports how long a freshly inspected confirmation may be
// trusted for one key. It follows the same rule as the import path, so a manual
// sync and an automatic refresh never disagree about how long the evidence
// lives; an inspection used to hard-code one hour, which lapsed a
// subscription-only key between two syncs and then re-queried the upstream.
func (s *Store) BillingConfirmWindow(ctx context.Context, tokenID int64) time.Duration {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return manualBillingWindow
	}
	defer tx.Rollback()
	return billingWindow(managementIntervalMinutes(ctx, tx, tokenID), accountAutoSync(ctx, tx, tokenID))
}

// ApplyBillingInspection stores one inspection result without clobbering what the
// operator owns.
//
// The read, the merge and the write share one transaction: reading the settings,
// fetching from the upstream and writing them back as separate statements let
// two concurrent confirmations drop one of the two concurrency limits, and let an
// inspection overwrite a manual billing mode with the Sub2API default.
func (s *Store) ApplyBillingInspection(ctx context.Context, tokenID int64, next domain.TokenGatewaySettings) (domain.TokenGatewaySettings, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tokenID).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.TokenGatewaySettings{}, err
	}
	if err == nil {
		var current domain.TokenGatewaySettings
		if json.Unmarshal([]byte(raw), &current) == nil {
			if current.BillingSource == "manual" {
				// The operator pinned this key's billing mode and price; an
				// inspection is evidence, not authority.
				return current, ErrBillingManual
			}
			// Concurrency limits are operator policy, including an explicit 0.
			next.MaxAccountInflight, next.MaxKeyInflight = current.MaxAccountInflight, current.MaxKeyInflight
		}
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`, tokenID, string(encoded)); err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	return next, tx.Commit()
}

// BillingConfirmed reports whether stored settings are trustworthy evidence for
// scheduling. Balance billing needs an effective rate: without it the price is
// unknown, so a key that only has a mode must be inspected again instead of being
// treated as confirmed. Subscription groups are priced by the subscription, so the
// mode and its validity are enough.
func BillingConfirmed(settings domain.TokenGatewaySettings, now time.Time) bool {
	if settings.BillingSource == "manual" {
		return true
	}
	switch settings.BillingMode {
	case "balance":
		if settings.EffectiveRate == nil {
			return false
		}
	case "subscription":
	default:
		return false
	}
	until, err := time.Parse(time.RFC3339, settings.ValidUntil)
	return err == nil && now.Before(until)
}
