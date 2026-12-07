package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"modelharbor/internal/domain"
)

// manualBillingWindow bounds a sync-derived confirmation on an account without
// background sync. It is long on purpose: the operator asked for manual sync,
// and a short window turned "no background refresh" into an hourly outage of the
// whole pool. The next manual sync, credential change or probe error still
// invalidates it.
const manualBillingWindow = 30 * 24 * time.Hour

// initializeImportedKeyDefaults is only for newly imported, secret-bearing keys
// after SaveManagementSnapshot has verified the management credential and account
// identity. It neither fetches upstream data nor stores the invocation secret.
// Existing settings, including explicit pool disablement, are never overwritten.
type skipFirstPoolKey struct{}

// WithSkipFirstPool suppresses the one-time asynchronous first-check lane for
// imports whose caller explicitly requested skipping model fetch.
func WithSkipFirstPool(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipFirstPoolKey{}, true)
}

func initializeImportedKeyDefaults(ctx context.Context, tx *sql.Tx, tokenID int64, key domain.ManagementKey, snapshot domain.ManagementSnapshot, now time.Time) error {
	cfg := defaultPoolConfig()
	cfg.Enabled, cfg.AutoProbe = true, true
	// Non-text groups (image/video/audio/embedding/...) are billed per item, not
	// per token. Keep the key usable but never spend money probing them.
	excluded := false
	if key.GroupID != nil {
		for _, group := range snapshot.Groups {
			if group.ID == *key.GroupID {
				if skip, _ := ProbeGroupExcluded(group); skip {
					excluded = true
				}
			}
		}
	}
	if excluded {
		cfg.AutoProbe = false
	}
	// A site that opted out of automatic probing must not get it back through the
	// import path either.
	var optionsJSON string
	if err := tx.QueryRowContext(ctx, `SELECT s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, tokenID).Scan(&optionsJSON); err != nil {
		return err
	}
	optedOut := !siteAutoProbeEnabled(optionsJSON)
	if optedOut {
		cfg.Enabled, cfg.AutoProbe = false, false
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_config(token_id,version,config) VALUES(?,?,?) ON CONFLICT(token_id) DO NOTHING`, tokenID, cfg.Version, string(raw)); err != nil {
		return err
	}
	intervalMinutes, autoSync := billingPolicy(ctx, tx, tokenID)
	billing := importedKeyBilling(key, snapshot, now, intervalMinutes, autoSync)
	raw, err = json.Marshal(billing)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO NOTHING`, tokenID, string(raw)); err != nil {
		return err
	}
	status := "pending"
	if excluded {
		// No first-discovery lane for excluded groups; the operator can still
		// enable probing explicitly after reviewing the group.
		status = "skipped"
	}
	if optedOut {
		// The site disabled automatic probing, so there is nothing to schedule.
		status = "skipped"
	}
	if skip, _ := ctx.Value(skipFirstPoolKey{}).(bool); skip {
		status = "skipped"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO model_pool_first_queue(token_id,credential,status,expires_at) SELECT id,credential,?,? FROM account_tokens WHERE id=? AND credential<>'' ON CONFLICT(token_id) DO NOTHING`, status, now.Add(24*time.Hour).Unix(), tokenID)
	return err
}

