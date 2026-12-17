package persistence

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// 采集状态读取（MH-SPEC-07 FR-BILL-012/018；docs/plan-m2.md §4.4）。
//
// 只读 billing_tasks / billing_gates / billing_pending / accounts / sites；
// 不触发上游查询、不写 billing_reads、不修改任务或门（FR-BILL-020）。

// reportBillingTaskRow 是 billing_tasks 的一行只读投影。
type reportBillingTaskRow struct {
	accountID   int64
	model       string
	day         string
	page        int
	pageSize    int
	total       int
	scanCount   int
	nextAt      string
	lastAt      string
	lastError   string
	approximate bool
	headID      int64
}

// reportBillingTasks 读取采集任务；accountID>0 时只读该账号。
func (s *Store) reportBillingTasks(ctx context.Context, accountID int64) ([]reportBillingTaskRow, error) {
	query := `SELECT account_id, model, day, page, page_size, total, scan_count, next_at, last_at, last_error, approximate, head_id
		FROM billing_tasks`
	args := []any{}
	if accountID > 0 {
		query += ` WHERE account_id = ?`
		args = append(args, accountID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("load billing tasks", err)
	}
	defer rows.Close()
	out := make([]reportBillingTaskRow, 0, 8)
	for rows.Next() {
		var t reportBillingTaskRow
		var approximate int
		if err := rows.Scan(&t.accountID, &t.model, &t.day, &t.page, &t.pageSize, &t.total,
			&t.scanCount, &t.nextAt, &t.lastAt, &t.lastError, &approximate, &t.headID); err != nil {
			return nil, wrap("scan billing task", err)
		}
		t.approximate = approximate != 0
		out = append(out, t)
	}
	return out, wrap("iterate billing tasks", rows.Err())
}

// buildBillingScopes 把任务行投影为对外 BillingScope（带账号/站点名与暂停状态）。
// 排序：正在扫描的（page>1 或有 head）优先，其次 day DESC、model、account 升序。
func buildBillingScopes(tasks []reportBillingTaskRow, accounts map[int64]reportAccountRow, gates map[int64]*reportAccountGate, loc *time.Location) []domain.BillingScope {
	loc = reportLocation(loc)
	type item struct {
		scope    domain.BillingScope
		scanning bool
	}
	items := make([]item, 0, len(tasks))
	for _, t := range tasks {
		scope := domain.BillingScope{
			AccountID:   t.accountID,
			Model:       strings.ToLower(strings.TrimSpace(t.model)),
			Day:         t.day,
			Page:        t.page,
			PageSize:    t.pageSize,
			Total:       t.total,
			ScanCount:   t.scanCount,
			NextAt:      reportTimePtr(t.nextAt, loc),
			LastAt:      reportTimePtr(t.lastAt, loc),
			LastError:   t.lastError,
			Approximate: t.approximate,
		}
		if acct, ok := accounts[t.accountID]; ok {
			scope.AccountName = acct.Name
			scope.SiteID = acct.SiteID
			scope.SiteName = acct.SiteName
		}
		if g := gates[t.accountID]; g != nil {
			scope.Paused = g.Paused
			scope.PausedReason = g.PausedReason
			scope.CooldownUntil = g.CooldownUntil
		}
		items = append(items, item{scope: scope, scanning: t.page > 1 || t.headID > 0})
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.scanning != b.scanning {
			return a.scanning
		}
		if a.scope.Day != b.scope.Day {
			return a.scope.Day > b.scope.Day
		}
		if a.scope.Model != b.scope.Model {
			return a.scope.Model < b.scope.Model
		}
		return a.scope.AccountID < b.scope.AccountID
	})
	out := make([]domain.BillingScope, 0, len(items))
	for _, it := range items {
		out = append(out, it.scope)
	}
	return out
}

