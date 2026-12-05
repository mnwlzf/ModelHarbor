package httpapi

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"
)

// The probe-flow endpoints are read-only projections of the scheduling state the
// worker already persists. docs/probe-flow-contract.md §5 fixes the response
// shape: field names and nesting are a hard contract because the frontend is
// developed against them in parallel, so nothing here renames or omits a field.
//
// The two history tables (model_pool_probe_events / model_pool_probe_decisions)
// are owned by another group and may not exist yet. Every query therefore checks
// for the table first and degrades to an empty array, never to null and never to
// a 500: a half-migrated database must still render an empty page.
const (
	probeFlowDefaultLimit = 200
	probeFlowMaxLimit     = 1000
	// probeFlowDefaultRate and probeFlowDefaultDiscovery mirror the contract
	// defaults (§4.4) for a key whose configuration predates those fields.
	probeFlowDefaultRate      = 2
	probeFlowDefaultDiscovery = 12
)

// probeFlowText is the shared Chinese mapping of contract §6. The UI must never
// receive a bare English enum, so every enum travels with its label next to it.
var probeFlowText = map[string]string{
	"passed":              "通过",
	"failed":              "失败",
	"retry":               "待重试",
	"aborted":             "已中止",
	"account":             "账号受限",
	"model":               "模型不可用",
	"transport":           "网络异常",
	"none":                "无异常",
	"bootstrap":           "首屏预热",
	"revalidation":        "定期复审",
	"discovery":           "新模型发现",
	"recovery":            "冷却复测",
	"manual":              "人工触发",
	"not_due":             "未到复审时间",
	"queue_empty":         "暂无待办",
	"budget_discovery":    "今日新模型探测额度已用尽",
	"budget_rate":         "同站点速率上限，已排队",
	"gate_cooldown":       "站点冷却中",
	"backoff":             "该账号退避中",
	"first_pending":       "首检队列有未完成项",
	"upstream_status":     "上游状态过期，请同步账号",
	"billing":             "计费证据失效，请核验计费",
	"account_unavailable": "账号额度不足或被限流",
	"disabled":            "站点/账号/Key 已停用",
}

// probeFlowDecisionText is deliberately not part of the API payload: §5.3 fixes
// the `decision` field to the raw enum. The CSV export is opened by a human in
// Excel, so it renders the same value as Chinese instead.
var probeFlowDecisionText = map[string]string{
	"reserved_catalog":  "预留目录刷新",
	"reserved_probe":    "预留模型探测",
	"reserved_recovery": "预留冷却复测",
	"skipped":           "本轮跳过",
}

// probeFlowErrorText translates the upstream/probe error codes that actually
// reach model_pool_probes.error_code. It is a fallback: once the event table
// exists the recorded failure_class is authoritative.
var probeFlowErrorText = map[string]string{
	"upstream_auth_rejected":     "上游拒绝该凭证",
	"upstream_rate_limited":      "上游限流",
	"upstream_request_rejected":  "上游拒绝该模型请求",
	"upstream_http_error":        "上游返回错误状态",
	"upstream_error_envelope":    "上游返回错误报文",
	"upstream_invalid_envelope":  "上游响应结构无法解析",
	"upstream_body_incomplete":   "上游响应体不完整",
	"request_deadline_exceeded":  "探测超时",
	"request_cancelled":          "探测被取消",
	"upstream_transport_unknown": "网络中断，结果未知",
	"probe_feature_not_observed": "未观察到该能力",
}

func probeFlowLabel(key string) string {
	if key == "" {
		return ""
	}
	if text, ok := probeFlowText[key]; ok {
		return text
	}
	// An unmapped value is echoed instead of being hidden: a blank label would
	// make a new enum look like "no reason at all".
	return key
}

func probeFlowErrorLabel(failureClass, code string) string {
	if text, ok := probeFlowErrorText[code]; ok {
		return text
	}
	if failureClass != "" {
		return probeFlowLabel(failureClass)
	}
	if code != "" {
		return code
	}
	return ""
}

func probeFlowStamp(v int64) string {
	if v <= 0 {
		return ""
	}
	return time.Unix(v, 0).In(time.Local).Format(time.RFC3339)
}

// probeFlowEnv captures what this database can answer. It is resolved once per
// request so the handlers never query sqlite_master inside a loop.
type probeFlowEnv struct {
	now          time.Time
	hasEvents    bool
	hasDecisions bool
	// probeDue is the SQL expression that yields a probe row's next review
	// moment. The due_at column arrives with the scheduling group; until then
	// next_at is the only schedule the row carries.
	probeDue string
}

func (s *Server) probeFlowEnv(ctx context.Context) (probeFlowEnv, error) {
	env := probeFlowEnv{now: time.Now(), probeDue: "next_at"}
	var err error
	if env.hasEvents, err = s.probeFlowTable(ctx, "model_pool_probe_events"); err != nil {
		return env, err
	}
	if env.hasDecisions, err = s.probeFlowTable(ctx, "model_pool_probe_decisions"); err != nil {
		return env, err
	}
	due, err := s.probeFlowColumn(ctx, "model_pool_probes", "due_at")
	if err != nil {
		return env, err
	}
	if due {
		env.probeDue = "CASE WHEN due_at>0 THEN due_at ELSE next_at END"
	}
	return env, nil
}

