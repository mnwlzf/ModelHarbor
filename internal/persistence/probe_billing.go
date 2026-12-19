// 本文件实现探测事件与账单的关联（docs/plan-m2.md §3.4；MH-SPEC-07 FR-BILL-016）：
//
//  1. 探测也是真实的上游调用：拿到 X-Client-Request-ID 后，事件写入 account_id、
//     external_id（原始值，不带 client: 前缀）、模型（原样）、用量 token，并为
//     (账号, 小写模型, 业务日) 建/续一条 billing_tasks（active_until=+24h、首读 +90s 可配）；
//  2. 账本缓存后按 (account_id, request_id='client:'||external_id) 把实报金额写回事件
//     （cost_usd / rate_multiplier / cost_source='actual'）；未命中账本保持 cost_source=”，
//     只计 token 不计金额，**不写 0**；
//  3. 探测匹配不产生 billing_pending / billing_matches 行，共享同一份 billing_ledger。
//
// 不修改 probe.go 里既有方法（AddProbeEvent/ListProbeEvents 保留给旧调用与 timeline）。
package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
)

// ProbeBillingEvent 是一条带账单关联字段的探测事件（新增记录路径）。
// 金额字段初始为空：只有账本命中后才由 matchProbeBillingTx 写回 cost_usd/rate_multiplier。
type ProbeBillingEvent struct {
	TokenID   int64
	AccountID int64
	Model     string
	Protocol  string
	// ClientProtocol 仅转换链探测事件有值：Protocol 记上游协议 P，ClientProtocol 记客户端协议 C
	// （原生事件留空）。见 plan-m3 §3.3 / §6.1。
	ClientProtocol string
	Tier           string
	Status         string
	HTTPStatus     int
	ErrorCode      string
	FailureClass   string
	DurationMS     int64
	At             time.Time
	// ExternalID 是上游响应头 X-Client-Request-ID 的原始值（不带 client: 前缀）。
	ExternalID   string
	InputTokens  *int64
	OutputTokens *int64

	CacheReadTokens     *int64
	CacheCreationTokens *int64
}

// ProbeBillingEventRow 是探测事件的完整读取视图（含账单写回列），供测试与排查使用；
// 报表侧按自身口径只读查询，不依赖该方法。
type ProbeBillingEventRow struct {
	ID             int64
	TokenID        int64
	AccountID      int64
	Model          string
	Protocol       string
	ClientProtocol string
	Tier           string
	Status         string
	HTTPStatus     int
	ErrorCode      string
	FailureClass   string
	DurationMS     int64
	At             time.Time

	ExternalID     string
	CostUSD        *string
	RateMultiplier *string
	CostSource     string
	InputTokens    *int64
	OutputTokens   *int64
	CacheRead      *int64
	CacheCreation  *int64
}

// ProbeBillingMatch 是一条探测事件被账本写回的记录（事务提交后由 worker 记日志）。
type ProbeBillingMatch struct {
	EventID        int64
	AccountID      int64
	TokenID        int64
	Model          string
	ExternalID     string
	CostUSD        *string
	RateMultiplier *string
	CostPresent    bool
}

