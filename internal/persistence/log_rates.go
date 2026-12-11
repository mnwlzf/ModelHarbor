package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/observability"
)

// Ledger-derived rates live beside the settings row, never inside it.
//
// A sync, a billing inspection and an operator edit each rewrite the whole
// settings JSON from their own evidence. A rate the provider's usage ledger
// proved must survive all three without being re-derived by any of them, so it
// is stored in its own row and merged into the settings on read.
//
// rate_drift_gates is the account-level request to refresh the management
// snapshot because a matched ledger row disagreed with it. The row is the whole
// state machine: next_at=0 means "nothing pending", a positive next_at is when
// the refresh is due, attempts counts the refreshes that did not resolve the
// disagreement, and last_at keeps the cooldown honest across episodes.
const (
	tokenLogRatesDDL  = `CREATE TABLE IF NOT EXISTS token_log_rates(token_id INTEGER PRIMARY KEY REFERENCES account_tokens(id) ON DELETE CASCADE,rate REAL NOT NULL,occurred_at INTEGER NOT NULL,matched_at INTEGER NOT NULL,request_id TEXT NOT NULL DEFAULT '')`
	rateDriftGatesDDL = `CREATE TABLE IF NOT EXISTS rate_drift_gates(account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,next_at INTEGER NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,detected_at INTEGER NOT NULL,last_at INTEGER NOT NULL DEFAULT 0)`
)

// Drift-triggered refresh pacing. A disagreement that a refresh cannot resolve is
// structural (the upstream reports one price and charges another), so retrying it
// on every matched row would hammer the upstream for a fact that will not change;
// the backoff grows while the disagreement persists and resets once it is gone.
const (
	rateDriftCooldown   = 15 * time.Minute
	rateDriftBackoff    = 30 * time.Minute
	rateDriftBackoff2   = time.Hour
	rateDriftBackoffMax = 4 * time.Hour
)

// TokenRateFacts is what the upstream key list shows about one key's rates.
type TokenRateFacts struct {
	LogRate          *float64
	LogRateAt        string
	LogRateMatchedAt string
	SnapshotRate     *float64
	// Drift is true when the latest matched ledger rate and the snapshot rate
	// are both known and disagree. It is derived on read, so it can never go
	// stale relative to the two numbers it compares.
	Drift bool
}

// RateDrift is one detected disagreement between the provider ledger and the
// management snapshot, handed to the caller so the event is emitted only after
// the transaction that recorded it has committed.
type RateDrift struct {
	AccountID    int64
	TokenID      int64
	RequestID    string
	LogRate      float64
	SnapshotRate float64
	At           time.Time
	// Drift is true when the snapshot prices this key and disagrees with the
	// ledger. A key the snapshot does not price cannot drift.
	Drift bool
	// GateCreated is true when this detection armed the account gate. A drift
	// seen while a gate is already pending (or backing off) does not re-arm it.
	GateCreated bool
	// RateChanged is true when the stored ledger rate moved to a new value.
	RateChanged bool
}

// marshalTokenSettings encodes settings for storage. Ledger-derived fields are
// stripped: they are read from token_log_rates, and a copy inside the settings
// JSON could only ever be a stale one that a later read would have to distrust.
func marshalTokenSettings(v domain.TokenGatewaySettings) (string, error) {
	v.LogRate, v.LogRateAt, v.LogRateMatchedAt = nil, "", ""
	raw, err := json.Marshal(v)
	return string(raw), err
}

// logRateFields turns a stored ledger rate row into the API-facing fields. A row
// without all three columns proves nothing and yields the zero values, which
// read as "no ledger rate".
func logRateFields(rate sql.NullFloat64, occurredAt, matchedAt sql.NullInt64) (*float64, string, string) {
	if !rate.Valid || !occurredAt.Valid || !matchedAt.Valid {
		return nil, "", ""
	}
	value := rate.Float64
	return &value, time.Unix(occurredAt.Int64, 0).UTC().Format(time.RFC3339Nano), time.Unix(matchedAt.Int64, 0).UTC().Format(time.RFC3339Nano)
}

// applyTokenLogRate merges a ledger rate row into settings read from storage.
func applyTokenLogRate(v *domain.TokenGatewaySettings, rate sql.NullFloat64, occurredAt, matchedAt sql.NullInt64) {
	// A settings JSON written by an older build, or by a writer that did not go
	// through marshalTokenSettings, must not survive a missing ledger row.
	v.LogRate, v.LogRateAt, v.LogRateMatchedAt = logRateFields(rate, occurredAt, matchedAt)
}

