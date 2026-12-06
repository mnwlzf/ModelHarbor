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

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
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
	// The scheduler stops a key with "disabled" both when the pool is switched off
	// and when only automatic probing is off. The page must not say "站点/账号/Key
	// 已停用" for a healthy key whose operator merely turned probing off, so the
	// overview splits the two reasons instead of reusing one label.
	"pool_disabled":  "自动维护已关闭",
	"probe_disabled": "真实探测未开启",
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

// probeFlowMatrixReasonText explains why a matrix cell that already has probe
// evidence still cannot be served. These are runtime gates (pool switch, billing,
// upstream snapshot, cooldown), not probe failures, so they are kept apart from
// probeFlowErrorText: mixing them would make an expired billing snapshot look
// like an upstream rejection. The wording mirrors pool-status.ts so the matrix and
// the model-pool card describe the same blocker the same way.
var probeFlowMatrixReasonText = map[string]string{
	"pool_disabled":                    "自动维护已关闭",
	"billing_required":                 "计费证据失效，请核验计费",
	"upstream_cooldown":                "上游冷却中",
	"source_disabled":                  "站点/账号/Key 已停用",
	"upstream_status_unverified":       "上游状态尚未核验",
	"upstream_status_expired":          "上游状态快照已过期",
	"upstream_account_unavailable":     "上游账号不可用",
	"upstream_balance_exhausted":       "上游余额不足",
	"upstream_key_identity_unverified": "上游 Key 身份待核验",
	"upstream_key_unavailable":         "上游 Key 已停用",
	"upstream_key_expired":             "上游 Key 已到期",
	"upstream_quota_exhausted":         "上游 Key 配额已耗尽",
	"upstream_group_unavailable":       "上游分组不可用",
	"upstream_key_missing":             "上游 Key 已不存在",
	"subscription_not_supported":       "订阅 Key 暂不参与",
	"billing_mode_unverified":          "计费类型未核验",
}

