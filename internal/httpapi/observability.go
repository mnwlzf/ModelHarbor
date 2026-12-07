package httpapi

// 观测读接口：/api/v1/admin/observability/*（契约 docs/probe-observability.md §4）。
//
// 六个只读视图 + 一个管理员动作（重置当日探测预算）。这一层的唯一职责是
// "形状"：字段名、嵌套、空数组与 RFC3339 本地时区，全部逐字来自契约 §4；
// 数据怎么查由 persistence 决定，不做改名、不做省略。
//
// 既有 /probe-flow/* 接口保持原样（契约 §6），两套视图共用底层的探测历史，
// 但互不替代：probe-flow 是池内部审计，这里是跨模块观察流。

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
)

const (
	obsDefaultEventLimit = 100
	obsMaxEventLimit     = 1000
	// obsDefaultWindow / obsMaxTimelineHours mirror the contract defaults of §4.1
	// and §4.4.
	obsDefaultWindow      = "24h"
	obsDefaultTimelineHrs = 24
	obsMaxTimelineHours   = 24 * 30
)

// obsWindows is contract §4.1's window set. The key travels back in the payload
// unchanged, so the page can render "近 7 天" without re-deriving it.
var obsWindows = map[string]time.Duration{
	"1h":  time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
}

// obsStamp renders a moment the way §5 requires: RFC3339 in the local zone, and
// an empty string for "never" (the contract's own empty-string convention).
func obsStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(time.Local).Format(time.RFC3339)
}

// obsWindow parses ?window= of /summary and /channels.
func obsWindow(w http.ResponseWriter, r *http.Request) (string, time.Duration, bool) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = obsDefaultWindow
	}
	span, ok := obsWindows[window]
	if !ok {
		problem(w, 400, "invalid_window", "窗口取值需为 1h、24h 或 7d")
		return "", 0, false
	}
	return window, span, true
}

// ---------------------------------------------------------------------------
// §4.1 聚合指标
// ---------------------------------------------------------------------------

type obsProbesView struct {
	Total         int            `json:"total"`
	Healthy       int            `json:"healthy"`
	Failed        int            `json:"failed"`
	ByTrigger     map[string]int `json:"byTrigger"`
	Tokens        int64          `json:"tokens"`
	AvgDurationMs int64          `json:"avgDurationMs"`
	DroppedEvents int64          `json:"droppedEvents"`
}

type obsGateView struct {
	Requests         int            `json:"requests"`
	NoCandidate      int            `json:"noCandidate"`
	DegradedFallback int            `json:"degradedFallback"`
	RejectedReasons  map[string]int `json:"rejectedReasons"`
}

type obsChannelsView struct {
	Total    int `json:"total"`
	Healthy  int `json:"healthy"`
	Degraded int `json:"degraded"`
	Failed   int `json:"failed"`
	Unknown  int `json:"unknown"`
}

type obsBudgetView struct {
	Used     int  `json:"used"`
	Limit    int  `json:"limit"`
	Rejected int  `json:"rejected"`
	Paused   bool `json:"paused"`
}

type obsDegradeView struct {
	Retries             int `json:"retries"`
	Success             int `json:"success"`
	BlockedCapabilities int `json:"blockedCapabilities"`
}

type obsSummaryView struct {
	Window   string          `json:"window"`
	Probes   obsProbesView   `json:"probes"`
	Gate     obsGateView     `json:"gate"`
	Channels obsChannelsView `json:"channels"`
	Budget   obsBudgetView   `json:"budget"`
	Degrade  obsDegradeView  `json:"degrade"`
}

