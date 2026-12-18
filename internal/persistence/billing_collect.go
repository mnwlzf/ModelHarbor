// 本文件实现上游账单对账的写入侧：播种、扫描任务、预算/门、分页提交（缓存+精确匹配+
// 检查点 CAS）、失败退避、恢复与页大小选项。
//
// 需求编号：MH-SPEC-07 FR-BILL-001（播种）、FR-BILL-003（预算与节奏）、FR-BILL-004（严格校验）、
// FR-BILL-005（检查点与游标）、FR-BILL-006（精确 ID 匹配）、FR-BILL-007（失败与退避）、
// FR-BILL-008（暂停与恢复）、FR-BILL-011（页大小）、FR-BILL-012（可观测性）。
// 实现口径见 docs/plan-m2.md §2、§3。
//
// 不变量：
//   - 金额全程十进制字符串 / big.Rat，**禁止 float**（AGENTS.md §3）；
//   - 未知不等于 0：缺字段保持 nil，不补 0；
//   - 先扣预算（写 billing_reads）再联网；失败状态用 context.WithoutCancel 落库；
//   - 只读路径（报表）不经过本文件，也不会增加 billing_reads（FR-BILL-020）。
package persistence

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // 业务时区解析不依赖宿主 tzdata

	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
)

// 对账采集的固定口径（FR-BILL-001/003/005/007；docs/plan-m2.md §2）。
const (
	// billingWindow 是未对账尝试的过期窗口（7 天，FR-BILL-001/010）。
	billingWindow = 7 * 24 * time.Hour
	// billingCacheTTL 是账本缓存与任务活动窗口（24 小时，FR-BILL-003）。
	billingCacheTTL = 24 * time.Hour
	// billingReadsTTL 是读取审计保留期（48 小时，FR-BILL-003）。
	billingReadsTTL = 48 * time.Hour
	// billingMaxSeedPerRound 是每轮播种上限（500，FR-BILL-001）。
	billingMaxSeedPerRound = 500
	// 账本缓存上限（FR-BILL-007 §7）：每账号 2000 条/2 MiB，全局 10000 条/8 MiB。
	billingCacheAccountRows  = 2000
	billingCacheGlobalRows   = 10000
	billingCacheAccountBytes = 2 << 20
	billingCacheGlobalBytes  = 8 << 20
	// billingQuotaUnitsPerUSD 是额度换算美元的固定比例（上游 quota 口径）。
	billingQuotaUnitsPerUSD = 500000
	// 默认小时预算（FR-BILL-003）：账号 12 次、同源 30 次。
	defaultBillingAccountBudget = 12
	defaultBillingOriginBudget  = 30
	// defaultBillingFirstReadDelay 是播种后首读延迟（90 秒，FR-BILL-003）。
	defaultBillingFirstReadDelay = 90 * time.Second
	// billingTimeLayout 是账单表时间列的固定宽度 UTC 格式：可被 RFC3339Nano 解析，
	// 且按字符串比较即时间顺序（供 next_at/expires_at 等 SQL 条件使用）。
	billingTimeLayout = "2006-01-02T15:04:05.000000000Z"
)

// 采集侧稳定哨兵错误。
var (
	// ErrBillingInvalidPage 表示提交的一页不满足分页几何或行级严格校验（FR-BILL-004）。
	ErrBillingInvalidPage = errors.New("invalid billing page")
	// ErrBillingCursorConflict 表示检查点/任务在读取期间被并发修改（CAS 失败，FR-BILL-005）。
	ErrBillingCursorConflict = errors.New("billing checkpoint changed while fetching")
)

// ---------------------------------------------------------------------------
// 运行时配置（由 billing.Worker 构造时注入，见 docs/plan-m2.md §3.2/§3.4）
// ---------------------------------------------------------------------------

var (
	billingConfigMu       sync.RWMutex
	billingLocation       = defaultBillingLocation()
	billingFirstReadDelay = defaultBillingFirstReadDelay
	billingSeedLimit      = billingMaxSeedPerRound
)

// defaultBillingLocation 取业务时区（NFR-COMPAT-001）：默认 MODELHARBOR_BUSINESS_ZONE，
// 缺省 Asia/Shanghai；非法值退回 UTC（配置加载阶段已拒绝非法时区）。
func defaultBillingLocation() *time.Location {
	name := strings.TrimSpace(os.Getenv("MODELHARBOR_BUSINESS_ZONE"))
	if name == "" || name == "Local" {
		name = "Asia/Shanghai"
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}

// SetBillingLocation 注入业务时区（billing.Worker 用 bizclock.Location 覆盖）。
// 业务日切分与上游 usage 查询的时区必须同口径（FR-BILL-002/017）。
func SetBillingLocation(loc *time.Location) {
	if loc == nil {
		return
	}
	billingConfigMu.Lock()
	billingLocation = loc
	billingConfigMu.Unlock()
}

func currentBillingLocation() *time.Location {
	billingConfigMu.RLock()
	defer billingConfigMu.RUnlock()
	return billingLocation
}

// SetBillingFirstReadDelay 设置播种/探测建任务后的首读延迟（FR-BILL-003，默认 90s）。
func SetBillingFirstReadDelay(d time.Duration) {
	if d < 0 {
		d = 0
	}
	billingConfigMu.Lock()
	billingFirstReadDelay = d
	billingConfigMu.Unlock()
}

// BillingFirstReadDelay 返回当前首读延迟（探测事件建任务时复用同一配置）。
func BillingFirstReadDelay() time.Duration {
	billingConfigMu.RLock()
	defer billingConfigMu.RUnlock()
	return billingFirstReadDelay
}

// SetBillingSeedLimit 设置每轮播种上限；只能调低（上限 500，FR-BILL-001 不允许超过）。
func SetBillingSeedLimit(n int) {
	if n <= 0 || n > billingMaxSeedPerRound {
		n = billingMaxSeedPerRound
	}
	billingConfigMu.Lock()
	billingSeedLimit = n
	billingConfigMu.Unlock()
}

func currentBillingSeedLimit() int {
	billingConfigMu.RLock()
	defer billingConfigMu.RUnlock()
	return billingSeedLimit
}

// billingTime 把时间格式化为账单表使用的固定宽度 UTC 字符串。
func billingTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(billingTimeLayout)
}

// parseBillingTime 解析账单表时间列；空/非法返回零值。
func parseBillingTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// billingDay 返回业务时区自然日 YYYY-MM-DD（FR-BILL-001/017）。
func billingDay(t time.Time) string {
	return t.In(currentBillingLocation()).Format("2006-01-02")
}

// BillingDay 暴露业务日口径给同进程的采集/装配代码（探测任务与播种共用）。
func BillingDay(t time.Time) string { return billingDay(t) }

// originOf 取站点根地址的 scheme://host，作为"同源"预算与退避的 scope（FR-BILL-007）。
func originOf(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.TrimSpace(baseURL)
	}
	return u.Scheme + "://" + u.Host
}

// ---------------------------------------------------------------------------
// 播种（FR-BILL-001）
// ---------------------------------------------------------------------------

// billingSeedRow 是播种候选：一条已完成、已发往上游、尚未入账的尝试。
type billingSeedRow struct {
	requestID      int64
	sequence       int
	tokenID        int64
	requestStatus  string
	requestStarted string
	data           domain.AttemptData
	accountID      int64
	siteID         int64
	sitePlatform   string
	siteBaseURL    string
}