func (s *Server) probeFlowTable(ctx context.Context, name string) (bool, error) {
	var count int
	if err := s.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// probeFlowColumn reports whether a column exists. PRAGMA table_info on a
// missing table returns no rows rather than an error, which is exactly the
// "not migrated yet" answer this needs.
func (s *Server) probeFlowColumn(ctx context.Context, table, column string) (bool, error) {
	rows, err := s.Store.DB.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, kind string
		var fallback sql.NullString
		if err = rows.Scan(&cid, &name, &kind, &notNull, &fallback, &primaryKey); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// probeFlowRows drains a query into a slice before returning, because the store
// runs a single connection: a caller must never open a second query while a
// cursor is still open.
func probeFlowRows[T any](ctx context.Context, db *sql.DB, query string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]T, 0)
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

// probeFlowFilter is the shared query-parameter set of timeline and export.
type probeFlowFilter struct {
	siteID       int64
	accountID    int64
	tokenID      int64
	model        string
	status       string
	failureClass string
	from         int64
	to           int64
	limit        int
}

var (
	probeFlowStatuses = map[string]bool{"passed": true, "failed": true, "retry": true, "aborted": true}
	probeFlowClasses  = map[string]bool{"account": true, "model": true, "transport": true, "none": true}
)

func (s *Server) probeFlowFilter(w http.ResponseWriter, r *http.Request) (probeFlowFilter, bool) {
	query := r.URL.Query()
	filter := probeFlowFilter{limit: probeFlowDefaultLimit}
	for _, item := range []struct {
		key    string
		target *int64
	}{
		{"siteId", &filter.siteID},
		{"accountId", &filter.accountID},
		{"tokenId", &filter.tokenID},
	} {
		raw := query.Get(item.key)
		if raw == "" {
			continue
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 {
			problem(w, 400, "invalid_id", "站点、账号或 Key 编号无效")
			return filter, false
		}
		*item.target = value
	}
	filter.model = query.Get("model")
	if len(filter.model) > 200 {
		problem(w, 400, "invalid_model", "模型名称过长")
		return filter, false
	}
	filter.status = query.Get("status")
	if filter.status != "" && !probeFlowStatuses[filter.status] {
		problem(w, 400, "invalid_status", "探测状态无效")
		return filter, false
	}
	filter.failureClass = query.Get("failureClass")
	if filter.failureClass != "" && !probeFlowClasses[filter.failureClass] {
		problem(w, 400, "invalid_failure_class", "失败归属无效")
		return filter, false
	}
	for _, item := range []struct {
		key    string
		target *int64
	}{
		{"from", &filter.from},
		{"to", &filter.to},
	} {
		raw := query.Get(item.key)
		if raw == "" {
			continue
		}
		stamp, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			problem(w, 400, "invalid_time", "时间参数需为 RFC3339 格式")
			return filter, false
		}
		*item.target = stamp.Unix()
	}
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			problem(w, 400, "invalid_limit", "条数上限需为正整数")
			return filter, false
		}
		// An oversized limit is clamped instead of rejected: the page asks for
		// "everything" and a 400 would leave it empty.
		if value > probeFlowMaxLimit {
			value = probeFlowMaxLimit
		}
		filter.limit = value
	}
	return filter, true
}

// ---------------------------------------------------------------------------
// overview
// ---------------------------------------------------------------------------

type probeFlowKeyView struct {
	SiteID                int64  `json:"siteId"`
	SiteName              string `json:"siteName"`
	AccountID             int64  `json:"accountId"`
	AccountName           string `json:"accountName"`
	TokenID               int64  `json:"tokenId"`
	TokenName             string `json:"tokenName"`
	Tier                  string `json:"tier"`
	TierText              string `json:"tierText"`
	QueueLen              int    `json:"queueLen"`
	OverdueCount          int    `json:"overdueCount"`
	DiscoveryUsed         int    `json:"discoveryUsed"`
	DiscoveryLimit        int    `json:"discoveryLimit"`
	RevalidationToday     int    `json:"revalidationToday"`
	RatePerMinute         int    `json:"ratePerMinute"`
	RateUsedLastMinute    int    `json:"rateUsedLastMinute"`
	BlockedBy             string `json:"blockedBy"`
	BlockedByText         string `json:"blockedByText"`
	NextActionAt          string `json:"nextActionAt"`
	LastEventAt           string `json:"lastEventAt"`
	OKLastHour            int    `json:"okLastHour"`
	AccountFailedLastHour int    `json:"accountFailedLastHour"`
	ModelFailedLastHour   int    `json:"modelFailedLastHour"`
}

type probeFlowOverviewView struct {
	GeneratedAt string             `json:"generatedAt"`
	Keys        []probeFlowKeyView `json:"keys"`
}

type probeFlowProbeStats struct {
	queue, overdue, pending, nextAction, lastTested int64
}