func (s *Server) observabilitySummary(w http.ResponseWriter, r *http.Request) {
	window, span, ok := obsWindow(w, r)
	if !ok {
		return
	}
	now := time.Now()
	summary, err := s.Store.ObservabilitySummary(r.Context(), window, now.Add(-span), now)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, obsSummaryView{
		Window: summary.Window,
		Probes: obsProbesView{
			Total:         summary.Probes.Total,
			Healthy:       summary.Probes.Healthy,
			Failed:        summary.Probes.Failed,
			ByTrigger:     obsMap(summary.Probes.ByTrigger),
			Tokens:        summary.Probes.Tokens,
			AvgDurationMs: summary.Probes.AvgDurationMs,
			// The queue's own health: a non-zero count means the observation
			// stream itself lost events, which is the one number that explains a
			// summary that looks too quiet.
			DroppedEvents: observability.Dropped(),
		},
		Gate: obsGateView{
			Requests:         summary.Gate.Requests,
			NoCandidate:      summary.Gate.NoCandidate,
			DegradedFallback: summary.Gate.DegradedFallback,
			RejectedReasons:  obsMap(summary.Gate.RejectedReasons),
		},
		Channels: obsChannelsView{
			Total:    summary.Channels.Total,
			Healthy:  summary.Channels.Healthy,
			Degraded: summary.Channels.Degraded,
			Failed:   summary.Channels.Failed,
			Unknown:  summary.Channels.Unknown,
		},
		Budget: obsBudgetView{
			Used:     summary.Budget.Used,
			Limit:    summary.Budget.Limit,
			Rejected: summary.Budget.Rejected,
			Paused:   summary.Budget.Paused,
		},
		Degrade: obsDegradeView{
			Retries:             summary.Degrade.Retries,
			Success:             summary.Degrade.Success,
			BlockedCapabilities: summary.Degrade.BlockedCapabilities,
		},
	})
}

// obsMap guarantees `{}` instead of `null` for every count map.
func obsMap(source map[string]int) map[string]int {
	out := make(map[string]int, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

// ---------------------------------------------------------------------------
// §4.2 事件流
// ---------------------------------------------------------------------------

type obsEventView struct {
	ID         int64          `json:"id"`
	At         string         `json:"at"`
	Kind       string         `json:"kind"`
	TokenID    int64          `json:"tokenId"`
	Protocol   string         `json:"protocol"`
	Model      string         `json:"model"`
	RequestID  string         `json:"requestId"`
	Outcome    string         `json:"outcome"`
	Reason     string         `json:"reason"`
	Trigger    string         `json:"trigger"`
	HTTPStatus int            `json:"httpStatus"`
	DurationMs int64          `json:"durationMs"`
	TokensIn   int64          `json:"tokensIn"`
	TokensOut  int64          `json:"tokensOut"`
	Fields     map[string]any `json:"fields"`
}

type obsEventsView struct {
	Items      []obsEventView `json:"items"`
	NextCursor string         `json:"nextCursor"`
}

func obsEventViews(events []persistence.ObservabilityEvent) []obsEventView {
	out := make([]obsEventView, 0, len(events))
	for _, event := range events {
		out = append(out, obsEventView{
			ID:         event.ID,
			At:         obsStamp(event.At),
			Kind:       event.Kind,
			TokenID:    event.TokenID,
			Protocol:   event.Protocol,
			Model:      event.Model,
			RequestID:  event.RequestID,
			Outcome:    event.Outcome,
			Reason:     event.Reason,
			Trigger:    event.Trigger,
			HTTPStatus: event.HTTPStatus,
			DurationMs: event.DurationMs,
			TokensIn:   event.TokensIn,
			TokensOut:  event.TokensOut,
			Fields:     obsFields(event.Fields),
		})
	}
	return out
}

func obsFields(fields map[string]any) map[string]any {
	if fields == nil {
		return map[string]any{}
	}
	return fields
}

func (s *Server) observabilityEvents(w http.ResponseWriter, r *http.Request) {
	filter, ok := obsEventFilter(w, r)
	if !ok {
		return
	}
	items, next, err := s.Store.ObservabilityEventPage(r.Context(), filter)
	if err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, obsEventsView{Items: obsEventViews(items), NextCursor: next})
}

func obsEventFilter(w http.ResponseWriter, r *http.Request) (persistence.ObservabilityEventFilter, bool) {
	query := r.URL.Query()
	filter := persistence.ObservabilityEventFilter{Limit: obsDefaultEventLimit}
	for _, item := range []struct {
		key    string
		limit  int
		target *string
	}{
		{"kind", 64, &filter.Kind},
		{"requestId", 200, &filter.RequestID},
		{"outcome", 64, &filter.Outcome},
	} {
		value := query.Get(item.key)
		if len(value) > item.limit {
			problem(w, 400, "invalid_filter", "筛选条件过长")
			return filter, false
		}
		*item.target = value
	}
	if raw := query.Get("tokenId"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 {
			problem(w, 400, "invalid_id", "Key 编号无效")
			return filter, false
		}
		filter.TokenID = value
	}
	for _, item := range []struct {
		key    string
		target *time.Time
	}{
		{"from", &filter.From},
		{"to", &filter.To},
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
		*item.target = stamp
	}
	if raw := query.Get("cursor"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 {
			problem(w, 400, "invalid_cursor", "分页游标无效")
			return filter, false
		}
		filter.Cursor = value
	}
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			problem(w, 400, "invalid_limit", "条数上限需为正整数")
			return filter, false
		}
		// An oversized limit is clamped instead of rejected: a page asking for
		// "everything" must still render.
		if value > obsMaxEventLimit {
			value = obsMaxEventLimit
		}
		filter.Limit = value
	}
	return filter, true
}

