package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
)

func (s *Store) migrateBillingReconciliation() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS billing_pending(request_id TEXT NOT NULL,sequence INTEGER NOT NULL,account_id INTEGER NOT NULL,site_id INTEGER NOT NULL,origin TEXT NOT NULL,upstream_id TEXT NOT NULL,model TEXT NOT NULL,day TEXT NOT NULL,queued_at INTEGER NOT NULL,status TEXT NOT NULL DEFAULT 'pending',billing TEXT NOT NULL DEFAULT '{}',PRIMARY KEY(request_id,sequence),FOREIGN KEY(request_id,sequence) REFERENCES proxy_attempts(request_id,sequence))`,
		`CREATE INDEX IF NOT EXISTS billing_pending_scope_idx ON billing_pending(account_id,model,day,status)`,
		// Expiring the queue filters on status+queued_at, which the account- and
		// day-leading indexes cannot serve: without a status prefix the sweep scans
		// every reconciled row before it can retire the stale ones.
		`CREATE INDEX IF NOT EXISTS billing_pending_status_idx ON billing_pending(status,queued_at)`,
		`CREATE TABLE IF NOT EXISTS billing_options(account_id INTEGER PRIMARY KEY REFERENCES accounts(id),page_size INTEGER NOT NULL DEFAULT 20)`,
		`CREATE TABLE IF NOT EXISTS billing_tasks(account_id INTEGER NOT NULL,model TEXT NOT NULL,day TEXT NOT NULL,page INTEGER NOT NULL DEFAULT 1,page_size INTEGER NOT NULL DEFAULT 20,total INTEGER NOT NULL DEFAULT -1,highest_id INTEGER NOT NULL DEFAULT 0,scan_count INTEGER NOT NULL DEFAULT 0,next_at INTEGER NOT NULL,last_at INTEGER NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',PRIMARY KEY(account_id,model,day))`,
		`CREATE TABLE IF NOT EXISTS billing_gates(scope TEXT PRIMARY KEY,next_at INTEGER NOT NULL DEFAULT 0,cooldown INTEGER NOT NULL DEFAULT 0,paused INTEGER NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',failures INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS billing_reads(id INTEGER PRIMARY KEY,origin TEXT NOT NULL,account_id INTEGER NOT NULL,at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS billing_reads_time_idx ON billing_reads(at)`,
		`CREATE TABLE IF NOT EXISTS billing_ledger(account_id INTEGER NOT NULL,external_id INTEGER NOT NULL,request_id TEXT NOT NULL,model TEXT NOT NULL,record TEXT NOT NULL,PRIMARY KEY(account_id,external_id))`,
		`CREATE TABLE IF NOT EXISTS billing_matches(account_id INTEGER NOT NULL,external_id INTEGER NOT NULL,request_id TEXT NOT NULL,sequence INTEGER NOT NULL,PRIMARY KEY(account_id,external_id),UNIQUE(request_id,sequence))`,
	} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// billingMissingCode names why an attempt has no correlation ID. An attempt that
// never received a response (timeout, reset, caller gone) has no headers to
// capture at all; an attempt that was answered but carried no usable
// X-Client-Request-ID is a provider-side omission. Reporting both as "missing
// X-Client-Request-ID" sent operators looking for an upstream header problem
// that did not exist, so the two causes keep separate codes.
func billingMissingCode(a domain.ProxyAttempt) string {
	if a.HTTPStatus == 0 {
		return "upstream_response_missing"
	}
	return "upstream_client_request_id_missing"
}