type probeFlowDecision struct {
	decision string
	reason   string
	tier     string
	nextAt   int64
}

type probeFlowConfig struct {
	rate      int
	discovery int
}

func (s *Server) probeFlowOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	env, err := s.probeFlowEnv(ctx)
	if err != nil {
		s.internal(w, err)
		return
	}
	keys, err := s.probeFlowKeys(ctx, env)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, probeFlowOverviewView{GeneratedAt: env.now.In(time.Local).Format(time.RFC3339), Keys: keys})
}

func (s *Server) probeFlowKeys(ctx context.Context, env probeFlowEnv) ([]probeFlowKeyView, error) {
	keys, err := probeFlowRows(ctx, s.Store.DB, `SELECT t.id,t.name,a.id,a.name,s.id,s.name,(s.enabled=1 AND a.enabled=1 AND t.enabled=1)
		FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id
		ORDER BY s.id,a.id,t.id`, func(rows *sql.Rows) (probeFlowKeyView, error) {
		var v probeFlowKeyView
		var active bool
		err := rows.Scan(&v.TokenID, &v.TokenName, &v.AccountID, &v.AccountName, &v.SiteID, &v.SiteName, &active)
		if err == nil && !active {
			v.BlockedBy = "disabled"
		}
		return v, err
	})
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return keys, nil
	}
	now := env.now.Unix()
	index := make(map[int64]int, len(keys))
	for i := range keys {
		index[keys[i].TokenID] = i
	}
	probes, err := probeFlowRows(ctx, s.Store.DB, `SELECT token_id,COUNT(*),
		COALESCE(SUM(CASE WHEN `+env.probeDue+`>0 AND `+env.probeDue+`<=? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status='pending' OR tested_at=0 THEN 1 ELSE 0 END),0),
		COALESCE(MIN(CASE WHEN `+env.probeDue+`>? THEN `+env.probeDue+` END),0),
		COALESCE(MAX(tested_at),0)
		FROM model_pool_probes GROUP BY token_id`, func(rows *sql.Rows) (struct {
		token int64
		stats probeFlowProbeStats
	}, error) {
		var out struct {
			token int64
			stats probeFlowProbeStats
		}
		err := rows.Scan(&out.token, &out.stats.queue, &out.stats.overdue, &out.stats.pending, &out.stats.nextAction, &out.stats.lastTested)
		return out, err
	}, now, now)
	if err != nil {
		return nil, err
	}
	// Today is the operator's local day: the page answers "how much of today's
	// quota is gone", not a UTC quota.
	startOfDay := time.Date(env.now.Year(), env.now.Month(), env.now.Day(), 0, 0, 0, 0, env.now.Location()).Unix()
	window := startOfDay
	if minute := now - 60; minute < window {
		window = minute
	}
	// The visit log records what was actually spent. Until the scheduler writes
	// dedicated discovery/revalidation kinds, a plain probe is the discovery
	// lane and a recovery visit is the revalidation lane, so both spellings are
	// counted and a later switch needs no change here.
	visits, err := probeFlowRows(ctx, s.Store.DB, `SELECT token_id,
		COALESCE(SUM(CASE WHEN at>=? AND kind IN ('discovery','probe','first_probe') THEN request_count ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN at>=? AND kind IN ('revalidation','recovery') THEN request_count ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN at>=? THEN request_count ELSE 0 END),0)
		FROM model_pool_visits WHERE at>=? GROUP BY token_id`, func(rows *sql.Rows) (struct {
		token              int64
		discovery, revalid int
		lastMinute         int
	}, error) {
		var out struct {
			token              int64
			discovery, revalid int
			lastMinute         int
		}
		err := rows.Scan(&out.token, &out.discovery, &out.revalid, &out.lastMinute)
		return out, err
	}, startOfDay, startOfDay, now-60, window)
	if err != nil {
		return nil, err
	}
	configs, err := s.probeFlowConfigs(ctx)
	if err != nil {
		return nil, err
	}
	decisions := map[int64]probeFlowDecision{}
	if env.hasDecisions {
		latest, err := probeFlowRows(ctx, s.Store.DB, `SELECT token_id,decision,reason,tier,next_action_at FROM model_pool_probe_decisions
			WHERE id IN (SELECT MAX(id) FROM model_pool_probe_decisions GROUP BY token_id)`, func(rows *sql.Rows) (struct {
			token int64
			value probeFlowDecision
		}, error) {
			var out struct {
				token int64
				value probeFlowDecision
			}
			err := rows.Scan(&out.token, &out.value.decision, &out.value.reason, &out.value.tier, &out.value.nextAt)
			return out, err
		})
		if err != nil {
			return nil, err
		}
		for _, item := range latest {
			decisions[item.token] = item.value
		}
	}
	events := map[int64]struct {
		lastAt, ok, account, model int64
	}{}
	if env.hasEvents {
		rows, err := probeFlowRows(ctx, s.Store.DB, `SELECT token_id,COALESCE(MAX(started_at),0),
			COALESCE(SUM(CASE WHEN started_at>=? AND status='passed' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN started_at>=? AND failure_class='account' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN started_at>=? AND failure_class='model' THEN 1 ELSE 0 END),0)
			FROM model_pool_probe_events GROUP BY token_id`, func(rows *sql.Rows) (struct {
			token                      int64
			lastAt, ok, account, model int64
		}, error) {
			var out struct {
				token                      int64
				lastAt, ok, account, model int64
			}
			err := rows.Scan(&out.token, &out.lastAt, &out.ok, &out.account, &out.model)
			return out, err
		}, now-3600, now-3600, now-3600)
		if err != nil {
			return nil, err
		}
		for _, item := range rows {
			events[item.token] = struct {
				lastAt, ok, account, model int64
			}{item.lastAt, item.ok, item.account, item.model}
		}
	}
	for _, item := range probes {
		if i, ok := index[item.token]; ok {
			keys[i].QueueLen = int(item.stats.queue)
			keys[i].OverdueCount = int(item.stats.overdue)
			if item.stats.nextAction > 0 {
				keys[i].NextActionAt = probeFlowStamp(item.stats.nextAction)
			}
			// A key that has never been probed is warming up, not reviewing.
			if item.stats.pending > 0 && item.stats.lastTested == 0 {
				keys[i].Tier = "bootstrap"
			} else if item.stats.queue > 0 {
				keys[i].Tier = "revalidation"
			}
		}
	}
	for _, item := range visits {
		if i, ok := index[item.token]; ok {
			keys[i].DiscoveryUsed = item.discovery
			keys[i].RevalidationToday = item.revalid
			keys[i].RateUsedLastMinute = item.lastMinute
		}
	}
	for i := range keys {
		cfg, ok := configs[keys[i].TokenID]
		if !ok {
			cfg = probeFlowConfig{rate: probeFlowDefaultRate, discovery: probeFlowDefaultDiscovery}
		}
		keys[i].RatePerMinute = cfg.rate
		keys[i].DiscoveryLimit = cfg.discovery
		if decision, ok := decisions[keys[i].TokenID]; ok {
			// §5.1: blockedBy is the reason of the latest decision, and only a
			// skipped decision carries one. A reservation means the key is
			// working, so any stale reason must not leak into the page.
			if decision.tier != "" {
				keys[i].Tier = decision.tier
			}
			if decision.decision == "skipped" {
				keys[i].BlockedBy = decision.reason
			} else {
				keys[i].BlockedBy = ""
			}
			if keys[i].NextActionAt == "" {
				keys[i].NextActionAt = probeFlowStamp(decision.nextAt)
			}
		}
		if event, ok := events[keys[i].TokenID]; ok {
			keys[i].LastEventAt = probeFlowStamp(event.lastAt)
			keys[i].OKLastHour = int(event.ok)
			keys[i].AccountFailedLastHour = int(event.account)
			keys[i].ModelFailedLastHour = int(event.model)
		}
		keys[i].TierText = probeFlowLabel(keys[i].Tier)
		keys[i].BlockedByText = probeFlowLabel(keys[i].BlockedBy)
	}
	return keys, nil
}

