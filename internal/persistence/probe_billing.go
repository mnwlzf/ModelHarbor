package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
)

// 探测也是真实的上游调用：上游账本里同样按 `client:<id>` 记一笔。这里负责两件事：
//   1. 探测拿到 client id 时，为它建一条账单任务，让对账 worker 顺带把那一页读回来；
//   2. 账本页落缓存后，把实报金额写回对应的探测事件。
// 不复用 billing_pending：那张表的主键外键到 proxy_attempts，探测没有 attempt 行。

// ensureProbeBillingTask 保证 (账号 × 模型 × 业务日) 有一条账单任务。
//
// 模型用上游账本里的写法（小写）：账本行本身就是小写，任务模型只影响上游分页过滤，
// 而匹配按 request id 做，不依赖大小写。只延长 active_until，不改动已有任务的页码与
// 检查点——业务对账的进度不能被一次探测打断。
func ensureProbeBillingTask(ctx context.Context, tx *sql.Tx, w PoolWork, now time.Time) error {
	model := strings.ToLower(strings.TrimSpace(w.Model))
	if model == "" || w.AccountID <= 0 {
		return nil
	}
	day := bizclock.DayKey(now)
	_, err := tx.ExecContext(ctx, `INSERT INTO billing_tasks(account_id,model,day,next_at,page_size,active_until)
		VALUES(?,?,?,?,COALESCE((SELECT page_size FROM billing_options WHERE account_id=?),20),?)
		ON CONFLICT(account_id,model,day) DO UPDATE SET active_until=MAX(billing_tasks.active_until,excluded.active_until)`,
		w.AccountID, model, day, now.Add(90*time.Second).Unix(), w.AccountID, now.Add(billingCacheTTL).Unix())
	return err
}

// matchProbeBilling 把账本缓存里已经读到的行对回探测事件。
//
// 只按 (账号, request_id) 匹配：探测的模型名保留上游目录的大小写，而账本行是小写，
// 用模型名比较会把同一笔请求判成两笔。external_id 是每次调用唯一的，足够。
func matchProbeBilling(ctx context.Context, tx *sql.Tx, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT e.id,l.record
		FROM model_pool_probe_events e
		JOIN billing_ledger l ON l.account_id=e.account_id AND l.request_id='client:'||e.external_id
		WHERE e.external_id<>'' AND e.cost_source='' AND l.conflicted=0 AND l.expires_at>?
		ORDER BY l.expires_at DESC LIMIT 200`, now.Unix())
	if err != nil {
		return err
	}
	type hit struct {
		id  int64
		raw string
	}
	hits := []hit{}
	for rows.Next() {
		var h hit
		if err = rows.Scan(&h.id, &h.raw); err != nil {
			rows.Close()
			return err
		}
		hits = append(hits, h)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, h := range hits {
		var v cachedBillingValues
		if json.Unmarshal([]byte(h.raw), &v) != nil {
			continue
		}
		cost := ""
		if v.ActualCostUSD != nil {
			cost = strings.TrimSpace(*v.ActualCostUSD)
		}
		rate := ""
		if v.RateMultiplier != nil {
			rate = strings.TrimSpace(*v.RateMultiplier)
		}
		// 账本没有的字段保留事件里已有的 token（COALESCE 到原值），不要清零。
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probe_events SET
			cost_usd=?,rate_multiplier=?,cost_source='actual',
			input_tokens=COALESCE(?,input_tokens),
			output_tokens=COALESCE(?,output_tokens),
			cache_read_tokens=COALESCE(?,cache_read_tokens),
			cache_write_tokens=COALESCE(?,cache_write_tokens)
			WHERE id=?`, cost, rate, v.Input, v.Output, v.CacheRead, v.CacheCreation, h.id); err != nil {
			return err
		}
	}
	return nil
}