// refreshImportedKeyBilling renews billing metadata for keys maintained by the
// import/sync pipeline. Manual configurations are never overwritten. Without
// this, an auto-imported key silently loses scheduling eligibility one hour
// after import because its ValidUntil is never extended.
func refreshImportedKeyBilling(ctx context.Context, tx *sql.Tx, tokenID int64, key domain.ManagementKey, snapshot domain.ManagementSnapshot, now time.Time) error {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tokenID).Scan(&raw)
	var current domain.TokenGatewaySettings
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if exists && json.Unmarshal([]byte(raw), &current) != nil {
		// Unreadable settings are rebuilt from upstream rather than trusted.
		exists = false
	}
	if exists {
		switch current.BillingSource {
		case "", "sub2api_management_import", "sub2api_key_group", "management_identity_changed":
			// Derivable from the freshly synced snapshot; renewing keeps the
			// short-lived evidence valid without inventing new facts.
		default:
			// "manual" and "unverified" belong to the operator or to a failed
			// inspection and must not be overwritten by a sync.
			return nil
		}
	}
	intervalMinutes, autoSync := billingPolicy(ctx, tx, tokenID)
	next := importedKeyBilling(key, snapshot, now, intervalMinutes, autoSync)
	if exists {
		// Preserve operator concurrency limits, including an explicit 0 (unlimited).
		next.MaxAccountInflight, next.MaxKeyInflight = current.MaxAccountInflight, current.MaxKeyInflight
		// A key verified through the Sub2API key-group billing endpoint has a real
		// effective rate. Keep it only while nothing upstream changed: moving the key
		// to another group, switching to a subscription group or repricing it must
		// invalidate the old number instead of renewing a stale price forever.
		// A subscription group has no per-token rate at all, so it must never inherit
		// a balance-mode effective rate.
		if current.BillingSource == "sub2api_key_group" && current.EffectiveRate != nil && next.BillingMode == "balance" && billingStillMatches(current, key, snapshot) {
			next.BillingMode = current.BillingMode
			next.BillingSource = current.BillingSource
			next.EffectiveRate = current.EffectiveRate
			next.GroupRate = current.GroupRate
			next.GroupID = current.GroupID
		}
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`, tokenID, string(encoded))
	return err
}

// billingStillMatches reports whether a previously verified key-group price is
// still backed by the freshly synced snapshot: same group, still a standard
// (token-billed) group, no peak multiplier and unchanged rates.
//
// Two rates are compared, each against the value the verification recorded:
//
//   - the anchor (the group's own rate, or the per-user override when the snapshot
//     reports no base rate at all) against GroupRate, so a repriced group cannot
//     renew the old number;
//   - the price that actually bills this key (the per-user override when the
//     snapshot reports one, otherwise the group rate) against EffectiveRate.
//     Comparing the override with the base rate invalidated every discounted key
//     on every sync, while comparing only the base rate let a discount appear,
//     move or disappear without invalidating the verified price.
//
// Missing stored evidence never matches on its own: a verified price without a
// group id, or without the rate it was derived from, cannot be re-proved by a
// later snapshot. The one exception is a snapshot that reports no rate at all,
// where there is nothing left to contradict; every other invariant is still
// checked in that case.
func billingStillMatches(current domain.TokenGatewaySettings, key domain.ManagementKey, snapshot domain.ManagementSnapshot) bool {
	if key.GroupID == nil || current.GroupID == "" || current.GroupID != strconv.FormatInt(*key.GroupID, 10) {
		return false
	}
	if current.GroupRate == nil || current.EffectiveRate == nil {
		return false
	}
	for _, group := range snapshot.Groups {
		if group.ID != *key.GroupID {
			continue
		}
		if group.Status != "" && group.Status != "active" {
			return false
		}
		if group.SubscriptionType != "" && group.SubscriptionType != "standard" {
			return false
		}
		// A peak multiplier means the price is no longer the flat rate that was
		// verified: renewing it would bill the off-peak number during peak hours.
		if group.PeakEnabled {
			return false
		}
		// A rate that is present but unusable is broken evidence, not a missing
		// value: the verified number cannot be re-proved from it.
		if group.Rate != nil && !usableRate(*group.Rate) {
			return false
		}
		if group.UserRate != nil && !usableRate(*group.UserRate) {
			return false
		}
		if anchor := billingAnchorRate(group); anchor != nil && !sameRate(*anchor, current.GroupRate) {
			return false
		}
		if price := billingPriceRate(group); price != nil && !sameRate(*price, current.EffectiveRate) {
			return false
		}
		return true
	}
	return false
}

// billingAnchorRate is the base rate a verified price was derived from: the
// group's own rate, or the per-user override when the snapshot reports no base
// rate. An unusable number is reported as missing instead of being compared.
func billingAnchorRate(group domain.ManagementGroup) *float64 {
	if group.Rate != nil {
		if !usableRate(*group.Rate) {
			return nil
		}
		return group.Rate
	}
	if group.UserRate != nil && usableRate(*group.UserRate) {
		return group.UserRate
	}
	return nil
}

// billingPriceRate is the rate that actually bills this key: the per-user override
// when the snapshot reports one, otherwise the group's own rate.
func billingPriceRate(group domain.ManagementGroup) *float64 {
	if group.UserRate != nil {
		if !usableRate(*group.UserRate) {
			return nil
		}
		return group.UserRate
	}
	if group.Rate != nil && usableRate(*group.Rate) {
		return group.Rate
	}
	return nil
}

// usableRate rejects numbers that cannot price a request.
func usableRate(rate float64) bool {
	return !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate >= 0 && rate <= 100000
}

// sameRate compares an upstream rate with the verified one; a missing verified
// rate is not a contradiction.
func sameRate(rate float64, verified *float64) bool {
	if verified == nil {
		return true
	}
	diff := rate - *verified
	return diff < 1e-9 && diff > -1e-9
}

// enforceProbeExclusion disables automatic probing for an existing key that
// belongs to a non-text group. It only ever turns autoProbe off; the operator can
// re-enable it deliberately after reviewing the group.
func enforceProbeExclusion(ctx context.Context, tx *sql.Tx, tokenID int64, key domain.ManagementKey, snapshot domain.ManagementSnapshot) error {
	if key.GroupID == nil {
		return nil
	}
	excluded := false
	for _, group := range snapshot.Groups {
		if group.ID == *key.GroupID {
			if skip, _ := ProbeGroupExcluded(group); skip {
				excluded = true
			}
		}
	}
	if !excluded {
		return nil
	}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT config FROM model_pool_config WHERE token_id=?`, tokenID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg domain.ModelPoolConfig
	if json.Unmarshal([]byte(raw), &cfg) != nil || !cfg.AutoProbe {
		return nil
	}
	cfg.AutoProbe = false
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET config=? WHERE token_id=?`, string(encoded), tokenID)
	return err
}

// maxAutoBillingWindow caps a background-refreshed confirmation at one day. Without
// the cap a seven-day sync interval trusted the evidence for fourteen days, so a
// stalled sync stayed "confirmed" long after its snapshot was stale.
const maxAutoBillingWindow = 24 * time.Hour

// accountBillingPolicy reads the account's background sync policy for one token.
// ok is false when the policy exists but cannot be read. Callers must then use the
// conservative hour: an unreadable policy used to look exactly like "the operator
// turned background sync off" and granted the month-long manual window, keeping a
// key confirmed long after its evidence was gone.
func accountBillingPolicy(ctx context.Context, tx *sql.Tx, tokenID int64) (intervalMinutes int, autoSync bool, ok bool) {
	var settings string
	err := tx.QueryRowContext(ctx, `SELECT m.settings FROM account_tokens t JOIN account_management m ON m.account_id=t.account_id WHERE t.id=?`, tokenID).Scan(&settings)
	if errors.Is(err, sql.ErrNoRows) {
		// No row means the account was never configured; ManagementState reports
		// that same state as "manual, 30 minutes", so it is a policy, not a fault.
		return 0, false, true
	}
	if err != nil {
		return 0, false, false
	}
	var cfg domain.ManagementSettings
	if json.Unmarshal([]byte(settings), &cfg) != nil || cfg.IntervalMinutes < 0 || cfg.IntervalMinutes > 24*60 {
		return 0, false, false
	}
	return cfg.IntervalMinutes, cfg.AutoSync, true
}

// billingPolicy is accountBillingPolicy for the import path: an unreadable policy
// becomes "background sync on, no interval", i.e. the one-hour window, instead of
// the manual month.
func billingPolicy(ctx context.Context, tx *sql.Tx, tokenID int64) (intervalMinutes int, autoSync bool) {
	intervalMinutes, autoSync, ok := accountBillingPolicy(ctx, tx, tokenID)
	if !ok {
		return 0, true
	}
	return intervalMinutes, autoSync
}

// billingWindow decides how long a sync- or inspection-derived confirmation may
// be trusted. A background-refreshed account covers at least two sync intervals;
// an account synced only by the operator keeps the long manual window, because a
// short one turned every healthy key into "billing_required" between syncs.
func billingWindow(intervalMinutes int, autoSync bool) time.Duration {
	if !autoSync {
		return manualBillingWindow
	}
	window := time.Hour
	if intervalMinutes > 0 {
		if doubled := time.Duration(intervalMinutes) * 2 * time.Minute; doubled > window {
			window = doubled
		}
	}
	if window > maxAutoBillingWindow {
		window = maxAutoBillingWindow
	}
	return window
}

// BillingWindowFor exposes billingWindow to callers outside this package, with
// the sanity clamp an inspection needs: a policy that cannot be read, or that
// yields an implausible duration, falls back to the conservative one hour instead
// of a month-long trust.
func BillingWindowFor(intervalMinutes int, autoSync bool) time.Duration {
	window := billingWindow(intervalMinutes, autoSync)
	if window < time.Hour || window > manualBillingWindow {
		return time.Hour
	}
	return window
}

func importedKeyBilling(key domain.ManagementKey, snapshot domain.ManagementSnapshot, now time.Time, intervalMinutes int, autoSync bool) domain.TokenGatewaySettings {
	// 0 means "no cap" for both fields, matching the documented operator
	// semantics; an import must not silently limit concurrency to 2.
	v := domain.TokenGatewaySettings{BillingMode: "unknown", BillingSource: "sub2api_management_import", MaxAccountInflight: 0, MaxKeyInflight: 0}
	if snapshot.Source != "sub2api-management" || snapshot.Profile.ID <= 0 || snapshot.Profile.Status != "active" || key.ID <= 0 || key.Status != "active" || key.GroupID == nil || *key.GroupID <= 0 {
		return v
	}
	// A background-refreshed account confirms at least two sync intervals ahead,
	// so a slow maintenance cadence cannot let the confirmation lapse between
	// syncs. A manually synced account has no background refresh: a one-hour
	// window used to turn every healthy key into "billing_required" an hour after
	// each manual sync, which surfaced as a whole-pool 503.
	until := now.Add(billingWindow(intervalMinutes, autoSync))
	if key.ExpiresAt != "" {
		expires, err := time.Parse(time.RFC3339, key.ExpiresAt)
		if err != nil || !now.Before(expires) {
			return v
		}
		if expires.Before(until) {
			until = expires
		}
	}
	var group *domain.ManagementGroup
	for i := range snapshot.Groups {
		if snapshot.Groups[i].ID == *key.GroupID {
			if group != nil { // Ambiguous group identity must not authorize probes.
				return v
			}
			group = &snapshot.Groups[i]
		}
	}
	if group == nil || group.Status != "active" {
		return v
	}
	v.GroupID = strconv.FormatInt(group.ID, 10)
	switch group.SubscriptionType {
	case "standard":
		v.BillingMode = "balance"
	case "subscription":
		v.BillingMode = "subscription"
	default:
		return v
	}
	// Record the same anchor billingStillMatches compares against, so a snapshot
	// that reports only a per-user rate is still recorded consistently.
	if rate := billingAnchorRate(*group); rate != nil {
		v.GroupRate = rate
	}
	// Account-specific and peak multipliers are not token billing evidence.
	// Leave EffectiveRate unknown rather than manufacturing an effective price.
	v.ValidUntil = until.UTC().Format(time.RFC3339)
	return v
}

// rescheduleAccountBillingWindows recomputes the trust window of every
// sync-derived key of one account after its background-sync policy changed.
//
// Without this, switching autoSync off kept the one-hour window: the whole pool
// dropped to "billing_required" an hour later and stayed dark until somebody
// pressed sync by hand. Switching it on has the mirror problem: the long manual
// window would outlive a stalled background sync. Operator-owned ("manual")
// settings and keys that never had a window are left untouched, because neither
// carries a sync-derived confirmation to reschedule.
//
// The window is anchored on the moment the evidence was collected (the snapshot's
// syncedAt), never on the moment the switch was flipped. Anchoring it on "now"
// renewed a key whose snapshot was weeks old — including keys whose snapshot had
// been cleared by a management credential change — for another month, i.e. it
// authorized traffic on evidence nobody had verified.
//
// A key the snapshot no longer lists, or lists as no longer active, is not
// rescheduled at all. A sync never deletes the local row of a key that disappeared
// upstream, so renewing it re-authorized a key the provider had already revoked;
// its old window is left to lapse instead.
func rescheduleAccountBillingWindows(ctx context.Context, tx *sql.Tx, accountID int64, intervalMinutes int, autoSync bool, now time.Time) error {
	anchor, active, ok, err := accountSyncEvidence(ctx, tx, accountID, now)
	if err != nil || !ok {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,s.settings FROM account_tokens t LEFT JOIN token_gateway_settings s ON s.token_id=t.id WHERE t.account_id=?`, accountID)
	if err != nil {
		return err
	}
	type billingUpdate struct {
		tokenID  int64
		settings string
	}
	updates := []billingUpdate{}
	for rows.Next() {
		var tokenID int64
		var raw sql.NullString
		if err = rows.Scan(&tokenID, &raw); err != nil {
			rows.Close()
			return err
		}
		if !raw.Valid || raw.String == "" {
			continue
		}
		var settings domain.TokenGatewaySettings
		if json.Unmarshal([]byte(raw.String), &settings) != nil {
			continue
		}
		if settings.BillingSource == "manual" || settings.ValidUntil == "" {
			continue
		}
		rawExpiry, known := active[tokenID]
		if !known {
			// The snapshot does not (or no longer) report this key as active, so
			// there is no upstream evidence left to reschedule it on.
			continue
		}
		until := anchor.Add(billingWindow(intervalMinutes, autoSync))
		// The upstream key stops working at its own expiry whatever the sync
		// policy says, so a rescheduled window must never outlive it either. An
		// expiry that cannot be parsed is not a missing cap: falling back to the
		// policy window trusted the key for up to a month, so it collapses to the
		// conservative hour the rest of this file uses for unreadable evidence.
		switch parsed, parseErr := time.Parse(time.RFC3339, rawExpiry); {
		case rawExpiry == "":
		case parseErr != nil:
			until = anchor.Add(time.Hour)
		case parsed.Before(until):
			until = parsed
		}
		settings.ValidUntil = until.UTC().Format(time.RFC3339)
		encoded, encodeErr := json.Marshal(settings)
		if encodeErr != nil {
			return encodeErr
		}
		updates = append(updates, billingUpdate{tokenID: tokenID, settings: string(encoded)})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// Update after the read cursor is closed: the same transaction cannot keep
	// iterating a SELECT while rewriting the rows it is reading.
	for _, update := range updates {
		if _, err = tx.ExecContext(ctx, `UPDATE token_gateway_settings SET settings=? WHERE token_id=?`, update.settings, update.tokenID); err != nil {
			return err
		}
	}
	return nil
}

