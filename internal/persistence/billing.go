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
		`CREATE TABLE IF NOT EXISTS billing_options(account_id INTEGER PRIMARY KEY REFERENCES accounts(id),page_size INTEGER NOT NULL DEFAULT 200)`,
		`CREATE TABLE IF NOT EXISTS billing_tasks(account_id INTEGER NOT NULL,model TEXT NOT NULL,day TEXT NOT NULL,page INTEGER NOT NULL DEFAULT 1,page_size INTEGER NOT NULL DEFAULT 200,total INTEGER NOT NULL DEFAULT -1,highest_id INTEGER NOT NULL DEFAULT 0,scan_count INTEGER NOT NULL DEFAULT 0,next_at INTEGER NOT NULL,last_at INTEGER NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',PRIMARY KEY(account_id,model,day))`,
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

// SeedBillingPending never invokes the provider and is safe after restart.
// Completed attempts are queued in batches; no replayed generation is involved.
func (s *Store) SeedBillingPending(ctx context.Context, now time.Time) error {
	if _, err := s.DB.ExecContext(ctx, `UPDATE billing_pending SET status='expired',billing=json_set(billing,'$.status','expired','$.reconcileError','reconciliation_window_expired') WHERE status='pending' AND queued_at<?`, now.Add(-7*24*time.Hour).Unix()); err != nil {
		return err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT a.data,s.id,t.account_id,s.base_url FROM proxy_attempts a
 JOIN account_tokens t ON t.id=a.token_id JOIN accounts ac ON ac.id=t.account_id JOIN sites s ON s.id=ac.site_id JOIN proxy_requests r ON r.id=a.request_id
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
			b.ReconcileError = "upstream_client_request_id_missing"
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
		raw, _ := json.Marshal(b)
		day := started.UTC().Format("2006-01-02")
		if _, err = tx.ExecContext(ctx, `INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, v.a.RequestID, v.a.Sequence, v.account, v.site, v.origin, billingID, v.a.UpstreamModel, day, now.Unix(), status, string(raw)); err != nil {
			return err
		}
		if status == "pending" {
			if _, err = tx.ExecContext(ctx, `INSERT INTO billing_tasks(account_id,model,day,next_at,page_size) VALUES(?,?,?,?,COALESCE((SELECT page_size FROM billing_options WHERE account_id=?),200)) ON CONFLICT DO NOTHING`, v.account, v.a.UpstreamModel, day, now.Add(90*time.Second).Unix(), v.account); err != nil {
				return err
			}
		}
		if status == "pending" {
			end, e := time.Parse(time.RFC3339Nano, v.a.FinishedAt)
			if e == nil && end.UTC().Format("2006-01-02") != day {
				if _, err = tx.ExecContext(ctx, `INSERT INTO billing_tasks(account_id,model,day,next_at,page_size) VALUES(?,?,?,?,COALESCE((SELECT page_size FROM billing_options WHERE account_id=?),200)) ON CONFLICT DO NOTHING`, v.account, v.a.UpstreamModel, end.UTC().Format("2006-01-02"), now.Add(90*time.Second).Unix(), v.account); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}

type BillingTask struct {
	AccountID, SiteID           int64
	Origin, BaseURL, Model, Day string
	Page, PageSize, Total       int
	HighestID                   int64
	ScanCount                   int
	NextAt                      int64
}

func (s *Store) DueBillingTasks(ctx context.Context, now time.Time) ([]BillingTask, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT t.account_id,p.site_id,p.origin,s.base_url,t.model,t.day,t.page,t.page_size,t.total,t.highest_id,t.scan_count,t.next_at
 FROM billing_tasks t JOIN billing_pending p ON p.account_id=t.account_id AND p.model=t.model AND (p.day=t.day OR p.day=date(t.day,'-1 day'))
 JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id
 WHERE p.status='pending' AND t.next_at<=? AND s.enabled=1 AND a.enabled=1 GROUP BY t.account_id,t.model,t.day ORDER BY t.next_at LIMIT 30`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []BillingTask{}
	for rows.Next() {
		var v BillingTask
		if err = rows.Scan(&v.AccountID, &v.SiteID, &v.Origin, &v.BaseURL, &v.Model, &v.Day, &v.Page, &v.PageSize, &v.Total, &v.HighestID, &v.ScanCount, &v.NextAt); err != nil {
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
	for i, scope := range scopes {
		gap := time.Minute
		if i == 1 {
			gap = 5 * time.Minute
		}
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
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	highest := t.HighestID
	for _, r := range records {
		if r.ID > highest {
			highest = r.ID
		}
		raw, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO billing_ledger(account_id,external_id,request_id,model,record) VALUES(?,?,?,?,?) ON CONFLICT(account_id,external_id) DO UPDATE SET record=excluded.record`, t.AccountID, r.ID, r.RequestID, r.Model, string(raw)); err != nil {
			return err
		}
		// A same-ID collision is ambiguous. Never guess by time or model similarity.
		rows, err := tx.QueryContext(ctx, "SELECT request_id,sequence FROM billing_pending WHERE account_id=? AND upstream_id=? AND model=? AND status='pending'", t.AccountID, r.RequestID, r.Model)
		if err != nil {
			return err
		}
		type match struct {
			id  string
			seq int
		}
		matches := []match{}
		for rows.Next() {
			var m match
			if err = rows.Scan(&m.id, &m.seq); err != nil {
				rows.Close()
				return err
			}
			matches = append(matches, m)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(matches) != 1 {
			continue
		}
		m := matches[0]
		b := domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", RequestID: r.RequestID, MatchedAt: now.UTC().Format(time.RFC3339Nano), Input: r.Input, Output: r.Output, CacheRead: r.CacheRead, CacheCreation: r.CacheCreation, ActualCostUSD: r.ActualCostUSD, ListedCostUSD: r.ListedCostUSD, QuotaUnits: r.QuotaUnits, CostSource: "actual_cost"}
		if b.ActualCostUSD == nil && r.QuotaUnits != nil {
			value := new(big.Rat).SetFrac(big.NewInt(*r.QuotaUnits), big.NewInt(500000)).FloatString(12)
			b.ActualCostUSD = &value
			b.CostSource = "quota_derived"
		}
		result, err := tx.ExecContext(ctx, "INSERT INTO billing_matches(account_id,external_id,request_id,sequence) VALUES(?,?,?,?) ON CONFLICT DO NOTHING", t.AccountID, r.ID, m.id, m.seq)
		if err != nil {
			return err
		}
		n, _ := result.RowsAffected()
		if n != 1 {
			continue
		}
		data, _ := json.Marshal(b)
		if _, err = tx.ExecContext(ctx, "UPDATE billing_pending SET status='matched',billing=? WHERE request_id=? AND sequence=?", string(data), m.id, m.seq); err != nil {
			return err
		}
	}
	nextPage := t.Page + 1
	next := now.Add(time.Minute).Unix()
	scans := t.ScanCount
	nextTotal := total
	complete := t.Page*t.PageSize >= total
	if complete {
		nextPage = 1
		scans++
		next = now.Add(10 * time.Minute).Unix()
		highest = 0
		nextTotal = -1
	}
	if t.Page > 1 && (total < t.Total || len(records) == 0 || highest <= t.HighestID) {
		nextPage = 1
		highest = 0
		nextTotal = -1
		next = now.Add(15 * time.Minute).Unix()
	}
	checkpoint, err := tx.ExecContext(ctx, `UPDATE billing_tasks SET page=?,total=?,highest_id=?,scan_count=?,next_at=?,last_at=?,last_error='' WHERE account_id=? AND model=? AND day=? AND page=? AND page_size=?`, nextPage, nextTotal, highest, scans, next, now.Unix(), t.AccountID, t.Model, t.Day, t.Page, t.PageSize)
	if err != nil {
		return err
	}
	if n, _ := checkpoint.RowsAffected(); n != 1 {
		return fmt.Errorf("billing checkpoint changed while fetching")
	}
	_, err = tx.ExecContext(ctx, "UPDATE billing_gates SET failures=0,last_error='' WHERE scope IN (?,?)", "origin:"+t.Origin, fmt.Sprintf("account:%d", t.AccountID))
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) AttachBilling(ctx context.Context, d *domain.RequestDetail) error {
	d.Request.Billing = domain.UpstreamBilling{Status: "not_applicable"}
	sum := new(big.Rat)
	all := len(d.Attempts) > 0
	matched := false
	for i := range d.Attempts {
		a := &d.Attempts[i]
		b, err := s.AttemptBilling(ctx, a.RequestID, a.Sequence)
		if err != nil {
			return err
		}
		a.Billing = b
		if b.Status == "matched" {
			matched = true
		}
		if b.Status != "matched" && b.Status != "not_applicable" || b.ActualCostUSD == nil {
			all = false
		} else {
			amount, ok := new(big.Rat).SetString(*b.ActualCostUSD)
			if !ok {
				return fmt.Errorf("invalid ledger decimal")
			}
			sum.Add(sum, amount)
		}
	}
	if matched || len(d.Attempts) > 0 {
		d.Request.Billing = domain.UpstreamBilling{Status: "pending", Source: "sub2api_usage_log"}
		if all {
			v := sum.FloatString(18)
			d.Request.Billing.Status = "matched"
			d.Request.Billing.ActualCostUSD = &v
			d.Request.Billing.CostSource = "actual_cost"
		} else {
			for _, a := range d.Attempts {
				if a.Billing.Status == "paused" || a.Billing.Status == "unmatchable" || a.Billing.Status == "expired" || a.Billing.Status == "not_applicable" {
					d.Request.Billing.Status = a.Billing.Status
					d.Request.Billing.ReconcileError = a.Billing.ReconcileError
					break
				}
			}
		}
	}
	return nil
}
func (s *Store) AttemptBilling(ctx context.Context, id string, seq int) (domain.UpstreamBilling, error) {
	var raw, status, origin, model, day string
	var account int64
	err := s.DB.QueryRowContext(ctx, "SELECT billing,status,origin,account_id,model,day FROM billing_pending WHERE request_id=? AND sequence=?", id, seq).Scan(&raw, &status, &origin, &account, &model, &day)
	if errors.Is(err, sql.ErrNoRows) {
		var platform string
		e := s.DB.QueryRowContext(ctx, `SELECT s.platform FROM proxy_attempts p JOIN account_tokens t ON t.id=p.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE p.request_id=? AND p.sequence=?`, id, seq).Scan(&platform)
		if e == nil && platform != "sub2api" {
			return domain.UpstreamBilling{Status: "not_applicable", ReconcileError: "platform_ledger_not_supported"}, nil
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
			} else if code != "" && b.ReconcileError == "" {
				b.ReconcileError = code
			}
		}
		if next > 0 {
			b.NextAttemptAt = time.Unix(next, 0).UTC().Format(time.RFC3339)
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
	if _, err = tx.ExecContext(ctx, "UPDATE billing_gates SET paused=0 WHERE scope IN (?,?)", fmt.Sprintf("account:%d", id), "origin:"+u.Scheme+"://"+u.Host); err != nil {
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
		cutoff := time.Now().Add(-time.Hour).Unix()
		if err = s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM billing_reads WHERE account_id=? AND at>?", v.AccountID, cutoff).Scan(&v.AccountReads); err != nil {
			return nil, err
		}
		if err = s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM billing_reads WHERE origin=? AND at>?", origins[i], cutoff).Scan(&v.OriginReads); err != nil {
			return nil, err
		}
		v.PageSize = 200
		var size int
		if err = s.DB.QueryRowContext(ctx, "SELECT page_size FROM billing_options WHERE account_id=?", v.AccountID).Scan(&size); err == nil {
			v.PageSize = size
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var last int64
		_ = s.DB.QueryRowContext(ctx, "SELECT COALESCE(MAX(last_at),0) FROM billing_tasks WHERE account_id=?", v.AccountID).Scan(&last)
		if last > 0 {
			v.LastPageAt = time.Unix(last, 0).UTC().Format(time.RFC3339)
		}
		next, cooldown := int64(0), int64(0)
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
				v.Paused = 1
			}
			if code != "" {
				v.LastError = code
			}
		}
		if next > 0 {
			v.NextAllowedAt = time.Unix(next, 0).UTC().Format(time.RFC3339)
		}
		if cooldown > 0 {
			v.CooldownUntil = time.Unix(cooldown, 0).UTC().Format(time.RFC3339)
		}
	}
	return items, nil
}

func (s *Store) SetAccountManagementCredential(ctx context.Context, id int64, plain string) error {
	var name string
	if err := s.DB.QueryRowContext(ctx, "SELECT name FROM accounts WHERE id=?", id).Scan(&name); err != nil {
		return err
	}
	return s.UpdateAccountDetails(ctx, id, name, &plain)
}

func (s *Store) SetBillingPageSize(ctx context.Context, id int64, size int) error {
	if size != 200 && size != 500 && size != 1000 {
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
	// Reset scan position when offset geometry changes; ID dedup makes it safe.
	if _, err = tx.ExecContext(ctx, "UPDATE billing_tasks SET page=1,page_size=?,total=-1,highest_id=0 WHERE account_id=?", size, id); err != nil {
		return err
	}
	return tx.Commit()
}