// probeFlowConfigs reads only the fields the overview shows. The pool config is
// a JSON document owned by the scheduling group, so it is decoded loosely: a
// field that has not been introduced yet falls back to the contract default
// instead of failing the whole page.
func (s *Server) probeFlowConfigs(ctx context.Context) (map[int64]probeFlowConfig, error) {
	rows, err := probeFlowRows(ctx, s.Store.DB, `SELECT token_id,config FROM model_pool_config`, func(rows *sql.Rows) (struct {
		token int64
		raw   string
	}, error) {
		var out struct {
			token int64
			raw   string
		}
		err := rows.Scan(&out.token, &out.raw)
		return out, err
	})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]probeFlowConfig, len(rows))
	for _, item := range rows {
		cfg := probeFlowConfig{rate: probeFlowDefaultRate, discovery: probeFlowDefaultDiscovery}
		var document map[string]any
		if json.Unmarshal([]byte(item.raw), &document) == nil {
			cfg.rate = probeFlowNumber(document, "probeRatePerMinute", cfg.rate)
			cfg.discovery = probeFlowNumber(document, "discoveryDailyLimit", cfg.discovery)
		}
		out[item.token] = cfg
	}
	return out, nil
}

func probeFlowNumber(document map[string]any, key string, fallback int) int {
	value, ok := document[key].(float64)
	if !ok || int(value) < 1 {
		return fallback
	}
	return int(value)
}

// ---------------------------------------------------------------------------
// matrix
// ---------------------------------------------------------------------------

type probeFlowAccountView struct {
	AccountID int64   `json:"accountId"`
	Name      string  `json:"name"`
	TokenIDs  []int64 `json:"tokenIds"`
}

type probeFlowCellView struct {
	Model        string `json:"model"`
	AccountID    int64  `json:"accountId"`
	TokenID      int64  `json:"tokenId"`
	State        string `json:"state"`
	FailureClass string `json:"failureClass"`
	LastError    string `json:"lastError"`
	ErrorText    string `json:"errorText"`
	VerifiedAt   string `json:"verifiedAt"`
	DueAt        string `json:"dueAt"`
}

