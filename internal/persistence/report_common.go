package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// 本文件是金额/价格/缓存三类报表与采集状态的只读公共层
// （MH-SPEC-07 FR-BILL-013~034；docs/plan-m2.md §4）。
//
// 只读约束（FR-BILL-020）：这里的所有查询只读本地库，不调用上游、
// 不写 billing_reads、不修改任何账本/任务/预算。实现集中在 report_*.go，
// 与采集侧 billing_*.go 的写入路径分离。
//
// 金额一律精确十进制（*big.Rat），输出经 domain.CostText（18 位小数去尾零）；
// 未知保持 nil，真实 0 输出 "0"（FR-BILL-019）。

// 窗口与分页边界（docs/plan-m2.md §4.1 / §4.4）。
const (
	// ReportMaxWindowDays 是窗口最长天数（含首尾）。
	ReportMaxWindowDays = 31
	// ReportLookbackDays 是最早可查的「今日前 N 天」。
	ReportLookbackDays = 30
	// ReportTargetDelaySeconds 是补账目标延迟（FR-BILL-018：≤5 分钟）。
	ReportTargetDelaySeconds = 300
	// ReportDefaultPageSize 是明细默认页大小。
	ReportDefaultPageSize = 20
	// ReportMaxPageSize 是明细分页上限。
	ReportMaxPageSize = 100
	// ReportMaxPage 是页码上限（防御异常大页码）。
	ReportMaxPage = 1000000
	// ReportDefaultTrendLimit 是缓存趋势默认天数。
	ReportDefaultTrendLimit = 31
	// ReportMaxTrendLimit 是缓存趋势天数上限。
	ReportMaxTrendLimit = 100
)

// 报表参数错误哨兵：handler 据此映射 400 稳定错误码（docs/plan-m2.md §4.5）。
var (
	ErrReportInvalidRange      = errors.New("invalid report range")
	ErrReportInvalidFilter     = errors.New("invalid report filter")
	ErrReportInvalidPagination = errors.New("invalid report pagination")
	ErrReportInvalidLimit      = errors.New("invalid report limit")
)

func fmtReportInvalidPagination() error {
	return fmt.Errorf("%w: page 必须为正整数且 pageSize 在 1–%d 之间", ErrReportInvalidPagination, ReportMaxPageSize)
}

func fmtReportInvalidLimit() error {
	return fmt.Errorf("%w: limit 必须在 1–%d 之间", ErrReportInvalidLimit, ReportMaxTrendLimit)
}

// ReportFilter 是三类报表共用的窗口与筛选条件（docs/plan-m2.md §4.1）。
// Start/End 是业务时区自然日 YYYY-MM-DD；ID 为 0 表示不过滤。
type ReportFilter struct {
	Start     string
	End       string
	Model     string
	SiteID    int64
	AccountID int64
	TokenID   int64
	KeyID     int64
}

