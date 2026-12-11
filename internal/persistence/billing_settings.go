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

// ErrBillingInspectionStale reports that the account state an inspection result was
// derived from changed before the result could be stored. The caller must treat it
// as "not stored", never as a reason to overwrite the newer state.
var ErrBillingInspectionStale = errors.New("billing inspection evidence is stale")

// ErrBillingTokenGone reports that the key an inspection result belongs to was
// deleted while the upstream call was in flight. It is a missing target, not an
// internal fault: the caller answers "not found" instead of leaking the foreign-key
// violation the insert raises.
var ErrBillingTokenGone = errors.New("billing target key no longer exists")

// BillingInspectionGuard is the account state an inspection result was derived
// from: the sealed management credential, the raw management snapshot and the sync
// policy the trust window was computed from. ApplyBillingInspection re-reads them
// inside the write transaction, so evidence gathered against an older credential,
// snapshot or policy can never overwrite newer evidence.
//
// Settings is part of the guard because the window follows the sync interval: an
// operator who changed the interval while an inspection was in flight had already
// had every window rescheduled, and the inspection then wrote a window derived from
// the policy that no longer applied.
type BillingInspectionGuard struct {
	AccountID  int64
	Credential string
	Snapshot   string
	Settings   string
}

// BillingInspectionGuard reads the state an inspection of this account is about to
// be based on. Read it immediately before the upstream call, not after: a guard
// taken after the call would accept a snapshot that changed while the call was in
// flight.
//
// Callers that go through managementauth must read it inside the callback: the
// callback runs after any preventive or 401 refresh, so the credential it observes
// is the one that stays current for the rest of the call.
func (s *Store) BillingInspectionGuard(ctx context.Context, accountID int64) (BillingInspectionGuard, error) {
	guard := BillingInspectionGuard{AccountID: accountID}
	err := s.DB.QueryRowContext(ctx, `SELECT a.credential,COALESCE(m.snapshot,''),COALESCE(m.settings,'') FROM accounts a LEFT JOIN account_management m ON m.account_id=a.id WHERE a.id=?`, accountID).Scan(&guard.Credential, &guard.Snapshot, &guard.Settings)
	if err != nil {
		return guard, err
	}
	return guard, nil
}

// BillingConfirmWindow reports how long a freshly inspected confirmation may be
// trusted for one key. It follows the same rule as the import path, so a manual
// sync and an automatic refresh never disagree about how long the evidence
// lives; an inspection used to hard-code one hour, which lapsed a
// subscription-only key between two syncs and then re-queried the upstream.
//
// A policy that cannot be read falls back to the conservative hour instead of the
// month-long manual window: a transient database or JSON error used to pin a key as
// "confirmed" for 30 days.
func (s *Store) BillingConfirmWindow(ctx context.Context, tokenID int64) time.Duration {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return time.Hour
	}
	defer tx.Rollback()
	intervalMinutes, ok := accountBillingPolicy(ctx, tx, tokenID)
	if !ok {
		return time.Hour
	}
	return BillingWindowFor(intervalMinutes)
}

// ApplyBillingInspection stores one inspection result without clobbering what the
// operator owns.
//
// The read, the merge and the write share one transaction: reading the settings,
// fetching from the upstream and writing them back as separate statements let
// two concurrent confirmations drop one of the two concurrency limits, and let an
// inspection overwrite a manual billing mode with the Sub2API default.
//
// guard closes the remaining window between "evidence gathered" and "evidence
// stored": a management sync that committed in between moved the credential or the
// snapshot, and its evidence must win over a window derived from the older one.
func (s *Store) ApplyBillingInspection(ctx context.Context, tokenID int64, next domain.TokenGatewaySettings, guard BillingInspectionGuard) (domain.TokenGatewaySettings, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	defer tx.Rollback()
	if guard.AccountID > 0 {
		var credential, snapshot, settings string
		if err = tx.QueryRowContext(ctx, `SELECT a.credential,COALESCE(m.snapshot,''),COALESCE(m.settings,'') FROM accounts a LEFT JOIN account_management m ON m.account_id=a.id WHERE a.id=?`, guard.AccountID).Scan(&credential, &snapshot, &settings); err != nil {
			return domain.TokenGatewaySettings{}, err
		}
		if credential != guard.Credential || snapshot != guard.Snapshot || settings != guard.Settings {
			return domain.TokenGatewaySettings{}, ErrBillingInspectionStale
		}
	}
	// The key itself can be deleted while the upstream call is in flight. Checking
	// it inside the write transaction turns the foreign-key violation that would
	// follow into "the target is gone", which the caller can answer with a 404.
	var exists int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_tokens WHERE id=?`, tokenID).Scan(&exists); err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	if exists == 0 {
		return domain.TokenGatewaySettings{}, ErrBillingTokenGone
	}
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
			// The snapshot rate belongs to the snapshot, not to the inspection:
			// an inspection answers "what does this key cost now" and knows
			// nothing about the group price a rate window falls back to.
			next.SnapshotRate = current.SnapshotRate
		}
	}
	var rate sql.NullFloat64
	var occurredAt, matchedAt sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT rate,occurred_at,matched_at FROM token_log_rates WHERE token_id=?`, tokenID).Scan(&rate, &occurredAt, &matchedAt); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.TokenGatewaySettings{}, err
	}
	applyTokenLogRate(&next, rate, occurredAt, matchedAt)
	encoded, err := marshalTokenSettings(next)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`, tokenID, encoded); err != nil {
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
