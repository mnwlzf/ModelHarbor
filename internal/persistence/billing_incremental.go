package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
)

const (
	billingCacheTTL          = 24 * time.Hour
	billingCacheAccountRows  = 2000
	billingCacheGlobalRows   = 10000
	billingCacheAccountBytes = 2 * 1024 * 1024
	billingCacheGlobalBytes  = 8 * 1024 * 1024
)

// Cache values deliberately exclude provider payloads, account objects, prompts
// and credentials. Identity and expiration are indexed columns, not JSON copies.
// The per class costs and the rate multiplier are kept because they are the only
// record of how the provider reached its total; a row cached by an older build
// simply lacks them and stays "incomplete" instead of being rewritten.
type cachedBillingValues struct {
	Input                *int64  `json:",omitempty"`
	Output               *int64  `json:",omitempty"`
	CacheRead            *int64  `json:",omitempty"`
	CacheCreation        *int64  `json:",omitempty"`
	InputCostUSD         *string `json:",omitempty"`
	OutputCostUSD        *string `json:",omitempty"`
	CacheReadCostUSD     *string `json:",omitempty"`
	CacheCreationCostUSD *string `json:",omitempty"`
	ActualCostUSD        *string `json:",omitempty"`
	ListedCostUSD        *string `json:",omitempty"`
	RateMultiplier       *string `json:",omitempty"`
	QuotaUnits           *int64  `json:",omitempty"`
	// Pricing context (see domain.UpstreamBilling): it explains a unit price and
	// never changes an amount, so a cached row without it stays usable.
	ImageInput  *int64 `json:",omitempty"`
	ImageOutput *int64 `json:",omitempty"`
	LongContext bool   `json:",omitempty"`
	ServiceTier string `json:",omitempty"`
	BillingMode string `json:",omitempty"`
}