type probeFlowMatrixView struct {
	Models   []string               `json:"models"`
	Accounts []probeFlowAccountView `json:"accounts"`
	Cells    []probeFlowCellView    `json:"cells"`
}

type probeFlowCellProbe struct {
	status    string
	tested    int64
	valid     int64
	due       int64
	errorCode string
	failure   string
}

func (s *Server) probeFlowMatrix(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	env, err := s.probeFlowEnv(ctx)
	if err != nil {
		s.internal(w, err)
		return
	}
	var siteID int64
	if raw := r.URL.Query().Get("siteId"); raw != "" {
		siteID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || siteID <= 0 {
			problem(w, 400, "invalid_id", "站点编号无效")
			return
		}
	}
	limit := probeFlowDefaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			problem(w, 400, "invalid_limit", "条数上限需为正整数")
			return
		}
		if value > probeFlowMaxLimit {
			value = probeFlowMaxLimit
		}
		limit = value
	}
	view, err := s.probeFlowMatrixView(ctx, env, siteID, limit)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, view)
}

func (s *Server) probeFlowMatrixView(ctx context.Context, env probeFlowEnv, siteID int64, limit int) (probeFlowMatrixView, error) {
	view := probeFlowMatrixView{Models: []string{}, Accounts: []probeFlowAccountView{}, Cells: []probeFlowCellView{}}
	siteClause, siteArgs := "", []any{}
	if siteID > 0 {
		siteClause, siteArgs = " AND a.site_id=?", []any{siteID}
	}
	type tokenRow struct {
		token       int64
		account     int64
		accountName string
	}
	tokens, err := probeFlowRows(ctx, s.Store.DB, `SELECT t.id,a.id,a.name FROM account_tokens t JOIN accounts a ON a.id=t.account_id WHERE 1=1`+siteClause+` ORDER BY a.id,t.id`, func(rows *sql.Rows) (tokenRow, error) {
		var out tokenRow
		err := rows.Scan(&out.token, &out.account, &out.accountName)
		return out, err
	}, siteArgs...)
	if err != nil {
		return view, err
	}
	if len(tokens) == 0 {
		return view, nil
	}
	accountIndex := map[int64]int{}
	for _, item := range tokens {
		if _, ok := accountIndex[item.account]; !ok {
			accountIndex[item.account] = len(view.Accounts)
			view.Accounts = append(view.Accounts, probeFlowAccountView{AccountID: item.account, Name: item.accountName, TokenIDs: []int64{}})
		}
		index := accountIndex[item.account]
		view.Accounts[index].TokenIDs = append(view.Accounts[index].TokenIDs, item.token)
	}
	// The holders are also the row/column intersection: a model listed by one of
	// an account's keys is a cell even before it was ever probed, which is
	// exactly the "probe_required" state the matrix exists to surface.
	type cellKey struct {
		token int64
		model string
	}
	holders, err := probeFlowRows(ctx, s.Store.DB, `SELECT tm.token_id,tm.name FROM token_models tm JOIN account_tokens t ON t.id=tm.token_id JOIN accounts a ON a.id=t.account_id
		WHERE tm.enabled=1 AND tm.available=1`+siteClause+` ORDER BY tm.name,tm.token_id`, func(rows *sql.Rows) (struct {
		token int64
		model string
	}, error) {
		var out struct {
			token int64
			model string
		}
		err := rows.Scan(&out.token, &out.model)
		return out, err
	}, siteArgs...)
	if err != nil {
		return view, err
	}
	holds := make(map[cellKey]bool, len(holders))
	models := make([]string, 0, len(holders))
	for _, item := range holders {
		holds[cellKey{item.token, item.model}] = true
		if len(models) == 0 || models[len(models)-1] != item.model {
			if len(models) >= limit {
				continue
			}
			models = append(models, item.model)
		}
	}
	view.Models = models
	if len(models) == 0 {
		return view, nil
	}
	probes, err := probeFlowRows(ctx, s.Store.DB, `SELECT p.token_id,p.model,p.status,p.tested_at,p.valid_until,`+env.probeDue+`,p.error_code
		FROM model_pool_probes p JOIN account_tokens t ON t.id=p.token_id JOIN accounts a ON a.id=t.account_id WHERE 1=1`+siteClause, func(rows *sql.Rows) (struct {
		token int64
		model string
		probe probeFlowCellProbe
	}, error) {
		var out struct {
			token int64
			model string
			probe probeFlowCellProbe
		}
		err := rows.Scan(&out.token, &out.model, &out.probe.status, &out.probe.tested, &out.probe.valid, &out.probe.due, &out.probe.errorCode)
		return out, err
	}, siteArgs...)
	if err != nil {
		return view, err
	}
	if env.hasEvents {
		latest, err := probeFlowRows(ctx, s.Store.DB, `SELECT token_id,model,failure_class,error_code FROM model_pool_probe_events
			WHERE id IN (SELECT MAX(id) FROM model_pool_probe_events GROUP BY token_id,model)`, func(rows *sql.Rows) (struct {
			token int64
			model string
			class string
			code  string
		}, error) {
			var out struct {
				token int64
				model string
				class string
				code  string
			}
			err := rows.Scan(&out.token, &out.model, &out.class, &out.code)
			return out, err
		})
		if err != nil {
			return view, err
		}
		failures := make(map[[2]any]struct{ class, code string }, len(latest))
		for _, item := range latest {
			failures[[2]any{item.token, item.model}] = struct{ class, code string }{item.class, item.code}
		}
		for i := range probes {
			if item, ok := failures[[2]any{probes[i].token, probes[i].model}]; ok {
				probes[i].probe.failure = item.class
				if probes[i].probe.errorCode == "" {
					probes[i].probe.errorCode = item.code
				}
			}
		}
	}
	// Aggregate every protocol row of a (token, model) pair into one cell: the
	// matrix answers "can this key serve this model", not "what did each
	// protocol do".
	aggregated := map[cellKey]*probeFlowCellProbe{}
	for _, item := range probes {
		key := cellKey{item.token, item.model}
		current, ok := aggregated[key]
		if !ok {
			copy := item.probe
			aggregated[key] = &copy
			continue
		}
		if item.probe.valid > current.valid {
			current.valid, current.tested, current.status = item.probe.valid, item.probe.tested, item.probe.status
		}
		if item.probe.due > 0 && (current.due == 0 || item.probe.due < current.due) {
			current.due = item.probe.due
		}
		if current.status != "passed" && item.probe.status == "passed" {
			current.status, current.tested = "passed", item.probe.tested
		}
		if current.status != "passed" && item.probe.status == "failed" {
			current.status = "failed"
		}
		if current.errorCode == "" {
			current.errorCode = item.probe.errorCode
		}
		if current.failure == "" {
			current.failure = item.probe.failure
		}
	}
	now := env.now.Unix()
	for _, model := range models {
		for _, account := range view.Accounts {
			// The account's token that carries this model; a model may be held by
			// several keys of one account, and the first is the representative.
			for _, token := range account.TokenIDs {
				if !holds[cellKey{token, model}] {
					continue
				}
				probe, ok := aggregated[cellKey{token, model}]
				if !ok {
					// Listed by the catalog but never probed: no evidence at all.
					view.Cells = append(view.Cells, probeFlowCellView{Model: model, AccountID: account.AccountID, TokenID: token, State: "probe_required"})
					break
				}
				cell := probeFlowCellView{Model: model, AccountID: account.AccountID, TokenID: token}
				switch {
				case probe.status == "passed" && probe.valid > now:
					cell.State = "ready"
					cell.VerifiedAt = probeFlowStamp(probe.tested)
					cell.DueAt = probeFlowStamp(probe.due)
				case probe.status == "failed" || probe.status == "passed":
					// A passed row whose evidence expired is no longer usable, but it
					// is not a failure either: it has to be probed again.
					cell.State = "blocked"
					if probe.status != "failed" {
						cell.State = "probe_required"
					}
					cell.VerifiedAt = probeFlowStamp(probe.tested)
					cell.DueAt = probeFlowStamp(probe.due)
					cell.LastError = probe.errorCode
					cell.FailureClass = probe.failure
					if cell.FailureClass == "" {
						cell.FailureClass = probeFlowClassOf(probe.errorCode)
					}
					cell.ErrorText = probeFlowErrorLabel(cell.FailureClass, probe.errorCode)
				default:
					cell.State = "probe_required"
					cell.VerifiedAt = probeFlowStamp(probe.tested)
					cell.DueAt = probeFlowStamp(probe.due)
				}
				view.Cells = append(view.Cells, cell)
				break
			}
		}
	}
	sort.SliceStable(view.Cells, func(i, j int) bool {
		if view.Cells[i].Model != view.Cells[j].Model {
			return view.Cells[i].Model < view.Cells[j].Model
		}
		return view.Cells[i].AccountID < view.Cells[j].AccountID
	})
	return view, nil
}