// accountSyncEvidence returns the timestamp a rescheduled window must start from
// and, for every key the snapshot still reports as active, its raw upstream expiry
// (empty when the key never expires).
//
// ok is false when there is nothing to anchor on: no snapshot row, an empty
// snapshot (a credential change clears it), an unparsable one, or a syncedAt in the
// future (clock skew is not evidence). Callers must then leave every window alone
// instead of restarting it from now.
func accountSyncEvidence(ctx context.Context, tx *sql.Tx, accountID int64, now time.Time) (time.Time, map[int64]string, bool, error) {
	active := map[int64]string{}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(snapshot,'') FROM account_management WHERE account_id=?`, accountID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, active, false, nil
	}
	if err != nil {
		return time.Time{}, active, false, err
	}
	if raw == "" {
		return time.Time{}, active, false, nil
	}
	var snapshot domain.ManagementSnapshot
	if json.Unmarshal([]byte(raw), &snapshot) != nil {
		return time.Time{}, active, false, nil
	}
	anchor, parseErr := time.Parse(time.RFC3339Nano, snapshot.SyncedAt)
	if parseErr != nil || anchor.IsZero() || anchor.After(now.Add(time.Minute)) {
		return time.Time{}, active, false, nil
	}
	for _, key := range snapshot.Keys {
		// Only an active key is upstream evidence. A key that was deleted upstream
		// has no entry here at all, and one that was disabled is not a key the
		// gateway may keep authorizing; renewing either renewed a revoked key.
		if key.LocalTokenID > 0 && key.Status == "active" {
			active[key.LocalTokenID] = key.ExpiresAt
		}
	}
	return anchor, active, true, nil
}