func (s *Store) migrateIncrementalBilling() error {
	if err := s.requireColumns("billing_tasks", map[string]string{
		"checkpoint_time": "INTEGER NOT NULL DEFAULT 0", "checkpoint_id": "INTEGER NOT NULL DEFAULT 0",
		"head_time": "INTEGER NOT NULL DEFAULT 0", "head_id": "INTEGER NOT NULL DEFAULT 0",
		"tail_time": "INTEGER NOT NULL DEFAULT 0", "tail_id": "INTEGER NOT NULL DEFAULT 0",
		"cursor_version": "INTEGER NOT NULL DEFAULT 0", "active_until": "INTEGER NOT NULL DEFAULT 0",
		"approximate": "INTEGER NOT NULL DEFAULT 0",
		"lookback":    "INTEGER NOT NULL DEFAULT 0",
	}); err != nil {
		return err
	}
	if err := s.requireColumns("billing_ledger", map[string]string{
		"expires_at": "INTEGER NOT NULL DEFAULT 0", "occurred_at": "INTEGER NOT NULL DEFAULT 0", "conflicted": "INTEGER NOT NULL DEFAULT 0",
	}); err != nil {
		return err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`CREATE INDEX IF NOT EXISTS billing_ledger_identity_idx ON billing_ledger(account_id,request_id,model)`,
		`CREATE INDEX IF NOT EXISTS billing_pending_identity_idx ON billing_pending(account_id,upstream_id,model)`,
		`CREATE INDEX IF NOT EXISTS billing_ledger_expiry_idx ON billing_ledger(expires_at)`,
	} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	var applied int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='billing_time_checkpoint_v1'`).Scan(&applied); err != nil {
		return err
	}
	if applied == 0 {
		now := time.Now()
		// The old ID/ascending page geometry is incompatible. Keep all visit
		// budgets, cooldowns, financial results and error state unchanged.
		if _, err = tx.Exec(`UPDATE billing_tasks AS t SET page=1,total=-1,highest_id=0,recent=0,
 head_time=0,head_id=0,tail_time=0,tail_id=0,cursor_version=cursor_version+1,
 active_until=CASE WHEN EXISTS(SELECT 1 FROM billing_pending p WHERE p.account_id=t.account_id AND p.model=t.model AND p.day=t.day AND p.status='pending') THEN ? ELSE 0 END`, now.Add(billingCacheTTL).Unix()); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE billing_ledger SET occurred_at=0,
 expires_at=?,record=json_object('Input',json_extract(record,'$.Input'),'Output',json_extract(record,'$.Output'),
 'CacheRead',json_extract(record,'$.CacheRead'),'CacheCreation',json_extract(record,'$.CacheCreation'),
 'ActualCostUSD',json_extract(record,'$.ActualCostUSD'),'ListedCostUSD',json_extract(record,'$.ListedCostUSD'),
 'QuotaUnits',json_extract(record,'$.QuotaUnits'))`, now.Add(billingCacheTTL).Unix()); err != nil {
			return err
		}
		if err = pruneBillingCache(context.Background(), tx, now); err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('billing_time_checkpoint_v1')`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func billingPosition(r domain.Sub2APIUsageRecord) (int64, error) {
	t, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
	if err != nil || t.Year() < 2000 || t.Year() > 2200 || r.ID <= 0 {
		return 0, fmt.Errorf("invalid billing position")
	}
	return t.UnixNano(), nil
}

func positionBefore(at, id, otherAt, otherID int64) bool {
	return at < otherAt || at == otherAt && id < otherID
}

// applyIncrementalBillingPage commits cache, matches and cursor together. The
// committed checkpoint changes only after the previous boundary is reached.
func (s *Store) applyIncrementalBillingPage(ctx context.Context, t BillingTask, records []domain.Sub2APIUsageRecord, total int, now time.Time) error {
	trace := diagnostics.NewBatch(ctx, "billing.request_matched")
	if t.Page < 1 || t.PageSize < 1 || t.PageSize > 100 || total < 0 || len(records) > t.PageSize || len(records) != min(t.PageSize, max(0, total-(t.Page-1)*t.PageSize)) {
		return fmt.Errorf("invalid billing page")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkBillingEpoch(ctx, tx, t); err != nil {
		return err
	}
	if err = pruneBillingCache(ctx, tx, now); err != nil {
		return err
	}
	headTime, headID := t.HeadTime, t.HeadID
	tailTime, tailID := t.TailTime, t.TailID
	hit, progressed := false, false
	lastTime, lastID := int64(0), int64(0)
	seen := make(map[int64]bool, len(records))
	for i, r := range records {
		at, e := billingPosition(r)
		if e != nil || r.Model != t.Model || bizclock.DayKey(time.Unix(0, at)) != t.Day || seen[r.ID] || i > 0 && !positionBefore(at, r.ID, lastTime, lastID) {
			return fmt.Errorf("invalid billing page order or scope")
		}
		seen[r.ID] = true
		lastTime, lastID = at, r.ID
		if t.Page == 1 && i == 0 {
			headTime, headID = at, r.ID
		}
		if t.CheckpointID != 0 && at == t.CheckpointTime && r.ID == t.CheckpointID {
			hit = true
		}
		if t.TailID == 0 || positionBefore(at, r.ID, t.TailTime, t.TailID) {
			progressed = true
		}
		// Even below the boundary keep this one page of overlap. It provides
		// inexpensive compensation for late inserts at an earlier timestamp.
		if err = cacheBillingRecord(ctx, tx, t.AccountID, r, at, now); err != nil {
			return err
		}
	}
	if len(records) > 0 && (tailID == 0 || positionBefore(lastTime, lastID, tailTime, tailID)) {
		tailTime, tailID = lastTime, lastID
	}
	drifts, err := matchBillingCache(ctx, tx, now, trace)
	if err != nil {
		return err
	}
	if err = pruneBillingCache(ctx, tx, now); err != nil {
		return err
	}
	checkpointTime, checkpointID := t.CheckpointTime, t.CheckpointID
	page, scans, nextTotal := t.Page+1, t.ScanCount, total
	next := now.Add(time.Minute).Unix()
	approximate := t.Approximate
	end := t.Page*t.PageSize >= total
	drift := t.Page > 1 && total < t.Total && !hit
	complete := hit || end && t.CheckpointID == 0 && !drift
	lastError := ""
	if complete {
		// Never move a committed checkpoint backwards, including after deletion.
		if headID != 0 && (checkpointID == 0 || positionBefore(checkpointTime, checkpointID, headTime, headID)) {
			checkpointTime, checkpointID = headTime, headID
		}
		page, nextTotal, scans = 1, -1, scans+1
		headTime, headID, tailTime, tailID = 0, 0, 0, 0
		next = now.Add(5 * time.Minute).Unix()
	} else if drift {
		page, nextTotal = 1, -1
		headTime, headID, tailTime, tailID = 0, 0, 0, 0
		approximate = true
	} else if end {
		// Reaching an older timestamp or the end is not an exact boundary hit.
		// Preserve the old committed checkpoint and expose the missing anchor;
		// do not silently certify the sweep or hammer the entire date again.
		page, nextTotal = 1, -1
		headTime, headID, tailTime, tailID = 0, 0, 0, 0
		approximate, lastError = true, "checkpoint_missing"
		next = now.Add(30 * time.Minute).Unix()
	} else if t.Page > 1 && !progressed {
		// A whole new page may have been inserted ahead of this offset. The
		// repeated page is NOT the previous completed boundary; continue older
		// pages rather than restarting at the head and starving the sweep.
		approximate = true
	}
	res, err := tx.ExecContext(ctx, `UPDATE billing_tasks SET page=?,total=?,scan_count=?,next_at=?,last_at=?,last_error=?,
 checkpoint_time=?,checkpoint_id=?,head_time=?,head_id=?,tail_time=?,tail_id=?,cursor_version=cursor_version+1,approximate=?,lookback=?,recent=0
 WHERE account_id=? AND model=? AND day=? AND page=? AND page_size=? AND cursor_version=?`,
		page, nextTotal, scans, next, now.Unix(), lastError, checkpointTime, checkpointID, headTime, headID, tailTime, tailID, approximate, false,
		t.AccountID, t.Model, t.Day, t.Page, t.PageSize, t.CursorVersion)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("billing checkpoint changed while fetching")
	}
	if _, err = tx.ExecContext(ctx, `UPDATE billing_gates SET failures=0,last_error='' WHERE scope IN (?,?)`, "origin:"+t.Origin, fmt.Sprintf("account:%d", t.AccountID)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	trace.Flush()
	emitRateDrifts(ctx, drifts)
	return nil
}

func cacheBillingRecord(ctx context.Context, tx *sql.Tx, account int64, r domain.Sub2APIUsageRecord, at int64, now time.Time) error {
	client, ok := strings.CutPrefix(r.RequestID, "client:")
	if !ok || !domain.ValidCorrelationID(client) {
		return nil
	}
	v := cachedBillingValues{
		Input: r.Input, Output: r.Output, CacheRead: r.CacheRead, CacheCreation: r.CacheCreation,
		InputCostUSD: r.InputCostUSD, OutputCostUSD: r.OutputCostUSD,
		CacheReadCostUSD: r.CacheReadCostUSD, CacheCreationCostUSD: r.CacheCreationCostUSD,
		ActualCostUSD: r.ActualCostUSD, ListedCostUSD: r.ListedCostUSD,
		RateMultiplier: r.RateMultiplier, QuotaUnits: r.QuotaUnits,
		ImageInput: r.ImageInput, ImageOutput: r.ImageOutput,
		LongContext: r.LongContext, ServiceTier: r.ServiceTier, BillingMode: r.BillingMode,
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO billing_ledger(account_id,external_id,request_id,model,record,occurred_at,expires_at)
 SELECT ?,?,?,?,?,?,? WHERE NOT EXISTS(SELECT 1 FROM billing_matches WHERE account_id=? AND external_id=? AND account_epoch=COALESCE((SELECT management_epoch FROM accounts WHERE id=billing_matches.account_id),0))
 ON CONFLICT(account_id,external_id) DO UPDATE SET
 conflicted=CASE WHEN billing_ledger.request_id<>excluded.request_id OR billing_ledger.model<>excluded.model OR (billing_ledger.occurred_at<>0 AND billing_ledger.occurred_at<>excluded.occurred_at) THEN 1 ELSE billing_ledger.conflicted END,
 occurred_at=CASE WHEN billing_ledger.occurred_at=0 THEN excluded.occurred_at ELSE billing_ledger.occurred_at END,
 record=CASE WHEN billing_ledger.request_id=excluded.request_id AND billing_ledger.model=excluded.model THEN excluded.record ELSE billing_ledger.record END`,
		account, r.ID, r.RequestID, r.Model, string(raw), at, now.Add(billingCacheTTL).Unix(), account, r.ID)
	return err
}