func probeFlowMatrixReason(code string) string {
	if text, ok := probeFlowMatrixReasonText[code]; ok {
		return text
	}
	return probeFlowLabel(code)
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
	// origin is the site's scheme://host. The probe rate is shared by every key
	// on one origin, so the card has to attribute the origin's usage, not the
	// key's own; it is internal and never serialized.
	origin string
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
	// present/enabled/autoProbe answer "can the scheduler ever run this key".
	// The overview used to read only the budgets, so a key whose pool was
	// switched off still rendered as idle with no blocker.
	present   bool
	enabled   bool
	autoProbe bool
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
	// The active flag mirrors ModelProtocolReady: a key without a credential can
	// never serve or be probed, so it is just as disabled as a switched-off row.
	keys, err := probeFlowRows(ctx, s.Store.DB, `SELECT t.id,t.name,a.id,a.name,s.id,s.name,s.base_url,(s.enabled=1 AND a.enabled=1 AND t.enabled=1 AND t.credential<>'')
		FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id
		ORDER BY s.id,a.id,t.id`, func(rows *sql.Rows) (probeFlowKeyView, error) {
		var v probeFlowKeyView
		var active bool
		var baseURL string
		err := rows.Scan(&v.TokenID, &v.TokenName, &v.AccountID, &v.AccountName, &v.SiteID, &v.SiteName, &baseURL, &active)
		if err == nil {
			v.origin = persistence.PoolOrigin(baseURL)
			if !active {
				v.BlockedBy = "disabled"
			}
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
	// QueueLen used to be COUNT(*) over every probe row, so a key whose evidence
	// was healthy and not yet due still reported a backlog while its decision row
	// said "暂无待办". Only rows the scheduler would actually pick count: an
	// unverified row (tested_at=0) or one that is due/expired, and never one whose
	// model the operator excluded from the pool. A zero schedule counts as due,
	// exactly like DueProbes (next_at<=now), so legacy rows are not hidden; an
	// overdue row still needs a real past schedule, otherwise a never-tested row
	// would read as "逾期" instead of "待首次探测".
	probes, err := probeFlowRows(ctx, s.Store.DB, `SELECT p.token_id,
		COALESCE(SUM(CASE WHEN p.tested_at=0 OR `+env.probeDue+`<=? OR p.valid_until<=? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN `+env.probeDue+`>0 AND `+env.probeDue+`<=? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN p.tested_at=0 THEN 1 ELSE 0 END),0),
		COALESCE(MIN(CASE WHEN `+env.probeDue+`>? THEN `+env.probeDue+` END),0),
		COALESCE(MAX(p.tested_at),0)
		FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model
		WHERE m.enabled=1 AND m.available=1 AND m.manual_disabled=0
		GROUP BY p.token_id`, func(rows *sql.Rows) (struct {
		token int64
		stats probeFlowProbeStats
	}, error) {
		var out struct {
			token int64
			stats probeFlowProbeStats
		}
		err := rows.Scan(&out.token, &out.stats.queue, &out.stats.overdue, &out.stats.pending, &out.stats.nextAction, &out.stats.lastTested)
		return out, err
	}, now, now, now, now)
	if err != nil {
		return nil, err
	}
	// The scheduler bounds the discovery quota by the UTC day (ReservePoolWork:
	// now.UTC().Truncate(24h)) and counts only the 'probe' lane. A local day and
	// the 'first_probe' lane used to leak in here, so the page reported a quota
	// the scheduler never spent.
	dayStart := env.now.UTC().Truncate(24 * time.Hour).Unix()
	visits, err := probeFlowRows(ctx, s.Store.DB, `SELECT token_id,
		COALESCE(SUM(CASE WHEN kind='probe' THEN request_count ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN kind='revalidation' THEN request_count ELSE 0 END),0)
		FROM model_pool_visits WHERE at>=? GROUP BY token_id`, func(rows *sql.Rows) (struct {
		token              int64
		discovery, revalid int
	}, error) {
		var out struct {
			token              int64
			discovery, revalid int
		}
		err := rows.Scan(&out.token, &out.discovery, &out.revalid)
		return out, err
	}, dayStart)
	if err != nil {
		return nil, err
	}
	// The per-minute budget belongs to the origin (scheme://host), not to one
	// key: two accounts on the same site take turns under it, so a per-key count
	// showed 0/2 while the origin was already saturated. The kind list is the one
	// ReservePoolWork sums, so the page and the scheduler can never disagree.
	rates, err := probeFlowRows(ctx, s.Store.DB, `SELECT origin,COALESCE(SUM(request_count),0)
		FROM model_pool_visits WHERE at>=? AND kind IN ('catalog','probe','recovery','revalidation','manual','first_catalog','first_probe')
		GROUP BY origin`, func(rows *sql.Rows) (struct {
		origin string
		used   int
	}, error) {
		var out struct {
			origin string
			used   int
		}
		err := rows.Scan(&out.origin, &out.used)
		return out, err
	}, now-60)
	if err != nil {
		return nil, err
	}
	originRate := make(map[string]int, len(rates))
	for _, item := range rates {
		originRate[item.origin] = item.used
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
		}
	}
	for i := range keys {
		keys[i].RateUsedLastMinute = originRate[keys[i].origin]
	}
	for i := range keys {
		cfg, ok := configs[keys[i].TokenID]
		if !ok {
			cfg = probeFlowConfig{rate: probeFlowDefaultRate, discovery: probeFlowDefaultDiscovery}
		}
		keys[i].RatePerMinute = cfg.rate
		keys[i].DiscoveryLimit = cfg.discovery
		// A switched-off pool, or one whose automatic probing is off, never
		// produces work: ReservePoolWork stops with "disabled" before it reads a
		// probe. Keep that verdict separate from the decision overlay below,
		// because a stale reservation written before the switch used to clear the
		// reason and leave "当前阻塞: 无" on a key that cannot run at all.
		blocked := keys[i].BlockedBy
		if blocked == "" {
			switch {
			case !cfg.present || !cfg.enabled:
				blocked = "pool_disabled"
			case !cfg.autoProbe:
				blocked = "probe_disabled"
			}
		}
		if decision, ok := decisions[keys[i].TokenID]; ok {
			// §5.1: blockedBy is the reason of the latest decision, and only a
			// skipped decision carries one. A reservation means the key is
			// working, so any stale reason must not leak into the page.
			if decision.tier != "" {
				keys[i].Tier = decision.tier
			}
			if blocked == "" && decision.decision == "skipped" {
				blocked = decision.reason
			}
			if keys[i].NextActionAt == "" {
				keys[i].NextActionAt = probeFlowStamp(decision.nextAt)
			}
		}
		keys[i].BlockedBy = blocked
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
		cfg := probeFlowConfig{rate: probeFlowDefaultRate, discovery: probeFlowDefaultDiscovery, present: true}
		var document map[string]any
		if json.Unmarshal([]byte(item.raw), &document) == nil {
			cfg.rate = probeFlowNumber(document, "probeRatePerMinute", cfg.rate)
			cfg.discovery = probeFlowNumber(document, "discoveryDailyLimit", cfg.discovery)
			// The scheduler refuses every reservation when either switch is off
			// (ReservePoolWork: "disabled"). Reading the same two fields here is
			// what lets the page name the switch instead of showing an idle key.
			cfg.enabled, _ = document["enabled"].(bool)
			cfg.autoProbe, _ = document["autoProbe"].(bool)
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
	// protocols lists every protocol row of the cell. Readiness is re-checked per
	// protocol against the current credential and endpoint, so a passed row that
	// predates a key rotation or an endpoint change cannot keep the cell green.
	protocols []string
}

// probeFlowMatrixKey is the per-key state the matrix needs to judge whether
// evidence is still usable. It mirrors the gates the gateway applies before it
// serves a request: pool switch, verified billing, upstream snapshot, cooldown.
type probeFlowMatrixKey struct {
	snapshot  persistence.ProtocolSnapshot
	enabled   bool
	billingOK bool
	upstream  string
	// accountBlocked covers account:<id> and token:<id> cooldowns, which stop
	// every model of the key; channelCooldown is per model.
	accountBlocked  bool
	channelCooldown map[string]bool
}

// probeFlowCellState is the verdict for one matrix cell. Only `ready` is green;
// every runtime gate produces `blocked` with the reason that stopped it.
type probeFlowCellState struct {
	state        string
	lastError    string
	failureClass string
	errorText    string
}

type probeFlowCooldown struct{ until string }
type probeFlowModelCooldown struct{ model, until string }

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
	tokenIDs := make([]int64, 0, len(tokens))
	for _, item := range tokens {
		if _, ok := accountIndex[item.account]; !ok {
			accountIndex[item.account] = len(view.Accounts)
			view.Accounts = append(view.Accounts, probeFlowAccountView{AccountID: item.account, Name: item.accountName, TokenIDs: []int64{}})
		}
		index := accountIndex[item.account]
		view.Accounts[index].TokenIDs = append(view.Accounts[index].TokenIDs, item.token)
		tokenIDs = append(tokenIDs, item.token)
	}
	// The holders are also the row/column intersection: a model listed by one of
	// an account's keys is a cell even before it was ever probed, which is
	// exactly the "probe_required" state the matrix exists to surface.
	//
	// A disabled key, an excluded model and a non-text model are not holders:
	// they can never serve, and rendering them as gray "待验证" cells both hid the
	// switch that stopped them and mixed image/audio models into a text probe
	// matrix. ModelProtocolReady applies exactly this set of flags.
	type cellKey struct {
		token int64
		model string
	}
	holders, err := probeFlowRows(ctx, s.Store.DB, `SELECT tm.token_id,tm.name FROM token_models tm JOIN account_tokens t ON t.id=tm.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id
		WHERE tm.enabled=1 AND tm.available=1 AND tm.manual_disabled=0 AND t.enabled=1 AND t.credential<>'' AND a.enabled=1 AND s.enabled=1`+siteClause+` ORDER BY tm.name,tm.token_id`, func(rows *sql.Rows) (struct {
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
		// ProbeModelExcluded is the same list the scheduler uses, so the matrix
		// can never advertise a model that automatic probing refuses to touch.
		if excluded, _ := persistence.ProbeModelExcluded(item.model); excluded {
			continue
		}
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
	probes, err := probeFlowRows(ctx, s.Store.DB, `SELECT p.token_id,p.model,p.protocol,p.status,p.tested_at,p.valid_until,`+env.probeDue+`,p.error_code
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
		var protocol string
		err := rows.Scan(&out.token, &out.model, &protocol, &out.probe.status, &out.probe.tested, &out.probe.valid, &out.probe.due, &out.probe.errorCode)
		// Only a passed/retry row can carry usable evidence; a failed row keeps its
		// own status and must never make the cell look current.
		if out.probe.status == "passed" || out.probe.status == "retry" {
			out.probe.protocols = []string{protocol}
		}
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
		current.protocols = append(current.protocols, item.probe.protocols...)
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
	keyStates, err := s.probeFlowMatrixKeys(ctx, env, tokenIDs)
	if err != nil {
		return view, err
	}
	for _, model := range models {
		for _, account := range view.Accounts {
			// Every key of the account that carries this model gets its own cell.
			// Stopping at the first holder hid the second and later keys of the
			// same account entirely, so a working second key never showed up and a
			// broken first key made the whole account look broken.
			for _, token := range account.TokenIDs {
				if !holds[cellKey{token, model}] {
					continue
				}
				cell := probeFlowCellView{Model: model, AccountID: account.AccountID, TokenID: token}
				probe, ok := aggregated[cellKey{token, model}]
				if !ok {
					// Listed by the catalog but never probed: no evidence at all.
					cell.State = "probe_required"
					view.Cells = append(view.Cells, cell)
					continue
				}
				cell.VerifiedAt = probeFlowStamp(probe.tested)
				cell.DueAt = probeFlowStamp(probe.due)
				state, err := s.probeFlowMatrixCell(ctx, token, keyStates[token], model, probe)
				if err != nil {
					return view, err
				}
				cell.State = state.state
				cell.LastError = state.lastError
				cell.FailureClass = state.failureClass
				cell.ErrorText = state.errorText
				view.Cells = append(view.Cells, cell)
			}
		}
	}
	sort.SliceStable(view.Cells, func(i, j int) bool {
		if view.Cells[i].Model != view.Cells[j].Model {
			return view.Cells[i].Model < view.Cells[j].Model
		}
		if view.Cells[i].AccountID != view.Cells[j].AccountID {
			return view.Cells[i].AccountID < view.Cells[j].AccountID
		}
		return view.Cells[i].TokenID < view.Cells[j].TokenID
	})
	return view, nil
}

// probeFlowMatrixKeys loads the per-key gates once per request. Everything it
// reads is the same source the scheduler and the gateway use, so the matrix
// cannot drift from what a request would really be allowed to do.
func (s *Server) probeFlowMatrixKeys(ctx context.Context, env probeFlowEnv, tokens []int64) (map[int64]probeFlowMatrixKey, error) {
	out := make(map[int64]probeFlowMatrixKey, len(tokens))
	for _, token := range tokens {
		key := probeFlowMatrixKey{channelCooldown: map[string]bool{}}
		var err error
		if key.snapshot, err = s.Store.ProtocolSnapshot(ctx, token); err != nil {
			return nil, err
		}
		// A key without a pool row is not scheduled at all, so it cannot be ready.
		var config string
		err = s.Store.DB.QueryRowContext(ctx, `SELECT config FROM model_pool_config WHERE token_id=?`, token).Scan(&config)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if config != "" {
			var cfg domain.ModelPoolConfig
			if json.Unmarshal([]byte(config), &cfg) == nil {
				key.enabled = cfg.Enabled
			}
		}
		// A paid probe and a real request both require a verified balance mode;
		// this is the same BillingReady verdict the model-pool overview shows.
		var billing string
		err = s.Store.DB.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&billing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if billing != "" {
			var settings domain.TokenGatewaySettings
			if json.Unmarshal([]byte(billing), &settings) == nil {
				until, e := time.Parse(time.RFC3339, settings.ValidUntil)
				key.billingOK = e == nil && env.now.Before(until) && settings.BillingMode == "balance"
			}
		}
		// Bounded-age management facts: an expired snapshot, an exhausted balance
		// or a subscription key makes the key unusable even with fresh local
		// evidence. This is upstreamStatusReason, the same call the scheduler makes.
		if key.upstream, err = s.Store.UpstreamStatusReason(ctx, token, env.now); err != nil {
			return nil, err
		}
		if err = s.probeFlowMatrixCooldowns(ctx, env, token, &key); err != nil {
			return nil, err
		}
		out[token] = key
	}
	return out, nil
}

// probeFlowMatrixCooldowns collects the unexpired cooldowns that stop this key.
// Account/token scopes stop every model; a channel scope only stops the model it
// belongs to, exactly like recoveryScopes.
func (s *Server) probeFlowMatrixCooldowns(ctx context.Context, env probeFlowEnv, token int64, key *probeFlowMatrixKey) error {
	scopes, err := probeFlowRows(ctx, s.Store.DB, `SELECT until_at FROM gateway_cooldowns
		WHERE scope='account:'||(SELECT account_id FROM account_tokens WHERE id=?) OR scope='token:'||?`, func(rows *sql.Rows) (probeFlowCooldown, error) {
		var out probeFlowCooldown
		err := rows.Scan(&out.until)
		return out, err
	}, token, token)
	if err != nil {
		return err
	}
	for _, item := range scopes {
		if probeFlowCooldownActive(item.until, env.now) {
			key.accountBlocked = true
		}
	}
	channels, err := probeFlowRows(ctx, s.Store.DB, `SELECT rc.upstream_model,g.until_at FROM gateway_cooldowns g
		JOIN route_channels rc ON g.scope='channel:'||rc.id WHERE rc.token_id=?`, func(rows *sql.Rows) (probeFlowModelCooldown, error) {
		var out probeFlowModelCooldown
		err := rows.Scan(&out.model, &out.until)
		return out, err
	}, token)
	if err != nil {
		return err
	}
	for _, item := range channels {
		if probeFlowCooldownActive(item.until, env.now) {
			key.channelCooldown[item.model] = true
		}
	}
	return nil
}

// probeFlowCooldownActive fails closed: an unparsable timestamp blocks, so a
// corrupt row can never silently authorize traffic.
func probeFlowCooldownActive(until string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, until)
	return err != nil || at.After(now)
}

// probeFlowMatrixCell decides one cell. `ready` is the only green state and it
// requires current evidence on this credential/endpoint *and* every runtime gate
// the gateway would apply; a cell that is disabled, rotated, unbilled, upstream
// unavailable or cooling down is blocked instead of green.
func (s *Server) probeFlowMatrixCell(ctx context.Context, token int64, key probeFlowMatrixKey, model string, probe *probeFlowCellProbe) (probeFlowCellState, error) {
	// The pool switch is checked first: with the pool off nothing runs, and
	// PoolProtocolReady would report the same row as "no evidence", which reads
	// like a missing probe instead of a switch the operator turned off.
	// A recorded failure is the most specific fact about the last attempt, so it
	// is reported even when a switch would also explain the idle key.
	failure := func() probeFlowCellState {
		class := probe.failure
		if class == "" {
			class = probeFlowClassOf(probe.errorCode)
		}
		return probeFlowCellState{state: "blocked", lastError: probe.errorCode, failureClass: class, errorText: probeFlowErrorLabel(class, probe.errorCode)}
	}
	// The pool switch is checked before the evidence: with the pool off nothing
	// runs, and PoolProtocolReady would report the same row as "no evidence",
	// which reads like a missing probe instead of a switch the operator turned off.
	if !key.enabled {
		if probe.status == "failed" {
			return failure(), nil
		}
		return probeFlowCellState{state: "blocked", lastError: "pool_disabled", errorText: probeFlowMatrixReason("pool_disabled")}, nil
	}
	evidence := false
	// protocols only holds passed/retry rows, so a stale passed row is re-checked
	// here instead of trusting the aggregated status: a later failed row could
	// otherwise make the cell look failed while another protocol is still valid.
	for _, protocol := range probe.protocols {
		ready, err := s.Store.PoolProtocolReady(ctx, token, model, protocol, key.snapshot.Endpoint)
		if err != nil {
			return probeFlowCellState{}, err
		}
		if ready {
			evidence = true
			break
		}
	}
	if !evidence {
		if probe.status == "failed" {
			return failure(), nil
		}
		// Expired, never probed, or earned on a credential/endpoint that no longer
		// exists: not a failure, but it must be probed again.
		return probeFlowCellState{state: "probe_required"}, nil
	}
	switch {
	case !key.billingOK:
		return probeFlowCellState{state: "blocked", lastError: "billing_required", errorText: probeFlowMatrixReason("billing_required")}, nil
	case key.upstream != "":
		return probeFlowCellState{state: "blocked", lastError: key.upstream, errorText: probeFlowMatrixReason(key.upstream)}, nil
	case key.accountBlocked || key.channelCooldown[model]:
		return probeFlowCellState{state: "blocked", lastError: "upstream_cooldown", errorText: probeFlowMatrixReason("upstream_cooldown")}, nil
	}
	return probeFlowCellState{state: "ready"}, nil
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
	// The page used to print "详见原始详情" for the error code because the code was
	// missing from the payload it shows. Keeping it inside detail makes the raw
	// JSON self-contained: copying one event into a report keeps the code.
	view.Detail = probeFlowDetailWithCode(view.Detail, view.ErrorCode)
	write(w, 200, view)
}

// probeFlowDetailWithCode merges errorCode into an object-shaped detail payload
// without touching the fields the scheduler already wrote. A non-object payload
// (plain text, array) is left alone: rewriting it would destroy the evidence the
// operator is looking at.
func probeFlowDetailWithCode(detail, code string) string {
	if code == "" {
		return detail
	}
	document := map[string]any{}
	if detail != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(detail), &parsed) != nil || parsed == nil {
			return detail
		}
		document = parsed
	}
	if _, ok := document["errorCode"]; !ok {
		document["errorCode"] = code
	}
	raw, err := json.Marshal(document)
	if err != nil {
		return detail
	}
	return string(raw)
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