// Normalize 校验并规范化窗口与筛选（FR-BILL-017）。
//
// 口径：默认今日（start 空 → 今日；end 空 → start）；start≤end；end≤今日；
// start≥今日-30 天；跨度 ≤31 天。越界不静默截断，而是返回 ErrReportInvalidRange。
func (f ReportFilter) Normalize(now time.Time, loc *time.Location) (ReportFilter, error) {
	loc = reportLocation(loc)
	today := now.In(loc).Format("2006-01-02")
	startRaw := strings.TrimSpace(f.Start)
	endRaw := strings.TrimSpace(f.End)
	if startRaw == "" {
		startRaw = today
	}
	if endRaw == "" {
		endRaw = startRaw
	}
	start, err := reportParseDay(startRaw, loc)
	if err != nil {
		return f, fmt.Errorf("%w: start 必须是业务时区的 YYYY-MM-DD", ErrReportInvalidRange)
	}
	end, err := reportParseDay(endRaw, loc)
	if err != nil {
		return f, fmt.Errorf("%w: end 必须是业务时区的 YYYY-MM-DD", ErrReportInvalidRange)
	}
	if start.After(end) {
		return f, fmt.Errorf("%w: start 不能晚于 end", ErrReportInvalidRange)
	}
	todayDate, _ := reportParseDay(today, loc)
	if end.After(todayDate) {
		return f, fmt.Errorf("%w: end 不能晚于业务今日", ErrReportInvalidRange)
	}
	oldest := todayDate.AddDate(0, 0, -ReportLookbackDays)
	if start.Before(oldest) {
		return f, fmt.Errorf("%w: start 不能早于业务今日前 %d 天", ErrReportInvalidRange, ReportLookbackDays)
	}
	if reportDaysInclusive(start, end) > ReportMaxWindowDays {
		return f, fmt.Errorf("%w: 窗口不能超过 %d 天", ErrReportInvalidRange, ReportMaxWindowDays)
	}
	if f.SiteID < 0 || f.AccountID < 0 || f.TokenID < 0 || f.KeyID < 0 {
		return f, fmt.Errorf("%w: 记录编号必须为正整数", ErrReportInvalidFilter)
	}
	model := strings.ToLower(strings.TrimSpace(f.Model))
	if len(model) > 200 {
		return f, fmt.Errorf("%w: model 过长", ErrReportInvalidFilter)
	}
	f.Start, f.End, f.Model = start.Format("2006-01-02"), end.Format("2006-01-02"), model
	return f, nil
}

// canonicalReportFilter 把筛选模型名解析为规范模型名（FR-POOL-036）。
// 报表读取时同时把历史行/探测事件的原始模型名归一到同一规范名，不要求重写历史数据。
func (s *Store) canonicalReportFilter(ctx context.Context, f *ReportFilter) error {
	if f.Model == "" {
		return nil
	}
	resolver, err := s.ModelNameResolver(ctx)
	if err != nil {
		return err
	}
	f.Model = resolver.Canonical(f.Model)
	return nil
}

// reportLocation 在未注入业务时区时退回 UTC（展示口径可退化，服务不可挂）。
func reportLocation(loc *time.Location) *time.Location {
	if loc == nil {
		return time.UTC
	}
	return loc
}

// reportParseDay 解析业务时区的 YYYY-MM-DD，要求严格往返（拒绝 2026-1-1 等）。
func reportParseDay(raw string, loc *time.Location) (time.Time, error) {
	t, err := time.ParseInLocation("2006-01-02", raw, loc)
	if err != nil {
		return time.Time{}, err
	}
	if t.Format("2006-01-02") != raw {
		return time.Time{}, fmt.Errorf("non-canonical day %q", raw)
	}
	return t, nil
}

// reportDaysInclusive 统计 start..end 的自然日数。
func reportDaysInclusive(start, end time.Time) int {
	days := 0
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		days++
		if days > 400 {
			break
		}
	}
	return days
}

// reportDayList 返回窗口内全部业务日（升序）。
func reportDayList(f ReportFilter, loc *time.Location) ([]string, error) {
	loc = reportLocation(loc)
	start, err := reportParseDay(f.Start, loc)
	if err != nil {
		return nil, fmt.Errorf("%w: start 非法", ErrReportInvalidRange)
	}
	end, err := reportParseDay(f.End, loc)
	if err != nil {
		return nil, fmt.Errorf("%w: end 非法", ErrReportInvalidRange)
	}
	out := make([]string, 0, ReportMaxWindowDays)
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format("2006-01-02"))
	}
	return out, nil
}

// reportWindowRange 返回窗口的 UTC 起止（start 含，end 不含）。
func reportWindowRange(f ReportFilter, loc *time.Location) (time.Time, time.Time, error) {
	loc = reportLocation(loc)
	start, err := reportParseDay(f.Start, loc)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: start 非法", ErrReportInvalidRange)
	}
	end, err := reportParseDay(f.End, loc)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: end 非法", ErrReportInvalidRange)
	}
	return start.UTC(), end.AddDate(0, 0, 1).UTC(), nil
}