// BillingSync 返回采集状态、新鲜度与全部作用域进度（docs/plan-m2.md §4.4）。
// enabled 取 Deps.WorkersEnabled（MODELHARBOR_DISABLE_WORKERS=1 时为 false），
// 报表与状态仍可读已落库数据。
func (s *Store) BillingSync(ctx context.Context, now time.Time, loc *time.Location, enabled bool) (domain.BillingSync, error) {
	loc = reportLocation(loc)
	out := domain.BillingSync{
		Enabled:     enabled,
		Scopes:      []domain.BillingScope{},
		GeneratedAt: reportGeneratedAt(now, loc),
	}
	freshness, err := s.reportFreshness(ctx, now, loc)
	if err != nil {
		return out, err
	}
	out.Freshness = freshness
	accounts, err := s.reportBillingAccounts(ctx)
	if err != nil {
		return out, err
	}
	byID := make(map[int64]reportAccountRow, len(accounts))
	for _, a := range accounts {
		byID[a.ID] = a
	}
	gates, err := s.reportAccountGates(ctx, accounts, loc)
	if err != nil {
		return out, err
	}
	tasks, err := s.reportBillingTasks(ctx, 0)
	if err != nil {
		return out, err
	}
	if err := s.canonicalizeBillingTasks(ctx, tasks); err != nil {
		return out, err
	}
	out.Scopes = buildBillingScopes(tasks, byID, gates, loc)
	return out, nil
}

// BillingAccountScopes 返回一个账号的采集作用域与页大小设置。
// 账号不存在 → ErrNotFound（handler 映射 404 account_not_found）。
func (s *Store) BillingAccountScopes(ctx context.Context, accountID int64, now time.Time, loc *time.Location) (domain.BillingAccountScopes, error) {
	loc = reportLocation(loc)
	out := domain.BillingAccountScopes{
		AccountID: accountID,
		Options:   domain.BillingOptions{PageSize: ReportDefaultPageSize},
		Scopes:    []domain.BillingScope{},
	}
	if accountID <= 0 {
		return out, ErrReportInvalidFilter
	}
	accounts, err := s.reportBillingAccounts(ctx)
	if err != nil {
		return out, err
	}
	byID := make(map[int64]reportAccountRow, len(accounts))
	found := false
	for _, a := range accounts {
		byID[a.ID] = a
		if a.ID == accountID {
			found = true
		}
	}
	if !found {
		return out, ErrNotFound
	}
	acct := byID[accountID]
	out.AccountName = acct.Name
	// 页大小读取复用采集侧的 GetBillingOptions（无行/非法值 → 20，FR-BILL-011）。
	pageSize, err := s.GetBillingOptions(ctx, accountID)
	if err != nil {
		return out, err
	}
	out.Options.PageSize = pageSize
	gates, err := s.reportAccountGates(ctx, accounts, loc)
	if err != nil {
		return out, err
	}
	if g := gates[accountID]; g != nil {
		out.Paused = g.Paused
		out.PausedReason = g.PausedReason
		out.CooldownUntil = g.CooldownUntil
	}
	tasks, err := s.reportBillingTasks(ctx, accountID)
	if err != nil {
		return out, err
	}
	if err := s.canonicalizeBillingTasks(ctx, tasks); err != nil {
		return out, err
	}
	out.Scopes = buildBillingScopes(tasks, byID, gates, loc)
	return out, nil
}

// canonicalizeBillingTasks 只归一采集范围的展示模型名；采集任务本身仍按原始上游名查询。
func (s *Store) canonicalizeBillingTasks(ctx context.Context, tasks []reportBillingTaskRow) error {
	resolver, err := s.ModelNameResolver(ctx)
	if err != nil {
		return err
	}
	for i := range tasks {
		tasks[i].model = resolver.Canonical(tasks[i].model)
	}
	return nil
}

// BillingAccountExists 是写端点的前置校验：账号不存在 → ErrNotFound。
func (s *Store) BillingAccountExists(ctx context.Context, accountID int64) error {
	if accountID <= 0 {
		return ErrReportInvalidFilter
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id = ?`, accountID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return wrap("check billing account", err)
}