// ledgerRate is the multiplier the provider applied to one usage row: the rate
// it published, or the ratio of the two amounts when it published none. A row
// without either cannot price anything and must not overwrite a known rate.
func ledgerRate(r cachedBillingValues) (float64, bool) {
	if r.RateMultiplier != nil {
		if value, ok := new(big.Rat).SetString(strings.TrimSpace(*r.RateMultiplier)); ok && value.Sign() >= 0 {
			return usableLogRate(value)
		}
	}
	if r.ActualCostUSD == nil || r.ListedCostUSD == nil {
		return 0, false
	}
	actual, okActual := new(big.Rat).SetString(strings.TrimSpace(*r.ActualCostUSD))
	listed, okListed := new(big.Rat).SetString(strings.TrimSpace(*r.ListedCostUSD))
	if !okActual || !okListed || listed.Sign() <= 0 {
		return 0, false
	}
	return usableLogRate(new(big.Rat).Quo(actual, listed))
}

// usableLogRate rejects a number that cannot be a price multiplier.
func usableLogRate(value *big.Rat) (float64, bool) {
	if value == nil || value.Sign() < 0 {
		return 0, false
	}
	out, _ := value.Float64()
	if math.IsNaN(out) || math.IsInf(out, 0) || out > 100000 {
		return 0, false
	}
	return out, true
}

// recordTokenLogRate stores the rate of one matched ledger row for its key and
// reports whether the drift gate was armed. It runs inside the matching
// transaction: the rate, the request match and the gate must commit together.
//
// occurredAt is the time of the upstream call, so an older row that happens to
// match later never replaces a newer rate. matchedAt is when reconciliation saw
// it — the moment an operator is shown as "obtained".
func recordTokenLogRate(ctx context.Context, tx *sql.Tx, accountID, tokenID int64, rate float64, occurredAt int64, matchedAt time.Time, requestID string) (RateDrift, bool, error) {
	drift := RateDrift{AccountID: accountID, TokenID: tokenID, RequestID: requestID, LogRate: rate, At: matchedAt}
	var previous sql.NullFloat64
	if err := tx.QueryRowContext(ctx, `SELECT rate FROM token_log_rates WHERE token_id=?`, tokenID).Scan(&previous); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return drift, false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO token_log_rates(token_id,rate,occurred_at,matched_at,request_id) VALUES(?,?,?,?,?)
	 ON CONFLICT(token_id) DO UPDATE SET rate=excluded.rate,occurred_at=excluded.occurred_at,matched_at=excluded.matched_at,request_id=excluded.request_id
	 WHERE excluded.occurred_at>=token_log_rates.occurred_at`, tokenID, rate, occurredAt, matchedAt.Unix(), requestID)
	if err != nil {
		return drift, false, err
	}
	written, _ := res.RowsAffected()
	if written == 0 {
		// An older row matched after a newer one: nothing changed, so nothing
		// can be said about drift either.
		return drift, false, nil
	}
	drift.RateChanged = !previous.Valid || !domain.SameRate(previous.Float64, rate)
	var raw string
	if err = tx.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tokenID).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return drift, true, nil
		}
		return drift, false, err
	}
	var settings domain.TokenGatewaySettings
	if json.Unmarshal([]byte(raw), &settings) != nil || settings.SnapshotRate == nil {
		return drift, true, nil
	}
	if domain.SameRate(*settings.SnapshotRate, rate) {
		return drift, true, nil
	}
	drift.SnapshotRate = *settings.SnapshotRate
	drift.Drift = true
	armed, err := armRateDriftGate(ctx, tx, accountID, matchedAt)
	if err != nil {
		return drift, false, err
	}
	drift.GateCreated = armed
	return drift, true, nil
}

// armRateDriftGate schedules a snapshot refresh for one account and reports
// whether this detection is what scheduled it.
//
// A pending or backing-off gate is never pulled forward: the rows that keep
// matching while the disagreement lasts are the same disagreement, and each of
// them pulling the refresh closer would turn a backoff into a retry storm. A
// fresh episode still waits out the cooldown since the last refresh.
func armRateDriftGate(ctx context.Context, tx *sql.Tx, accountID int64, now time.Time) (bool, error) {
	nextAt, lastAt, attempts := now.Unix(), int64(0), 0
	err := tx.QueryRowContext(ctx, `SELECT next_at,last_at,attempts FROM rate_drift_gates WHERE account_id=?`, accountID).Scan(&nextAt, &lastAt, &attempts)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, err
	case nextAt > 0:
		return false, nil
	default:
		if floor := lastAt + int64(rateDriftCooldown/time.Second); floor > nextAt {
			nextAt = floor
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO rate_drift_gates(account_id,next_at,attempts,detected_at,last_at) VALUES(?,?,0,?,0)
	 ON CONFLICT(account_id) DO UPDATE SET next_at=excluded.next_at,detected_at=excluded.detected_at`, accountID, nextAt, now.Unix())
	return err == nil, err
}