// reportWindow 构造窗口描述。
func reportWindow(f ReportFilter, loc *time.Location) domain.ConsumptionWindow {
	loc = reportLocation(loc)
	days := 0
	if start, err := reportParseDay(f.Start, loc); err == nil {
		if end, err := reportParseDay(f.End, loc); err == nil {
			days = reportDaysInclusive(start, end)
		}
	}
	return domain.ConsumptionWindow{Start: f.Start, End: f.End, Days: days, TimeZone: loc.String()}
}

// reportGeneratedAt 以业务时区偏移输出生成时间（RFC3339）。
func reportGeneratedAt(now time.Time, loc *time.Location) string {
	return now.In(reportLocation(loc)).Format(time.RFC3339)
}

// reportTimePtr 把存储的 UTC RFC3339 解析成业务时区时间；空/非法 → nil。
func reportTimePtr(raw string, loc *time.Location) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || t.IsZero() {
		return nil
	}
	local := t.In(reportLocation(loc))
	return &local
}

// reportTimeText 把时间以业务时区偏移渲染为 RFC3339；零值 → ""。
func reportTimeText(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return ""
	}
	return t.In(reportLocation(loc)).Format(time.RFC3339)
}

// reportTimeTextPtr 与 reportTimeText 相同，但零值返回 nil。
func reportTimeTextPtr(t time.Time, loc *time.Location) *string {
	if t.IsZero() {
		return nil
	}
	s := reportTimeText(t, loc)
	return &s
}

// reportParseTime 解析存储时间；非法/空返回零值时间。
func reportParseTime(raw string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}
	}
	return t
}

// ----------------------------- 金额与 token 小工具 -----------------------------

// reportRatText 输出精确十进制字符串（18 位小数去尾零）；nil 保持 nil。
func reportRatText(v *big.Rat) *string {
	if v == nil {
		return nil
	}
	s := domain.CostText(v)
	return &s
}

// reportAddRat 精确相加：跳过 nil；首次贡献复制，避免别名改写。
func reportAddRat(sum *big.Rat, v *big.Rat) *big.Rat {
	if v == nil {
		return sum
	}
	if sum == nil {
		return new(big.Rat).Set(v)
	}
	return sum.Add(sum, v)
}

// reportAmount 解析十进制金额；nil/非法/负数 → nil（未知）。
func reportAmount(raw *string) *big.Rat {
	v, ok := domain.ParseCost(raw)
	if !ok {
		return nil
	}
	return v
}

// reportRawAmount 返回规范化后的金额字符串（去尾零）；nil/非法 → nil。
func reportRawAmount(raw *string) *string {
	return reportRatText(reportAmount(raw))
}

// reportUnitPrice 计算「该类费用 ÷ 该类 token × 1,000,000」；缺一不可，返回 nil。
func reportUnitPrice(cost *big.Rat, tokens int64) *big.Rat {
	if cost == nil || tokens <= 0 {
		return nil
	}
	million := new(big.Rat).SetInt64(1000000)
	return new(big.Rat).Quo(new(big.Rat).Mul(cost, million), new(big.Rat).SetInt64(tokens))
}

// reportRatio 计算 a ÷ b；任一缺失或 b=0 → nil。
func reportRatio(a, b *big.Rat) *big.Rat {
	if a == nil || b == nil || b.Sign() == 0 {
		return nil
	}
	return new(big.Rat).Quo(a, b)
}

// reportTokens 过滤非法 token 计数（负数视为未知）。
func reportTokens(p *int64) *int64 {
	if p == nil || *p < 0 {
		return nil
	}
	v := *p
	return &v
}

// reportInt64 读取 token 计数；nil/负数按 0 参与整数求和（与「金额未知」不同，
// token 计数是整数累计字段，结构上不可为 null）。
func reportInt64(p *int64) int64 {
	if p == nil || *p < 0 {
		return 0
	}
	return *p
}

// reportTextTokens 返回扣除图片 token 后的文本 token（FR-BILL-022）。
func reportTextTokens(total, image *int64) int64 {
	if total == nil || *total <= 0 {
		return 0
	}
	if image == nil || *image <= 0 {
		return *total
	}
	if *image >= *total {
		return 0
	}
	return *total - *image
}