// AddProbeBillingEvent 记录一条探测事件，并在拿到合法 client 关联 ID 时为
// (账号, 小写模型, 业务日) 建/续探测对账任务（FR-BILL-003/016；docs/plan-m2.md §3.4）。
//
// 模型在事件里保留原样（上游目录写法），任务里统一小写；业务日按事件 at 的业务时区计算。
// 只有 sub2api 站点才建任务（New API 账单未适配，MH-SPEC-07 §9）。
func (s *Store) AddProbeBillingEvent(ctx context.Context, ev ProbeBillingEvent) (int64, error) {
	if ev.Status == "" || ev.Tier == "" {
		return 0, wrap("add probe billing event", errors.New("missing probe event status/tier"))
	}
	externalID := ""
	if platform.ValidCorrelationID(ev.ExternalID) {
		externalID = ev.ExternalID
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, wrap("begin probe billing event", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO model_pool_probe_events(token_id, model, protocol, tier, status, http_status,
			error_code, failure_class, duration_ms, at, account_id, external_id,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_source, client_protocol)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'',?)`,
		ev.TokenID, ev.Model, ev.Protocol, ev.Tier, ev.Status, ev.HTTPStatus,
		nullString(ev.ErrorCode), nullString(ev.FailureClass), ev.DurationMS, FormatTime(at),
		ev.AccountID, externalID,
		nullInt64(ev.InputTokens), nullInt64(ev.OutputTokens),
		nullInt64(ev.CacheReadTokens), nullInt64(ev.CacheCreationTokens), ev.ClientProtocol)
	if err != nil {
		return 0, wrap("insert probe billing event", err)
	}
	eventID, err := res.LastInsertId()
	if err != nil {
		return 0, wrap("probe billing event id", err)
	}

	// 探测是真实计费调用：拿到合法 client id 就让对账 worker 扫一次这个范围；
	// 命中后实报金额写回这条事件（见 matchProbeBillingTx）。
	if externalID != "" && ev.AccountID > 0 {
		model := strings.ToLower(strings.TrimSpace(ev.Model))
		if model != "" {
			var sitePlatform string
			err := tx.QueryRowContext(ctx, `
				SELECT s.platform FROM accounts a JOIN sites s ON s.id = a.site_id WHERE a.id = ?`,
				ev.AccountID).Scan(&sitePlatform)
			switch {
			case err == nil && sitePlatform == domain.PlatformSub2API:
				day := billingDay(at)
				schedule, scheduleErr := getBillingScheduleTx(ctx, tx)
				if scheduleErr != nil {
					return 0, scheduleErr
				}
				if err := ensureBillingTaskTx(ctx, tx, ev.AccountID, model, day,
					at.Add(s.billingFirstReadWait(schedule)), at.Add(billingCacheTTL)); err != nil {
					return 0, err
				}
			case err == nil, errors.Is(err, sql.ErrNoRows):
				// 非 sub2api 或账号已删：只记事件，不建任务。
			default:
				return 0, wrap("resolve probe billing site", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, wrap("commit probe billing event", err)
	}
	return eventID, nil
}

// ListProbeBillingEvents 读取某 Key 最近的探测事件（含账单写回列），供测试与排查。
func (s *Store) ListProbeBillingEvents(ctx context.Context, tokenID int64, limit int) ([]ProbeBillingEventRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, token_id, account_id, model, protocol, client_protocol, tier, status, http_status,
		       error_code, failure_class, duration_ms, at,
		       external_id, cost_usd, rate_multiplier, cost_source,
		       input_tokens, output_tokens, cache_read_tokens, cache_write_tokens
		FROM model_pool_probe_events WHERE token_id = ? ORDER BY id DESC LIMIT ?`, tokenID, limit)
	if err != nil {
		return nil, wrap("list probe billing events", err)
	}
	defer rows.Close()
	out := make([]ProbeBillingEventRow, 0, limit)
	for rows.Next() {
		var (
			r                ProbeBillingEventRow
			errCode, failCls sql.NullString
			at               string
			cost, rate       sql.NullString
			in, outTok       sql.NullInt64
			cacheRead        sql.NullInt64
			cacheWrite       sql.NullInt64
		)
		if err := rows.Scan(&r.ID, &r.TokenID, &r.AccountID, &r.Model, &r.Protocol, &r.ClientProtocol, &r.Tier,
			&r.Status, &r.HTTPStatus, &errCode, &failCls, &r.DurationMS, &at,
			&r.ExternalID, &cost, &rate, &r.CostSource,
			&in, &outTok, &cacheRead, &cacheWrite); err != nil {
			return nil, wrap("scan probe billing event", err)
		}
		r.ErrorCode = errCode.String
		r.FailureClass = failCls.String
		r.At = parseTime(at)
		if cost.Valid {
			v := cost.String
			r.CostUSD = &v
		}
		if rate.Valid {
			v := rate.String
			r.RateMultiplier = &v
		}
		r.InputTokens = ptrIfValid(in)
		r.OutputTokens = ptrIfValid(outTok)
		r.CacheRead = ptrIfValid(cacheRead)
		r.CacheCreation = ptrIfValid(cacheWrite)
		out = append(out, r)
	}
	return out, wrap("iterate probe billing events", rows.Err())
}