// probeFlowClassOf classifies an error code when the event table is absent and
// the recorded failure_class is therefore unavailable. §2.3 defines the split:
// credential/quota problems belong to the account, model rejections to the
// model, everything network-shaped to the transport.
func probeFlowClassOf(code string) string {
	switch code {
	case "":
		return ""
	case "upstream_auth_rejected", "upstream_rate_limited":
		return "account"
	case "upstream_request_rejected", "upstream_error_envelope", "upstream_invalid_envelope", "probe_feature_not_observed":
		return "model"
	case "request_deadline_exceeded", "request_cancelled", "upstream_body_incomplete", "upstream_transport_unknown":
		return "transport"
	}
	return ""
}

// ---------------------------------------------------------------------------
// timeline
// ---------------------------------------------------------------------------

type probeFlowItem struct {
	Kind             string `json:"kind"`
	At               string `json:"at"`
	TokenID          int64  `json:"tokenId"`
	TokenName        string `json:"tokenName"`
	Model            string `json:"model"`
	Tier             string `json:"tier"`
	TierText         string `json:"tierText"`
	Status           string `json:"status"`
	StatusText       string `json:"statusText"`
	HTTPStatus       int    `json:"httpStatus"`
	FailureClass     string `json:"failureClass"`
	FailureClassText string `json:"failureClassText"`
	ErrorCode        string `json:"errorCode"`
	DurationMs       int64  `json:"durationMs"`
	Decision         string `json:"decision"`
	Reason           string `json:"reason"`
	ReasonText       string `json:"reasonText"`
	QueueLen         int    `json:"queueLen"`
	ID               int64  `json:"id"`
}