// ---------------------------------------------------------------------------
// §4.3 渠道健康
// ---------------------------------------------------------------------------

type obsChannelProbesView struct {
	Total  int `json:"total"`
	Failed int `json:"failed"`
}

type obsChannelRequestsView struct {
	Total       int     `json:"total"`
	Failed      int     `json:"failed"`
	SuccessRate float64 `json:"successRate"`
}

type obsChannelBudgetView struct {
	Used  int `json:"used"`
	Limit int `json:"limit"`
}

type obsChannelView struct {
	TokenID       int64                  `json:"tokenId"`
	TokenName     string                 `json:"tokenName"`
	Protocol      string                 `json:"protocol"`
	State         string                 `json:"state"`
	CooldownUntil string                 `json:"cooldownUntil"`
	Reason        string                 `json:"reason"`
	LastProbeAt   string                 `json:"lastProbeAt"`
	LastSuccessAt string                 `json:"lastSuccessAt"`
	LastFailureAt string                 `json:"lastFailureAt"`
	Probes        obsChannelProbesView   `json:"probes"`
	Requests      obsChannelRequestsView `json:"requests"`
	Budget        obsChannelBudgetView   `json:"budget"`
}

type obsChannelsList struct {
	Items []obsChannelView `json:"items"`
}

func (s *Server) observabilityChannels(w http.ResponseWriter, r *http.Request) {
	_, span, ok := obsWindow(w, r)
	if !ok {
		return
	}
	now := time.Now()
	channels, err := s.Store.ObservabilityChannels(r.Context(), now.Add(-span), now)
	if err != nil {
		s.internal(w, err)
		return
	}
	items := make([]obsChannelView, 0, len(channels))
	for _, channel := range channels {
		items = append(items, obsChannelView{
			TokenID:       channel.TokenID,
			TokenName:     channel.TokenName,
			Protocol:      channel.Protocol,
			State:         channel.State,
			CooldownUntil: obsStamp(channel.CooldownUntil),
			Reason:        channel.Reason,
			LastProbeAt:   obsStamp(channel.LastProbeAt),
			LastSuccessAt: obsStamp(channel.LastSuccessAt),
			LastFailureAt: obsStamp(channel.LastFailureAt),
			Probes:        obsChannelProbesView{Total: channel.ProbesTotal, Failed: channel.ProbesFailed},
			Requests: obsChannelRequestsView{
				Total:       channel.RequestsTotal,
				Failed:      channel.RequestsFailed,
				SuccessRate: obsSuccessRate(channel.RequestsTotal, channel.RequestsFailed),
			},
			Budget: obsChannelBudgetView{Used: channel.BudgetUsed, Limit: channel.BudgetLimit},
		})
	}
	write(w, 200, obsChannelsList{Items: items})
}

// obsSuccessRate is the contract's 0.981: three decimals, 0 when nothing ran
// (never a division artifact or NaN).
func obsSuccessRate(total, failed int) float64 {
	if total <= 0 {
		return 0
	}
	rate := float64(total-failed) / float64(total)
	return float64(int64(rate*1000+0.5)) / 1000
}

// ---------------------------------------------------------------------------
// §4.4 单渠道时间线
// ---------------------------------------------------------------------------

type obsTransitionView struct {
	At            string `json:"at"`
	From          string `json:"from"`
	To            string `json:"to"`
	Reason        string `json:"reason"`
	CooldownUntil string `json:"cooldownUntil"`
}

type obsTimelineView struct {
	Transitions  []obsTransitionView `json:"transitions"`
	Probes       []obsEventView      `json:"probes"`
	Degradations []obsEventView      `json:"degradations"`
}