// ----------------------------- 名称兜底 -----------------------------

// 维度名称前缀（实体已删除时用 ID 兜底；不显示凭证）。
const (
	reportSitePrefix    = "站点"
	reportAccountPrefix = "账号"
	reportTokenPrefix   = "上游 Key"
	reportKeyPrefix     = "分发 Key"
)

// reportFallbackName 当实体已删/名称为空时用 ID 兜底；id=0 时返回空串。
func reportFallbackName(name, prefix string, id int64) string {
	name = strings.TrimSpace(name)
	if name != "" {
		return name
	}
	if id > 0 {
		return prefix + " #" + strconv.FormatInt(id, 10)
	}
	return ""
}

// reportJoinDetail 用 " / " 连接非空片段，避免出现 "站点 / " 这类悬空分隔。
func reportJoinDetail(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, " / ")
}

// ----------------------------- 账本行读取 -----------------------------

// reportRowSelect 读取 billing_pending 与名称/Key 关联。金额与 token 只来自
// billing JSON 本身，不联入任何本地价格估算（FR-BILL-013/021）。
// 名称缺失（实体已删）时由调用方用 ID 兜底；凭证永不读取。
const reportRowSelect = `SELECT p.request_id, p.sequence, p.account_id, p.site_id, p.token_id,
	p.model, p.day, p.status, p.queued_at, p.started_at, COALESCE(p.matched_at,''), p.billing,
	COALESCE(s.name,''), COALESCE(ac.name,''), COALESCE(t.name,''),
	COALESCE(r.key_id,0), COALESCE(k.policy,'')
FROM billing_pending p
LEFT JOIN sites s ON s.id = p.site_id
LEFT JOIN accounts ac ON ac.id = p.account_id
LEFT JOIN account_tokens t ON t.id = p.token_id
LEFT JOIN proxy_requests r ON r.id = p.request_id
LEFT JOIN downstream_keys k ON k.id = r.key_id
WHERE p.day >= ? AND p.day <= ?`

// reportRow 是一行对账账本及其解析后的精确数值。
type reportRow struct {
	RequestID int64
	Sequence  int
	AccountID int64
	SiteID    int64
	TokenID   int64
	KeyID     int64

	Model  string
	Day    string
	Status string

	QueuedAtRaw  string
	StartedAtRaw string
	MatchedAtRaw string
	BillingRaw   string

	SiteName    string
	AccountName string
	TokenName   string
	KeyName     string
	KeyPrefix   string

	Billing domain.UpstreamBilling

	// 金额与 token 按 [input, output, cacheRead, cacheCreation] 排列。
	Actual *big.Rat
	Listed *big.Rat
	Rate   *big.Rat
	Costs  [4]*big.Rat
	Tokens [4]*int64
	Image  [2]*int64

	// siteLabel/accountLabel/tokenLabel 是带 ID 兜底的展示名。
	siteLabel    string
	accountLabel string
	tokenLabel   string
	keyLabel     string
	keyDetail    string
}

// reportRowWhere 组装窗口与筛选条件（返回以 " AND " 开头的片段）。
func (f ReportFilter) reportRowWhere() (string, []any) {
	clause := ""
	args := make([]any, 0, 4)
	appendCond := func(cond string, arg any) {
		clause += " AND " + cond
		args = append(args, arg)
	}
	if f.SiteID > 0 {
		appendCond("p.site_id = ?", f.SiteID)
	}
	if f.AccountID > 0 {
		appendCond("p.account_id = ?", f.AccountID)
	}
	if f.TokenID > 0 {
		appendCond("p.token_id = ?", f.TokenID)
	}
	if f.KeyID > 0 {
		appendCond("r.key_id = ?", f.KeyID)
	}
	return clause, args
}

