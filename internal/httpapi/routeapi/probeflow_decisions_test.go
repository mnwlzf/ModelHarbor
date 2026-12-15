package routeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

type timelineItemJSON struct {
	Type           string `json:"type"`
	At             string `json:"at"`
	TokenID        int64  `json:"tokenId"`
	Model          string `json:"model"`
	Protocol       string `json:"protocol"`
	ClientProtocol string `json:"clientProtocol"`
	Tier           string `json:"tier"`
	Status         string `json:"status"`
	Decision       string `json:"decision"`
	Reason         string `json:"reason"`
	HTTPStatus     int    `json:"httpStatus"`
	ErrorCode      string `json:"errorCode"`
	FailureClass   string `json:"failureClass"`
	DurationMS     int64  `json:"durationMs"`
}

type timelineJSON struct {
	Items              []timelineItemJSON `json:"items"`
	Total              int                `json:"total"`
	DecisionsAvailable bool               `json:"decisionsAvailable"`
}

func decodeTimeline(t *testing.T, rec *httptest.ResponseRecorder) timelineJSON {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("timeline status = %d (body %s)", rec.Code, rec.Body.String())
	}
	var out timelineJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode timeline %q: %v", rec.Body.String(), err)
	}
	return out
}

func getFromMux(t *testing.T, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestProbeFlowTimelineMergesDecisions 覆盖 GAP-26 / FR-POOL-022/034：
// 注入持久层决策读取后，时间线把决策与事件按 at 倒序合并，overview 标记可用。
func TestProbeFlowTimelineMergesDecisions(t *testing.T) {
	f := newAPIFixture(t, 1)
	ctx := context.Background()
	now := f.now

	if _, err := f.store.AddProbeEvent(ctx, f.token.ID, f.model, domain.ProtocolChat, "discovery",
		domain.ProbePassed, 200, "", "none", 12, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("add event: %v", err)
	}
	// 决策：一条最新（token 1）、一条更早（token 999，用于过滤）、一条超出 7 天窗口。
	if err := f.store.AddProbeDecision(ctx, f.token.ID, "skipped", "not_due", "discovery", now.Add(-1*time.Hour)); err != nil {
		t.Fatalf("add decision 1: %v", err)
	}
	if err := f.store.AddProbeDecision(ctx, 999, "probe", "", "revalidation", now.Add(-3*time.Hour)); err != nil {
		t.Fatalf("add decision 2: %v", err)
	}
	if err := f.store.AddProbeDecision(ctx, f.token.ID, "skipped", "old", "discovery", now.Add(-8*24*time.Hour)); err != nil {
		t.Fatalf("add old decision: %v", err)
	}

	// 1) 合并后按 at 倒序：决策(-1h) → 事件(-2h) → 决策(-3h)；7 天外的决策不出现。
	tl := decodeTimeline(t, f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=10", nil))
	if !tl.DecisionsAvailable {
		t.Fatal("decisionsAvailable = false, want true when Decisions reader is injected")
	}
	if tl.Total != 3 || len(tl.Items) != 3 {
		t.Fatalf("timeline total/items = %d/%d, want 3/3: %s", tl.Total, len(tl.Items), f.mustTimelineBody(t))
	}
	if tl.Items[0].Type != "decision" || tl.Items[0].TokenID != f.token.ID ||
		tl.Items[0].Decision != "skipped" || tl.Items[0].Reason != "not_due" || tl.Items[0].Tier != "discovery" {
		t.Fatalf("item[0] = %+v, want newest decision", tl.Items[0])
	}
	if tl.Items[1].Type != "event" || tl.Items[1].TokenID != f.token.ID ||
		tl.Items[1].Model != f.model || tl.Items[1].Protocol != domain.ProtocolChat ||
		tl.Items[1].Status != domain.ProbePassed || tl.Items[1].HTTPStatus != 200 || tl.Items[1].DurationMS != 12 {
		t.Fatalf("item[1] = %+v, want probe event", tl.Items[1])
	}
	if tl.Items[2].Type != "decision" || tl.Items[2].TokenID != 999 ||
		tl.Items[2].Decision != "probe" || tl.Items[2].Reason != "" || tl.Items[2].Tier != "revalidation" {
		t.Fatalf("item[2] = %+v, want older decision", tl.Items[2])
	}
	// 时间戳必须可解析为 RFC3339Nano 且严格倒序。
	prev := time.Time{}
	for i, item := range tl.Items {
		at, err := time.Parse(time.RFC3339Nano, item.At)
		if err != nil {
			t.Fatalf("item[%d].at %q: %v", i, item.At, err)
		}
		if i > 0 && !prev.After(at) {
			t.Fatalf("items not in descending at order: item[%d] %s <= prev %s", i, at, prev)
		}
		prev = at
	}
	// decision 行不得带事件专属字段（JSON 形状保持兼容：omitempty 生效）。
	rawItems := func() []map[string]any {
		var body struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=10", nil).Body.Bytes(), &body); err != nil {
			t.Fatalf("decode raw timeline: %v", err)
		}
		return body.Items
	}()
	for _, key := range []string{"model", "protocol", "status", "httpStatus", "durationMs"} {
		if _, ok := rawItems[0][key]; ok {
			t.Fatalf("decision item must not contain %q: %v", key, rawItems[0])
		}
	}
	if _, ok := rawItems[2]["reason"]; ok {
		t.Fatalf("empty reason must be omitted: %v", rawItems[2])
	}

	// 2) tokenId 过滤只保留该 Key 的决策与事件。
	filtered := decodeTimeline(t, f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=10&tokenId="+strconvI64(f.token.ID), nil))
	if filtered.Total != 2 || len(filtered.Items) != 2 {
		t.Fatalf("filtered timeline = %s", f.mustTimelineBody(t))
	}
	for _, item := range filtered.Items {
		if item.TokenID != f.token.ID {
			t.Fatalf("filtered item tokenId = %d, want %d", item.TokenID, f.token.ID)
		}
	}

	// 3) limit 截断最新若干条。
	limited := decodeTimeline(t, f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=2", nil))
	if limited.Total != 2 || len(limited.Items) != 2 || limited.Items[0].Type != "decision" || limited.Items[1].Type != "event" {
		t.Fatalf("limited timeline = %s", f.mustTimelineBody(t))
	}

	// 4) overview 标记决策读取可用。
	overview := decodeEnvelope(t, f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/overview", nil))
	if got := overview["decisionsAvailable"]; got != true {
		t.Fatalf("overview decisionsAvailable = %v, want true", got)
	}
}

// TestProbeFlowWithoutDecisionReader 验证未注入 Decisions 时：
// decisionsAvailable=false，且 timeline 不返回伪造决策行（GAP-26 降级路径）。
func TestProbeFlowWithoutDecisionReader(t *testing.T) {
	f := newAPIFixture(t, 1)
	ctx := context.Background()
	now := f.now
	if _, err := f.store.AddProbeEvent(ctx, f.token.ID, f.model, domain.ProtocolChat, "discovery",
		domain.ProbePassed, 200, "", "none", 12, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("add event: %v", err)
	}
	if err := f.store.AddProbeDecision(ctx, f.token.ID, "skipped", "not_due", "discovery", now.Add(-1*time.Hour)); err != nil {
		t.Fatalf("add decision: %v", err)
	}

	mux := http.NewServeMux()
	Mount(mux, Deps{Store: f.store, Clock: f.clock, Planner: f.planner, Worker: f.worker})

	tl := decodeTimeline(t, getFromMux(t, mux, "/api/v1/admin/probe-flow/timeline?limit=10"))
	if tl.DecisionsAvailable {
		t.Fatal("decisionsAvailable = true without DecisionReader")
	}
	if len(tl.Items) != 1 || tl.Items[0].Type != "event" {
		t.Fatalf("timeline items = %+v, want only the probe event", tl.Items)
	}
	for _, item := range tl.Items {
		if item.Type == "decision" {
			t.Fatalf("unexpected forged decision row: %+v", item)
		}
	}

	overview := decodeEnvelope(t, getFromMux(t, mux, "/api/v1/admin/probe-flow/overview"))
	if got := overview["decisionsAvailable"]; got != false {
		t.Fatalf("overview decisionsAvailable = %v, want false", got)
	}
}

type failingDecisionReader struct{}

func (failingDecisionReader) ListProbeDecisions(context.Context, time.Time, int) ([]domain.ProbeDecision, error) {
	return nil, errors.New("decisions unavailable")
}

// 读取决策失败时 timeline 返回 500 storage_error，而不是静默丢弃决策。
func TestProbeFlowTimelineDecisionReadError(t *testing.T) {
	f := newAPIFixture(t, 1)
	mux := http.NewServeMux()
	Mount(mux, Deps{Store: f.store, Clock: f.clock, Planner: f.planner, Worker: f.worker, Decisions: failingDecisionReader{}})
	rec := getFromMux(t, mux, "/api/v1/admin/probe-flow/timeline?limit=10")
	expectError(t, rec, http.StatusInternalServerError, domain.CodeStorageError)
}

// TestProbeFlowConversionOverviewAndTimeline 覆盖 plan-m3 §6.2：
//   - /probe-flow/overview 增 conversion {total,passed,pending,failed,retry}（基于转换探测行）；
//   - /probe-flow/timeline 事件项带 clientProtocol（原生事件缺省）；
//   - Model Pool/matrix 语义不变：原生 probes 计数不混入转换探测行。
func TestProbeFlowConversionOverviewAndTimeline(t *testing.T) {
	f := newAPIFixture(t, 1)
	ctx := context.Background()
	now := f.now
	next := now.Add(24 * time.Hour)

	// 转换探测队列：通过 / 待验证 / 失败 / 重试各一条（含不同上游协议）。
	conversions := []domain.ConversionProbe{
		{TokenID: f.token.ID, Model: f.model, ClientProtocol: domain.ProtocolMessages, UpstreamProtocol: domain.ProtocolChat,
			Status: domain.ConversionProbePassed, TestedAt: &now},
		{TokenID: f.token.ID, Model: f.model, ClientProtocol: domain.ProtocolResponses, UpstreamProtocol: domain.ProtocolChat,
			Status: domain.ConversionProbeFailed, TestedAt: &now, NextAt: &next, FailCount: 1, ErrorCode: "upstream_model_not_found"},
		{TokenID: f.token.ID, Model: f.model, ClientProtocol: domain.ProtocolGemini, UpstreamProtocol: domain.ProtocolChat,
			Status: domain.ConversionProbePending},
		{TokenID: f.token.ID, Model: f.model, ClientProtocol: domain.ProtocolResponses, UpstreamProtocol: domain.ProtocolMessages,
			Status: domain.ConversionProbeRetry, TestedAt: &now, NextAt: &next, FailCount: 2, ErrorCode: "upstream_rate_limited"},
	}
	for _, cp := range conversions {
		if err := f.store.UpsertConversionProbe(ctx, cp); err != nil {
			t.Fatalf("upsert conversion probe: %v", err)
		}
	}

	// 事件：一条原生（client_protocol 空）与一条转换探测（protocol=chat, client_protocol=messages）。
	if _, err := f.store.AddProbeEvent(ctx, f.token.ID, f.model, domain.ProtocolChat, "discovery",
		domain.ProbePassed, 200, "", "none", 10, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("add native event: %v", err)
	}
	if _, err := f.store.AddProbeEvent(ctx, f.token.ID, f.model, domain.ProtocolChat, "discovery",
		domain.ProbePassed, 200, "", "none", 11, now.Add(-1*time.Hour), domain.ProtocolMessages); err != nil {
		t.Fatalf("add conversion event: %v", err)
	}

	// 1) overview 增 conversion 计数。
	overview := decodeEnvelope(t, f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/overview", nil))
	raw, ok := overview["conversion"]
	if !ok {
		t.Fatalf("overview missing conversion: %v", overview)
	}
	conv, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("overview.conversion type = %T, want object", raw)
	}
	wantConv := map[string]float64{"total": 4, "passed": 1, "pending": 1, "failed": 1, "retry": 1}
	for key, want := range wantConv {
		got, ok := conv[key].(float64)
		if !ok || got != want {
			t.Fatalf("overview.conversion.%s = %v, want %v (conversion=%v)", key, conv[key], want, conv)
		}
	}
	// 原生 probes 计数不混入转换探测行（fixture 有 1 条原生 passed）。
	probes, ok := overview["probes"].(map[string]any)
	if !ok {
		t.Fatalf("overview.probes type = %T, want object", overview["probes"])
	}
	if got := probes["total"]; got != float64(1) {
		t.Fatalf("overview.probes.total = %v, want 1 (native probes only)", got)
	}

	// 2) timeline 事件项带 clientProtocol；原生事件缺省。
	tl := decodeTimeline(t, f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=10", nil))
	if tl.Total != 2 || len(tl.Items) != 2 {
		t.Fatalf("timeline total/items = %d/%d, want 2/2: %s", tl.Total, len(tl.Items), f.mustTimelineBody(t))
	}
	// 倒序：转换事件（-1h）在前，原生事件（-2h）在后。
	if tl.Items[0].Type != "event" || tl.Items[0].Protocol != domain.ProtocolChat ||
		tl.Items[0].ClientProtocol != domain.ProtocolMessages {
		t.Fatalf("conversion event item = %+v, want protocol=chat clientProtocol=messages", tl.Items[0])
	}
	if tl.Items[1].Type != "event" || tl.Items[1].Protocol != domain.ProtocolChat || tl.Items[1].ClientProtocol != "" {
		t.Fatalf("native event item = %+v, want empty clientProtocol", tl.Items[1])
	}
	// 原生事件的 JSON 不得输出 clientProtocol 键（omitempty）。
	var rawBody struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=10", nil).Body.Bytes(), &rawBody); err != nil {
		t.Fatalf("decode raw timeline: %v", err)
	}
	if _, exists := rawBody.Items[1]["clientProtocol"]; exists {
		t.Fatalf("native event must omit clientProtocol: %v", rawBody.Items[1])
	}
	if got, _ := rawBody.Items[0]["clientProtocol"].(string); got != domain.ProtocolMessages {
		t.Fatalf("raw conversion event clientProtocol = %q, want messages", got)
	}
}

func (f *apiFixture) mustTimelineBody(t *testing.T) string {
	t.Helper()
	rec := f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=10", nil)
	return rec.Body.String()
}
