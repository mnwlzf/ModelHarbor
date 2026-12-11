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
	"strings"
	"time"

	"modelharbor/internal/bizclock"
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
	// A 402 from the upstream is recorded as billing_required. It is an
	// account-scoped failure, and it reaches the matrix through the probe row, so
	// it needs both a label and a class here (see probeFlowClassOf).
	"billing_required": "计费证据失效，请核验计费",
	// Codes the probe/relay layers write but the page used to echo in English.
	"upstream_invalid_json":           "上游响应不是合法 JSON",
	"upstream_invalid_tool_arguments": "上游工具调用参数无法解析",
	"upstream_response_failed":        "上游响应失败",
	"upstream_not_sse":                "上游未按 SSE 流式返回",
	"upstream_stream_line_too_large":  "上游流式单行超出长度上限",
	"probe_response_context_expired":  "探测上下文已过期，将重试",
	// Not a failure: PoolStatus rewrites a row bound to a removed endpoint to
	// probe_required and only marks it with this code, so the cell stays gray.
	"endpoint_changed": "端点已变更，需重新探测",
	// The gateway now answers an upstream 402 with this outward code instead of
	// echoing the internal billing_required literal, and it reports a
	// prompt-level safety block as content_blocked. Both reach the timeline and
	// the event detail, so they need the same Chinese wording as the rest.
	"upstream_billing_unavailable": "上游账号余额不足，暂时无法完成请求",
	"content_blocked":              "内容被上游安全策略拦截",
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
	// An expired cooldown is not usable yet: the key waits for the paid recovery
	// probe. Showing it green was the "expired cooldown looks ready" bug.
	"upstream_recovery_pending": "冷却已结束，等待受限恢复探测",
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
	return bizclock.Stamp(time.Unix(v, 0))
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
	write(w, 200, probeFlowOverviewView{GeneratedAt: bizclock.Stamp(env.now), Keys: keys})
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
	//
	// The scheduler also skips a protocol the operator did not select and every
	// non-text model (scanProbeCandidate). Those rows were counted forever, so the
	// queue never drained. ProbeModelExcluded is a Go helper, hence the resolved
	// NOT IN list instead of a SQL predicate.
	excluded, err := s.probeFlowExcludedModels(ctx)
	if err != nil {
		return nil, err
	}
	excludedClause := ""
	excludedArgs := make([]any, 0, len(excluded))
	if len(excluded) > 0 {
		marks := make([]string, len(excluded))
		for i, model := range excluded {
			marks[i] = "?"
			excludedArgs = append(excludedArgs, model)
		}
		excludedClause = " AND p.model NOT IN (" + strings.Join(marks, ",") + ")"
	}
	due := env.probeDue
	// A failed row or a retry in backoff is parked until next_at and carries
	// valid_until=0; the old "valid_until<=now" test therefore counted it forever.
	// Only the scheduler's own due moment makes it actionable again.
	actionable := `(CASE
		WHEN p.status IN ('failed','retry') AND p.valid_until<=? THEN CASE WHEN p.next_at<=? THEN 1 ELSE 0 END
		WHEN p.tested_at=0 THEN 1
		WHEN ` + due + `>0 AND ` + due + `<=? THEN 1
		WHEN p.status IN ('passed','retry') AND p.valid_until<=? THEN 1
		ELSE 0 END)`
	// Overdue must be a subset of actionable. Counting the schedule alone reported
	// rows the queue deliberately excludes — a failed/retry row parked in backoff
	// whose due_at is already behind us — which produced the impossible
	// "0 待办 · 1 逾期" card. Reusing `actionable` keeps the two numbers on one
	// definition: overdue means "queued *and* past its planned moment".
	overdue := `(CASE WHEN ` + actionable + ` THEN CASE WHEN ` + due + `>0 AND ` + due + `<=? THEN 1 ELSE 0 END ELSE 0 END)`
	// Every placeholder of this aggregate is the same "now": the queue predicate
	// twice, plus the next-action moment. Counting them keeps the argument list in
	// sync with the SQL above instead of hard-coding a magic six.
	nowArgs := make([]any, strings.Count(actionable, "?")*2+2)
	for i := range nowArgs {
		nowArgs[i] = now
	}
	args := append(nowArgs, excludedArgs...)
	probes, err := probeFlowRows(ctx, s.Store.DB, `SELECT p.token_id,
		COALESCE(SUM(`+actionable+`),0),
		COALESCE(SUM(`+overdue+`),0),
		COALESCE(SUM(CASE WHEN p.tested_at=0 THEN 1 ELSE 0 END),0),
		COALESCE(MIN(CASE WHEN `+due+`>? THEN `+due+` END),0),
		COALESCE(MAX(p.tested_at),0)
		FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model
		WHERE m.enabled=1 AND m.available=1 AND m.manual_disabled=0
		AND EXISTS(SELECT 1 FROM json_each((SELECT c.config FROM model_pool_config c WHERE c.token_id=p.token_id),'$.protocols') WHERE value=p.protocol)`+excludedClause+`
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
	}, args...)
	if err != nil {
		return nil, err
	}
	// The scheduler bounds the discovery quota by the business day (ReservePoolWork:
	// bizclock.DayStart(now)) and counts only the 'probe' lane. A local day and
	// the 'first_probe' lane used to leak in here, so the page reported a quota
	// the scheduler never spent.
	dayStart := bizclock.DayStart(env.now).Unix()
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
			// Invariant guard: the card sums both numbers, and "0 待办 · 1 逾期" is
			// never a true statement. The SQL already derives overdue from the queue
			// predicate, so this only protects against a future edit drifting again.
			if keys[i].OverdueCount > keys[i].QueueLen {
				keys[i].OverdueCount = keys[i].QueueLen
			}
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

// probeFlowExcludedModels resolves the non-text model names once per request.
// The scheduler filters them in Go (ProbeModelExcluded), so the overview must
// use the same function instead of guessing with a SQL fragment.
func (s *Server) probeFlowExcludedModels(ctx context.Context) ([]string, error) {
	rows, err := probeFlowRows(ctx, s.Store.DB, `SELECT DISTINCT p.model FROM model_pool_probes p
		JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model
		WHERE m.enabled=1 AND m.available=1 AND m.manual_disabled=0`, func(rows *sql.Rows) (string, error) {
		var model string
		err := rows.Scan(&model)
		return model, err
	})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, model := range rows {
		if excluded, _ := persistence.ProbeModelExcluded(model); excluded {
			out = append(out, model)
		}
	}
	return out, nil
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

// probeFlowCellEvidence is one model_pool_probes row reduced to the fields the
// readiness verdict needs. Keeping the row's credential and endpoint is what
// lets the matrix reproduce PoolProtocolReady without a query per cell.
type probeFlowCellEvidence struct {
	protocol   string
	credential string
	endpoint   string
	status     string
	valid      int64
	errorCode  string
	// failure is the failure_class recorded for this attempt's protocol and error
	// code. It belongs to the evidence, never to the aggregated cell: one cell
	// merges several protocols and capabilities.
	failure string
}

type probeFlowCellProbe struct {
	protocol  string
	status    string
	tested    int64
	valid     int64
	due       int64
	errorCode string
	// passed holds passed/retry rows (the only statuses PoolProtocolReady accepts).
	// failed holds failed rows: only one bound to the current credential, selected
	// protocol and allowed endpoint may still paint the cell red.
	passed []probeFlowCellEvidence
	failed []probeFlowCellEvidence
}

// probeFlowMatrixKey is the per-key state the matrix needs to judge whether
// evidence is still usable. It mirrors the gates the gateway applies before it
// serves a request: pool switch, verified billing, upstream snapshot, cooldown.
type probeFlowMatrixKey struct {
	enabled   bool
	autoProbe bool
	billingOK bool
	upstream  string
	// protocols are the operator-selected protocols; evidence for anything else
	// is not usable, exactly like PoolProtocolReady's json_each check.
	protocols map[string]bool
	// endpoints holds every currently allowed endpoint fingerprint (site config
	// plus enabled apiEndpoints). A row bound to a removed endpoint is stale.
	endpoints  map[string]bool
	credential string
	// accountBlocked covers account:<id> and token:<id> cooldowns, which stop
	// every model of the key; channelCooldown is per model.
	accountBlocked  bool
	channelCooldown map[string]bool
	// accountRecovery/channelRecovery record cooldowns that already expired. With
	// autoProbe on they leave the key in upstream_recovery_pending until the paid
	// recovery probe passes, so they must not be painted green.
	accountRecovery bool
	channelRecovery map[string]bool
}

// probeFlowCellState is the verdict for one matrix cell. Only `ready` is green;
// every runtime gate produces `blocked` with the reason that stopped it.
type probeFlowCellState struct {
	state        string
	lastError    string
	failureClass string
	errorText    string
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
	probes, err := probeFlowRows(ctx, s.Store.DB, `SELECT p.token_id,p.model,p.protocol,p.status,p.tested_at,p.valid_until,`+env.probeDue+`,p.error_code,p.credential,p.endpoint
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
		var evidence probeFlowCellEvidence
		err := rows.Scan(&out.token, &out.model, &evidence.protocol, &out.probe.status, &out.probe.tested, &out.probe.valid, &out.probe.due, &evidence.errorCode, &evidence.credential, &evidence.endpoint)
		out.probe.protocol = evidence.protocol
		out.probe.errorCode = evidence.errorCode
		evidence.status = out.probe.status
		evidence.valid = out.probe.valid
		// Only a passed/retry row can carry usable evidence; a failed row keeps its
		// own status and must never make the cell look current.
		switch out.probe.status {
		case "passed", "retry":
			out.probe.passed = []probeFlowCellEvidence{evidence}
		case "failed":
			out.probe.failed = []probeFlowCellEvidence{evidence}
		}
		return out, err
	}, siteArgs...)
	if err != nil {
		return view, err
	}
	if env.hasEvents {
		// A site filter must reach the event table too: without it a single-site
		// matrix scanned every event of every site on each poll.
		eventFilter := ""
		eventArgs := []any{}
		if siteID > 0 {
			eventFilter = " AND site_id=?"
			eventArgs = []any{siteID}
		}
		// Only the keys this matrix actually renders can contribute a class; without
		// it an all-sites matrix grouped every failure event of the retention window.
		eventFilter += " AND token_id IN (" + probeFlowMarks(len(tokenIDs)) + ")"
		for _, token := range tokenIDs {
			eventArgs = append(eventArgs, token)
		}
		// The latest event of a (key, model) pair used to be applied to every
		// protocol row of that pair. One capability probe (tools, reasoning) or one
		// sibling protocol succeeding then handed its failure_class="none" to a row
		// that had really failed: the recorded class was non-empty, so the
		// probeFlowClassOf fallback never ran and the red cell reported
		// failureClass:"none". The class is therefore taken from a real failure of
		// the same protocol *and* the same error code, which is exactly the attempt
		// the row is reporting.
		latest, err := probeFlowRows(ctx, s.Store.DB, `SELECT e.token_id,e.model,e.upstream_protocol,e.error_code,e.failure_class
			FROM model_pool_probe_events e JOIN (
				SELECT token_id,model,upstream_protocol,error_code,MAX(id) AS id FROM model_pool_probe_events
				WHERE failure_class<>'' AND failure_class<>'none'`+eventFilter+`
				GROUP BY token_id,model,upstream_protocol,error_code) g ON g.id=e.id
			ORDER BY e.id DESC`, func(rows *sql.Rows) (struct {
			token    int64
			model    string
			protocol string
			code     string
			class    string
		}, error) {
			var out struct {
				token    int64
				model    string
				protocol string
				code     string
				class    string
			}
			err := rows.Scan(&out.token, &out.model, &out.protocol, &out.code, &out.class)
			return out, err
		}, eventArgs...)
		if err != nil {
			return view, err
		}
		type failureKey struct {
			token    int64
			model    string
			protocol string
			code     string
		}
		classes := make(map[failureKey]string, len(latest))
		// latestByProtocol is only the fallback for a row that recorded no code at
		// all; the scan is newest-first, so the first entry per protocol wins.
		latestByProtocol := make(map[[3]any]struct{ class, code string }, len(latest))
		for _, item := range latest {
			classes[failureKey{item.token, item.model, item.protocol, item.code}] = item.class
			group := [3]any{item.token, item.model, item.protocol}
			if _, ok := latestByProtocol[group]; !ok {
				latestByProtocol[group] = struct{ class, code string }{item.class, item.code}
			}
		}
		for i := range probes {
			item := &probes[i]
			class, code := "", item.probe.errorCode
			if code != "" {
				class = classes[failureKey{item.token, item.model, item.probe.protocol, code}]
			} else if item.probe.status == "failed" || item.probe.status == "retry" {
				// Only a row that is really reporting a failure may inherit the code of
				// the last real failure on its own protocol; a healthy row must never
				// look like it failed.
				if fallback, ok := latestByProtocol[[3]any{item.token, item.model, item.probe.protocol}]; ok {
					class, code = fallback.class, fallback.code
					item.probe.errorCode = code
				}
			}
			if class == "" && code == "" {
				continue
			}
			// The class travels with the evidence, not with the aggregated cell: a
			// cell merges several protocols, and a class that belongs to one of them
			// must never explain another one's failure.
			for j := range item.probe.passed {
				item.probe.passed[j].failure = class
			}
			for j := range item.probe.failed {
				item.probe.failed[j].failure = class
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
		current.passed = append(current.passed, item.probe.passed...)
		current.failed = append(current.failed, item.probe.failed...)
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
					// Listed by the catalog but never probed: no evidence at all. The
					// key's own gates still decide, though: a key whose pool is
					// switched off used to render as gray "待验证", which hid the
					// switch that stops it (probeFlowMatrixCell returns blocked).
					probe = &probeFlowCellProbe{}
				}
				cell.VerifiedAt = probeFlowStamp(probe.tested)
				cell.DueAt = probeFlowStamp(probe.due)
				state := probeFlowMatrixCell(keyStates[token], model, probe, env.now.Unix())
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
	if len(tokens) == 0 {
		return out, nil
	}
	// One query for every key-level gate: pool config, billing settings and the
	// management snapshot UpstreamStatusReason reads. The old code issued four
	// queries per key and then three more per matrix cell (PoolProtocolReady),
	// which serialised thousands of statements on the single SQLite connection.
	// The site base URL and options are no longer selected here: the batch below
	// reads them together with the credential.
	args := make([]any, len(tokens))
	for i, token := range tokens {
		args[i] = token
	}
	rows, err := probeFlowRows(ctx, s.Store.DB, `SELECT t.id,t.credential,
		COALESCE(c.config,''),COALESCE(g.settings,''),t.upstream_id,s.platform,
		COALESCE(m.snapshot,''),COALESCE(m.settings,'{}')
		FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id
		LEFT JOIN model_pool_config c ON c.token_id=t.id
		LEFT JOIN token_gateway_settings g ON g.token_id=t.id
		LEFT JOIN account_management m ON m.account_id=a.id
		WHERE t.id IN (`+probeFlowMarks(len(tokens))+`) ORDER BY t.id`, func(rows *sql.Rows) (struct {
		token      int64
		credential string
		config     string
		billing    string
		upstreamID int64
		platform   string
		snapshot   string
		settings   string
	}, error) {
		var item struct {
			token      int64
			credential string
			config     string
			billing    string
			upstreamID int64
			platform   string
			snapshot   string
			settings   string
		}
		err := rows.Scan(&item.token, &item.credential, &item.config, &item.billing,
			&item.upstreamID, &item.platform, &item.snapshot, &item.settings)
		return item, err
	}, args...)
	if err != nil {
		return nil, err
	}
	// The endpoint fingerprints come from persistence's hash helpers, so they are
	// read in one batch: ProtocolRoutes returns, for every key, the same
	// site-level snapshot and the same allowed endpoint hashes the per-key
	// helpers produced with 1+E statements each (one per key plus one per enabled
	// endpoint, all reading the same site row). The credential the probe rows
	// must match still comes from the batch query above (the same column
	// ProtocolSnapshot returned).
	routes, err := s.Store.ProtocolRoutes(ctx, tokens)
	if err != nil {
		return nil, err
	}
	for _, item := range rows {
		key := probeFlowMatrixKey{
			protocols:       map[string]bool{},
			channelCooldown: map[string]bool{},
			channelRecovery: map[string]bool{},
		}
		if item.config != "" {
			var cfg domain.ModelPoolConfig
			if json.Unmarshal([]byte(item.config), &cfg) == nil {
				key.enabled = cfg.Enabled
				key.autoProbe = cfg.AutoProbe
				for _, protocol := range cfg.Protocols {
					key.protocols[protocol] = true
				}
			}
		}
		// A paid probe and a real request both require a verified balance mode;
		// this is the same BillingReady verdict the model-pool overview shows.
		if item.billing != "" {
			var settings domain.TokenGatewaySettings
			if json.Unmarshal([]byte(item.billing), &settings) == nil {
				until, e := time.Parse(time.RFC3339, settings.ValidUntil)
				key.billingOK = e == nil && env.now.Before(until) && settings.BillingMode == "balance"
			}
		}
		// Bounded-age management facts, evaluated from the same row the scheduler's
		// upstreamStatusReason reads (see probeFlowUpstreamReason).
		key.upstream = probeFlowUpstreamReason(item.token, item.upstreamID, item.platform, item.snapshot, item.settings, env.now)
		key.credential = item.credential
		route, ok := routes[item.token]
		if !ok {
			// The key's site row disappeared between the two batch reads. The old
			// per-key read returned sql.ErrNoRows here; guessing an empty endpoint
			// set would silently paint every cell of that key as blocked instead.
			return nil, sql.ErrNoRows
		}
		// Every enabled sibling endpoint is allowed too: PoolProtocolReady accepts
		// evidence from any of them, and the batch already carries their hashes.
		endpoints := make(map[string]bool, len(route.Endpoints))
		for _, endpoint := range route.Endpoints {
			endpoints[endpoint.Hash] = true
		}
		key.endpoints = endpoints
		out[item.token] = key
	}
	if err = s.probeFlowMatrixCooldowns(ctx, env, tokens, out); err != nil {
		return nil, err
	}
	return out, nil
}

// probeFlowMarks builds the "?,?,?" placeholder list for an IN clause.
func probeFlowMarks(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// probeFlowMatrixCooldowns collects cooldowns for the whole batch in two
// queries. Account/token scopes stop every model; a channel scope only stops the
// model it belongs to, exactly like recoveryScopes. Expired rows are kept too:
// with autoProbe on they mean upstream_recovery_pending, not ready.
func (s *Server) probeFlowMatrixCooldowns(ctx context.Context, env probeFlowEnv, tokens []int64, keys map[int64]probeFlowMatrixKey) error {
	if len(tokens) == 0 {
		return nil
	}
	args := make([]any, len(tokens))
	for i, token := range tokens {
		args[i] = token
	}
	marks := probeFlowMarks(len(tokens))
	scopes, err := probeFlowRows(ctx, s.Store.DB, `SELECT t.id,g.until_at FROM account_tokens t
		JOIN gateway_cooldowns g ON g.scope='account:'||t.account_id OR g.scope='token:'||t.id
		WHERE t.id IN (`+marks+`)`, func(rows *sql.Rows) (struct {
		token int64
		until string
	}, error) {
		var item struct {
			token int64
			until string
		}
		err := rows.Scan(&item.token, &item.until)
		return item, err
	}, args...)
	if err != nil {
		return err
	}
	for _, item := range scopes {
		key := keys[item.token]
		if probeFlowCooldownActive(item.until, env.now) {
			key.accountBlocked = true
		} else {
			key.accountRecovery = true
		}
		keys[item.token] = key
	}
	channels, err := probeFlowRows(ctx, s.Store.DB, `SELECT rc.token_id,rc.upstream_model,g.until_at FROM gateway_cooldowns g
		JOIN route_channels rc ON g.scope='channel:'||rc.id WHERE rc.token_id IN (`+marks+`)`, func(rows *sql.Rows) (struct {
		token int64
		model string
		until string
	}, error) {
		var item struct {
			token int64
			model string
			until string
		}
		err := rows.Scan(&item.token, &item.model, &item.until)
		return item, err
	}, args...)
	if err != nil {
		return err
	}
	for _, item := range channels {
		key := keys[item.token]
		if probeFlowCooldownActive(item.until, env.now) {
			key.channelCooldown[item.model] = true
		} else {
			key.channelRecovery[item.model] = true
		}
		keys[item.token] = key
	}
	return nil
}

// probeFlowUpstreamReason mirrors persistence.UpstreamStatusReason. That helper
// takes one key at a time, and calling it inside the cell loop was the N+1 the
// matrix has to avoid; the batch loader already selected the same
// account_management row, so the branches are evaluated here in the same order.
// Keep them in sync: the scheduler must never see a different verdict.
func probeFlowUpstreamReason(token, upstreamID int64, platform, raw, settings string, now time.Time) string {
	if platform != "sub2api" {
		return ""
	}
	if raw == "" {
		if upstreamID > 0 {
			return "upstream_status_unverified"
		}
		return ""
	}
	var snap domain.ManagementSnapshot
	var cfg domain.ManagementSettings
	if json.Unmarshal([]byte(raw), &snap) != nil || json.Unmarshal([]byte(settings), &cfg) != nil {
		return "upstream_status_unverified"
	}
	// 自动同步始终开启：快照有效期跟着同步周期走（至少 15 分钟、最多一天），
	// 同步停摆就必须表现为过期，而不是让旧快照一直给路由背书。
	ttl := time.Duration(cfg.IntervalMinutes*2) * time.Minute
	if ttl < 15*time.Minute {
		ttl = 15 * time.Minute
	}
	if ttl > 24*time.Hour {
		ttl = 24 * time.Hour
	}
	at, e := time.Parse(time.RFC3339Nano, snap.SyncedAt)
	if e != nil || at.After(now.Add(time.Minute)) || !now.Before(at.Add(ttl)) {
		return "upstream_status_expired"
	}
	if snap.Profile.Status != "active" {
		return "upstream_account_unavailable"
	}
	if snap.Profile.Balance != nil && *snap.Profile.Balance <= 0 {
		return "upstream_balance_exhausted"
	}
	for _, k := range snap.Keys {
		if k.LocalTokenID != token {
			continue
		}
		if upstreamID <= 0 || upstreamID != k.ID {
			return "upstream_key_identity_unverified"
		}
		if k.Status != "active" {
			return "upstream_key_unavailable"
		}
		if k.ExpiresAt != "" {
			expiry, e := time.Parse(time.RFC3339, k.ExpiresAt)
			if e != nil || !now.Before(expiry) {
				return "upstream_key_expired"
			}
		}
		if k.Quota != nil && *k.Quota > 0 && k.QuotaUsed != nil && *k.QuotaUsed >= *k.Quota {
			return "upstream_quota_exhausted"
		}
		if k.GroupID != nil {
			for _, g := range snap.Groups {
				if g.ID == *k.GroupID {
					if g.Status != "active" {
						return "upstream_group_unavailable"
					}
					if g.SubscriptionType == "subscription" {
						return "subscription_not_supported"
					}
					if g.SubscriptionType != "standard" {
						return "billing_mode_unverified"
					}
					return ""
				}
			}
			return "upstream_group_unavailable"
		}
		return "billing_mode_unverified"
	}
	if upstreamID > 0 {
		return "upstream_key_missing"
	}
	return ""
}

// probeFlowCooldownActive fails closed: an unparsable timestamp blocks, so a
// corrupt row can never silently authorize traffic.
func probeFlowCooldownActive(until string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, until)
	return err != nil || at.After(now)
}

// probeFlowMatrixCell decides one cell in memory. `ready` is the only green state
// and it requires current evidence on this credential/endpoint *and* every
// runtime gate the gateway would apply; a cell that is disabled, rotated,
// unbilled, upstream unavailable, cooling down or waiting for a recovery probe
// is blocked instead of green.
func probeFlowMatrixCell(key probeFlowMatrixKey, model string, probe *probeFlowCellProbe, now int64) probeFlowCellState {
	// PoolProtocolReady accepts only a row bound to the current credential, the
	// currently allowed endpoints and a selected protocol. Re-checking those
	// three facts here is what lets one batch query replace a query per cell.
	current := func(evidence probeFlowCellEvidence) bool {
		if evidence.credential != key.credential {
			return false
		}
		if !key.protocols[evidence.protocol] {
			return false
		}
		return evidence.endpoint == "" || key.endpoints[evidence.endpoint]
	}
	ready := func() bool {
		for _, evidence := range probe.passed {
			if evidence.valid > now && current(evidence) {
				return true
			}
		}
		return false
	}
	// A failure (or a retry) earned on an old credential, a removed endpoint or a
	// protocol the operator no longer selected describes a target that no longer
	// exists: it must read as "probe again", never as a current red failure.
	currentFailure := func() (probeFlowCellEvidence, bool) {
		for _, evidence := range probe.failed {
			if current(evidence) {
				return evidence, true
			}
		}
		return probeFlowCellEvidence{}, false
	}
	currentRetry := func() (probeFlowCellEvidence, bool) {
		for _, evidence := range probe.passed {
			if evidence.status == "retry" && evidence.valid <= now && current(evidence) {
				return evidence, true
			}
		}
		return probeFlowCellEvidence{}, false
	}
	// failure builds the red/retry verdict from the evidence that triggered it. The
	// class comes from that evidence's own protocol; "none" is the recorded class of
	// a *successful* event and "" means the event table had nothing to say, so both
	// must fall back to the code table instead of reaching the page as a failure
	// class (a blocked cell used to report failureClass:"none").
	failure := func(state string, evidence probeFlowCellEvidence) probeFlowCellState {
		code := evidence.errorCode
		if code == "" {
			code = probe.errorCode
		}
		class := evidence.failure
		if class == "" || class == "none" {
			class = probeFlowClassOf(code)
		}
		return probeFlowCellState{state: state, lastError: code, failureClass: class, errorText: probeFlowErrorLabel(class, code)}
	}
	// The pool switch is checked before the evidence: with the pool off nothing
	// runs, and PoolProtocolReady would report the same row as "no evidence",
	// which reads like a missing probe instead of a switch the operator turned off.
	// A recorded current failure is the most specific fact about the last attempt,
	// so it is reported even when a switch would also explain the idle key.
	if !key.enabled {
		if evidence, ok := currentFailure(); ok {
			return failure("blocked", evidence)
		}
		return probeFlowCellState{state: "blocked", lastError: "pool_disabled", errorText: probeFlowMatrixReason("pool_disabled")}
	}
	if ready() {
		switch {
		// The upstream snapshot is judged before billing: a subscription key or an
		// expired upstream key is the real reason, and checking billing first used
		// to flatten both into billing_required.
		case key.upstream != "":
			return probeFlowCellState{state: "blocked", lastError: key.upstream, errorText: probeFlowMatrixReason(key.upstream)}
		case !key.billingOK:
			return probeFlowCellState{state: "blocked", lastError: "billing_required", errorText: probeFlowMatrixReason("billing_required")}
		case key.accountBlocked || key.channelCooldown[model]:
			return probeFlowCellState{state: "blocked", lastError: "upstream_cooldown", errorText: probeFlowMatrixReason("upstream_cooldown")}
		case key.autoProbe && (key.accountRecovery || key.channelRecovery[model]):
			// The cooldown expired but the paid recovery probe has not passed yet,
			// so the gateway still refuses the key (upstream_recovery_pending).
			return probeFlowCellState{state: "blocked", lastError: "upstream_recovery_pending", errorText: probeFlowMatrixReason("upstream_recovery_pending")}
		}
		return probeFlowCellState{state: "ready"}
	}
	if evidence, ok := currentFailure(); ok {
		return failure("blocked", evidence)
	}
	// A retry row is a transient failure (429/402/5xx/timeout) waiting for its
	// backoff. It is not "never probed", so the page must be able to tell the two
	// apart instead of painting both gray.
	if evidence, ok := currentRetry(); ok {
		return failure("probe_retry", evidence)
	}
	// Expired, never probed, or earned on a credential/endpoint that no longer
	// exists: not a failure, but it must be probed again.
	return probeFlowCellState{state: "probe_required"}
}

// probeFlowClassOf classifies an error code when the event table is absent and
// the recorded failure_class is therefore unavailable. §2.3 defines the split:
// credential/quota problems belong to the account, model rejections to the
// model, everything network-shaped to the transport. The code lists mirror
// persistence.ClassifyProbeFailure, which is what the write path stores, so the
// fallback can never contradict a recorded event.
func probeFlowClassOf(code string) string {
	switch code {
	case "":
		return ""
	case "upstream_auth_rejected", "upstream_rate_limited", "billing_required", "account_unavailable",
		// The outward 402 code says the same thing as billing_required: the
		// account has no balance left, so it belongs to the account.
		"upstream_billing_unavailable":
		return "account"
	case "upstream_request_rejected", "upstream_error_envelope", "upstream_invalid_envelope", "probe_feature_not_observed",
		// A 403 is "this key may not use this model/route", and a rejected tool
		// shape or a non-SSE stream is a hard conversion verdict: both belong to the
		// model, never to the account (ClassifyProbeFailure: 403 -> model).
		"upstream_invalid_tool_arguments", "upstream_not_sse", "model_missing", "model_disabled",
		// A prompt blocked by the upstream safety policy is a verdict about this
		// model's content policy, not a credential or network problem.
		"content_blocked":
		return "model"
	case "request_deadline_exceeded", "request_cancelled", "upstream_body_incomplete", "upstream_transport_unknown",
		// Malformed/failed/oversized upstream responses and a locally expired probe
		// context are transient (persistence.transientProbeFailure), so they are
		// transport-shaped rather than a verdict about the model.
		"upstream_invalid_json", "upstream_response_failed", "upstream_stream_line_too_large", "probe_response_context_expired":
		return "transport"
	}
	// endpoint_changed is a route marker ("probe again"), not a failure class.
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
	// 每次探测的消耗：token 来自上游响应，CostUSD 只有对账命中（costSource=actual）
	// 后才有值；costSource 为空表示还没有账本证据，页面不要把它显示成 0。
	InputTokens      int64  `json:"inputTokens"`
	OutputTokens     int64  `json:"outputTokens"`
	CacheReadTokens  int64  `json:"cacheReadTokens"`
	CacheWriteTokens int64  `json:"cacheWriteTokens"`
	CostUSD          string `json:"costUsd"`
	RateMultiplier   string `json:"rateMultiplier"`
	CostSource       string `json:"costSource"`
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
		events, err := probeFlowRows(ctx, s.Store.DB, `SELECT e.id,e.started_at,e.token_id,COALESCE(t.name,''),e.model,e.tier,e.status,e.http_status,e.failure_class,e.error_code,e.duration_ms,
			e.input_tokens,e.output_tokens,e.cache_read_tokens,e.cache_write_tokens,e.cost_usd,e.rate_multiplier,e.cost_source
			FROM model_pool_probe_events e LEFT JOIN account_tokens t ON t.id=e.token_id WHERE 1=1`+where+` ORDER BY e.started_at DESC,e.id DESC LIMIT ?`,
			func(rows *sql.Rows) (probeFlowItem, error) {
				var item probeFlowItem
				var at int64
				err := rows.Scan(&item.ID, &at, &item.TokenID, &item.TokenName, &item.Model, &item.Tier, &item.Status, &item.HTTPStatus, &item.FailureClass, &item.ErrorCode, &item.DurationMs,
					&item.InputTokens, &item.OutputTokens, &item.CacheReadTokens, &item.CacheWriteTokens, &item.CostUSD, &item.RateMultiplier, &item.CostSource)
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
	// 每次探测的消耗：token 一直有；CostUSD 来自上游账本，costSource=actual 之前为空。
	InputTokens      int64  `json:"inputTokens"`
	OutputTokens     int64  `json:"outputTokens"`
	CacheReadTokens  int64  `json:"cacheReadTokens"`
	CacheWriteTokens int64  `json:"cacheWriteTokens"`
	CostUSD          string `json:"costUsd"`
	RateMultiplier   string `json:"rateMultiplier"`
	CostSource       string `json:"costSource"`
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
		e.tier,e.started_at,e.finished_at,e.status,e.http_status,e.error_code,e.failure_class,e.duration_ms,e.request_bytes,e.response_bytes,e.state_before,e.state_after,e.detail,e.visit_id,
		e.input_tokens,e.output_tokens,e.cache_read_tokens,e.cache_write_tokens,e.cost_usd,e.rate_multiplier,e.cost_source
		FROM model_pool_probe_events e LEFT JOIN account_tokens t ON t.id=e.token_id WHERE e.id=?`, id).Scan(
		&view.ID, &view.SiteID, &view.AccountID, &view.TokenID, &view.TokenName, &view.Model, &view.UpstreamProtocol, &view.ClientProtocol, &view.Feature,
		&view.Tier, &started, &finished, &view.Status, &view.HTTPStatus, &view.ErrorCode, &view.FailureClass, &view.DurationMs, &view.RequestBytes, &view.ResponseBytes,
		&view.StateBefore, &view.StateAfter, &view.Detail, &view.VisitID,
		&view.InputTokens, &view.OutputTokens, &view.CacheReadTokens, &view.CacheWriteTokens, &view.CostUSD, &view.RateMultiplier, &view.CostSource)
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
	_ = out.Write([]string{"时间", "类型", "Key", "模型", "档位", "状态", "HTTP 状态", "失败归属", "错误码", "耗时(毫秒)", "输入token", "输出token", "缓存读token", "实报金额(USD)", "倍率", "决策", "原因", "队列长度", "记录编号"})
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
			strconv.FormatInt(item.InputTokens, 10),
			strconv.FormatInt(item.OutputTokens, 10),
			strconv.FormatInt(item.CacheReadTokens, 10),
			item.CostUSD,
			item.RateMultiplier,
			decision,
			item.ReasonText,
			strconv.Itoa(item.QueueLen),
			strconv.FormatInt(item.ID, 10),
		})
	}
	out.Flush()
}