// reportLoadRows 读取窗口与筛选内的全部账本行（含各状态；按 request_id、sequence 排序，
// 保证聚合与窗口边缘取样可复现）。数据量小，按行读入内存精确聚合。
func (s *Store) reportLoadRows(ctx context.Context, f ReportFilter) ([]*reportRow, error) {
	clause, extra := f.reportRowWhere()
	args := append([]any{f.Start, f.End}, extra...)
	resolver, err := s.ModelNameResolver(ctx)
	if err != nil {
		return nil, err
	}
	filterModel := ""
	if strings.TrimSpace(f.Model) != "" {
		filterModel = resolver.Canonical(f.Model)
	}
	rows, err := s.db.QueryContext(ctx, reportRowSelect+clause+` ORDER BY p.request_id, p.sequence`, args...)
	if err != nil {
		return nil, wrap("load report rows", err)
	}
	defer rows.Close()
	out := make([]*reportRow, 0, 64)
	for rows.Next() {
		row, err := scanReportRow(rows.Scan)
		if err != nil {
			return nil, wrap("scan report row", err)
		}
		// FR-POOL-036：历史账本保留原始模型名，报表归一到规范名后再过滤/聚合。
		row.Model = resolver.Canonical(row.Model)
		if filterModel != "" && row.Model != filterModel {
			continue
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("iterate report rows", err)
	}
	return out, nil
}

// scanReportRow 扫描并解析一行账本；Key 策略只取名称/前缀用于展示。
func scanReportRow(scan func(...any) error) (*reportRow, error) {
	row := &reportRow{}
	var policyRaw string
	if err := scan(&row.RequestID, &row.Sequence, &row.AccountID, &row.SiteID, &row.TokenID,
		&row.Model, &row.Day, &row.Status, &row.QueuedAtRaw, &row.StartedAtRaw, &row.MatchedAtRaw, &row.BillingRaw,
		&row.SiteName, &row.AccountName, &row.TokenName,
		&row.KeyID, &policyRaw); err != nil {
		return nil, err
	}
	if strings.TrimSpace(policyRaw) != "" {
		var policy reportKeyPolicy
		if json.Unmarshal([]byte(policyRaw), &policy) == nil {
			row.KeyName, row.KeyPrefix = policy.Name, policy.Prefix
		}
	}
	row.parse()
	return row, nil
}

// reportKeyPolicy 只解析下游 Key 策略里的展示字段（名称/前缀），不保留策略细节。
type reportKeyPolicy struct {
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
}

// parse 解析账本 JSON 与精确金额/token；未知保持 nil。
func (r *reportRow) parse() {
	r.Model = strings.ToLower(strings.TrimSpace(r.Model))
	if raw := strings.TrimSpace(r.BillingRaw); raw != "" && raw != "{}" {
		_ = json.Unmarshal([]byte(raw), &r.Billing)
	}
	r.Actual = reportAmount(r.Billing.ActualCostUSD)
	r.Listed = reportAmount(r.Billing.ListedCostUSD)
	r.Rate = reportAmount(r.Billing.RateMultiplier)
	r.Costs = [4]*big.Rat{
		reportAmount(r.Billing.InputCostUSD),
		reportAmount(r.Billing.OutputCostUSD),
		reportAmount(r.Billing.CacheReadCostUSD),
		reportAmount(r.Billing.CacheCreationCostUSD),
	}
	r.Tokens = [4]*int64{
		reportTokens(r.Billing.InputTokens),
		reportTokens(r.Billing.OutputTokens),
		reportTokens(r.Billing.CacheReadTokens),
		reportTokens(r.Billing.CacheCreationTokens),
	}
	r.Image = [2]*int64{reportTokens(r.Billing.ImageInputTokens), reportTokens(r.Billing.ImageOutputTokens)}

	r.siteLabel = reportFallbackName(r.SiteName, reportSitePrefix, r.SiteID)
	r.accountLabel = reportFallbackName(r.AccountName, reportAccountPrefix, r.AccountID)
	r.tokenLabel = reportFallbackName(r.TokenName, reportTokenPrefix, r.TokenID)
	r.keyLabel = reportFallbackName(r.KeyName, reportKeyPrefix, r.KeyID)
	r.keyDetail = strings.TrimSpace(r.KeyPrefix)
}

// reportPauseReasonDefault 是暂停门没有 last_error 时的兜底原因码。
const reportPauseReasonDefault = "billing_paused"

// ----------------------------- 暂停门与账号表 -----------------------------

// reportAccountRow 是采集状态计算所需的账号静态事实。
type reportAccountRow struct {
	ID       int64
	Name     string
	SiteID   int64
	SiteName string
	Origin   string
}

// reportBillingAccounts 读取全部账号及其站点（只读）。
func (s *Store) reportBillingAccounts(ctx context.Context) ([]reportAccountRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.name, s.id, s.name, s.base_url
		FROM accounts a JOIN sites s ON s.id = a.site_id
		ORDER BY a.id`)
	if err != nil {
		return nil, wrap("load billing accounts", err)
	}
	defer rows.Close()
	var out []reportAccountRow
	for rows.Next() {
		var a reportAccountRow
		var baseURL string
		if err := rows.Scan(&a.ID, &a.Name, &a.SiteID, &a.SiteName, &baseURL); err != nil {
			return nil, wrap("scan billing account", err)
		}
		// origin 归一化与采集侧 originOf 保持一致：scheme://host；非法地址退回原文。
		if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && u.Scheme != "" && u.Host != "" {
			a.Origin = u.Scheme + "://" + u.Host
		} else {
			a.Origin = strings.TrimSpace(baseURL)
		}
		out = append(out, a)
	}
	return out, wrap("iterate billing accounts", rows.Err())
}

// reportAccountGate 是一个账号在 billing_gates 上的暂停/冷却状态。
type reportAccountGate struct {
	Paused        bool
	PausedReason  string
	CooldownUntil *time.Time
}

// reportAccountGates 从 billing_gates 计算每个账号的暂停与冷却状态：
//   - scope=account:<id> 直接覆盖该账号；
//   - scope=origin:<scheme://host> 覆盖同源站点下的全部账号（FR-BILL-007 同源退避）。
//
// 只保留与现存账号相关的门；已删账号/站点的陈旧门不算暂停。
func (s *Store) reportAccountGates(ctx context.Context, accounts []reportAccountRow, loc *time.Location) (map[int64]*reportAccountGate, error) {
	loc = reportLocation(loc)
	byID := make(map[int64]*reportAccountGate, len(accounts))
	byOrigin := map[string][]int64{}
	for _, a := range accounts {
		byID[a.ID] = &reportAccountGate{}
		if a.Origin != "" {
			byOrigin[a.Origin] = append(byOrigin[a.Origin], a.ID)
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT scope, cooldown, paused, last_error FROM billing_gates`)
	if err != nil {
		return nil, wrap("load billing gates", err)
	}
	defer rows.Close()
	type gateRow struct {
		scope    string
		cooldown string
		paused   bool
		lastErr  string
	}
	var gates []gateRow
	for rows.Next() {
		var g gateRow
		var paused int
		if err := rows.Scan(&g.scope, &g.cooldown, &paused, &g.lastErr); err != nil {
			return nil, wrap("scan billing gate", err)
		}
		g.paused = paused != 0
		gates = append(gates, g)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("iterate billing gates", err)
	}
	merge := func(accountID int64, g gateRow) {
		target := byID[accountID]
		if target == nil {
			return
		}
		if g.paused {
			target.Paused = true
			if target.PausedReason == "" {
				target.PausedReason = strings.TrimSpace(g.lastErr)
			}
		}
		if until := reportTimePtr(g.cooldown, loc); until != nil {
			if target.CooldownUntil == nil || until.After(*target.CooldownUntil) {
				target.CooldownUntil = until
			}
		}
	}
	for _, g := range gates {
		if id, ok := strings.CutPrefix(g.scope, "account:"); ok {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil {
				merge(n, g)
			}
			continue
		}
		if origin, ok := strings.CutPrefix(g.scope, "origin:"); ok {
			for _, id := range byOrigin[origin] {
				merge(id, g)
			}
		}
	}
	for _, gate := range byID {
		if gate.Paused && gate.PausedReason == "" {
			gate.PausedReason = reportPauseReasonDefault
		}
	}
	return byID, nil
}