// matchProbeBillingTx 把账本缓存里已经读到的行对回探测事件（FR-BILL-016）：
//
//	只按 (account_id, request_id='client:'||external_id) 匹配；探测事件的模型保留上游
//	目录大小写而账本行是小写，用模型比较会把同一笔请求判成两笔。
//
// 命中且账本行未冲突/未过期时：写回 cost_usd（有实际金额才写，绝不以 0 代替未知）、
// rate_multiplier、cost_source='actual'（未知金额时 cost_usd 保持 NULL），并用账本里的
// token 覆盖/补齐事件 token。不产生 billing_pending / billing_matches 行。
func matchProbeBillingTx(ctx context.Context, tx *sql.Tx, now time.Time) ([]ProbeBillingMatch, error) {
	matched := make([]ProbeBillingMatch, 0)
	nowText := billingTime(now)
	for {
		rows, err := tx.QueryContext(ctx, `
			SELECT e.id, e.account_id, e.token_id, e.model, e.external_id, l.record
			FROM model_pool_probe_events e
			JOIN billing_ledger l ON l.account_id = e.account_id
				AND l.request_id = 'client:' || e.external_id
			WHERE e.external_id <> '' AND e.cost_source = ''
			  AND l.conflicted = 0 AND l.expires_at > ?
			ORDER BY l.expires_at DESC, e.id
			LIMIT 200`, nowText)
		if err != nil {
			return nil, wrap("select probe billing matches", err)
		}
		type hit struct {
			eventID    int64
			accountID  int64
			tokenID    int64
			model      string
			externalID string
			raw        string
		}
		hits := make([]hit, 0, 200)
		for rows.Next() {
			var h hit
			if err := rows.Scan(&h.eventID, &h.accountID, &h.tokenID, &h.model, &h.externalID, &h.raw); err != nil {
				rows.Close()
				return nil, wrap("scan probe billing match", err)
			}
			hits = append(hits, h)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, wrap("iterate probe billing matches", err)
		}
		rows.Close()
		if len(hits) == 0 {
			return matched, nil
		}

		for _, h := range hits {
			var v cachedBillingValues
			if err := json.Unmarshal([]byte(h.raw), &v); err != nil {
				return nil, wrap("decode cached probe billing record", err)
			}
			cost := probeActualCost(v)
			// 账本命中即标记 actual；金额未知时 cost_usd 保持 NULL（不写 0）。
			if _, err := tx.ExecContext(ctx, `
				UPDATE model_pool_probe_events SET
					cost_usd = COALESCE(?, cost_usd),
					rate_multiplier = COALESCE(?, rate_multiplier),
					cost_source = 'actual',
					input_tokens = COALESCE(?, input_tokens),
					output_tokens = COALESCE(?, output_tokens),
					cache_read_tokens = COALESCE(?, cache_read_tokens),
					cache_write_tokens = COALESCE(?, cache_write_tokens)
				WHERE id = ? AND cost_source = ''`,
				cost, v.RateMultiplier, v.Input, v.Output, v.CacheRead, v.CacheCreation, h.eventID); err != nil {
				return nil, wrap("write probe billing cost", err)
			}
			matched = append(matched, ProbeBillingMatch{
				EventID:        h.eventID,
				AccountID:      h.accountID,
				TokenID:        h.tokenID,
				Model:          h.model,
				ExternalID:     h.externalID,
				CostUSD:        cost,
				RateMultiplier: v.RateMultiplier,
				CostPresent:    cost != nil,
			})
		}
	}
}

// probeActualCost 从账本缓存值求探测可写回的实际金额（全程 big.Rat，禁止 float）：
//
//	上游 actual → 原样；否则 listed × rate（恒等式）；否则 quota 换算；
//	都没有 → nil（保持未知，不写 0）。
func probeActualCost(v cachedBillingValues) *string {
	if v.ActualCostUSD != nil {
		if r, ok := domain.ParseCost(v.ActualCostUSD); ok {
			text := domain.CostText(r)
			return &text
		}
	}
	if v.ListedCostUSD != nil && v.RateMultiplier != nil {
		if product, ok := domain.MulCosts(v.ListedCostUSD, v.RateMultiplier); ok {
			return product
		}
	}
	if v.QuotaUnits != nil {
		quota := new(big.Rat).SetFrac(big.NewInt(*v.QuotaUnits), big.NewInt(billingQuotaUnitsPerUSD))
		text := domain.CostText(quota)
		return &text
	}
	return nil
}