func (s *Server) probeFlowTimeline(w http.ResponseWriter, r *http.Request) {
	filter, ok := s.probeFlowFilter(w, r)
	if !ok {
		return
	}
	items, err := s.probeFlowItems(r.Context(), filter)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, map[string]any{"items": items})
}

func (s *Server) probeFlowItems(ctx context.Context, filter probeFlowFilter) ([]probeFlowItem, error) {
	env, err := s.probeFlowEnv(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]probeFlowItem, 0, filter.limit)
	if env.hasEvents {
		where, args := filter.eventClause()
		events, err := probeFlowRows(ctx, s.Store.DB, `SELECT e.id,e.started_at,e.token_id,COALESCE(t.name,''),e.model,e.tier,e.status,e.http_status,e.failure_class,e.error_code,e.duration_ms
			FROM model_pool_probe_events e LEFT JOIN account_tokens t ON t.id=e.token_id WHERE 1=1`+where+` ORDER BY e.started_at DESC,e.id DESC LIMIT ?`,
			func(rows *sql.Rows) (probeFlowItem, error) {
				var item probeFlowItem
				var at int64
				err := rows.Scan(&item.ID, &at, &item.TokenID, &item.TokenName, &item.Model, &item.Tier, &item.Status, &item.HTTPStatus, &item.FailureClass, &item.ErrorCode, &item.DurationMs)
				item.Kind = "event"
				item.At = probeFlowStamp(at)
				return item, err
			}, append(args, filter.limit)...)
		if err != nil {
			return nil, err
		}
		items = append(items, events...)
	}
	// A decision has neither a model nor a probe status, so a filter on either
	// one excludes decisions entirely: claiming they matched would be a lie.
	if env.hasDecisions && filter.model == "" && filter.status == "" && filter.failureClass == "" {
		where, args := filter.decisionClause()
		decisions, err := probeFlowRows(ctx, s.Store.DB, `SELECT d.id,d.at,d.token_id,COALESCE(t.name,''),d.tier,d.decision,d.reason,d.queue_len
			FROM model_pool_probe_decisions d LEFT JOIN account_tokens t ON t.id=d.token_id WHERE 1=1`+where+` ORDER BY d.at DESC,d.id DESC LIMIT ?`,
			func(rows *sql.Rows) (probeFlowItem, error) {
				var item probeFlowItem
				var at int64
				err := rows.Scan(&item.ID, &at, &item.TokenID, &item.TokenName, &item.Tier, &item.Decision, &item.Reason, &item.QueueLen)
				item.Kind = "decision"
				item.At = probeFlowStamp(at)
				return item, err
			}, append(args, filter.limit)...)
		if err != nil {
			return nil, err
		}
		items = append(items, decisions...)
	}
	for i := range items {
		items[i].TierText = probeFlowLabel(items[i].Tier)
		items[i].StatusText = probeFlowLabel(items[i].Status)
		items[i].FailureClassText = probeFlowLabel(items[i].FailureClass)
		items[i].ReasonText = probeFlowLabel(items[i].Reason)
	}
	// events and decisions are two tables with independent ids, so the merged
	// order is by timestamp; the id only breaks ties deterministically.
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].At != items[j].At {
			return items[i].At > items[j].At
		}
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		return items[i].ID > items[j].ID
	})
	if len(items) > filter.limit {
		items = items[:filter.limit]
	}
	return items, nil
}

func (f probeFlowFilter) eventClause() (string, []any) {
	where, args := "", []any{}
	if f.siteID > 0 {
		where += " AND e.site_id=?"
		args = append(args, f.siteID)
	}
	if f.accountID > 0 {
		where += " AND e.account_id=?"
		args = append(args, f.accountID)
	}
	if f.tokenID > 0 {
		where += " AND e.token_id=?"
		args = append(args, f.tokenID)
	}
	if f.model != "" {
		where += " AND e.model=?"
		args = append(args, f.model)
	}
	if f.status != "" {
		where += " AND e.status=?"
		args = append(args, f.status)
	}
	if f.failureClass != "" {
		where += " AND e.failure_class=?"
		args = append(args, f.failureClass)
	}
	if f.from > 0 {
		where += " AND e.started_at>=?"
		args = append(args, f.from)
	}
	if f.to > 0 {
		where += " AND e.started_at<=?"
		args = append(args, f.to)
	}
	return where, args
}