func (s *Server) observabilityTimeline(w http.ResponseWriter, r *http.Request) {
	tokenID, err := strconv.ParseInt(r.PathValue("tokenId"), 10, 64)
	if err != nil || tokenID <= 0 {
		problem(w, 400, "invalid_id", "Key 编号无效")
		return
	}
	protocol := strings.TrimSpace(r.PathValue("protocol"))
	if protocol == "" || len(protocol) > 32 {
		problem(w, 400, "invalid_protocol", "协议无效")
		return
	}
	hours := obsDefaultTimelineHrs
	if raw := r.URL.Query().Get("hours"); raw != "" {
		value, parseErr := strconv.Atoi(raw)
		if parseErr != nil || value < 1 {
			problem(w, 400, "invalid_hours", "小时数需为正整数")
			return
		}
		if value > obsMaxTimelineHours {
			value = obsMaxTimelineHours
		}
		hours = value
	}
	now := time.Now()
	timeline, err := s.Store.ObservabilityTimeline(r.Context(), tokenID, protocol, now.Add(-time.Duration(hours)*time.Hour), now)
	if err != nil {
		s.internal(w, err)
		return
	}
	view := obsTimelineView{
		Transitions:  make([]obsTransitionView, 0, len(timeline.Transitions)),
		Probes:       obsEventViews(timeline.Probes),
		Degradations: obsEventViews(timeline.Degradations),
	}
	for _, transition := range timeline.Transitions {
		view.Transitions = append(view.Transitions, obsTransitionView{
			At:            obsStamp(transition.At),
			From:          transition.From,
			To:            transition.To,
			Reason:        transition.Reason,
			CooldownUntil: obsStamp(transition.CooldownUntil),
		})
	}
	write(w, 200, view)
}

// ---------------------------------------------------------------------------
// §4.5 预算
// ---------------------------------------------------------------------------

type obsBudgetItemView struct {
	TokenID   int64          `json:"tokenId"`
	Used      int            `json:"used"`
	Limit     int            `json:"limit"`
	ByTrigger map[string]int `json:"byTrigger"`
	Tokens    int64          `json:"tokens"`
	Rejected  int            `json:"rejected"`
}

// obsBudgetDayView is deliberately not named obsBudgetView: that name belongs to
// the summary's nested block above.
type obsBudgetDayView struct {
	Day      string              `json:"day"`
	Items    []obsBudgetItemView `json:"items"`
	Paused   bool                `json:"paused"`
	PausedAt string              `json:"pausedAt"`
	ResetAt  string              `json:"resetAt"`
}

// obsBudgetDay resolves ?day=. Contract §4.5 documents `today`; an explicit
// YYYY-MM-DD (UTC, like the scheduler's day bucket) is also accepted so an
// operator can look at yesterday without waiting for midnight.
func obsBudgetDay(w http.ResponseWriter, r *http.Request, now time.Time) (time.Time, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("day"))
	if raw == "" || raw == "today" {
		return now.UTC().Truncate(24 * time.Hour), true
	}
	day, err := time.Parse("2006-01-02", raw)
	if err != nil {
		problem(w, 400, "invalid_day", "日期需为 today 或 YYYY-MM-DD")
		return time.Time{}, false
	}
	return day.UTC(), true
}

func (s *Server) observabilityBudget(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	day, ok := obsBudgetDay(w, r, now)
	if !ok {
		return
	}
	budget, err := s.Store.ObservabilityBudget(r.Context(), day.Add(12*time.Hour))
	if err != nil {
		s.internal(w, err)
		return
	}
	view := obsBudgetDayView{
		Day:      budget.Day.Format("2006-01-02"),
		Items:    make([]obsBudgetItemView, 0, len(budget.Items)),
		Paused:   budget.Paused,
		PausedAt: obsStamp(budget.PausedAt),
		// resetAt is the next automatic reset: the UTC day boundary the
		// scheduler itself uses (§2.2 budget.pause day_rollover).
		ResetAt: budget.Day.Add(24 * time.Hour).UTC().Format(time.RFC3339),
	}
	for _, item := range budget.Items {
		view.Items = append(view.Items, obsBudgetItemView{
			TokenID:   item.TokenID,
			Used:      item.Used,
			Limit:     item.Limit,
			ByTrigger: obsMap(item.ByTrigger),
			Tokens:    item.Tokens,
			Rejected:  item.Rejected,
		})
	}
	write(w, 200, view)
}