// MatchCachedBilling is local-only and remains available during provider pauses.
func (s *Store) MatchCachedBilling(ctx context.Context, now time.Time) error {
	trace := diagnostics.NewBatch(ctx, "billing.request_matched")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM billing_ledger WHERE expires_at<=?`, now.Unix()); err != nil {
		return err
	}
	drifts, err := matchBillingCache(ctx, tx, now, trace)
	if err != nil {
		return err
	}
	// 探测与业务请求共用同一份账本缓存：这里把已读到的行对回探测事件。
	if err = matchProbeBilling(ctx, tx, now); err != nil {
		return err
	}
	if err = pruneBillingCache(ctx, tx, now); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	trace.Flush()
	emitRateDrifts(ctx, drifts)
	return nil
}

func matchBillingCache(ctx context.Context, tx *sql.Tx, now time.Time, trace *diagnostics.Batch) ([]RateDrift, error) {
	drifts := []RateDrift{}
	for {
		rows, err := tx.QueryContext(ctx, `SELECT l.account_id,l.external_id,l.request_id,l.record,l.occurred_at,p.request_id,p.sequence,
 (SELECT a.token_id FROM proxy_attempts a WHERE a.request_id=p.request_id AND a.sequence=p.sequence)
 FROM billing_ledger l JOIN billing_pending p ON p.account_id=l.account_id AND p.upstream_id=l.request_id AND p.model=l.model JOIN accounts a ON a.id=l.account_id AND a.management_epoch=p.account_epoch
 WHERE p.status='pending' AND l.expires_at>? AND l.conflicted=0
 AND (SELECT COUNT(*) FROM billing_pending b WHERE b.account_id=l.account_id AND b.account_epoch=p.account_epoch AND b.upstream_id=l.request_id AND b.model=l.model)=1
 AND (SELECT COUNT(*) FROM billing_ledger b WHERE b.account_id=l.account_id AND b.request_id=l.request_id AND b.model=l.model)=1
 AND NOT EXISTS(SELECT 1 FROM billing_matches b WHERE (b.account_id=l.account_id AND b.account_epoch=p.account_epoch AND b.external_id=l.external_id) OR (b.request_id=p.request_id AND b.sequence=p.sequence))
 ORDER BY l.expires_at,l.account_id,l.external_id LIMIT 100`, now.Unix())
		if err != nil {
			return nil, err
		}
		type item struct {
			account, external int64
			upstream, raw, id string
			seq               int
			occurred, token   int64
		}
		items := make([]item, 0, 100)
		for rows.Next() {
			var v item
			var token sql.NullInt64
			if err = rows.Scan(&v.account, &v.external, &v.upstream, &v.raw, &v.occurred, &v.id, &v.seq, &token); err != nil {
				rows.Close()
				return nil, err
			}
			v.token = token.Int64
			items = append(items, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return drifts, nil
		}
		for _, v := range items {
			var r cachedBillingValues
			if err = json.Unmarshal([]byte(v.raw), &r); err != nil {
				return nil, err
			}
			b := domain.UpstreamBilling{Status: "matched", Source: "sub2api_usage_log", RequestID: v.upstream, MatchedAt: now.UTC().Format(time.RFC3339Nano),
				Input: r.Input, Output: r.Output, CacheRead: r.CacheRead, CacheCreation: r.CacheCreation,
				InputCostUSD: r.InputCostUSD, OutputCostUSD: r.OutputCostUSD,
				CacheReadCostUSD: r.CacheReadCostUSD, CacheCreationCostUSD: r.CacheCreationCostUSD,
				ActualCostUSD: r.ActualCostUSD, ListedCostUSD: r.ListedCostUSD,
				RateMultiplier: r.RateMultiplier, QuotaUnits: r.QuotaUnits, CostSource: "actual_cost",
				ImageInput: r.ImageInput, ImageOutput: r.ImageOutput,
				LongContext: r.LongContext, ServiceTier: r.ServiceTier, BillingMode: r.BillingMode}
			// The provider's own split is the authority: fill a missing total from
			// the components and a missing charge from total × rate before falling
			// back to the coarse quota conversion.
			domain.DeriveBillingCost(&b)
			if b.ActualCostUSD == nil && r.QuotaUnits != nil {
				value := new(big.Rat).SetFrac(big.NewInt(*r.QuotaUnits), big.NewInt(500000)).FloatString(12)
				b.ActualCostUSD, b.CostSource = &value, "quota_derived"
			}
			data, err := json.Marshal(b)
			if err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO billing_matches(account_id,external_id,request_id,sequence,account_epoch) VALUES(?,?,?,?,(SELECT management_epoch FROM accounts WHERE id=?))`, v.account, v.external, v.id, v.seq, v.account); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE billing_pending SET status='matched',billing=?,matched_at=? WHERE request_id=? AND sequence=?`, string(data), now.Unix(), v.id, v.seq); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM billing_ledger WHERE account_id=? AND external_id=?`, v.account, v.external); err != nil {
				return nil, err
			}
			// The matched row is also this key's price evidence: what the provider
			// charged for it is the only rate that does not have to be guessed. A
			// row that cannot be priced, or an attempt without a key, says nothing
			// and must leave the previously recorded rate alone.
			if v.token > 0 && v.occurred > 0 {
				if rate, ok := ledgerRate(r); ok {
					drift, written, rateErr := recordTokenLogRate(ctx, tx, v.account, v.token, rate, v.occurred, now, v.id)
					if rateErr != nil {
						return nil, rateErr
					}
					// A structural disagreement repeats on every matched row; the
					// event is for a new one, not for the thousandth confirmation.
					if written && drift.Drift && (drift.GateCreated || drift.RateChanged) {
						drifts = append(drifts, drift)
					}
				}
			}
			trace.Add("request_id", v.id, "attempt", v.seq, "account_id", v.account, "billing_ref", diagnostics.Ref(v.upstream), "cost_source", b.CostSource, "cost_present", b.ActualCostUSD != nil, "input_tokens", b.Input, "output_tokens", b.Output, "cache_read_tokens", b.CacheRead, "cache_write_tokens", b.CacheCreation)
		}
	}
}

