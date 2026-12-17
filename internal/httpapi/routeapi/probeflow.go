package routeapi

import (
	"context"
	"net/http"
	"sort"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
)

// timelineItem 是事件与决策合并展示的一行（FR-POOL-034）。
type timelineItem struct {
	Type     string    `json:"type"` // event | decision
	At       time.Time `json:"at"`
	TokenID  int64     `json:"tokenId"`
	Model    string    `json:"model,omitempty"`
	Protocol string    `json:"protocol,omitempty"`
	// ClientProtocol 仅转换链探测事件有值（protocol 记上游协议 P，clientProtocol 记客户端协议 C）；
	// 原生事件缺省。见 plan-m3 §6.2 / FR-POOL-024。
	ClientProtocol string `json:"clientProtocol,omitempty"`
	Tier           string `json:"tier,omitempty"`
	Status         string `json:"status,omitempty"`
	Decision       string `json:"decision,omitempty"`
	Reason         string `json:"reason,omitempty"`
	HTTPStatus     int    `json:"httpStatus,omitempty"`
	ErrorCode      string `json:"errorCode,omitempty"`
	FailureClass   string `json:"failureClass,omitempty"`
	DurationMS     int64  `json:"durationMs,omitempty"`
}

// handleProbeFlowOverview 汇总探测状态（只读本地记录，FR-POOL-035）。
func (d Deps) handleProbeFlowOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := d.now()
	probes, err := d.Store.ListAllProbes(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测证据失败")
		return
	}
	states := map[string]int{}
	failures := map[string]int{}
	tokens := map[int64]struct{}{}
	for _, probe := range probes {
		states[probe.Status]++
		if probe.FailureClass != "" {
			failures[probe.FailureClass]++
		}
		tokens[probe.TokenID] = struct{}{}
	}
	evidence, err := d.Store.ListAllProtocolEvidence(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取协议证据失败")
		return
	}
	// 转换链探测队列计数（plan-m3 §6.2 / FR-POOL-024）：独立于原生 probes，只读本地行。
	conversionProbes, err := d.Store.ListAllConversionProbes(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取转换探测失败")
		return
	}
	conversionStates := map[string]int{}
	for _, probe := range conversionProbes {
		conversionStates[probe.Status]++
	}
	supported, unsupported := 0, 0
	for _, item := range evidence {
		if item.Supported(now) {
			supported++
			continue
		}
		unsupported++
	}
	events, err := d.recentEvents(ctx, 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测事件失败")
		return
	}
	var lastEvent *time.Time
	if len(events) > 0 {
		at := events[0].At
		lastEvent = &at
	}
	writeOK(w, map[string]any{
		"generatedAt": now,
		"tokens":      len(tokens),
		"probes": map[string]any{
			"total":   len(probes),
			"passed":  states[domain.ProbePassed],
			"pending": states[domain.ProbePending],
			"failed":  states[domain.ProbeFailed],
			"retry":   states[domain.ProbeRetry],
		},
		"failureClasses": failures,
		// 转换链探测计数（plan-m3 §6.2）：total/passed/pending/failed/retry 与原生 probes 同口径。
		"conversion": map[string]any{
			"total":   len(conversionProbes),
			"passed":  conversionStates[domain.ConversionProbePassed],
			"pending": conversionStates[domain.ConversionProbePending],
			"failed":  conversionStates[domain.ConversionProbeFailed],
			"retry":   conversionStates[domain.ConversionProbeRetry],
		},
		"evidence": map[string]any{
			"total":       len(evidence),
			"supported":   supported,
			"unsupported": unsupported,
		},
		"lastEventAt": lastEvent,
		// 决策读取能力：注入 DecisionReader 即可用（GAP-26 已由 ListProbeDecisions 关闭）。
		"decisionsAvailable": d.Decisions != nil,
	})
}