// observabilityBudgetReset clears today's probe budget for every key (or for one
// key when ?tokenId= is given) and records a budget.resume event, so /budget and
// /summary stop reporting `paused` immediately.
func (s *Server) observabilityBudgetReset(w http.ResponseWriter, r *http.Request) {
	var tokenID int64
	if raw := r.URL.Query().Get("tokenId"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 {
			problem(w, 400, "invalid_id", "Key 编号无效")
			return
		}
		tokenID = value
	}
	now := time.Now()
	day, ok := obsBudgetDay(w, r, now)
	if !ok {
		return
	}
	reset, err := s.Store.ResetObservabilityBudget(r.Context(), day, tokenID)
	if err != nil {
		s.internal(w, err)
		return
	}
	// The resume event is written synchronously: the operator pressed the button
	// and the very next /budget read must show paused=false. The async Emit path
	// would leave a window where the page still reports the old state.
	event := persistence.ObservabilityEvent{
		At:      now,
		Kind:    observability.KindBudgetResume,
		TokenID: tokenID,
		Outcome: "resumed",
		Reason:  "manual_reset",
	}
	if err = s.Store.InsertObservabilityEvents(r.Context(), []persistence.ObservabilityEvent{event}); err != nil {
		s.internal(w, err)
		return
	}
	write(w, 200, map[string]any{"ok": true, "day": day.Format("2006-01-02"), "tokenId": tokenID, "reset": reset})
}

// ---------------------------------------------------------------------------
// §4.6 单请求决策链
// ---------------------------------------------------------------------------

type obsAttemptView struct {
	Sequence   int    `json:"sequence"`
	ChannelID  int64  `json:"channelId"`
	TokenID    int64  `json:"tokenId"`
	Status     string `json:"status"`
	HTTPStatus int    `json:"httpStatus"`
	DurationMs int64  `json:"durationMs"`
	UpstreamID string `json:"upstreamId"`
}

type obsDegradationView struct {
	Attempt    int      `json:"attempt"`
	Capability string   `json:"capability"`
	Dropped    []string `json:"dropped"`
	Outcome    string   `json:"outcome"`
}

type obsTraceView struct {
	RequestID    string               `json:"requestId"`
	RouteID      int64                `json:"routeId"`
	Model        string               `json:"model"`
	Protocol     string               `json:"protocol"`
	Outcome      string               `json:"outcome"`
	Candidates   json.RawMessage      `json:"candidates"`
	Attempts     []obsAttemptView     `json:"attempts"`
	Degradations []obsDegradationView `json:"degradations"`
}

func (s *Server) observabilityTrace(w http.ResponseWriter, r *http.Request) {
	requestID := strings.TrimSpace(r.PathValue("requestId"))
	if requestID == "" || len(requestID) > 200 {
		problem(w, 400, "invalid_request_id", "请求编号无效")
		return
	}
	trace, err := s.Store.ObservabilityTrace(r.Context(), requestID)
	if err != nil {
		s.internal(w, err)
		return
	}
	if !trace.Found {
		problem(w, 404, "request_not_found", "该请求的决策链不存在或已超出保留期")
		return
	}
	candidates := trace.Candidates
	if len(candidates) == 0 {
		candidates = json.RawMessage("[]")
	}
	view := obsTraceView{
		RequestID:    trace.RequestID,
		RouteID:      trace.RouteID,
		Model:        trace.Model,
		Protocol:     trace.Protocol,
		Outcome:      trace.Outcome,
		Candidates:   candidates,
		Attempts:     make([]obsAttemptView, 0, len(trace.Attempts)),
		Degradations: make([]obsDegradationView, 0, len(trace.Degradations)),
	}
	for _, attempt := range trace.Attempts {
		view.Attempts = append(view.Attempts, obsAttemptView{
			Sequence:   attempt.Sequence,
			ChannelID:  attempt.ChannelID,
			TokenID:    attempt.TokenID,
			Status:     attempt.Status,
			HTTPStatus: attempt.HTTPStatus,
			DurationMs: attempt.DurationMs,
			UpstreamID: attempt.UpstreamID,
		})
	}
	for _, degradation := range trace.Degradations {
		dropped := degradation.Dropped
		if dropped == nil {
			dropped = []string{}
		}
		view.Degradations = append(view.Degradations, obsDegradationView{
			Attempt:    degradation.Attempt,
			Capability: degradation.Capability,
			Dropped:    dropped,
			Outcome:    degradation.Outcome,
		})
	}
	write(w, 200, view)
}