// TokenRateFacts returns the rate facts of every key of one account for the key
// list. Reading them together keeps the list to one query per account.
func (s *Store) TokenRateFacts(ctx context.Context, accountID int64) (map[int64]TokenRateFacts, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT t.id,l.rate,l.occurred_at,l.matched_at,COALESCE(g.settings,'') FROM account_tokens t LEFT JOIN token_log_rates l ON l.token_id=t.id LEFT JOIN token_gateway_settings g ON g.token_id=t.id WHERE t.account_id=?`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TokenRateFacts{}
	for rows.Next() {
		var tokenID int64
		var rate sql.NullFloat64
		var occurredAt, matchedAt sql.NullInt64
		var raw string
		if err = rows.Scan(&tokenID, &rate, &occurredAt, &matchedAt, &raw); err != nil {
			return nil, err
		}
		var facts TokenRateFacts
		if raw != "" {
			var settings domain.TokenGatewaySettings
			if json.Unmarshal([]byte(raw), &settings) == nil {
				facts.SnapshotRate = settings.SnapshotRate
			}
		}
		facts.LogRate, facts.LogRateAt, facts.LogRateMatchedAt = logRateFields(rate, occurredAt, matchedAt)
		if facts.LogRate != nil && facts.SnapshotRate != nil && !domain.SameRate(*facts.SnapshotRate, *facts.LogRate) {
			facts.Drift = true
		}
		out[tokenID] = facts
	}
	return out, rows.Err()
}

// DueRateDriftSyncs lists the accounts whose snapshot refresh is due. A gate
// with next_at=0 is not pending and is never returned.
func (s *Store) DueRateDriftSyncs(ctx context.Context, now time.Time) ([]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT account_id FROM rate_drift_gates WHERE next_at>0 AND next_at<=? ORDER BY next_at,account_id LIMIT 20`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RateDriftResolved reports whether every key of the account now agrees with the
// snapshot. A key without both numbers cannot drift, so it never keeps an
// account in backoff.
func (s *Store) RateDriftResolved(ctx context.Context, accountID int64) (bool, error) {
	facts, err := s.TokenRateFacts(ctx, accountID)
	if err != nil {
		return false, err
	}
	for _, item := range facts {
		if item.Drift {
			return false, nil
		}
	}
	return true, nil
}

// ResolveRateDriftSync retires a gate whose disagreement is gone: nothing is
// pending, the backoff restarts, and the cooldown counts from this refresh.
func (s *Store) ResolveRateDriftSync(ctx context.Context, accountID int64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE rate_drift_gates SET attempts=0,next_at=0,last_at=? WHERE account_id=?`, now.Unix(), accountID)
	return err
}

// RetryRateDriftSync reschedules a refresh that could not run (the upstream was
// unreachable, or a regular sync was already in flight). The attempt counter
// stays: a transient failure is not evidence that the disagreement persists.
func (s *Store) RetryRateDriftSync(ctx context.Context, accountID int64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE rate_drift_gates SET next_at=?,last_at=? WHERE account_id=?`, now.Add(rateDriftCooldown).Unix(), now.Unix(), accountID)
	return err
}

// BackoffRateDriftSync reschedules a refresh that ran without resolving the
// disagreement: 30 minutes, then an hour, then four hours for as long as it
// lasts.
func (s *Store) BackoffRateDriftSync(ctx context.Context, accountID int64, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE rate_drift_gates SET attempts=attempts+1,last_at=?,
	 next_at=?+CASE attempts+1 WHEN 1 THEN ? WHEN 2 THEN ? ELSE ? END WHERE account_id=?`,
		now.Unix(), now.Unix(), int64(rateDriftBackoff/time.Second), int64(rateDriftBackoff2/time.Second), int64(rateDriftBackoffMax/time.Second), accountID)
	return err
}

// emitRateDrifts publishes detected disagreements. Callers must invoke it only
// after the transaction that recorded them has committed: an event for a drift
// that was rolled back would send an operator chasing a price nobody stored.
func emitRateDrifts(ctx context.Context, drifts []RateDrift) {
	for _, d := range drifts {
		observability.Emit(ctx, observability.Event{
			Kind:      observability.KindBillingRateDrift,
			At:        d.At,
			TokenID:   d.TokenID,
			RequestID: d.RequestID,
			Outcome:   "drift",
			Reason:    "rate_mismatch",
			Trigger:   "billing_match",
			Fields: map[string]any{
				"accountId":    d.AccountID,
				"snapshotRate": d.SnapshotRate,
				"logRate":      d.LogRate,
				"gateCreated":  d.GateCreated,
			},
		})
	}
}