// SeedBillingPending 把最多 500 条"已完成、已发往上游、尚未入队"的尝试入账单队
// （FR-BILL-001）。幂等：主键冲突 DO NOTHING；不联网、不重放任何请求。
//
// 状态优先级（与参考实现一致）：
//  1. 上游明确拒绝的 4xx → not_applicable（金额 "0"，cost_source=explicit_rejection）；
//  2. 无合法 client 关联 ID → unmatchable（无响应 upstream_response_missing /
//     有响应 upstream_client_request_id_missing）；
//  3. 调用时间超过 7 天 → expired（reconciliation_window_expired）；
//  4. 账号已删 → detached（account_deleted）；
//  5. 其余 → pending，并按 (账号, 模型, 业务日) 建/续扫描任务；
//     跨业务日的尝试各建一条任务（FR-BILL-001）。
func (s *Store) SeedBillingPending(ctx context.Context, now time.Time) error {
	// 1) 既有 pending 行超过 7 天：终态 expired，并把原因写进 billing JSON。
	//    以发起时间（started_at）为准；缺失时退回入队时间（queued_at）。
	cutoff := billingTime(now.Add(-billingWindow))
	if _, err := s.db.ExecContext(ctx, `
		UPDATE billing_pending SET status='expired',
			billing=json_set(billing,'$.status','expired','$.reconcileError','reconciliation_window_expired')
		WHERE status='pending' AND (
			(started_at<>'' AND started_at < ?) OR (started_at='' AND queued_at < ?))`,
		cutoff, cutoff); err != nil {
		return wrap("expire billing pending", err)
	}

	// 2) 选候选尝试：仅 sub2api 站点、已完成请求、真正发往上游（upstreamSent=true）。
	// M4（FR-UP-012）：只播种管理代次与账号当前代次一致的尝试（缺省 0）；账号已删时
	// 保留原有终态 detached 语义（旧尝试仍入队为 detached/account_deleted）。
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.request_id, a.sequence, a.token_id, a.status, a.data, r.started_at,
		       COALESCE(t.account_id, 0), COALESCE(ac.site_id, 0),
		       COALESCE(s.platform, ''), COALESCE(s.base_url, ''), s.id
		FROM proxy_attempts a
		JOIN proxy_requests r ON r.id = a.request_id
		LEFT JOIN billing_pending p ON p.request_id = a.request_id AND p.sequence = a.sequence
		LEFT JOIN account_tokens t ON t.id = a.token_id
		LEFT JOIN accounts ac ON ac.id = COALESCE(t.account_id, CAST(json_extract(a.data, '$.accountId') AS INTEGER))
		LEFT JOIN sites s ON s.id = COALESCE(ac.site_id,
			CAST(json_extract(a.data, '$.siteId') AS INTEGER))
		WHERE p.request_id IS NULL
		  AND r.status <> 'running' AND a.status <> 'running'
		  AND s.platform = 'sub2api'
		  AND COALESCE(CAST(json_extract(a.data, '$.upstreamSent') AS INTEGER), 0) = 1
		  AND (ac.id IS NULL OR COALESCE(CAST(json_extract(a.data, '$.managementEpoch') AS INTEGER), 0) = ac.management_epoch)
		ORDER BY a.id
		LIMIT ?`, currentBillingSeedLimit())
	if err != nil {
		return wrap("select billing seed attempts", err)
	}
	var pending []billingSeedRow
	for rows.Next() {
		var row billingSeedRow
		var raw string
		var tokenAccount, tokenSite, siteID int64
		if err := rows.Scan(&row.requestID, &row.sequence, &row.tokenID, &row.requestStatus, &raw,
			&row.requestStarted, &tokenAccount, &tokenSite, &row.sitePlatform, &row.siteBaseURL, &siteID); err != nil {
			rows.Close()
			return wrap("scan billing seed attempt", err)
		}
		if err := decodeJSON(raw, &row.data); err != nil {
			rows.Close()
			return wrap("decode billing seed attempt", err)
		}
		// 账号/站点优先取当前关系；账号已删时退回尝试快照里的 ID（FR-BILL-001）。
		row.accountID = tokenAccount
		if row.accountID <= 0 {
			row.accountID = row.data.AccountID
		}
		row.siteID = tokenSite
		if row.siteID <= 0 {
			row.siteID = siteID
		}
		if row.siteID <= 0 {
			row.siteID = row.data.SiteID
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return wrap("iterate billing seed attempts", err)
	}
	rows.Close()
	if len(pending) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin billing seed", err)
	}
	defer tx.Rollback()

	schedule, err := getBillingScheduleTx(ctx, tx)
	if err != nil {
		return err
	}
	firstReadAt := func() time.Time { return now.Add(s.billingFirstReadWait(schedule)) }
	activeUntil := now.Add(billingCacheTTL)
	queuedAt := billingTime(now)

	// 账号状态/代次缓存（同账号多条尝试只查一次）：alive 表示账号仍存在；epoch 为当前管理代次。
	type billingAccountState struct {
		alive bool
		epoch int64
	}
	accountStates := map[int64]billingAccountState{}
	accountState := func(accountID int64) (billingAccountState, error) {
		if st, ok := accountStates[accountID]; ok {
			return st, nil
		}
		st := billingAccountState{}
		if accountID > 0 {
			var epoch int64
			err := tx.QueryRowContext(ctx, `SELECT management_epoch FROM accounts WHERE id=?`, accountID).Scan(&epoch)
			switch {
			case err == nil:
				st.alive, st.epoch = true, epoch
			case errors.Is(err, sql.ErrNoRows):
			default:
				return st, wrap("check billing account", err)
			}
		}
		accountStates[accountID] = st
		return st, nil
	}
	for _, row := range pending {
		// 旧代次的迟到尝试不得写入新代次账目（FR-UP-012）：账号仍在但代次不符 → 不播种。
		// 账号已删（alive=false）的旧尝试仍入队为终态 detached（原有语义）。
		st, err := accountState(row.accountID)
		if err != nil {
			return err
		}
		if st.alive && row.data.ManagementEpoch != st.epoch {
			continue
		}
		started := time.Time{}
		if row.data.StartedAt != nil && !row.data.StartedAt.IsZero() {
			started = row.data.StartedAt.UTC()
		} else if parsed := parseBillingTime(row.requestStarted); !parsed.IsZero() {
			started = parsed
		}
		if started.IsZero() {
			started = now.UTC()
		}
		model := strings.ToLower(strings.TrimSpace(row.data.UpstreamModel))

		// 关联 ID 只接受合法的上游 client request id；非法/缺失不拼 client: 前缀。
		billingID := ""
		if platform.ValidCorrelationID(row.data.UpstreamClientRequestID) {
			billingID = domain.Sub2APIBillingRequestID(row.data.UpstreamClientRequestID)
		}

		status := domain.BillingStatusPending
		b := domain.UpstreamBilling{
			Status:    status,
			Source:    domain.BillingSourceSub2APIUsageLog,
			RequestID: billingID,
		}
		switch {
		case row.data.HTTPStatus >= 400 && row.data.HTTPStatus < 500:
			// 上游明确拒绝的 4xx（400/401/402/403/404/405/422/429）不产生用量：
			// not_applicable、金额真实 0、不进覆盖度分母（FR-BILL-001/010）。
			status = domain.BillingStatusNotApplicable
			zero := "0"
			b = domain.UpstreamBilling{
				Status:        status,
				Source:        domain.BillingSourceSub2APIUsageLog,
				RequestID:     billingID,
				ActualCostUSD: &zero,
				CostSource:    domain.CostSourceExplicitReject,
			}
		case billingID == "":
			status = domain.BillingStatusUnmatchable
			b.Status = status
			if row.data.HTTPStatus == 0 {
				b.ReconcileError = domain.ReconcileMissingResponse
			} else {
				b.ReconcileError = domain.ReconcileMissingClientID
			}
		case now.Sub(started) > billingWindow:
			status = domain.BillingStatusExpired
			b.Status = status
			b.ReconcileError = domain.ReconcileWindowExpired
		default:
			if !st.alive {
				// 账号已删：不再对账，终态 detached（FR-BILL-001）。
				status = domain.BillingStatusDetached
				b.Status = status
				b.ReconcileError = domain.ReconcileAccountDeleted
			}
		}

		rawBilling, err := json.Marshal(b)
		if err != nil {
			return wrap("encode billing pending", err)
		}
		day := billingDay(started)
		// 播种时写入账号当前管理代次（账号已删时保留尝试自带的代次）。
		accountEpoch := row.data.ManagementEpoch
		if st.alive {
			accountEpoch = st.epoch
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO billing_pending(request_id, sequence, account_id, site_id, token_id, origin,
				upstream_id, model, day, queued_at, started_at, status, billing, account_epoch)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(request_id, sequence) DO NOTHING`,
			row.requestID, row.sequence, row.accountID, row.siteID, row.tokenID,
			originOf(row.siteBaseURL), billingID, model, day, queuedAt, billingTime(started),
			status, string(rawBilling), accountEpoch); err != nil {
			return wrap("insert billing pending", err)
		}

		if status != domain.BillingStatusPending {
			continue
		}
		// 任务按 (账号, 模型, 业务日) 建/续；跨两个业务日的尝试各建一条（FR-BILL-001）。
		if err := ensureBillingTaskTx(ctx, tx, row.accountID, model, day, firstReadAt(), activeUntil); err != nil {
			return err
		}
		if row.data.FinishedAt != nil && !row.data.FinishedAt.IsZero() {
			if finishedDay := billingDay(*row.data.FinishedAt); finishedDay != day {
				if err := ensureBillingTaskTx(ctx, tx, row.accountID, model, finishedDay, firstReadAt(), activeUntil); err != nil {
					return err
				}
			}
		}
	}
	return wrap("commit billing seed", tx.Commit())
}