func pruneBillingCache(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM billing_ledger WHERE expires_at<=? OR substr(request_id,1,7)<>'client:'
 OR EXISTS(SELECT 1 FROM billing_matches m WHERE m.account_id=billing_ledger.account_id AND m.external_id=billing_ledger.external_id AND m.account_epoch=COALESCE((SELECT management_epoch FROM accounts WHERE id=m.account_id),0))`, now.Unix()); err != nil {
		return err
	}
	// Enforce count and byte bounds inside SQLite; never load the whole cache.
	if _, err := tx.ExecContext(ctx, `DELETE FROM billing_ledger WHERE rowid IN (SELECT rid FROM (
 SELECT rowid rid,ROW_NUMBER() OVER(PARTITION BY account_id ORDER BY expires_at DESC,external_id DESC) n,
 SUM(length(CAST(record AS BLOB))+length(CAST(request_id AS BLOB))+length(CAST(model AS BLOB))+64) OVER(PARTITION BY account_id ORDER BY expires_at DESC,external_id DESC ROWS UNBOUNDED PRECEDING) bytes
 FROM billing_ledger) WHERE n>? OR bytes>?)`, billingCacheAccountRows, billingCacheAccountBytes); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM billing_ledger WHERE rowid IN (SELECT rid FROM (
 SELECT rowid rid,ROW_NUMBER() OVER(ORDER BY expires_at DESC,account_id,external_id DESC) n,
 SUM(length(CAST(record AS BLOB))+length(CAST(request_id AS BLOB))+length(CAST(model AS BLOB))+64) OVER(ORDER BY expires_at DESC,account_id,external_id DESC ROWS UNBOUNDED PRECEDING) bytes
 FROM billing_ledger) WHERE n>? OR bytes>?)`, billingCacheGlobalRows, billingCacheGlobalBytes)
	return err
}