// handleProbeFlowMatrix 输出 模型 × 协议 的状态矩阵。
func (d Deps) handleProbeFlowMatrix(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := d.now()
	resolver, err := d.Store.ModelNameResolver(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取模型名称映射失败")
		return
	}
	probes, err := d.Store.ListAllProbes(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测证据失败")
		return
	}
	type key struct{ model, protocol string }
	type matrixRow struct {
		Model, Protocol                       string
		Total, Passed, Failed, Retry, Pending int
	}
	rows := map[key]*matrixRow{}
	for _, probe := range probes {
		// FR-POOL-036：矩阵按规范模型名聚合，原始名不同的同模型只占一行。
		model := resolver.Canonical(probe.Model)
		k := key{model, probe.Protocol}
		row, ok := rows[k]
		if !ok {
			row = &matrixRow{Model: model, Protocol: probe.Protocol}
			rows[k] = row
		}
		row.Total++
		switch probe.Status {
		case domain.ProbePassed:
			row.Passed++
		case domain.ProbeFailed:
			row.Failed++
		case domain.ProbeRetry:
			row.Retry++
		case domain.ProbePending:
			row.Pending++
		}
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{
			"model":    row.Model,
			"protocol": row.Protocol,
			"total":    row.Total,
			"passed":   row.Passed,
			"failed":   row.Failed,
			"retry":    row.Retry,
			"pending":  row.Pending,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i]["model"].(string) != out[j]["model"].(string) {
			return out[i]["model"].(string) < out[j]["model"].(string)
		}
		return out[i]["protocol"].(string) < out[j]["protocol"].(string)
	})
	writeOK(w, map[string]any{"generatedAt": now, "rows": out})
}

// handleProbeFlowTimeline 合并事件与决策（按 at 倒序）。
func (d Deps) handleProbeFlowTimeline(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	limit, err := httpx.QueryInt(r, "limit", 50)
	if err != nil || limit < 1 || limit > 200 {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidPagination, "limit 必须在 1–200 之间")
		return
	}
	tokenFilter, err := httpx.QueryInt(r, "tokenId", 0)
	if err != nil || tokenFilter < 0 {
		writeError(w, http.StatusBadRequest, domain.CodeInvalidFilter, "tokenId 非法")
		return
	}
	resolver, err := d.Store.ModelNameResolver(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取模型名称映射失败")
		return
	}

	events, err := d.recentEvents(ctx, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测事件失败")
		return
	}
	items := make([]timelineItem, 0, limit)
	for _, event := range events {
		if tokenFilter > 0 && event.TokenID != int64(tokenFilter) {
			continue
		}
		items = append(items, timelineItem{
			Type: "event", At: event.At, TokenID: event.TokenID,
			Model: resolver.Canonical(event.Model), Protocol: event.Protocol, ClientProtocol: event.ClientProtocol, Tier: event.Tier,
			Status: event.Status, HTTPStatus: event.HTTPStatus,
			ErrorCode: event.ErrorCode, FailureClass: event.FailureClass, DurationMS: event.DurationMS,
		})
	}
	// 决策读取窗口与探测历史保留期一致（168 小时，FR-POOL-034）。
	if d.Decisions != nil {
		decisions, err := d.Decisions.ListProbeDecisions(ctx, d.now().Add(-7*24*time.Hour), limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, domain.CodeStorageError, "读取探测决策失败")
			return
		}
		for _, decision := range decisions {
			if tokenFilter > 0 && decision.TokenID != int64(tokenFilter) {
				continue
			}
			items = append(items, timelineItem{
				Type: "decision", At: decision.At, TokenID: decision.TokenID,
				Decision: decision.Decision, Reason: decision.Reason, Tier: decision.Tier,
			})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].At.After(items[j].At) })
	if len(items) > limit {
		items = items[:limit]
	}
	writeOK(w, map[string]any{
		"items":              items,
		"total":              len(items),
		"decisionsAvailable": d.Decisions != nil,
	})
}

// recentEvents 汇总所有 Key 的最近探测事件（按时间倒序）。
func (d Deps) recentEvents(ctx context.Context, limit int) ([]persistence.ProbeEvent, error) {
	probes, err := d.Store.ListAllProbes(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[int64]struct{}{}
	out := make([]persistence.ProbeEvent, 0, limit)
	for _, probe := range probes {
		if _, ok := seen[probe.TokenID]; ok {
			continue
		}
		seen[probe.TokenID] = struct{}{}
		events, err := d.Store.ListProbeEvents(ctx, probe.TokenID, limit)
		if err != nil {
			return nil, err
		}
		out = append(out, events...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