// ensureBillingTaskTx 建/续一个对账任务：新建时写 next_at、active_until 与账号当前管理代次；
// 已存在且代次相同时只延长活动窗口，不改动已有页码/检查点（探测对账不能打断业务进度）；
// 代次不同（极少数残留旧任务）则重置游标并把任务改挂到当前代次，避免旧身份进度污染新账目。
func ensureBillingTaskTx(ctx context.Context, tx *sql.Tx, accountID int64, model, day string,
	firstReadAt, activeUntil time.Time) error {
	if accountID <= 0 || model == "" || day == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO billing_tasks(account_id, model, day, page, page_size, total, next_at, active_until, account_epoch)
		VALUES(?,?,?,1,COALESCE((SELECT page_size FROM billing_options WHERE account_id=?),20),-1,?,?,
		       COALESCE((SELECT management_epoch FROM accounts WHERE id=?),0))
		ON CONFLICT(account_id, model, day) DO UPDATE SET
			active_until=MAX(billing_tasks.active_until, excluded.active_until),
			page=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN 1 ELSE billing_tasks.page END,
			total=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN -1 ELSE billing_tasks.total END,
			head_time=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN '' ELSE billing_tasks.head_time END,
			head_id=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN 0 ELSE billing_tasks.head_id END,
			scan_count=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN 0 ELSE billing_tasks.scan_count END,
			last_error=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN '' ELSE billing_tasks.last_error END,
			checkpoint_time=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN '' ELSE billing_tasks.checkpoint_time END,
			checkpoint_id=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN 0 ELSE billing_tasks.checkpoint_id END,
			checkpoint_hit=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN 0 ELSE billing_tasks.checkpoint_hit END,
			approximate=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN 0 ELSE billing_tasks.approximate END,
			next_at=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN excluded.next_at ELSE billing_tasks.next_at END,
			cursor_version=CASE WHEN billing_tasks.account_epoch<>excluded.account_epoch THEN billing_tasks.cursor_version+1 ELSE billing_tasks.cursor_version END,
			account_epoch=excluded.account_epoch`,
		accountID, model, day, accountID, billingTime(firstReadAt), billingTime(activeUntil), accountID); err != nil {
		return wrap("ensure billing task", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 扫描任务（FR-BILL-003/005）
// ---------------------------------------------------------------------------

// BillingTask 是一个 (账号, 模型, 业务日) 扫描任务及其游标（docs/plan-m2.md §2）。
type BillingTask struct {
	AccountID int64
	// AccountEpoch 是任务建立时账号的管理代次（FR-UP-012）：写入前必须与当前代次一致，
	// 否则返回 ErrManagementChanged（旧身份的迟到扫描不得写入新代次账目）。
	AccountEpoch   int64
	SiteID         int64
	Origin         string
	BaseURL        string
	Model          string
	Day            string
	Page           int
	PageSize       int
	Total          int
	HeadTime       time.Time
	HeadID         int64
	ScanCount      int
	NextAt         time.Time
	LastAt         time.Time
	LastError      string
	CheckpointTime time.Time
	CheckpointID   int64
	CheckpointHit  bool
	Approximate    bool
	CursorVersion  int64
	ActiveUntil    time.Time
}

const billingTaskSelect = `SELECT t.account_id, s.id, COALESCE(s.base_url,''), t.model, t.day,
	t.page, t.page_size, t.total, t.head_time, t.head_id, t.scan_count, t.next_at, t.last_at,
	t.last_error, t.checkpoint_time, t.checkpoint_id, t.checkpoint_hit, t.approximate,
	t.cursor_version, t.active_until, t.account_epoch
FROM billing_tasks t
JOIN accounts a ON a.id = t.account_id
JOIN sites s ON s.id = a.site_id`

func scanBillingTask(row rowScanner) (BillingTask, error) {
	var t BillingTask
	var baseURL, headTime, nextAt, lastAt, checkpointTime, activeUntil string
	if err := row.Scan(&t.AccountID, &t.SiteID, &baseURL, &t.Model, &t.Day,
		&t.Page, &t.PageSize, &t.Total, &headTime, &t.HeadID, &t.ScanCount, &nextAt, &lastAt,
		&t.LastError, &checkpointTime, &t.CheckpointID, &t.CheckpointHit, &t.Approximate,
		&t.CursorVersion, &activeUntil, &t.AccountEpoch); err != nil {
		return t, err
	}
	t.BaseURL = baseURL
	t.Origin = originOf(baseURL)
	t.HeadTime = parseBillingTime(headTime)
	t.NextAt = parseBillingTime(nextAt)
	t.LastAt = parseBillingTime(lastAt)
	t.CheckpointTime = parseBillingTime(checkpointTime)
	t.ActiveUntil = parseBillingTime(activeUntil)
	return t, nil
}

// DueBillingTasks 选出到期任务（≤limit，默认由 worker 传入 30）。
//
// 到期条件：next_at 已到；且任务仍活跃（活动窗口内 / 正在扫一轮 / 该范围仍有 pending 行）。
// 只读启用的 sub2api 账号/站点（启停是运行时判定，不级联写库）。
// 优先级：进行中的一轮（page>1 或有 head）优先，其次按 next_at 先后（FR-BILL-003/005）。
func (s *Store) DueBillingTasks(ctx context.Context, now time.Time, limit int) ([]BillingTask, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	nowText := billingTime(now)
	rows, err := s.db.QueryContext(ctx, billingTaskSelect+`
		WHERE t.next_at <> '' AND t.next_at <= ?
		  AND s.platform = 'sub2api' AND s.enabled = 1 AND a.enabled = 1
		  AND (t.active_until > ? OR t.page > 1 OR t.head_id <> 0 OR EXISTS(
			SELECT 1 FROM billing_pending p
			WHERE p.account_id = t.account_id AND p.model = t.model AND p.status = 'pending'
			  AND (p.day = t.day OR p.day = date(t.day, '-1 day'))))
		ORDER BY CASE WHEN t.page > 1 OR t.head_id <> 0 THEN 0 ELSE 1 END,
		         t.next_at, t.account_id, t.model, t.day
		LIMIT ?`, nowText, nowText, limit)
	if err != nil {
		return nil, wrap("due billing tasks", err)
	}
	defer rows.Close()
	out := make([]BillingTask, 0, limit)
	for rows.Next() {
		task, err := scanBillingTask(rows)
		if err != nil {
			return nil, wrap("scan billing task", err)
		}
		out = append(out, task)
	}
	return out, wrap("iterate billing tasks", rows.Err())
}

// GetBillingTask 读取单个任务的最新游标（worker 提交后写日志用）。
func (s *Store) GetBillingTask(ctx context.Context, accountID int64, model, day string) (BillingTask, error) {
	row := s.db.QueryRowContext(ctx, billingTaskSelect+`
		WHERE t.account_id = ? AND t.model = ? AND t.day = ?`, accountID, model, day)
	task, err := scanBillingTask(row)
	if err != nil {
		return task, wrap("get billing task", err)
	}
	return task, nil
}

// BillingPendingRow 是 billing_pending 一行的读取视图（采集侧诊断与测试断言用；
// 报表的只读查询在 report_*.go 按页面口径自行实现，不依赖该方法）。
type BillingPendingRow struct {
	RequestID  int64
	Sequence   int
	AccountID  int64
	SiteID     int64
	TokenID    int64
	Origin     string
	UpstreamID string
	Model      string
	Day        string
	QueuedAt   time.Time
	StartedAt  time.Time
	Status     string
	Billing    domain.UpstreamBilling
	MatchedAt  *time.Time
}

// GetBillingPending 读取一条对账行的当前状态与账单 JSON（FR-BILL-006/012）。
func (s *Store) GetBillingPending(ctx context.Context, requestID int64, sequence int) (BillingPendingRow, error) {
	var (
		row             BillingPendingRow
		queued, started string
		raw, matchedAt  sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT request_id, sequence, account_id, site_id, token_id, origin, upstream_id, model, day,
		       queued_at, started_at, status, billing, matched_at
		FROM billing_pending WHERE request_id=? AND sequence=?`, requestID, sequence).
		Scan(&row.RequestID, &row.Sequence, &row.AccountID, &row.SiteID, &row.TokenID, &row.Origin,
			&row.UpstreamID, &row.Model, &row.Day, &queued, &started, &row.Status, &raw, &matchedAt)
	if err != nil {
		return row, wrap("get billing pending", err)
	}
	row.QueuedAt = parseBillingTime(queued)
	row.StartedAt = parseBillingTime(started)
	if raw.Valid {
		if err := decodeJSON(raw.String, &row.Billing); err != nil {
			return row, wrap("decode billing pending JSON", err)
		}
	}
	if matchedAt.Valid && matchedAt.String != "" {
		if t := parseBillingTime(matchedAt.String); !t.IsZero() {
			row.MatchedAt = &t
		}
	}
	return row, nil
}