func (f probeFlowFilter) decisionClause() (string, []any) {
	where, args := "", []any{}
	if f.siteID > 0 {
		where += " AND d.site_id=?"
		args = append(args, f.siteID)
	}
	if f.accountID > 0 {
		where += " AND d.account_id=?"
		args = append(args, f.accountID)
	}
	if f.tokenID > 0 {
		where += " AND d.token_id=?"
		args = append(args, f.tokenID)
	}
	if f.from > 0 {
		where += " AND d.at>=?"
		args = append(args, f.from)
	}
	if f.to > 0 {
		where += " AND d.at<=?"
		args = append(args, f.to)
	}
	return where, args
}

// ---------------------------------------------------------------------------
// event detail
// ---------------------------------------------------------------------------

type probeFlowEventView struct {
	ID               int64  `json:"id"`
	SiteID           int64  `json:"siteId"`
	AccountID        int64  `json:"accountId"`
	TokenID          int64  `json:"tokenId"`
	TokenName        string `json:"tokenName"`
	Model            string `json:"model"`
	UpstreamProtocol string `json:"upstreamProtocol"`
	ClientProtocol   string `json:"clientProtocol"`
	Feature          string `json:"feature"`
	Tier             string `json:"tier"`
	TierText         string `json:"tierText"`
	StartedAt        string `json:"startedAt"`
	FinishedAt       string `json:"finishedAt"`
	Status           string `json:"status"`
	StatusText       string `json:"statusText"`
	HTTPStatus       int    `json:"httpStatus"`
	ErrorCode        string `json:"errorCode"`
	FailureClass     string `json:"failureClass"`
	FailureClassText string `json:"failureClassText"`
	DurationMs       int64  `json:"durationMs"`
	RequestBytes     int64  `json:"requestBytes"`
	ResponseBytes    int64  `json:"responseBytes"`
	StateBefore      string `json:"stateBefore"`
	StateAfter       string `json:"stateAfter"`
	Detail           string `json:"detail"`
	VisitID          int64  `json:"visitId"`
}

func (s *Server) probeFlowEvent(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	env, err := s.probeFlowEnv(ctx)
	if err != nil {
		s.internal(w, err)
		return
	}
	if !env.hasEvents {
		problem(w, 404, "event_not_found", "探测事件不存在")
		return
	}
	var view probeFlowEventView
	var started, finished int64
	err = s.Store.DB.QueryRowContext(ctx, `SELECT e.id,e.site_id,e.account_id,e.token_id,COALESCE(t.name,''),e.model,e.upstream_protocol,e.client_protocol,e.feature,
		e.tier,e.started_at,e.finished_at,e.status,e.http_status,e.error_code,e.failure_class,e.duration_ms,e.request_bytes,e.response_bytes,e.state_before,e.state_after,e.detail,e.visit_id
		FROM model_pool_probe_events e LEFT JOIN account_tokens t ON t.id=e.token_id WHERE e.id=?`, id).Scan(
		&view.ID, &view.SiteID, &view.AccountID, &view.TokenID, &view.TokenName, &view.Model, &view.UpstreamProtocol, &view.ClientProtocol, &view.Feature,
		&view.Tier, &started, &finished, &view.Status, &view.HTTPStatus, &view.ErrorCode, &view.FailureClass, &view.DurationMs, &view.RequestBytes, &view.ResponseBytes,
		&view.StateBefore, &view.StateAfter, &view.Detail, &view.VisitID)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "event_not_found", "探测事件不存在")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	view.StartedAt = probeFlowStamp(started)
	view.FinishedAt = probeFlowStamp(finished)
	view.TierText = probeFlowLabel(view.Tier)
	view.StatusText = probeFlowLabel(view.Status)
	view.FailureClassText = probeFlowLabel(view.FailureClass)
	write(w, 200, view)
}

// ---------------------------------------------------------------------------
// CSV export
// ---------------------------------------------------------------------------

func (s *Server) probeFlowExport(w http.ResponseWriter, r *http.Request) {
	filter, ok := s.probeFlowFilter(w, r)
	if !ok {
		return
	}
	items, err := s.probeFlowItems(r.Context(), filter)
	if err != nil {
		s.internal(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="probe-flow.csv"`)
	w.WriteHeader(200)
	// Excel reads a UTF-8 CSV without the BOM as mojibake, so the byte order
	// mark is part of the contract, not a nicety.
	if _, err = w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return
	}
	out := csv.NewWriter(w)
	_ = out.Write([]string{"时间", "类型", "Key", "模型", "档位", "状态", "HTTP 状态", "失败归属", "错误码", "耗时(毫秒)", "决策", "原因", "队列长度", "记录编号"})
	for _, item := range items {
		kind := "探测事件"
		if item.Kind == "decision" {
			kind = "调度决策"
		}
		decision := item.Decision
		if text, ok := probeFlowDecisionText[decision]; ok {
			decision = text
		}
		_ = out.Write([]string{
			item.At,
			kind,
			item.TokenName,
			item.Model,
			item.TierText,
			item.StatusText,
			strconv.Itoa(item.HTTPStatus),
			item.FailureClassText,
			item.ErrorCode,
			strconv.FormatInt(item.DurationMs, 10),
			decision,
			item.ReasonText,
			strconv.Itoa(item.QueueLen),
			strconv.FormatInt(item.ID, 10),
		})
	}
	out.Flush()
}