// SeedBillingPending never invokes the provider and is safe after restart.
// Completed attempts are queued in batches; no replayed generation is involved.
func (s *Store) SeedBillingPending(ctx context.Context, now time.Time) error {
	trace := diagnostics.NewBatch(ctx, "billing.request_queued")
	if _, err := s.DB.ExecContext(ctx, `UPDATE billing_pending SET status='expired',billing=json_set(billing,'$.status','expired','$.reconcileError','reconciliation_window_expired') WHERE status='pending' AND queued_at<?`, now.Add(-7*24*time.Hour).Unix()); err != nil {
		return err
	}
	// The attempt snapshot carries site/account ids, so a key deleted inside the
	// reconciliation window still gets its bill queued instead of being dropped
	// together with its account_tokens row.
	rows, err := s.DB.QueryContext(ctx, `SELECT a.data,
	 s.id,
	 COALESCE(t.account_id, CAST(json_extract(a.data,'$.accountId') AS INTEGER), 0),
	 s.base_url FROM proxy_attempts a
	 LEFT JOIN account_tokens t ON t.id=a.token_id
	 LEFT JOIN accounts ac ON ac.id=t.account_id
	 JOIN sites s ON s.id=COALESCE(ac.site_id, CAST(json_extract(a.data,'$.siteId') AS INTEGER))
	 JOIN proxy_requests r ON r.id=a.request_id
	 LEFT JOIN billing_pending p ON p.request_id=a.request_id AND p.sequence=a.sequence
	 WHERE s.platform='sub2api' AND r.status<>'running' AND a.status<>'running' AND p.request_id IS NULL ORDER BY a.rowid LIMIT 500`)
	if err != nil {
		return err
	}
	type item struct {
		a             domain.ProxyAttempt
		site, account int64
		origin        string
	}
	items := []item{}
	for rows.Next() {
		var raw, base string
		var v item
		if err = rows.Scan(&raw, &v.site, &v.account, &base); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal([]byte(raw), &v.a); err != nil {
			rows.Close()
			return err
		}
		u, e := url.Parse(base)
		if e != nil {
			continue
		}
		v.origin = u.Scheme + "://" + u.Host
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, v := range items {
		started, e := time.Parse(time.RFC3339Nano, v.a.StartedAt)
		if e != nil {
			started = now
		}
		status := "pending"
		billingID := domain.Sub2APIBillingRequestID(v.a.UpstreamClientRequestID)
		b := domain.UpstreamBilling{Status: "pending", Source: "sub2api_usage_log", RequestID: billingID}
		if billingID == "" {
			status = "unmatchable"
			b.Status = status
			b.ReconcileError = billingMissingCode(v.a)
		} else if now.Sub(started) > 7*24*time.Hour {
			status = "expired"
			b.Status = status
			b.ReconcileError = "reconciliation_window_expired"
		}
		if v.a.CostSource == "explicit_rejection" {
			status = "not_applicable"
			zero := "0.000000000000"
			b = domain.UpstreamBilling{Status: status, ActualCostUSD: &zero, CostSource: "explicit_rejection"}
		}
		var epoch int64
		accountGone := false
		if e := tx.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, v.account).Scan(&epoch); e != nil {
			if !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			// The account was deleted inside the reconciliation window. This row
			// must reach a terminal state now: an attempt that is selected and then
			// skipped is selected again on every tick, and once enough of them exist
			// they fill the ORDER BY a.rowid LIMIT 500 window and starve every live
			// account of reconciliation for good.
			accountGone = true
		}
		if accountGone && status == "pending" {
			status = "detached"
			b.Status = status
			b.ReconcileError = "account_deleted"
		}
		if !accountGone && epoch != v.a.ManagementEpoch && status == "pending" {
			status = "detached"
			b.Status = status
			b.ReconcileError = "management_identity_changed"
		}
		raw, _ := json.Marshal(b)
		// The ledger day is the business-zone day, the same boundary the provider
		// usage query asks for and the report groups by.
		day := bizclock.DayKey(started)
		if _, err = tx.ExecContext(ctx, `INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing,account_epoch) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, v.a.RequestID, v.a.Sequence, v.account, v.site, v.origin, billingID, v.a.UpstreamModel, day, now.Unix(), status, string(raw), v.a.ManagementEpoch); err != nil {
			return err
		}
		if status == "pending" {
			if _, err = tx.ExecContext(ctx, `INSERT INTO billing_tasks(account_id,model,day,next_at,page_size,active_until) VALUES(?,?,?,?,COALESCE((SELECT page_size FROM billing_options WHERE account_id=?),20),?) ON CONFLICT(account_id,model,day) DO UPDATE SET active_until=MAX(billing_tasks.active_until,excluded.active_until)`, v.account, v.a.UpstreamModel, day, now.Add(90*time.Second).Unix(), v.account, now.Add(billingCacheTTL).Unix()); err != nil {
				return err
			}
		}
		if status == "pending" {
			end, e := time.Parse(time.RFC3339Nano, v.a.FinishedAt)
			if e == nil && bizclock.DayKey(end) != day {
				if _, err = tx.ExecContext(ctx, `INSERT INTO billing_tasks(account_id,model,day,next_at,page_size,active_until) VALUES(?,?,?,?,COALESCE((SELECT page_size FROM billing_options WHERE account_id=?),20),?) ON CONFLICT(account_id,model,day) DO UPDATE SET active_until=MAX(billing_tasks.active_until,excluded.active_until)`, v.account, v.a.UpstreamModel, bizclock.DayKey(end), now.Add(90*time.Second).Unix(), v.account, now.Add(billingCacheTTL).Unix()); err != nil {
					return err
				}
			}
		}
		trace.Add("request_id", v.a.RequestID, "attempt", v.a.Sequence, "account_id", v.account, "site_id", v.site, "status", status, "reason", b.ReconcileError, "billing_ref", diagnostics.Ref(billingID))
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	trace.Flush()
	return nil
}

type BillingTask struct {
	AccountEpoch                       int64
	CheckpointTime, CheckpointID       int64
	HeadTime, HeadID, TailTime, TailID int64
	CursorVersion                      int64
	Approximate                        bool
	Lookback                           bool
	Recent                             bool
	AccountID, SiteID                  int64
	Origin, BaseURL, Model, Day        string
	Page, PageSize, Total              int
	HighestID                          int64
	ScanCount                          int
	NextAt                             int64
}

func (s *Store) DueBillingTasks(ctx context.Context, now time.Time) ([]BillingTask, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT t.account_id,p.site_id,p.origin,s.base_url,t.model,t.day,t.page,t.page_size,t.total,t.highest_id,t.scan_count,t.next_at,t.recent,
 t.checkpoint_time,t.checkpoint_id,t.head_time,t.head_id,t.tail_time,t.tail_id,t.cursor_version,t.approximate,t.lookback,a.management_epoch
 FROM billing_tasks t JOIN billing_pending p ON p.account_id=t.account_id AND p.model=t.model AND (p.day=t.day OR p.day=date(t.day,'-1 day'))
 JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id
 WHERE (p.status='pending' OR t.active_until>? OR t.head_id>0) AND t.next_at<=? AND s.enabled=1 AND a.enabled=1 GROUP BY t.account_id,t.model,t.day
 ORDER BY CASE WHEN t.page>1 OR t.head_id>0 THEN 0 ELSE 1 END,t.next_at,t.account_id,t.model,t.day LIMIT 30`, now.Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []BillingTask{}
	for rows.Next() {
		var v BillingTask
		if err = rows.Scan(&v.AccountID, &v.SiteID, &v.Origin, &v.BaseURL, &v.Model, &v.Day, &v.Page, &v.PageSize, &v.Total, &v.HighestID, &v.ScanCount, &v.NextAt, &v.Recent,
			&v.CheckpointTime, &v.CheckpointID, &v.HeadTime, &v.HeadID, &v.TailTime, &v.TailID, &v.CursorVersion, &v.Approximate, &v.Lookback, &v.AccountEpoch); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

// ReserveBillingRead consumes both persistent budgets BEFORE any network I/O.
// All same-origin accounts share the origin gate; a failed read still counts.
func (s *Store) ReserveBillingRead(ctx context.Context, t BillingTask, now time.Time, jitter time.Duration) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err = checkBillingEpoch(ctx, tx, t); err != nil {
		if errors.Is(err, ErrManagementChanged) || errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	scopes := []string{"origin:" + t.Origin, fmt.Sprintf("account:%d", t.AccountID)}
	for _, scope := range scopes {
		if _, err = tx.ExecContext(ctx, "INSERT INTO billing_gates(scope) VALUES(?) ON CONFLICT DO NOTHING", scope); err != nil {
			return false, err
		}
		var next, cooldown int64
		var paused int
		if err = tx.QueryRowContext(ctx, "SELECT next_at,cooldown,paused FROM billing_gates WHERE scope=?", scope).Scan(&next, &cooldown, &paused); err != nil {
			return false, err
		}
		if paused != 0 || next > now.Unix() || cooldown > now.Unix() {
			return false, nil
		}
	}
	var account, origin int
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM billing_reads WHERE account_id=? AND at>?", t.AccountID, now.Add(-time.Hour).Unix()).Scan(&account); err != nil {
		return false, err
	}
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM billing_reads WHERE origin=? AND at>?", t.Origin, now.Add(-time.Hour).Unix()).Scan(&origin); err != nil {
		return false, err
	}
	if account >= 12 || origin >= 30 {
		if account >= 12 {
			var first int64
			if err = tx.QueryRowContext(ctx, "SELECT MIN(at) FROM billing_reads WHERE account_id=? AND at>?", t.AccountID, now.Add(-time.Hour).Unix()).Scan(&first); err != nil {
				return false, err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE billing_gates SET next_at=MAX(next_at,?) WHERE scope=?", first+3600, scopes[1]); err != nil {
				return false, err
			}
		}
		if origin >= 30 {
			var first int64
			if err = tx.QueryRowContext(ctx, "SELECT MIN(at) FROM billing_reads WHERE origin=? AND at>?", t.Origin, now.Add(-time.Hour).Unix()).Scan(&first); err != nil {
				return false, err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE billing_gates SET next_at=MAX(next_at,?) WHERE scope=?", first+3600, scopes[0]); err != nil {
				return false, err
			}
		}
		return false, tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO billing_reads(origin,account_id,at) VALUES(?,?,?)", t.Origin, t.AccountID, now.Unix()); err != nil {
		return false, err
	}
	// Five minutes separates completed sweeps, not pages. Both persistent
	// gates space continuation reads by at least a minute plus jitter; hourly
	// budgets and defense cooldowns still apply to every individual page.
	for _, scope := range scopes {
		gap := time.Minute
		if _, err = tx.ExecContext(ctx, "UPDATE billing_gates SET next_at=? WHERE scope=?", now.Add(gap+jitter).Unix(), scope); err != nil {
			return false, err
		}
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM billing_reads WHERE at<?", now.Add(-48*time.Hour).Unix())
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) BillingReadFailed(ctx context.Context, t BillingTask, now time.Time, code string, retry time.Duration, pause bool) error {
	// Authentication failures are account-scoped; provider defenses/rate limits
	// stop every account on the origin. Credentials are never rotated to evade.
	scope := "origin:" + t.Origin
	if code == "management_credential_required" || code == "upstream_unauthorized" {
		scope = fmt.Sprintf("account:%d", t.AccountID)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkBillingEpoch(ctx, tx, t); err != nil {
		if errors.Is(err, ErrManagementChanged) || errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	var failures int
	_ = tx.QueryRowContext(ctx, "SELECT failures FROM billing_gates WHERE scope=?", scope).Scan(&failures)
	if retry < time.Minute {
		retry = time.Minute
	}
	if code == "upstream_unavailable" {
		retry = time.Duration(1<<min(failures, 5)) * 5 * time.Minute
	}
	cooldown := now.Add(retry).Unix()
	p := 0
	if pause {
		p = 1
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO billing_gates(scope,cooldown,paused,last_error,failures) VALUES(?,?,?,?,1) ON CONFLICT(scope) DO UPDATE SET cooldown=excluded.cooldown,paused=excluded.paused,last_error=excluded.last_error,failures=billing_gates.failures+1`, scope, cooldown, p, code); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE billing_tasks SET next_at=?,last_at=?,last_error=? WHERE account_id=? AND model=? AND day=?", cooldown, now.Unix(), code, t.AccountID, t.Model, t.Day); err != nil {
		return err
	}
	return tx.Commit()
}

// ApplyBillingPage is atomic: store provider rows, exact-ID associations and the
// next checkpoint together. No local budget/currency is altered by USD bills.
func (s *Store) ApplyBillingPage(ctx context.Context, t BillingTask, records []domain.Sub2APIUsageRecord, total int, now time.Time) error {
	return s.applyIncrementalBillingPage(ctx, t, records, total, now)
}

func (s *Store) AttachBilling(ctx context.Context, d *domain.RequestDetail) error {
	d.Request.Billing = domain.UpstreamBilling{Status: "not_applicable"}
	if len(d.Attempts) == 0 {
		return nil
	}
	sum := new(big.Rat)
	listedSum := new(big.Rat)
	listedComplete := true
	costSums := [4]*big.Rat{}
	costComplete := [4]bool{true, true, true, true}
	rate, rateUniform, rateSeen := "", true, false
	allMatched, anyMatched, allNotApplicable, allExplicitRejection := true, false, true, true
	quotaDerived, amountMissing, rateDerived := false, false, false
	worst := domain.UpstreamBilling{}
	worstRank := -1
	rank := func(status string) int {
		switch status {
		case "paused":
			return 5
		case "detached":
			return 4
		case "unmatchable":
			return 3
		case "expired":
			return 2
		case "pending":
			return 1
		case "not_queued":
			// Not queued yet is weaker than pending: an attempt that has not
			// reached the provider ledger must never hide a real unsettled bill.
			return 0
		case "not_applicable":
			return 0
		}
		return 2
	}
	for i := range d.Attempts {
		a := &d.Attempts[i]
		b, err := s.AttemptBilling(ctx, a.RequestID, a.Sequence)
		if err != nil {
			return err
		}
		a.Billing = b
		switch b.Status {
		case "matched":
			anyMatched = true
			allNotApplicable = false
			if b.ActualCostUSD == nil {
				// The ledger matched the attempt but recorded no amount. That is a
				// terminal state, not a reason to stay pending forever.
				allMatched = false
				amountMissing = true
			} else {
				amount, ok := new(big.Rat).SetString(*b.ActualCostUSD)
				if !ok {
					return fmt.Errorf("invalid ledger decimal")
				}
				sum.Add(sum, amount)
			}
			// The request total is only claimed when every attempt published the
			// same side of the identity: a partial split must not be reported as a
			// complete breakdown.
			if b.ListedCostUSD == nil {
				listedComplete = false
			} else if amount, ok := new(big.Rat).SetString(*b.ListedCostUSD); ok {
				listedSum.Add(listedSum, amount)
			} else {
				return fmt.Errorf("invalid ledger decimal")
			}
			for i, part := range []*string{b.InputCostUSD, b.OutputCostUSD, b.CacheReadCostUSD, b.CacheCreationCostUSD} {
				if part == nil {
					costComplete[i] = false
					continue
				}
				amount, ok := new(big.Rat).SetString(*part)
				if !ok {
					return fmt.Errorf("invalid ledger decimal")
				}
				if costSums[i] == nil {
					costSums[i] = new(big.Rat)
				}
				costSums[i].Add(costSums[i], amount)
			}
			// Attempts can land on different upstream groups, so a shared rate is
			// only meaningful when every matched attempt reported the same one.
			if b.RateMultiplier == nil {
				rateUniform = false
			} else if !rateSeen {
				rate, rateSeen = *b.RateMultiplier, true
			} else if rate != *b.RateMultiplier {
				rateUniform = false
			}
			if b.CostSource == "quota_derived" {
				quotaDerived = true
			}
			if b.CostSource == "rate_derived" {
				rateDerived = true
			}
		case "not_applicable":
			// An explicit rejection costs nothing; it neither blocks matching nor
			// turns the request into "matched". A platform without a usage ledger
			// is not a rejection: its cost is unknown, so the request total cannot
			// be certified as a complete provider amount. Clearing allMatched here
			// is what keeps a mixed matched+unsupported request from reporting the
			// known attempts' sum as the whole charge.
			if b.CostSource != "explicit_rejection" {
				allMatched = false
				allExplicitRejection = false
				amountMissing = true
			}
		default:
			allMatched = false
			allNotApplicable = false
			if r := rank(b.Status); r > worstRank {
				worstRank, worst = r, b
			}
		}
	}
	switch {
	case anyMatched && allMatched:
		v := sum.FloatString(18)
		billing := domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ActualCostUSD: &v, CostSource: "actual_cost"}
		if listedComplete {
			billing.ListedCostUSD = ratText(listedSum)
		}
		parts := []**string{&billing.InputCostUSD, &billing.OutputCostUSD, &billing.CacheReadCostUSD, &billing.CacheCreationCostUSD}
		for i := range parts {
			if costComplete[i] {
				*parts[i] = ratText(costSums[i])
			}
		}
		if rateSeen && rateUniform {
			r := rate
			billing.RateMultiplier = &r
		}
		// Deriving here keeps the request-level row honest about which identity it
		// could verify, exactly like the per-attempt row it was summed from.
		domain.DeriveBillingCost(&billing)
		if quotaDerived {
			// Any derived amount makes the aggregate derived; calling a mixed
			// total an upstream actual charge would overstate its precision.
			billing.CostSource = "quota_derived"
		} else if rateDerived {
			// The provider did not send an actual charge for at least one attempt:
			// the total is its own arithmetic on the published split, not a figure
			// the ledger printed.
			billing.CostSource = "rate_derived"
		}
		d.Request.Billing = billing
	case worstRank >= 0:
		// Report the most severe outstanding state instead of the first attempt's
		// benign one, so a pending/paused attempt is never hidden.
		d.Request.Billing = domain.UpstreamBilling{Status: worst.Status, Source: "sub2api_usage_log", ReconcileError: worst.ReconcileError}
	case anyMatched && amountMissing:
		// Matched, but at least one amount is absent. No total is claimed so the
		// consumption page counts the request as unknown instead of pending. A
		// derived amount among the matched attempts still marks the source: the
		// page must not hide quota_derived just because the total is incomplete.
		d.Request.Billing = domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", ReconcileError: "amount_missing"}
		if quotaDerived {
			d.Request.Billing.CostSource = "quota_derived"
		} else if rateDerived {
			d.Request.Billing.CostSource = "rate_derived"
		}
	case allNotApplicable && allExplicitRejection:
		// Every attempt was an explicit zero-cost rejection from a real ledger row.
		d.Request.Billing = domain.UpstreamBilling{Status: "not_applicable", Source: "sub2api_usage_log", CostSource: "explicit_rejection"}
	case allNotApplicable:
		// No ledger exists for this platform, so no source and no cost source are
		// claimed; a successful non-sub2api request is not a rejection.
		d.Request.Billing = domain.UpstreamBilling{Status: "not_applicable", ReconcileError: "platform_ledger_not_supported"}
	default:
		d.Request.Billing = domain.UpstreamBilling{Status: "pending", Source: "sub2api_usage_log"}
	}
	return nil
}
func (s *Store) AttemptBilling(ctx context.Context, id string, seq int) (domain.UpstreamBilling, error) {
	var raw, status, origin, model, day string
	var account int64
	err := s.DB.QueryRowContext(ctx, "SELECT billing,status,origin,account_id,model,day FROM billing_pending WHERE request_id=? AND sequence=?", id, seq).Scan(&raw, &status, &origin, &account, &model, &day)
	if errors.Is(err, sql.ErrNoRows) {
		// The attempt never got a reconciliation row. Report the terminal reason
		// rather than "not_queued": an attempt whose account was deleted while its
		// site survived used to look merely unfinished, so an operator saw a
		// permanently pending bill that would never be picked up.
		var platform string
		var attemptAccount int64
		e := s.DB.QueryRowContext(ctx, `SELECT COALESCE(s.platform,''),COALESCE(CAST(json_extract(p.data,'$.accountId') AS INTEGER),0) FROM proxy_attempts p
		 LEFT JOIN account_tokens t ON t.id=p.token_id
		 LEFT JOIN accounts a ON a.id=t.account_id
		 LEFT JOIN sites s ON s.id=COALESCE(a.site_id, CAST(json_extract(p.data,'$.siteId') AS INTEGER))
		 WHERE p.request_id=? AND p.sequence=?`, id, seq).Scan(&platform, &attemptAccount)
		if e == nil {
			if platform != "" && platform != "sub2api" {
				return domain.UpstreamBilling{Status: "not_applicable", ReconcileError: "platform_ledger_not_supported"}, nil
			}
			var count int
			if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM proxy_attempts WHERE request_id=? AND sequence=?`, id, seq).Scan(&count); err != nil {
				return domain.UpstreamBilling{}, err
			}
			if count == 1 && attemptAccount > 0 {
				var alive int
				if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id=?`, attemptAccount).Scan(&alive); err != nil {
					return domain.UpstreamBilling{}, err
				}
				if alive == 0 {
					return domain.UpstreamBilling{Status: "detached", ReconcileError: "account_deleted"}, nil
				}
			}
		}
		if errors.Is(e, sql.ErrNoRows) {
			var count int
			if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM proxy_attempts WHERE request_id=? AND sequence=?`, id, seq).Scan(&count); err != nil {
				return domain.UpstreamBilling{}, err
			}
			if count == 1 {
				return domain.UpstreamBilling{Status: "detached", ReconcileError: "account_deleted"}, nil
			}
		}
		return domain.UpstreamBilling{Status: "not_queued"}, nil
	}
	if err != nil {
		return domain.UpstreamBilling{}, err
	}
	var b domain.UpstreamBilling
	if err = json.Unmarshal([]byte(raw), &b); err != nil {
		return b, err
	}
	if status == "pending" {
		now := time.Now().Unix()
		var next int64
		_ = s.DB.QueryRowContext(ctx, "SELECT next_at FROM billing_tasks WHERE account_id=? AND model=? AND day=?", account, model, day).Scan(&next)
		for _, scope := range []string{"origin:" + origin, fmt.Sprintf("account:%d", account)} {
			var n, c int64
			var p int
			var code string
			err = s.DB.QueryRowContext(ctx, "SELECT next_at,cooldown,paused,last_error FROM billing_gates WHERE scope=?", scope).Scan(&n, &c, &p, &code)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return b, err
			}
			next = max(next, n, c)
			if p != 0 {
				b.Status = "paused"
				b.ReconcileError = code
			} else if code != "" && c > now && b.ReconcileError == "" {
				// Same rule as the billing list: only a cooldown that is still
				// running explains why this attempt is not being read. A stale
				// last_error next to a normal spacing gate is residue.
				b.ReconcileError = code
			}
		}
		if next > 0 {
			b.NextAttemptAt = bizclock.Stamp(time.Unix(next, 0))
		}
	}
	return b, nil
}

// ResumeBillingAuthentication only releases authentication pauses after safe token refresh.
// Origin-wide gates and permission/rate cooldowns remain untouched.
func (s *Store) ResumeBillingAuthentication(ctx context.Context, id int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE billing_gates SET paused=0,last_error='' WHERE scope=? AND last_error IN ('upstream_unauthorized','management_credential_required')`, fmt.Sprintf("account:%d", id))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE billing_tasks SET next_at=MAX(next_at,?),last_error=CASE WHEN last_error IN ('upstream_unauthorized','management_credential_required') THEN '' ELSE last_error END WHERE account_id=?`, time.Now().Unix(), id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ResumeBillingAccount(ctx context.Context, id int64) error {
	// Explicit operator resume only; retain hourly reads, spacing and cooldown.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var base string
	if err = tx.QueryRowContext(ctx, "SELECT s.base_url FROM accounts a JOIN sites s ON s.id=a.site_id WHERE a.id=?", id).Scan(&base); err != nil {
		return err
	}
	u, err := url.Parse(base)
	if err != nil {
		return err
	}
	// Clearing paused without clearing the reason made the old failure look like the
	// account's current pause cause. The WHERE clause keeps this scoped to the
	// account and its own origin, so a site-level pause elsewhere keeps its reason.
	if _, err = tx.ExecContext(ctx, "UPDATE billing_gates SET paused=0,last_error='' WHERE scope IN (?,?)", fmt.Sprintf("account:%d", id), "origin:"+u.Scheme+"://"+u.Host); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) BillingSyncAccounts(ctx context.Context) ([]domain.BillingSyncAccount, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.id,s.name,a.id,a.name,
 COALESCE(SUM(CASE WHEN p.status='pending' THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN p.status='matched' THEN 1 ELSE 0 END),0),s.base_url
 FROM accounts a JOIN sites s ON s.id=a.site_id LEFT JOIN billing_pending p ON p.account_id=a.id
 WHERE s.platform='sub2api' GROUP BY a.id ORDER BY s.id,a.id`)
	if err != nil {
		return nil, err
	}
	items := []domain.BillingSyncAccount{}
	origins := []string{}
	for rows.Next() {
		var v domain.BillingSyncAccount
		var base string
		if err = rows.Scan(&v.SiteID, &v.SiteName, &v.AccountID, &v.AccountName, &v.Pending, &v.Matched, &base); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, v)
		u, _ := url.Parse(base)
		origins = append(origins, u.Scheme+"://"+u.Host)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range items {
		v := &items[i]
		if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_ledger WHERE account_id=? AND expires_at>?`, v.AccountID, time.Now().Unix()).Scan(&v.CacheRecords); err != nil {
			return nil, err
		}
		var boundary int64
		if err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN page>1 OR head_id>0 THEN 1 ELSE 0 END),0),COALESCE(SUM(approximate),0),COALESCE(MAX(checkpoint_time),0) FROM billing_tasks WHERE account_id=?`, v.AccountID).Scan(&v.ScanningScopes, &v.ApproximateScopes, &boundary); err != nil {
			return nil, err
		}
		if boundary > 0 {
			v.CheckpointAt = bizclock.StampNano(time.Unix(0, boundary))
		}
		cutoff := time.Now().Add(-time.Hour).Unix()
		if err = s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM billing_reads WHERE account_id=? AND at>?", v.AccountID, cutoff).Scan(&v.AccountReads); err != nil {
			return nil, err
		}
		if err = s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM billing_reads WHERE origin=? AND at>?", origins[i], cutoff).Scan(&v.OriginReads); err != nil {
			return nil, err
		}
		v.PageSize = 20
		var size int
		if err = s.DB.QueryRowContext(ctx, "SELECT page_size FROM billing_options WHERE account_id=?", v.AccountID).Scan(&size); err == nil {
			v.PageSize = size
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var last int64
		_ = s.DB.QueryRowContext(ctx, "SELECT COALESCE(MAX(last_at),0) FROM billing_tasks WHERE account_id=?", v.AccountID).Scan(&last)
		if last > 0 {
			v.LastPageAt = bizclock.Stamp(time.Unix(last, 0))
		}
		next, cooldown := int64(0), int64(0)
		if err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(MIN(next_at),0) FROM billing_tasks t WHERE account_id=? AND (active_until>? OR head_id>0 OR EXISTS(SELECT 1 FROM billing_pending p WHERE p.account_id=t.account_id AND p.model=t.model AND p.day=t.day AND p.status='pending'))`, v.AccountID, time.Now().Unix()).Scan(&next); err != nil {
			return nil, err
		}
		now := time.Now().Unix()
		// A paused gate is the current cause and always wins. A gate that is not
		// paused only explains a stop while its cooldown is still running: errors
		// such as upstream_rate_limited and upstream_response_too_large only cool
		// down, so dropping every unpaused error here made them invisible, while a
		// finished cooldown's residue must not win over a paused reason either.
		pausedReason, cooldownReason := "", ""
		for _, scope := range []string{"origin:" + origins[i], fmt.Sprintf("account:%d", v.AccountID)} {
			var n, c int64
			var p int
			var code string
			e := s.DB.QueryRowContext(ctx, "SELECT next_at,cooldown,paused,last_error FROM billing_gates WHERE scope=?", scope).Scan(&n, &c, &p, &code)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return nil, e
			}
			next = max(next, n, c)
			cooldown = max(cooldown, c)
			if p > 0 {
				// The pause itself is the cause even when its reason was cleared:
				// skipping the row on an empty last_error reported the account as
				// running while every read was still refused.
				v.Paused = 1
				if code != "" {
					// The account scope is read last and is the more specific cause.
					pausedReason = code
				}
				continue
			}
			if code != "" && c > now {
				// next_at is the spacing of the last successful read, not a failure:
				// treating it as evidence surfaced a finished cooldown's old
				// last_error as the reason the account is stopped right now.
				cooldownReason = code
			}
		}
		if pausedReason != "" {
			v.LastError = pausedReason
		} else {
			v.LastError = cooldownReason
		}
		if next > 0 {
			v.NextAllowedAt = bizclock.Stamp(time.Unix(next, 0))
		}
		if cooldown > 0 {
			v.CooldownUntil = bizclock.Stamp(time.Unix(cooldown, 0))
		}
	}
	return items, nil
}

func (s *Store) SetBillingPageSize(ctx context.Context, id int64, size int) error {
	if size != 20 && size != 50 && size != 100 {
		return fmt.Errorf("unsupported page size")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO billing_options(account_id,page_size) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET page_size=excluded.page_size`, id, size); err != nil {
		return err
	}
	// Restart the in-flight sweep, retaining the committed time/ID boundary.
	if _, err = tx.ExecContext(ctx, "UPDATE billing_tasks SET page=1,page_size=?,total=-1,highest_id=0,recent=0,head_time=0,head_id=0,tail_time=0,tail_id=0,lookback=0,cursor_version=cursor_version+1 WHERE account_id=? AND page_size<>?", size, id, size); err != nil {
		return err
	}
	return tx.Commit()
}