// BillingReadCount 返回某账号（accountID>0）或某同源（origin!=""）在 since 之后写入的
// 读取审计条数。仅用于采集侧诊断与预算断言；报表只读路径不调用它、也不修改它（FR-BILL-020）。
func (s *Store) BillingReadCount(ctx context.Context, accountID int64, origin string, since time.Time) (int, error) {
	var n int
	var err error
	switch {
	case accountID > 0:
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_reads WHERE account_id=? AND at > ?`,
			accountID, billingTime(since)).Scan(&n)
	case origin != "":
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_reads WHERE origin=? AND at > ?`,
			origin, billingTime(since)).Scan(&n)
	default:
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_reads WHERE at > ?`,
			billingTime(since)).Scan(&n)
	}
	return n, wrap("count billing reads", err)
}

// ---------------------------------------------------------------------------
// 预算与门（FR-BILL-003/007）
// ---------------------------------------------------------------------------

func billingOriginScope(origin string) string { return "origin:" + origin }
func billingAccountScope(accountID int64) string {
	return "account:" + strconv.FormatInt(accountID, 10)
}

// ReserveBillingRead 在联网前扣减预算（FR-BILL-003）：
//
//	账号 12 次/小时、同源 30 次/小时；先写 billing_reads 再联网，失败也计次。
//
// 返回 false 表示被门（paused/cooldown/页间隔）或预算挡住：不联网、不计错误。
// 预算不足时把对应门与任务的 next_at 推到「本小时首读 + 3600s」。
// 成功时把 origin/account 两个门的 next_at 设为 now + pageGap + jitter（相邻分页最小间隔）。
func (s *Store) ReserveBillingRead(ctx context.Context, t BillingTask, now time.Time,
	pageGap, jitter time.Duration, accountBudget, originBudget int) (bool, error) {

	if pageGap < 0 {
		pageGap = 0
	}
	if jitter < 0 {
		jitter = 0
	}
	if accountBudget <= 0 {
		accountBudget = defaultBillingAccountBudget
	}
	if originBudget <= 0 {
		originBudget = defaultBillingOriginBudget
	}
	originScope := billingOriginScope(t.Origin)
	accountScope := billingAccountScope(t.AccountID)
	scopes := []string{originScope, accountScope}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, wrap("begin reserve billing read", err)
	}
	defer tx.Rollback()

	// 管理代次校验（FR-UP-012）：旧代次任务不得再扣预算、联网或推进门。
	if err := checkBillingEpoch(ctx, tx, t); err != nil {
		return false, err
	}

	for _, scope := range scopes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO billing_gates(scope) VALUES(?) ON CONFLICT(scope) DO NOTHING`, scope); err != nil {
			return false, wrap("ensure billing gate", err)
		}
		var nextAt, cooldown string
		var paused int
		if err := tx.QueryRowContext(ctx, `SELECT next_at, cooldown, paused FROM billing_gates WHERE scope=?`, scope).
			Scan(&nextAt, &cooldown, &paused); err != nil {
			return false, wrap("read billing gate", err)
		}
		next := parseBillingTime(nextAt)
		cool := parseBillingTime(cooldown)
		if paused != 0 || next.After(now) || cool.After(now) {
			// 门在生效：不联网、不扣预算、不记错误（billing.page_waiting）。
			return false, wrap("commit billing gate check", tx.Commit())
		}
	}

	hourAgo := billingTime(now.Add(-time.Hour))
	var accountReads, originReads int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_reads WHERE account_id=? AND at > ?`, t.AccountID, hourAgo).Scan(&accountReads); err != nil {
		return false, wrap("count account billing reads", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_reads WHERE origin=? AND at > ?`, t.Origin, hourAgo).Scan(&originReads); err != nil {
		return false, wrap("count origin billing reads", err)
	}

	if accountReads >= accountBudget || originReads >= originBudget {
		// 预算不足：只推 next_at 到本小时首读 + 3600s，不是错误（FR-BILL-003）。
		var pushTask time.Time
		if accountReads >= accountBudget {
			first, err := firstBillingReadTx(ctx, tx, "account", t.AccountID, hourAgo)
			if err != nil {
				return false, err
			}
			push := first.Add(time.Hour)
			if err := pushBillingGateTx(ctx, tx, accountScope, push); err != nil {
				return false, err
			}
			if push.After(pushTask) {
				pushTask = push
			}
		}
		if originReads >= originBudget {
			first, err := firstBillingReadTx(ctx, tx, "origin", t.Origin, hourAgo)
			if err != nil {
				return false, err
			}
			push := first.Add(time.Hour)
			if err := pushBillingGateTx(ctx, tx, originScope, push); err != nil {
				return false, err
			}
			if push.After(pushTask) {
				pushTask = push
			}
		}
		if !pushTask.IsZero() {
			if err := pushBillingTaskNextAtTx(ctx, tx, t, billingTime(pushTask)); err != nil {
				return false, err
			}
		}
		return false, wrap("commit billing budget wait", tx.Commit())
	}

	// 先扣预算再联网（FR-BILL-003）：写入审计行；失败也会计次。
	if _, err := tx.ExecContext(ctx, `INSERT INTO billing_reads(origin, account_id, at) VALUES(?,?,?)`,
		t.Origin, t.AccountID, billingTime(now)); err != nil {
		return false, wrap("insert billing read", err)
	}
	// 相邻分页读的最小间隔：两个门同时推进，所有同源账号共享页间隔。
	nextGate := now.Add(pageGap + jitter)
	for _, scope := range scopes {
		if _, err := tx.ExecContext(ctx, `UPDATE billing_gates SET next_at=? WHERE scope=?`, billingTime(nextGate), scope); err != nil {
			return false, wrap("advance billing gate", err)
		}
	}
	// 48 小时前的读取审计清理（FR-BILL-003）。
	if _, err := tx.ExecContext(ctx, `DELETE FROM billing_reads WHERE at < ?`, billingTime(now.Add(-billingReadsTTL))); err != nil {
		return false, wrap("prune billing reads", err)
	}
	return true, wrap("commit billing read reserve", tx.Commit())
}

func firstBillingReadTx(ctx context.Context, tx *sql.Tx, column string, value any, since string) (time.Time, error) {
	query := `SELECT MIN(at) FROM billing_reads WHERE account_id=? AND at > ?`
	if column == "origin" {
		query = `SELECT MIN(at) FROM billing_reads WHERE origin=? AND at > ?`
	}
	var raw sql.NullString
	if err := tx.QueryRowContext(ctx, query, value, since).Scan(&raw); err != nil {
		return time.Time{}, wrap("first billing read", err)
	}
	first := parseBillingTime(raw.String)
	if first.IsZero() {
		// 预算已满却查不到首读：用当前时间兜底推进一小时，避免死循环。
		first = parseBillingTime(since)
	}
	return first, nil
}

func pushBillingGateTx(ctx context.Context, tx *sql.Tx, scope string, push time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO billing_gates(scope, next_at) VALUES(?,?)
		ON CONFLICT(scope) DO UPDATE SET next_at=MAX(billing_gates.next_at, excluded.next_at)`,
		scope, billingTime(push)); err != nil {
		return wrap("push billing gate", err)
	}
	return nil
}

func pushBillingTaskNextAtTx(ctx context.Context, tx *sql.Tx, t BillingTask, nextAt string) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE billing_tasks SET next_at=MAX(next_at, ?)
		WHERE account_id=? AND model=? AND day=?`, nextAt, t.AccountID, t.Model, t.Day); err != nil {
		return wrap("push billing task", err)
	}
	return nil
}

// BillingReadFailed 记录一次分页读取失败（FR-BILL-007）：
//
//	需要管理凭证 / 上游 401 → 账号 scope，15 分钟 + paused=1；
//	上游不可达 → 同源 scope，5min × 2^min(failures,5)（5/10/20/40/80/160 分钟）；
//	其它 → 同源 scope，至少 1 分钟；
//	同时把任务 next_at 推到冷却结束并写 last_error（原因码）。
//
// 调用方必须用 context.WithoutCancel 传入，保证即使请求上下文取消也能落状态。
func (s *Store) BillingReadFailed(ctx context.Context, t BillingTask, now time.Time,
	code string, retry time.Duration, pause bool) error {

	if code == "" {
		code = platform.UsageCodeUpstreamUnavailable
	}
	scope := billingOriginScope(t.Origin)
	if code == "management_credential_required" || code == platform.UsageCodeUpstreamUnauthorized {
		// 鉴权/凭证类失败只停该账号；同源其它账号不受牵连（FR-BILL-007/008）。
		scope = billingAccountScope(t.AccountID)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin billing read failure", err)
	}
	defer tx.Rollback()

	// 管理代次校验（FR-UP-012）：旧代次的失败不得写入新代次的门/任务。
	if err := checkBillingEpoch(ctx, tx, t); err != nil {
		return err
	}

	var failures int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(failures,0) FROM billing_gates WHERE scope=?`, scope).Scan(&failures); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wrap("read billing gate failures", err)
	}
	if retry < time.Minute {
		retry = time.Minute
	}
	if code == platform.UsageCodeUpstreamUnavailable {
		// 5/10/20/40/80/160 分钟封顶（FR-BILL-007）。
		retry = time.Duration(int64(1)<<min(failures, 5)) * 5 * time.Minute
	}
	cooldown := now.Add(retry)
	paused := 0
	if pause {
		paused = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO billing_gates(scope, cooldown, paused, last_error, failures) VALUES(?,?,?,?,1)
		ON CONFLICT(scope) DO UPDATE SET
			cooldown=excluded.cooldown, paused=excluded.paused,
			last_error=excluded.last_error, failures=billing_gates.failures+1`,
		scope, billingTime(cooldown), paused, code); err != nil {
		return wrap("upsert billing failure gate", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE billing_tasks SET next_at=?, last_at=?, last_error=?
		WHERE account_id=? AND model=? AND day=?`,
		billingTime(cooldown), billingTime(now), code, t.AccountID, t.Model, t.Day); err != nil {
		return wrap("mark billing task failed", err)
	}
	return wrap("commit billing read failure", tx.Commit())
}

// ---------------------------------------------------------------------------
// 分页提交：缓存 → 精确匹配 → 游标 CAS（FR-BILL-004/005/006）
// ---------------------------------------------------------------------------

// BillingPosition 是一个上游 usage 行的日志位置 (created_at, id)。
type BillingPosition struct {
	At time.Time
	ID int64
}

func (p BillingPosition) before(other BillingPosition) bool {
	if p.At.Before(other.At) {
		return true
	}
	if p.At.After(other.At) {
		return false
	}
	return p.ID < other.ID
}

// BillingTiming 是一次分页提交后下一轮/下一页的间隔（来自 billing.WorkerOptions）。
type BillingTiming struct {
	PageInterval  time.Duration
	RoundInterval time.Duration
	RoundGap      time.Duration
	Jitter        time.Duration
}

func (t BillingTiming) normalized() BillingTiming {
	if t.PageInterval < 0 {
		t.PageInterval = 0
	}
	if t.RoundInterval < 0 {
		t.RoundInterval = 0
	}
	if t.RoundGap < 0 {
		t.RoundGap = 0
	}
	if t.Jitter < 0 {
		t.Jitter = 0
	}
	return t
}

func (s *Store) billingFirstReadWait(schedule *domain.BillingSchedule) time.Duration {
	if schedule != nil {
		return time.Duration(schedule.FirstReadDelaySeconds)*time.Second + billingScheduleJitter(time.Duration(schedule.JitterSeconds)*time.Second)
	}
	return BillingFirstReadDelay() + billingScheduleJitter(s.billingFirstReadJitter)
}

func billingScheduleJitter(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)+1))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64())
}

// BillingPageInput 是提交一页时除上游记录外的上下文。
//
// PreviousLast 是同一轮上一页的最后一条位置，用于识别"整页重叠"（新行插在头部导致
// 本页与上一页完全重复）：本页最旧位置没有比它更旧 → 只标 approximate，不重开本轮
// （FR-BILL-005）。它由 worker 记忆；进程重启后缺失时按"有进展"处理（不误报）。
type BillingPageInput struct {
	Timing       BillingTiming
	PreviousLast *BillingPosition
}

// BillingMatch 是一条业务尝试的对账成功记录（事务提交后由 worker 记
// billing.request_matched；FR-BILL-012：回滚不会留下"已匹配"日志）。
type BillingMatch struct {
	RequestID     int64
	Sequence      int
	AccountID     int64
	UpstreamID    string // "client:<id>"，日志里只输出其哈希（billing_ref）
	ExternalID    string // 上游 usage 行 ID
	CostSource    string
	CostPresent   bool
	InputTokens   *int64
	OutputTokens  *int64
	CacheRead     *int64
	CacheCreation *int64
	MatchedAt     time.Time
}

// BillingPageOutcome 是一次分页提交的结果（全部在事务提交后才可对外记录日志）。
type BillingPageOutcome struct {
	Task         BillingTask
	LastPosition *BillingPosition
	Matched      []BillingMatch
	ProbeMatched []ProbeBillingMatch
}

// BillingMatchOutcome 是一次本地匹配（不做上游读取）的结果。
type BillingMatchOutcome struct {
	Matched      []BillingMatch
	ProbeMatched []ProbeBillingMatch
}

// cachedBillingValues 是 billing_ledger.record 的缓存体：只保留对账/定价需要的字段，
// 不保存上游原始报文、凭证或账号对象（NFR-SEC-010）。金额为 nil 表示上游未提供。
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
	ImageInput           *int64  `json:",omitempty"`
	ImageOutput          *int64  `json:",omitempty"`
	LongContext          *bool   `json:",omitempty"`
	ServiceTier          string  `json:",omitempty"`
	BillingMode          string  `json:",omitempty"`
}

// ApplyBillingPage 原子提交一页上游 usage（FR-BILL-004/005/006/012）：
//
//	校验页几何与行级严格条件 → 缓存账本行 → 精确 ID 匹配（业务 + 探测）→
//	推进/重开游标（AND cursor_version=? 做 CAS）→ 重置失败计数 → 提交。
//
// 页合法性、模型/业务日/严格倒序任何一项不满足都拒绝整页；检查点被并发修改返回
// ErrBillingCursorConflict。金额只来自上游账单，不触碰本地额度/价格（两套账）。
func (s *Store) ApplyBillingPage(ctx context.Context, t BillingTask, records []domain.Sub2APIUsageRecord,
	total int, now time.Time, in BillingPageInput) (BillingPageOutcome, error) {

	out := BillingPageOutcome{}
	// 分页几何（FR-BILL-004）：与上游适配层同一套规则，持久层再做一次防御校验。
	if t.Page < 1 || t.PageSize < 1 || t.PageSize > 100 || total < 0 || len(records) > t.PageSize ||
		len(records) != min(t.PageSize, max(0, total-(t.Page-1)*t.PageSize)) {
		return out, fmt.Errorf("%w: page geometry", ErrBillingInvalidPage)
	}
	timing := in.Timing.normalized()

	// 行级严格校验：id>0、created_at 可解析且年份 2000–2200、模型一致（大小写不敏感）、
	// 业务日一致、页内 ID 唯一、严格 (created_at,id) 倒序。
	type positioned struct {
		rec domain.Sub2APIUsageRecord
		pos BillingPosition
	}
	items := make([]positioned, 0, len(records))
	seen := make(map[int64]struct{}, len(records))
	for i, rec := range records {
		if rec.ID <= 0 {
			return out, fmt.Errorf("%w: non-positive usage id", ErrBillingInvalidPage)
		}
		at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.CreatedAt))
		if err != nil || at.Year() < 2000 || at.Year() > 2200 {
			return out, fmt.Errorf("%w: invalid usage created_at", ErrBillingInvalidPage)
		}
		if !strings.EqualFold(strings.TrimSpace(rec.Model), t.Model) {
			return out, fmt.Errorf("%w: usage model mismatch", ErrBillingInvalidPage)
		}
		if billingDay(at) != t.Day {
			return out, fmt.Errorf("%w: usage day mismatch", ErrBillingInvalidPage)
		}
		if _, dup := seen[rec.ID]; dup {
			return out, fmt.Errorf("%w: duplicate usage id", ErrBillingInvalidPage)
		}
		seen[rec.ID] = struct{}{}
		pos := BillingPosition{At: at.UTC(), ID: rec.ID}
		// 严格 (created_at,id) 倒序：后一行必须严格更旧（时间更早，或同时间 ID 更小）。
		if i > 0 && !pos.before(items[i-1].pos) {
			return out, fmt.Errorf("%w: usage rows not strictly descending", ErrBillingInvalidPage)
		}
		items = append(items, positioned{rec: rec, pos: pos})
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, wrap("begin billing page", err)
	}
	defer tx.Rollback()

	// 管理代次校验（FR-UP-012）：旧代次任务不得把迟到页写入新代次账目/游标。
	if err := checkBillingEpoch(ctx, tx, t); err != nil {
		return out, err
	}

	if err := pruneBillingLedgerTx(ctx, tx, now); err != nil {
		return out, err
	}

	// 冻结本轮头部：第 1 页第一条；后续页沿用任务上的 head（FR-BILL-005）。
	head := BillingPosition{At: t.HeadTime, ID: t.HeadID}
	if t.Page == 1 {
		head = BillingPosition{}
		if len(items) > 0 {
			head = items[0].pos
		}
	}

	hit := false
	var pageLast *BillingPosition
	for _, item := range items {
		// 命中旧检查点需 (time,id) 双字段同时相等（FR-BILL-005）。
		if t.CheckpointID != 0 && item.pos.ID == t.CheckpointID && item.pos.At.Equal(t.CheckpointTime) {
			hit = true
		}
		if err := cacheBillingRecordTx(ctx, tx, t.AccountID, item.rec, item.pos, now); err != nil {
			return out, err
		}
		pos := item.pos
		pageLast = &pos
	}

	// 精确 ID 匹配（业务尝试 + 探测事件）；与游标更新同一事务（FR-BILL-006/012）。
	matched, err := matchBillingCacheTx(ctx, tx, now)
	if err != nil {
		return out, err
	}
	probeMatched, err := matchProbeBillingTx(ctx, tx, now)
	if err != nil {
		return out, err
	}
	if err := pruneBillingLedgerTx(ctx, tx, now); err != nil {
		return out, err
	}

	// 游标推进（FR-BILL-005）。
	checkpointTime, checkpointID := t.CheckpointTime, t.CheckpointID
	page, scans, nextTotal := t.Page+1, t.ScanCount, total
	nextAt := now.Add(timing.PageInterval + timing.Jitter)
	approximate := t.Approximate
	lastError := ""
	end := t.Page*t.PageSize >= total
	drift := t.Page > 1 && total < t.Total && !hit
	complete := hit || (end && t.CheckpointID == 0 && !drift)
	// 整页重叠：本页最旧位置没有比上一页最旧位置更旧 → 没有推进（FR-BILL-005）。
	progressed := true
	if t.Page > 1 && in.PreviousLast != nil {
		progressed = pageLast != nil && pageLast.before(*in.PreviousLast)
	}

	switch {
	case complete:
		// 检查点单调前进到冻结头部，绝不回退（FR-BILL-005）。
		if head.ID != 0 {
			oldCheckpoint := BillingPosition{At: checkpointTime, ID: checkpointID}
			if checkpointID == 0 || oldCheckpoint.before(head) {
				checkpointTime, checkpointID = head.At, head.ID
			}
		}
		page, nextTotal, scans = 1, -1, scans+1
		head = BillingPosition{}
		nextAt = now.Add(timing.RoundInterval + timing.Jitter)
	case drift:
		// 总数变少且未命中：重开本轮并标 approximate（FR-BILL-005）。
		page, nextTotal = 1, -1
		head = BillingPosition{}
		approximate = true
	case end:
		// 到末页仍没命中旧检查点：checkpoint_missing，+30 分钟（可配）。
		page, nextTotal = 1, -1
		head = BillingPosition{}
		approximate, lastError = true, "checkpoint_missing"
		nextAt = now.Add(timing.RoundGap + timing.Jitter)
	default:
		if t.Page > 1 && !progressed {
			// 整页可能被新插入的行顶掉：只标 approximate，继续向更旧页扫（不重开本轮）。
			approximate = true
		}
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE billing_tasks SET page=?, page_size=?, total=?, head_time=?, head_id=?,
			scan_count=?, next_at=?, last_at=?, last_error=?, checkpoint_time=?, checkpoint_id=?,
			checkpoint_hit=?, approximate=?, cursor_version=cursor_version+1
		WHERE account_id=? AND model=? AND day=? AND page=? AND page_size=? AND cursor_version=?`,
		page, t.PageSize, nextTotal, billingTime(head.At), head.ID,
		scans, billingTime(nextAt), billingTime(now), lastError, billingTime(checkpointTime), checkpointID,
		boolInt(hit), boolInt(approximate),
		t.AccountID, t.Model, t.Day, t.Page, t.PageSize, t.CursorVersion)
	if err != nil {
		return out, wrap("update billing task cursor", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return out, wrap("billing cursor rows affected", err)
	} else if n != 1 {
		// CAS 失败：检查点被并发修改（例如操作员改了页大小），整页回滚。
		return out, ErrBillingCursorConflict
	}
	// 一次成功提交清掉同源/账号门的失败计数与原因（暂停仍由 paused 控制，恢复只走显式路径）。
	if _, err := tx.ExecContext(ctx, `UPDATE billing_gates SET failures=0, last_error='' WHERE scope IN (?,?)`,
		billingOriginScope(t.Origin), billingAccountScope(t.AccountID)); err != nil {
		return out, wrap("reset billing gate failures", err)
	}
	if err := tx.Commit(); err != nil {
		return out, wrap("commit billing page", err)
	}

	out.Matched = matched
	out.ProbeMatched = probeMatched
	out.LastPosition = pageLast
	out.Task = t
	out.Task.Page = page
	out.Task.Total = nextTotal
	out.Task.HeadTime = head.At
	out.Task.HeadID = head.ID
	out.Task.ScanCount = scans
	out.Task.NextAt = nextAt
	out.Task.LastAt = now
	out.Task.LastError = lastError
	out.Task.CheckpointTime = checkpointTime
	out.Task.CheckpointID = checkpointID
	out.Task.CheckpointHit = hit
	out.Task.Approximate = approximate
	out.Task.CursorVersion = t.CursorVersion + 1
	return out, nil
}

// cacheBillingRecordTx 把一条上游 usage 行写入账本缓存（FR-BILL-006）：
// 只缓存带合法 client: 关联 ID 的行；已匹配过的 (账号, 外部行 ID) 不再入缓存。
// 同一 (账号, 外部行 ID) 若被上游以不同 request_id/model 重复给出 → 标 conflicted，保留旧值。
func cacheBillingRecordTx(ctx context.Context, tx *sql.Tx, accountID int64, rec domain.Sub2APIUsageRecord,
	pos BillingPosition, now time.Time) error {

	clientID, ok := strings.CutPrefix(rec.RequestID, "client:")
	if !ok || !platform.ValidCorrelationID(clientID) {
		return nil
	}
	model := strings.ToLower(strings.TrimSpace(rec.Model))
	v := cachedBillingValues{
		Input: rec.InputTokens, Output: rec.OutputTokens,
		CacheRead: rec.CacheReadTokens, CacheCreation: rec.CacheCreationTokens,
		InputCostUSD: rec.InputCostUSD, OutputCostUSD: rec.OutputCostUSD,
		CacheReadCostUSD: rec.CacheReadCostUSD, CacheCreationCostUSD: rec.CacheCreationCostUSD,
		ActualCostUSD: rec.ActualCostUSD, ListedCostUSD: rec.ListedCostUSD,
		RateMultiplier: rec.RateMultiplier, QuotaUnits: rec.QuotaUnits,
		ImageInput: rec.ImageInputTokens, ImageOutput: rec.ImageOutputTokens,
		LongContext: rec.LongContextBillingApplied,
		ServiceTier: rec.ServiceTier, BillingMode: rec.BillingMode,
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return wrap("encode billing ledger record", err)
	}
	externalID := strconv.FormatInt(rec.ID, 10)
	// 已匹配判定按管理代次判断（FR-UP-012）：旧代次已匹配的行不阻止新代次缓存同一外部行 ID。
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO billing_ledger(account_id, external_id, request_id, model, record, expires_at)
		SELECT ?,?,?,?,?,?
		WHERE NOT EXISTS(SELECT 1 FROM billing_matches
			WHERE account_id=? AND external_id=?
			  AND account_epoch=COALESCE((SELECT management_epoch FROM accounts WHERE id=?),0))
		ON CONFLICT(account_id, external_id) DO UPDATE SET
			conflicted=CASE WHEN billing_ledger.request_id<>excluded.request_id
				OR billing_ledger.model<>excluded.model THEN 1 ELSE billing_ledger.conflicted END,
			record=CASE WHEN billing_ledger.request_id=excluded.request_id
				AND billing_ledger.model=excluded.model THEN excluded.record ELSE billing_ledger.record END`,
		accountID, externalID, rec.RequestID, model, string(raw), billingTime(now.Add(billingCacheTTL)),
		accountID, externalID, accountID); err != nil {
		return wrap("cache billing ledger record", err)
	}
	return nil
}

// matchBillingCacheTx 把账本缓存中已读到的行对回本地 pending 尝试（FR-BILL-006）：
//
//	按 (account_id, upstream_id=request_id, model) 精确关联；
//	要求缓存未过期、未冲突、该 request_id+model 只有 1 条 pending 且只有 1 条账本、
//	尚未匹配。
//
// 命中后：插入 billing_matches、置 status='matched' 并写 billing JSON（含 Derived 费用与
// costCheck）、写 matched_at、删除账本缓存行、写 token_log_rates 实测倍率。
// 循环到没有可匹配项为止（LIMIT 100/批）；返回本次匹配清单，提交后由 worker 记日志。
func matchBillingCacheTx(ctx context.Context, tx *sql.Tx, now time.Time) ([]BillingMatch, error) {
	matched := make([]BillingMatch, 0)
	nowText := billingTime(now)
	for {
		// 代次隔离（FR-UP-012）：只匹配"任务/待对账行代次 == 账号当前代次"的 pending；
		// 已匹配判定与计数都带 account_epoch，旧代次匹配不会阻止新代次对账。
		rows, err := tx.QueryContext(ctx, `
			SELECT l.account_id, l.external_id, l.request_id, l.record,
			       p.request_id, p.sequence, p.started_at, p.account_epoch,
			       (SELECT a.token_id FROM proxy_attempts a
			        WHERE a.request_id=p.request_id AND a.sequence=p.sequence)
			FROM billing_ledger l
			JOIN billing_pending p ON p.account_id=l.account_id
				AND p.upstream_id=l.request_id AND p.model=l.model
			JOIN accounts ac ON ac.id=l.account_id AND ac.management_epoch=p.account_epoch
			WHERE p.status='pending' AND l.expires_at > ? AND l.conflicted=0
			  AND (SELECT COUNT(*) FROM billing_pending b
			       WHERE b.account_id=l.account_id AND b.account_epoch=p.account_epoch
			         AND b.upstream_id=l.request_id AND b.model=l.model)=1
			  AND (SELECT COUNT(*) FROM billing_ledger b
			       WHERE b.account_id=l.account_id AND b.request_id=l.request_id AND b.model=l.model)=1
			  AND NOT EXISTS(SELECT 1 FROM billing_matches m
			       WHERE (m.account_id=p.account_id AND m.account_epoch=p.account_epoch
			              AND m.external_id=l.external_id)
			          OR (m.request_id=p.request_id AND m.sequence=p.sequence))
			ORDER BY l.expires_at, l.account_id, l.external_id
			LIMIT 100`, nowText)
		if err != nil {
			return nil, wrap("select billing matches", err)
		}
		type candidate struct {
			accountID  int64
			externalID string
			upstreamID string
			raw        string
			requestID  int64
			sequence   int
			startedAt  string
			epoch      int64
			tokenID    sql.NullInt64
		}
		candidates := make([]candidate, 0, 100)
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.accountID, &c.externalID, &c.upstreamID, &c.raw,
				&c.requestID, &c.sequence, &c.startedAt, &c.epoch, &c.tokenID); err != nil {
				rows.Close()
				return nil, wrap("scan billing match candidate", err)
			}
			candidates = append(candidates, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, wrap("iterate billing match candidates", err)
		}
		rows.Close()
		if len(candidates) == 0 {
			return matched, nil
		}

		for _, c := range candidates {
			var v cachedBillingValues
			if err := json.Unmarshal([]byte(c.raw), &v); err != nil {
				return nil, wrap("decode cached billing record", err)
			}
			b := buildMatchedBilling(v, c.upstreamID)
			data, err := json.Marshal(b)
			if err != nil {
				return nil, wrap("encode matched billing", err)
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO billing_matches(request_id, sequence, account_id, external_id, matched_at, account_epoch)
				VALUES(?,?,?,?,?,?)`,
				c.requestID, c.sequence, c.accountID, c.externalID, nowText, c.epoch); err != nil {
				return nil, wrap("insert billing match", err)
			}
			res, err := tx.ExecContext(ctx, `
				UPDATE billing_pending SET status='matched', billing=?, matched_at=?
				WHERE request_id=? AND sequence=? AND status='pending' AND account_epoch=?`,
				string(data), nowText, c.requestID, c.sequence, c.epoch)
			if err != nil {
				return nil, wrap("update billing pending matched", err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return nil, wrap("billing pending rows affected", err)
			} else if n != 1 {
				return nil, fmt.Errorf("billing pending row changed while matching")
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM billing_ledger WHERE account_id=? AND external_id=?`,
				c.accountID, c.externalID); err != nil {
				return nil, wrap("delete matched billing ledger", err)
			}
			// 匹配成功的行同时是该 Key 的实测倍率证据（FR-BILL-006；漂移门不在本波，GAP-M2-04）。
			if c.tokenID.Valid && c.tokenID.Int64 > 0 {
				if rate, ok := ledgerRate(v); ok {
					occurred := parseBillingTime(c.startedAt)
					if occurred.IsZero() {
						occurred = now
					}
					if _, err := tx.ExecContext(ctx, `
						INSERT INTO token_log_rates(token_id, rate, occurred_at, matched_at, request_id)
						VALUES(?,?,?,?,?)`,
						c.tokenID.Int64, rate, billingTime(occurred), nowText, c.requestID); err != nil {
						return nil, wrap("record token log rate", err)
					}
				}
			}
			matched = append(matched, BillingMatch{
				RequestID:     c.requestID,
				Sequence:      c.sequence,
				AccountID:     c.accountID,
				UpstreamID:    c.upstreamID,
				ExternalID:    c.externalID,
				CostSource:    b.CostSource,
				CostPresent:   b.ActualCostUSD != nil,
				InputTokens:   b.InputTokens,
				OutputTokens:  b.OutputTokens,
				CacheRead:     b.CacheReadTokens,
				CacheCreation: b.CacheCreationTokens,
				MatchedAt:     now,
			})
		}
	}
}

// buildMatchedBilling 把账本缓存值还原为匹配后的 UpstreamBilling（FR-BILL-006/013）：
//
//   - 上游报的金额永不被改写；缺失的总额由四段之和补齐，缺失的实际费用由
//     标准费用 × 倍率补齐（DeriveBillingCost，并设置 costCheck）；
//   - 仍无实际费用时，才退回 quota 换算并标 cost_source=quota_derived；
//   - RequestID 与 upstream_id 同值（client:<id>）。
func buildMatchedBilling(v cachedBillingValues, upstreamID string) domain.UpstreamBilling {
	b := domain.UpstreamBilling{
		Status:                    domain.BillingStatusMatched,
		Source:                    domain.BillingSourceSub2APIUsageLog,
		RequestID:                 upstreamID,
		ActualCostUSD:             v.ActualCostUSD,
		ListedCostUSD:             v.ListedCostUSD,
		InputCostUSD:              v.InputCostUSD,
		OutputCostUSD:             v.OutputCostUSD,
		CacheReadCostUSD:          v.CacheReadCostUSD,
		CacheCreationCostUSD:      v.CacheCreationCostUSD,
		RateMultiplier:            v.RateMultiplier,
		InputTokens:               v.Input,
		OutputTokens:              v.Output,
		CacheReadTokens:           v.CacheRead,
		CacheCreationTokens:       v.CacheCreation,
		ImageInputTokens:          v.ImageInput,
		ImageOutputTokens:         v.ImageOutput,
		QuotaUnits:                v.QuotaUnits,
		CostSource:                domain.CostSourceActual,
		LongContextBillingApplied: v.LongContext,
		ServiceTier:               v.ServiceTier,
		BillingMode:               v.BillingMode,
	}
	domain.DeriveBillingCost(&b)
	if b.ActualCostUSD == nil && v.QuotaUnits != nil {
		// 额度换算只作最后兜底，并明确标注来源（FR-BILL-014 的 quotaDerived）。
		quota := new(big.Rat).SetFrac(big.NewInt(*v.QuotaUnits), big.NewInt(billingQuotaUnitsPerUSD))
		text := domain.CostText(quota)
		b.ActualCostUSD = &text
		b.CostSource = domain.CostSourceQuotaDerived
	}
	return b
}

// ledgerRate 取一条账本行的实测倍率：上游发布的 rate_multiplier 优先；
// 否则用 actual ÷ listed（仅当 listed>0）；都没有则返回 false（不覆盖已知倍率）。
// 全程 big.Rat，不经过 float；输出为规范化十进制字符串。
func ledgerRate(v cachedBillingValues) (string, bool) {
	if v.RateMultiplier != nil {
		if r, ok := domain.ParseCost(v.RateMultiplier); ok {
			return domain.CostText(r), true
		}
	}
	if v.ActualCostUSD != nil && v.ListedCostUSD != nil {
		actual, okA := domain.ParseCost(v.ActualCostUSD)
		listed, okL := domain.ParseCost(v.ListedCostUSD)
		if okA && okL && listed.Sign() > 0 {
			return domain.CostText(new(big.Rat).Quo(actual, listed)), true
		}
	}
	return "", false
}

// MatchCachedBilling 只读本地库（不再联网）执行一次匹配：清理过期账本、把已缓存行
// 对回业务尝试与探测事件（FR-BILL-006；探测写回见 probe_billing.go）。
// 返回本次匹配清单，提交后由 worker 记日志；不改变任何预算/门状态。
func (s *Store) MatchCachedBilling(ctx context.Context, now time.Time) (BillingMatchOutcome, error) {
	out := BillingMatchOutcome{}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, wrap("begin cached billing match", err)
	}
	defer tx.Rollback()
	if err := pruneBillingLedgerTx(ctx, tx, now); err != nil {
		return out, err
	}
	matched, err := matchBillingCacheTx(ctx, tx, now)
	if err != nil {
		return out, err
	}
	probeMatched, err := matchProbeBillingTx(ctx, tx, now)
	if err != nil {
		return out, err
	}
	if err := pruneBillingLedgerTx(ctx, tx, now); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, wrap("commit cached billing match", err)
	}
	out.Matched = matched
	out.ProbeMatched = probeMatched
	return out, nil
}

// CleanupBilling 清理过期账本、缓存上限外行与 48 小时前的读取审计（FR-BILL-003/007）。
func (s *Store) CleanupBilling(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin billing cleanup", err)
	}
	defer tx.Rollback()
	if err := pruneBillingLedgerTx(ctx, tx, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM billing_reads WHERE at < ?`, billingTime(now.Add(-billingReadsTTL))); err != nil {
		return wrap("prune billing reads", err)
	}
	return wrap("commit billing cleanup", tx.Commit())
}

// pruneBillingLedgerTx 清理账本缓存（FR-BILL-003 §7 / FR-BILL-006）：
// 过期行、非 client: 行、已匹配行，以及超出每账号 2000 条/2 MiB 与全局 10000 条/8 MiB 的行。
// 上限用 SQLite 窗口函数在库内裁剪，不把整张缓存读进内存。
func pruneBillingLedgerTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM billing_ledger WHERE expires_at <= ? OR substr(request_id, 1, 7) <> 'client:'`,
		billingTime(now)); err != nil {
		return wrap("prune expired billing ledger", err)
	}
	// 已匹配行按 (账号, 外部行 ID, 当前代次) 判断（FR-UP-012）：旧代次匹配保留供审计，
	// 不阻止新代次缓存同一外部行 ID。
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM billing_ledger WHERE EXISTS(
			SELECT 1 FROM billing_matches m
			WHERE m.account_id = billing_ledger.account_id AND m.external_id = billing_ledger.external_id
			  AND m.account_epoch = COALESCE((SELECT management_epoch FROM accounts WHERE id=m.account_id),0))`); err != nil {
		return wrap("prune matched billing ledger", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM billing_ledger WHERE rowid IN (SELECT rid FROM (
			SELECT rowid rid,
			       ROW_NUMBER() OVER(PARTITION BY account_id ORDER BY expires_at DESC, external_id DESC) n,
			       SUM(length(CAST(record AS BLOB)) + length(CAST(request_id AS BLOB)) + length(CAST(model AS BLOB)) + 64)
			           OVER(PARTITION BY account_id ORDER BY expires_at DESC, external_id DESC ROWS UNBOUNDED PRECEDING) bytes
			FROM billing_ledger) WHERE n > ? OR bytes > ?)`,
		billingCacheAccountRows, billingCacheAccountBytes); err != nil {
		return wrap("prune per-account billing cache", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM billing_ledger WHERE rowid IN (SELECT rid FROM (
			SELECT rowid rid,
			       ROW_NUMBER() OVER(ORDER BY expires_at DESC, account_id, external_id DESC) n,
			       SUM(length(CAST(record AS BLOB)) + length(CAST(request_id AS BLOB)) + length(CAST(model AS BLOB)) + 64)
			           OVER(ORDER BY expires_at DESC, account_id, external_id DESC ROWS UNBOUNDED PRECEDING) bytes
			FROM billing_ledger) WHERE n > ? OR bytes > ?)`,
		billingCacheGlobalRows, billingCacheGlobalBytes); err != nil {
		return wrap("prune global billing cache", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 选项 / 恢复（docs/plan-m2.md §3.3 冻结签名；FR-BILL-008/011）
// ---------------------------------------------------------------------------

// GetBillingOptions 返回账号的页大小选项；未设置/非法时返回默认 20（FR-BILL-011）。
func (s *Store) GetBillingOptions(ctx context.Context, accountID int64) (int, error) {
	var size int
	err := s.db.QueryRowContext(ctx, `SELECT page_size FROM billing_options WHERE account_id=?`, accountID).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 20, nil
	}
	if err != nil {
		return 20, wrap("get billing options", err)
	}
	if !validBillingPageSize(size) {
		return 20, nil
	}
	return size, nil
}

func validBillingPageSize(size int) bool {
	for _, allowed := range domain.BillingPageSizes {
		if size == allowed {
			return true
		}
	}
	return false
}

// SetBillingOptions 保存账号页大小（只允许 20/50/100，否则 *domain.ValidationError
// 携带 invalid_page_size；FR-BILL-011）。
//
// 仅当值真的变化时重置该账号任务：page=1、total=-1、head 清空、checkpoint_* 清零、
// cursor_version+1，并把任务 page_size 更新为新值。值相同则幂等、不重置游标。
func (s *Store) SetBillingOptions(ctx context.Context, accountID int64, pageSize int) error {
	if !validBillingPageSize(pageSize) {
		return domain.Invalid(domain.CodeInvalidPageSize, "页大小只允许 20、50 或 100")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin set billing options", err)
	}
	defer tx.Rollback()

	var current int
	err = tx.QueryRowContext(ctx, `SELECT page_size FROM billing_options WHERE account_id=?`, accountID).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wrap("read billing options", err)
	}
	if err == nil && current == pageSize {
		// 值未变化：不重置任何游标（FR-BILL-011）。
		return wrap("commit billing options", tx.Commit())
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO billing_options(account_id, page_size) VALUES(?,?)
		ON CONFLICT(account_id) DO UPDATE SET page_size=excluded.page_size`,
		accountID, pageSize); err != nil {
		return wrap("upsert billing options", err)
	}
	// 页几何变了：该账号所有使用其它页大小的任务重开一轮（保留已提交检查点的时间/ID 边界）。
	if _, err := tx.ExecContext(ctx, `
		UPDATE billing_tasks SET page=1, total=-1, head_time='', head_id=0,
			checkpoint_time='', checkpoint_id=0, checkpoint_hit=0, page_size=?,
			cursor_version=cursor_version+1
		WHERE account_id=? AND page_size<>?`, pageSize, accountID, pageSize); err != nil {
		return wrap("reset billing tasks for page size", err)
	}
	return wrap("commit billing options", tx.Commit())
}

// ResumeAccountBilling 操作员恢复该账号的采集（FR-BILL-008）：
// **只清 `account:<id>` 的 paused**（并清掉该 scope 的暂停原因），
// 保留冷却（cooldown）、页间隔（next_at）、失败计数与小时预算（billing_reads）。
// 幂等：没有暂停时为空操作。
func (s *Store) ResumeAccountBilling(ctx context.Context, accountID int64) error {
	if accountID <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE billing_gates SET paused=0, last_error=''
		WHERE scope=? AND paused<>0`, billingAccountScope(accountID))
	return wrap("resume account billing", err)
}
