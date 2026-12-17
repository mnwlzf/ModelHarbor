package modelpool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 本文件覆盖 T5 转换链探测（docs/plan-m3.md §3；FR-POOL-024/025/029~033）：
//   - 按需排期：只有路由开启 allowConversion 且原生支持集合 S 非空才为 C∉S、P∈S 排期；
//   - 四档选择：manual > recovery（failed/retry 到期）> discovery（pending）；每 Key 每轮 1 件、原生优先；
//   - 执行方向：buildProbeRequest(C) → ConvertRequest(C,P) → 按 P 发送 → ConvertResponse(P,C) 判定；
//   - 失败三分类与证据写入（通过=永久；model 类=unsupported 24h；account/transport 不写链证据）；
//   - 事件 client_protocol=C、protocol=P 与决策；不调用 OnPassed、不写 model_pool_probes；
//   - 不占 discoveryDailyLimit，但计入同源 probe 预算。

const (
	// chatProbeResp 是最小 chat 响应（P=chat 时的上游返回）：带 finish_reason 与 usage，
	// 才能被成对桥转成 messages / responses / gemini（FR-PROTO-013/015）。
	chatProbeResp = `{"id":"chatcmpl-1","object":"chat.completion","model":"m",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"42"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}`
	// messagesProbeResp 是最小 messages 响应（P=messages 时的上游返回）。
	messagesProbeResp = `{"id":"msg_1","type":"message","role":"assistant","model":"m",` +
		`"content":[{"type":"text","text":"42"}],"stop_reason":"end_turn","stop_sequence":null,` +
		`"usage":{"input_tokens":5,"output_tokens":7}}`
)

type capturedCall struct {
	Path   string
	Header http.Header
	Body   []byte
}

type capturedCalls struct {
	mu    sync.Mutex
	calls []capturedCall
}

func (c *capturedCalls) add(path string, header http.Header, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, capturedCall{Path: path, Header: header.Clone(), Body: append([]byte(nil), body...)})
}

func (c *capturedCalls) list() []capturedCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]capturedCall(nil), c.calls...)
}

// conversionTestServer 起一个记录请求的 mock 上游。
func conversionTestServer(t *testing.T, respond func(path string) (int, string)) (*httptest.Server, *capturedCalls) {
	t.Helper()
	calls := &capturedCalls{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls.add(r.URL.Path, r.Header, body)
		status, respBody := respond(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, respBody)
	}))
	t.Cleanup(server.Close)
	return server, calls
}

// seedNativeEvidence 直接落"原生协议已通过"的协议证据（FR-POOL-024/030）：
// 只有 client == upstream 的 basic 证据进入原生支持集合 S。
func (h *harness) seedNativeEvidence(t *testing.T, model string, protocols ...string) {
	t.Helper()
	ctx := context.Background()
	now := h.clock.Now()
	for _, p := range protocols {
		if err := h.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: h.token.ID, Model: model,
			ClientProtocol: p, UpstreamProtocol: p, Feature: "basic",
			Status: domain.SupportSupported, TestedAt: now,
			ValidUntil: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), Source: "probe", SiteID: h.site.ID,
		}); err != nil {
			t.Fatalf("seed native evidence (%s): %v", p, err)
		}
	}
}

// seedPassedConversion 预置一条已通过的转换链（行 + 永久证据）：Maintain 不会再排它，
// 本轮选择按 (model, client_protocol, upstream_protocol) 排序落到下一条 pending 链上。
func (h *harness) seedPassedConversion(t *testing.T, model, client, upstream string) {
	t.Helper()
	ctx := context.Background()
	now := h.clock.Now()
	if err := h.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
		TokenID: h.token.ID, Model: model, ClientProtocol: client, UpstreamProtocol: upstream,
		Feature: "basic", Status: domain.SupportSupported, TestedAt: now,
		ValidUntil: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		Source:     domain.EvidenceSourceConversionProbe, SiteID: h.site.ID,
	}); err != nil {
		t.Fatalf("seed passed conversion evidence: %v", err)
	}
	if err := h.store.UpsertConversionProbe(ctx, domain.ConversionProbe{
		TokenID: h.token.ID, Model: model, ClientProtocol: client, UpstreamProtocol: upstream,
		Status: domain.ConversionProbePassed, TestedAt: &now,
	}); err != nil {
		t.Fatalf("seed passed conversion row: %v", err)
	}
}

// enableConversionRoute 建路由并开启 allowConversion，挂上该 Key 的渠道。
// 渠道刻意不写协议声明：转换探测通过后渠道设置必须原样保留（证明不调用 OnPassed）。
func (h *harness) enableConversionRoute(t *testing.T, model string) domain.Route {
	t.Helper()
	ctx := context.Background()
	route, err := h.store.CreateRoute(ctx, model, domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route %s: %v", model, err)
	}
	settings := route.Settings
	settings.AllowConversion = true
	if _, err := h.store.UpdateRouteSettings(ctx, route.ID, settings, 0); err != nil {
		t.Fatalf("enable allowConversion: %v", err)
	}
	if _, err := h.store.UpsertChannel(ctx, route.ID, h.token.ID, model, 0); err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	return route
}

func (h *harness) conversionRows(t *testing.T) []domain.ConversionProbe {
	t.Helper()
	rows, err := h.store.ListConversionProbesByToken(context.Background(), h.token.ID)
	if err != nil {
		t.Fatalf("list conversion probes: %v", err)
	}
	return rows
}

func findConversionRow(rows []domain.ConversionProbe, model, client, upstream string) *domain.ConversionProbe {
	for i := range rows {
		if rows[i].Model == model && rows[i].ClientProtocol == client && rows[i].UpstreamProtocol == upstream {
			return &rows[i]
		}
	}
	return nil
}

func (h *harness) evidenceByProtocol(t *testing.T, client, upstream string) *domain.ProtocolEvidence {
	t.Helper()
	list, err := h.store.ListProtocolEvidence(context.Background(), h.token.ID)
	if err != nil {
		t.Fatalf("list evidence: %v", err)
	}
	for i := range list {
		if list[i].ClientProtocol == client && list[i].UpstreamProtocol == upstream {
			return &list[i]
		}
	}
	return nil
}

func (h *harness) decisionsSince(t *testing.T, since time.Time) []domain.ProbeDecision {
	t.Helper()
	out, err := h.store.ListProbeDecisions(context.Background(), since, 50)
	if err != nil {
		t.Fatalf("list decisions: %v", err)
	}
	return out
}

// TestConversionProbesScheduledOnlyWhenAllowConversion 覆盖 plan-m3 §3.2 的排期触发条件：
//   - 未开启 allowConversion：即使原生已证也不排期（不花探测预算）；
//   - 开启后：对 C ∈ 四协议 \ S、P ∈ S 各排一行 pending；C ∈ S 不排；
//   - 原生支持集合为空的模型不排期；
//   - 排期只写 model_pool_conversion_probes，不写 model_pool_probes。
func TestConversionProbesScheduledOnlyWhenAllowConversion(t *testing.T) {
	server := jsonServer(t, chatOK)
	h := newHarness(t, server.URL, Options{})
	ctx := context.Background()

	h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
	route := h.enableConversionRoute(t, "m1")
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })

	// 1) 关闭 allowConversion：不排期。
	route, err := h.store.GetRouteByName(ctx, "m1")
	if err != nil {
		t.Fatalf("get route: %v", err)
	}
	settings := route.Settings
	settings.AllowConversion = false
	if _, err := h.store.UpdateRouteSettings(ctx, route.ID, settings, 0); err != nil {
		t.Fatalf("disable allowConversion: %v", err)
	}
	if err := h.worker.Maintain(ctx, h.clock.Now()); err != nil {
		t.Fatalf("maintain (conversion off): %v", err)
	}
	if rows := h.conversionRows(t); len(rows) != 0 {
		t.Fatalf("allowConversion=false must not schedule conversion probes: %+v", rows)
	}

	// 2) 开启 allowConversion：S=[chat] → 只排 messages/responses/gemini → chat。
	settings.AllowConversion = true
	if _, err := h.store.UpdateRouteSettings(ctx, route.ID, settings, 0); err != nil {
		t.Fatalf("enable allowConversion: %v", err)
	}
	// 3) 无原生证据的模型（同样开启转换并挂渠道）：S 为空 → 不排期。
	noNative := h.enableConversionRoute(t, "m-no-native")

	if err := h.worker.Maintain(ctx, h.clock.Now()); err != nil {
		t.Fatalf("maintain (conversion on): %v", err)
	}
	rows := h.conversionRows(t)
	if len(rows) != 3 {
		t.Fatalf("want 3 conversion probe rows (messages/responses/gemini -> chat), got %d: %+v", len(rows), rows)
	}
	wantClients := map[string]bool{domain.ProtocolMessages: true, domain.ProtocolResponses: true, domain.ProtocolGemini: true}
	for _, row := range rows {
		if row.Model != "m1" {
			t.Fatalf("unexpected model in conversion queue: %+v", row)
		}
		if row.UpstreamProtocol != domain.ProtocolChat {
			t.Fatalf("upstream protocol = %q, want chat (only native-supported P): %+v", row.UpstreamProtocol, row)
		}
		if !wantClients[row.ClientProtocol] {
			t.Fatalf("client protocol = %q, want one of messages/responses/gemini (chat ∈ S must not be scheduled)", row.ClientProtocol)
		}
		delete(wantClients, row.ClientProtocol)
		if row.Status != domain.ConversionProbePending || row.TestedAt != nil || row.NextAt != nil || row.FailCount != 0 {
			t.Fatalf("new conversion row = %+v, want empty pending", row)
		}
	}
	// 无原生证据的模型没有被排期。
	for _, row := range rows {
		if row.Model == noNative.Name {
			t.Fatalf("model without native support must not be scheduled: %+v", row)
		}
	}
	// 转换探测不得写进 model_pool_probes（原生探测表）。
	if probes := mustProbes(t, h); len(probes) != 0 {
		t.Fatalf("conversion scheduling must not write model_pool_probes: %+v", probes)
	}

	// 重复 Maintain 幂等：不重复插入、不改状态。
	if err := h.worker.Maintain(ctx, h.clock.Now()); err != nil {
		t.Fatalf("maintain again: %v", err)
	}
	if again := h.conversionRows(t); len(again) != 3 {
		t.Fatalf("maintain must be idempotent, got %d rows", len(again))
	}
}

// TestConversionProbePassMessagesToChat 覆盖转换探测通过路径（C=messages → P=chat）：
// 请求按上游协议 chat 发送且体已转换为 chat 形态；响应转回 messages 后校验内容；通过写永久证据与事件。
func TestConversionProbePassMessagesToChat(t *testing.T) {
	server, calls := conversionTestServer(t, func(path string) (int, string) {
		if path == "/v1/chat/completions" {
			return http.StatusOK, chatProbeResp
		}
		return http.StatusNotFound, `{"error":{"message":"not found"}}`
	})
	h := newHarness(t, server.URL, Options{})
	ctx := context.Background()

	h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
	h.enableConversionRoute(t, "m1")
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })

	// 预置 gemini→chat 已通过且证据有效：Maintain 不会再排它，本轮按排序取 messages→chat。
	now := h.clock.Now()
	h.seedPassedConversion(t, "m1", domain.ProtocolGemini, domain.ProtocolChat)

	h.run(t)

	// 1) 上游请求：按 P=chat 的路径/头发送，体是把 C=messages 挑战请求转换后的 chat 体。
	list := calls.list()
	if len(list) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(list))
	}
	call := list[0]
	if call.Path != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions (send with upstream P)", call.Path)
	}
	if v := call.Header.Get("anthropic-version"); v != "" {
		t.Fatalf("upstream P=chat request must not carry anthropic-version, got %q", v)
	}
	var sent map[string]any
	if err := json.Unmarshal(call.Body, &sent); err != nil {
		t.Fatalf("upstream body is not JSON: %v (%s)", err, string(call.Body))
	}
	if sent["model"] != "m1" {
		t.Fatalf("upstream body model = %v, want m1", sent["model"])
	}
	if _, ok := sent["messages"].([]any); !ok {
		t.Fatalf("upstream body is not chat shape (missing messages array): %s", string(call.Body))
	}
	if _, ok := sent["contents"]; ok {
		t.Fatalf("upstream body still looks like another protocol: %s", string(call.Body))
	}

	// 2) 探测行：passed、tested_at 已写、无 next_at/错误码/失败计数。
	row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolMessages, domain.ProtocolChat)
	if row == nil {
		t.Fatalf("messages→chat conversion row missing: %+v", h.conversionRows(t))
	}
	if row.Status != domain.ConversionProbePassed || row.TestedAt == nil || row.NextAt != nil || row.FailCount != 0 || row.ErrorCode != "" {
		t.Fatalf("passed conversion row = %+v, want clean passed", *row)
	}

	// 3) 转换证据：永久有效，source=conversion_probe，身份 (messages, chat, basic)。
	ev := h.evidenceByProtocol(t, domain.ProtocolMessages, domain.ProtocolChat)
	if ev == nil {
		t.Fatal("conversion evidence (messages, chat) missing")
	}
	if ev.Status != domain.SupportSupported || ev.Source != domain.EvidenceSourceConversionProbe ||
		ev.Feature != featureBasic || ev.SiteID != h.site.ID {
		t.Fatalf("conversion evidence = %+v", *ev)
	}
	if ev.ValidUntil.Year() != 2100 {
		t.Fatalf("conversion pass evidence must be permanent (2100), got %s (FR-POOL-030)", ev.ValidUntil)
	}

	// 4) 探测事件：protocol=chat（P）、client_protocol=messages（C）；正文/凭证不落库。
	events, err := h.store.ListProbeEvents(ctx, h.token.ID, 10)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("probe events = %d, want 1: %+v", len(events), events)
	}
	evt := events[0]
	if evt.Protocol != domain.ProtocolChat || evt.ClientProtocol != domain.ProtocolMessages ||
		evt.Status != domain.ProbePassed || evt.Tier != TierDiscovery || evt.HTTPStatus != http.StatusOK ||
		evt.Model != "m1" || evt.ErrorCode != "" {
		t.Fatalf("conversion event = %+v", evt)
	}

	// 5) 决策：probed，reason=passed，tier=discovery。
	decisions := h.decisionsSince(t, now.Add(-time.Minute))
	if len(decisions) == 0 || decisions[0].Decision != decisionProbed ||
		decisions[0].Reason != domain.ProbePassed || decisions[0].Tier != TierDiscovery {
		t.Fatalf("decisions = %+v, want newest probed/passed/discovery", decisions)
	}

	// 6) 不调用 OnPassed、不写原生探测表：渠道设置保持原样（未声明协议），model_pool_probes 为空。
	route, err := h.store.GetRouteByName(ctx, "m1")
	if err != nil {
		t.Fatalf("get route: %v", err)
	}
	if len(route.Channels) != 1 {
		t.Fatalf("route channels = %d, want 1 (conversion pass must not add channels)", len(route.Channels))
	}
	if route.Channels[0].Settings.Protocol != "" || len(route.Channels[0].Settings.Protocols) != 0 {
		t.Fatalf("conversion pass must not rewrite channel protocols (OnPassed not called): %+v", route.Channels[0].Settings)
	}
	if probes := mustProbes(t, h); len(probes) != 0 {
		t.Fatalf("conversion probe must not write model_pool_probes: %+v", probes)
	}

	// 7) 预算：转换探测计入同源 probe（site kindProbe=1），不占发现额度（token kindDiscovery=0）。
	siteUsed, err := h.store.CountOriginReads(ctx, siteOriginKey(h.site.ID), kindProbe, now.Add(-time.Minute))
	if err != nil || siteUsed != 1 {
		t.Fatalf("site kindProbe reads = %d err=%v, want 1", siteUsed, err)
	}
	discoveryUsed, err := h.store.CountOriginReads(ctx, tokenOriginKey(h.token.ID), kindDiscovery, h.clock.StartOfToday())
	if err != nil || discoveryUsed != 0 {
		t.Fatalf("token kindDiscovery reads = %d err=%v, want 0 (conversion must not consume discovery limit)", discoveryUsed, err)
	}

	// 8) 再次 Maintain：已有转换证据 → 不重排该链；responses→chat 仍待验证。
	if err := h.worker.Maintain(ctx, h.clock.Now()); err != nil {
		t.Fatalf("maintain after pass: %v", err)
	}
	rows := h.conversionRows(t)
	if len(rows) != 3 {
		t.Fatalf("rows after pass = %d, want 3 (gemini passed, messages passed, responses pending): %+v", len(rows), rows)
	}
	if r := findConversionRow(rows, "m1", domain.ProtocolResponses, domain.ProtocolChat); r == nil || r.Status != domain.ConversionProbePending {
		t.Fatalf("responses→chat should remain pending: %+v", rows)
	}
}

// TestConversionProbePassChatToMessages 覆盖反方向（C=chat → P=messages）：
// 上游按 messages 路径/头发送、体是 chat→messages 转换结果；响应 messages→chat 转换后判定通过。
func TestConversionProbePassChatToMessages(t *testing.T) {
	server, calls := conversionTestServer(t, func(path string) (int, string) {
		if path == "/v1/messages" {
			return http.StatusOK, messagesProbeResp
		}
		return http.StatusNotFound, `{"error":{"message":"not found"}}`
	})
	h := newHarness(t, server.URL, Options{})
	h.seedNativeEvidence(t, "m1", domain.ProtocolMessages)
	h.enableConversionRoute(t, "m1")
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolMessages} })

	h.run(t)

	list := calls.list()
	if len(list) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(list))
	}
	call := list[0]
	if call.Path != "/v1/messages" {
		t.Fatalf("upstream path = %q, want /v1/messages", call.Path)
	}
	if call.Header.Get("anthropic-version") == "" {
		t.Fatal("upstream P=messages request must carry anthropic-version")
	}
	var sent map[string]any
	if err := json.Unmarshal(call.Body, &sent); err != nil {
		t.Fatalf("upstream body is not JSON: %v (%s)", err, string(call.Body))
	}
	if sent["model"] != "m1" {
		t.Fatalf("upstream body model = %v, want m1", sent["model"])
	}
	msgs, ok := sent["messages"].([]any)
	if !ok || len(msgs) != 1 {
		t.Fatalf("upstream body is not messages shape: %s", string(call.Body))
	}
	first, _ := msgs[0].(map[string]any)
	if first["role"] != "user" {
		t.Fatalf("converted messages[0] = %v", first)
	}
	if _, ok := first["content"].([]any); !ok {
		t.Fatalf("converted messages content must be blocks array (messages protocol): %v", first["content"])
	}
	if _, ok := sent["choices"]; ok {
		t.Fatalf("upstream body must not keep chat shape: %s", string(call.Body))
	}

	row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolChat, domain.ProtocolMessages)
	if row == nil || row.Status != domain.ConversionProbePassed {
		t.Fatalf("chat→messages row = %+v, want passed", row)
	}
	ev := h.evidenceByProtocol(t, domain.ProtocolChat, domain.ProtocolMessages)
	if ev == nil || ev.Status != domain.SupportSupported || ev.Source != domain.EvidenceSourceConversionProbe ||
		ev.ValidUntil.Year() != 2100 {
		t.Fatalf("chat→messages evidence = %+v", ev)
	}
}

// TestConversionProbeModelFailureWritesUnsupported24h 覆盖 model 类失败（plan-m3 §3.3）：
// 400/404/405/422、2xx 但转换/内容失败 → 行 failed、next_at=+24h；写 (C,P,basic)=unsupported 24h；
// 404/405 不给 30 天；不退账号、不设站点闸门；事件与决策落库。
func TestConversionProbeModelFailureWritesUnsupported24h(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		errorCode string
	}{
		{"400 bad request", http.StatusBadRequest, `{"error":{"message":"bad request"}}`, errUpstreamBadRequest},
		{"404 not found", http.StatusNotFound, `{"error":{"message":"not found"}}`, errUpstreamModelNotFound},
		{"405 method not allowed", http.StatusMethodNotAllowed, `{"error":{"message":"method not allowed"}}`, errUpstreamEndpointMissing},
		{"422 unprocessable", http.StatusUnprocessableEntity, `{"error":{"message":"unprocessable"}}`, errUpstreamUnprocessable},
		{"2xx unconvertible response", http.StatusOK, `not json at all`, errProbeConversionResponse},
		{"2xx empty content after conversion", http.StatusOK,
			`{"id":"chatcmpl-2","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`,
			errProbeEmptyResponse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, calls := conversionTestServer(t, func(path string) (int, string) {
				return tc.status, tc.body
			})
			h := newHarness(t, server.URL, Options{})
			ctx := context.Background()
			h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
			h.enableConversionRoute(t, "m1")
			// 预置 gemini→chat 已通过：本轮选择落到 messages→chat（排序第一条 pending）。
			h.seedPassedConversion(t, "m1", domain.ProtocolGemini, domain.ProtocolChat)
			h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })

			h.run(t)

			if n := len(calls.list()); n != 1 {
				t.Fatalf("upstream calls = %d, want 1", n)
			}
			now := h.clock.Now()
			row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolMessages, domain.ProtocolChat)
			if row == nil {
				t.Fatalf("conversion row missing: %+v", h.conversionRows(t))
			}
			if row.Status != domain.ConversionProbeFailed || row.FailCount != 1 {
				t.Fatalf("row = %s/%d, want failed/1", row.Status, row.FailCount)
			}
			if row.NextAt == nil {
				t.Fatal("failed conversion row must have next_at")
			}
			if d := row.NextAt.Sub(now); d < 23*time.Hour || d > 25*time.Hour {
				t.Fatalf("next_at in %s, want ~24h (not 30d native endpoint semantics)", d)
			}
			// 2xx 内容为空时错误码取决于转换器是否先报错：两者都是 model 类明确失败。
			if tc.errorCode == errProbeEmptyResponse {
				if row.ErrorCode != errProbeEmptyResponse && row.ErrorCode != errProbeConversionResponse {
					t.Fatalf("error code = %q, want %q or %q", row.ErrorCode, errProbeEmptyResponse, errProbeConversionResponse)
				}
			} else if row.ErrorCode != tc.errorCode {
				t.Fatalf("error code = %q, want %q", row.ErrorCode, tc.errorCode)
			}

			// 链证据：unsupported，24h 后复审，source=conversion_probe。
			ev := h.evidenceByProtocol(t, domain.ProtocolMessages, domain.ProtocolChat)
			if ev == nil {
				t.Fatal("unsupported conversion evidence missing")
			}
			if ev.Status != domain.SupportUnsupported || ev.Source != domain.EvidenceSourceConversionProbe ||
				ev.Feature != featureBasic {
				t.Fatalf("evidence = %+v, want unsupported/conversion_probe", *ev)
			}
			if d := ev.ValidUntil.Sub(now); d < 23*time.Hour || d > 25*time.Hour {
				t.Fatalf("unsupported evidence valid_until in %s, want ~24h", d)
			}

			// model 类失败不牵连账号、不设站点闸门。
			if next, _, err := h.store.GetAccountBackoff(ctx, h.account.ID); err != nil || next != nil {
				t.Fatalf("model failure must not back off account: next=%v err=%v", next, err)
			}
			if gate, err := h.store.GetGate(ctx, siteOriginKey(h.site.ID)); err != nil || gate != nil {
				t.Fatalf("model failure must not set site gate: gate=%v err=%v", gate, err)
			}

			// 事件：protocol=P、client_protocol=C、failed/model。
			events, err := h.store.ListProbeEvents(ctx, h.token.ID, 10)
			if err != nil || len(events) != 1 {
				t.Fatalf("events = %+v err=%v, want 1", events, err)
			}
			if events[0].Protocol != domain.ProtocolChat || events[0].ClientProtocol != domain.ProtocolMessages ||
				events[0].Status != domain.ProbeFailed || events[0].FailureClass != failureModel ||
				events[0].HTTPStatus != tc.status {
				t.Fatalf("event = %+v", events[0])
			}
			// 不改路由/渠道。
			route, err := h.store.GetRouteByName(ctx, "m1")
			if err != nil || len(route.Channels) != 1 {
				t.Fatalf("route changed by failed conversion probe: %+v err=%v", route, err)
			}
		})
	}
}

// TestConversionProbeAccountFailureBacksOffAccount 覆盖 account 类失败（401/403/429）：
// 不写链证据；行 retry、next_at=+15m、账号退避 15m；事件 status=retry、failure_class=account。
func TestConversionProbeAccountFailureBacksOffAccount(t *testing.T) {
	cases := []struct {
		status    int
		errorCode string
	}{
		{http.StatusUnauthorized, errUpstreamUnauthorized},
		{http.StatusForbidden, errUpstreamForbidden},
		{http.StatusTooManyRequests, errUpstreamRateLimited},
	}
	for _, tc := range cases {
		t.Run(tc.errorCode, func(t *testing.T) {
			server, calls := conversionTestServer(t, func(path string) (int, string) {
				return tc.status, `{"error":{"message":"denied"}}`
			})
			h := newHarness(t, server.URL, Options{})
			ctx := context.Background()
			h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
			h.enableConversionRoute(t, "m1")
			// 预置 gemini→chat 已通过：本轮选择落到 messages→chat（排序第一条 pending）。
			h.seedPassedConversion(t, "m1", domain.ProtocolGemini, domain.ProtocolChat)
			h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })

			h.run(t)

			if n := len(calls.list()); n != 1 {
				t.Fatalf("upstream calls = %d, want 1", n)
			}
			now := h.clock.Now()
			row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolMessages, domain.ProtocolChat)
			if row == nil {
				t.Fatalf("conversion row missing")
			}
			if row.Status != domain.ConversionProbeRetry || row.FailCount != 1 || row.ErrorCode != tc.errorCode {
				t.Fatalf("row = %+v, want retry/fail1/%s", *row, tc.errorCode)
			}
			if row.NextAt == nil {
				t.Fatal("account-failed conversion row must have next_at")
			}
			if d := row.NextAt.Sub(now); d < 14*time.Minute || d > 16*time.Minute {
				t.Fatalf("next_at in %s, want ~15m account backoff", d)
			}
			// 不写链证据：只有原生 chat 证据。
			if ev := h.evidenceByProtocol(t, domain.ProtocolMessages, domain.ProtocolChat); ev != nil {
				t.Fatalf("account failure must not write conversion evidence: %+v", *ev)
			}
			// 账号退避 15m，reason=错误码。
			next, reason, err := h.store.GetAccountBackoff(ctx, h.account.ID)
			if err != nil || next == nil {
				t.Fatalf("account backoff missing: next=%v err=%v", next, err)
			}
			if d := next.Sub(now); d < 14*time.Minute || d > 16*time.Minute {
				t.Fatalf("account backoff in %s, want ~15m", d)
			}
			if reason != tc.errorCode {
				t.Fatalf("account backoff reason = %q, want %q", reason, tc.errorCode)
			}
			// 账号类不设站点闸门。
			if gate, err := h.store.GetGate(ctx, siteOriginKey(h.site.ID)); err != nil || gate != nil {
				t.Fatalf("account failure must not set site gate: gate=%v err=%v", gate, err)
			}
			events, err := h.store.ListProbeEvents(ctx, h.token.ID, 10)
			if err != nil || len(events) != 1 {
				t.Fatalf("events = %+v err=%v, want 1", events, err)
			}
			if events[0].Status != domain.ProbeRetry || events[0].FailureClass != failureAccount ||
				events[0].ErrorCode != tc.errorCode || events[0].ClientProtocol != domain.ProtocolMessages {
				t.Fatalf("event = %+v", events[0])
			}
		})
	}
}

// TestConversionProbeTransportFailureRetriesWithLadder 覆盖 transport 类失败：
// 5xx / 超时 → 行 retry、退避阶梯（首败 10m）、站点短退避；不写链证据；事件 status=retry。
func TestConversionProbeTransportFailureRetriesWithLadder(t *testing.T) {
	t.Run("5xx", func(t *testing.T) {
		server, calls := conversionTestServer(t, func(path string) (int, string) {
			return http.StatusBadGateway, `{"error":{"message":"bad gateway"}}`
		})
		h := newHarness(t, server.URL, Options{})
		ctx := context.Background()
		h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
		h.enableConversionRoute(t, "m1")
		h.seedPassedConversion(t, "m1", domain.ProtocolGemini, domain.ProtocolChat)
		h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })

		h.run(t)

		if n := len(calls.list()); n != 1 {
			t.Fatalf("upstream calls = %d, want 1", n)
		}
		now := h.clock.Now()
		row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolMessages, domain.ProtocolChat)
		if row == nil {
			t.Fatal("conversion row missing")
		}
		if row.Status != domain.ConversionProbeRetry || row.FailCount != 1 || row.ErrorCode != errUpstreamServerError {
			t.Fatalf("row = %+v, want retry/fail1/%s", *row, errUpstreamServerError)
		}
		if row.NextAt == nil {
			t.Fatal("transport-failed conversion row must have next_at")
		}
		if d := row.NextAt.Sub(now); d < 9*time.Minute || d > 11*time.Minute {
			t.Fatalf("next_at in %s, want ~10m (transport ladder first step)", d)
		}
		if ev := h.evidenceByProtocol(t, domain.ProtocolMessages, domain.ProtocolChat); ev != nil {
			t.Fatalf("transport failure must not write conversion evidence: %+v", *ev)
		}
		gate, err := h.store.GetGate(ctx, siteOriginKey(h.site.ID))
		if err != nil || gate == nil || !gate.After(now.Add(-time.Second)) {
			t.Fatalf("site gate not set after transport failure: gate=%v err=%v", gate, err)
		}
		if next, _, err := h.store.GetAccountBackoff(ctx, h.account.ID); err != nil || next != nil {
			t.Fatalf("transport failure must not back off account: next=%v err=%v", next, err)
		}
		events, err := h.store.ListProbeEvents(ctx, h.token.ID, 10)
		if err != nil || len(events) != 1 {
			t.Fatalf("events = %+v err=%v, want 1", events, err)
		}
		if events[0].Status != domain.ProbeRetry || events[0].FailureClass != failureTransport ||
			events[0].ErrorCode != errUpstreamServerError || events[0].ClientProtocol != domain.ProtocolMessages {
			t.Fatalf("event = %+v", events[0])
		}
	})

	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(300 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, chatProbeResp)
		}))
		t.Cleanup(server.Close)
		h := newHarness(t, server.URL, Options{Timeout: 60 * time.Millisecond})
		ctx := context.Background()
		h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
		h.enableConversionRoute(t, "m1")
		h.seedPassedConversion(t, "m1", domain.ProtocolGemini, domain.ProtocolChat)
		h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })

		h.run(t)

		row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolMessages, domain.ProtocolChat)
		if row == nil {
			t.Fatal("conversion row missing")
		}
		if row.Status != domain.ConversionProbeRetry || row.ErrorCode != errUpstreamTimeout || row.FailCount != 1 {
			t.Fatalf("row = %+v, want retry/timeout/1", *row)
		}
		if ev := h.evidenceByProtocol(t, domain.ProtocolMessages, domain.ProtocolChat); ev != nil {
			t.Fatalf("timeout must not write conversion evidence: %+v", *ev)
		}
		if gate, err := h.store.GetGate(ctx, siteOriginKey(h.site.ID)); err != nil || gate == nil {
			t.Fatalf("site gate not set after timeout: gate=%v err=%v", gate, err)
		}
	})
}

// TestConversionProbeNotDueFailureSkipsAndRecoveryRuns 覆盖四档里的 recovery / not_due：
// 失败行 next_at 未到期 → 不重探（skipped/not_due，且 Maintain 不重置退避）；到期后按 recovery 档重探。
func TestConversionProbeNotDueFailureSkipsAndRecoveryRuns(t *testing.T) {
	server, calls := conversionTestServer(t, func(path string) (int, string) {
		return http.StatusOK, chatProbeResp
	})
	h := newHarness(t, server.URL, Options{})
	ctx := context.Background()
	h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
	h.enableConversionRoute(t, "m1")
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })

	// 三条转换链都在 model 类失败后的 24h 等待窗口内。
	now := h.clock.Now()
	tested := now.Add(-time.Hour)
	next := now.Add(24 * time.Hour)
	for _, client := range []string{domain.ProtocolMessages, domain.ProtocolResponses, domain.ProtocolGemini} {
		if err := h.store.UpsertConversionProbe(ctx, domain.ConversionProbe{
			TokenID: h.token.ID, Model: "m1", ClientProtocol: client, UpstreamProtocol: domain.ProtocolChat,
			Status: domain.ConversionProbeFailed, TestedAt: &tested, NextAt: &next, FailCount: 1, ErrorCode: errUpstreamBadRequest,
		}); err != nil {
			t.Fatalf("seed failed conversion row: %v", err)
		}
		if err := h.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: h.token.ID, Model: "m1", ClientProtocol: client, UpstreamProtocol: domain.ProtocolChat,
			Feature: "basic", Status: domain.SupportUnsupported, TestedAt: tested, ValidUntil: next,
			ErrorCode: errUpstreamBadRequest, Source: domain.EvidenceSourceConversionProbe, SiteID: h.site.ID,
		}); err != nil {
			t.Fatalf("seed unsupported conversion evidence: %v", err)
		}
	}

	// 1) 全部未到期：不发请求，记 skipped/not_due；Maintain 不得重置 next_at/fail_count。
	h.run(t)
	if n := len(calls.list()); n != 0 {
		t.Fatalf("not-due conversion rows must not be probed, got %d calls", n)
	}
	decisions := h.decisionsSince(t, now.Add(-time.Minute))
	if len(decisions) == 0 || decisions[0].Decision != decisionSkipped || decisions[0].Reason != reasonNotDue {
		t.Fatalf("decisions = %+v, want newest skipped/not_due", decisions)
	}
	for _, client := range []string{domain.ProtocolMessages, domain.ProtocolResponses, domain.ProtocolGemini} {
		row := findConversionRow(h.conversionRows(t), "m1", client, domain.ProtocolChat)
		if row == nil || row.Status != domain.ConversionProbeFailed || row.FailCount != 1 ||
			row.NextAt == nil || !row.NextAt.Equal(next) {
			t.Fatalf("not-due row %s was reset by Maintain: %+v", client, row)
		}
	}

	// 2) 把 gemini→chat 的 next_at 拨到过去：恢复档重探；通过后 unsupported 证据被 supported 覆盖。
	past := now.Add(-time.Minute)
	row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolGemini, domain.ProtocolChat)
	row.NextAt = &past
	if err := h.store.UpsertConversionProbe(ctx, *row); err != nil {
		t.Fatalf("make gemini row due: %v", err)
	}
	h.run(t)
	if n := len(calls.list()); n != 1 {
		t.Fatalf("recovery should probe exactly one conversion chain, got %d calls", n)
	}
	got := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolGemini, domain.ProtocolChat)
	if got == nil || got.Status != domain.ConversionProbePassed || got.FailCount != 0 || got.NextAt != nil {
		t.Fatalf("recovered gemini row = %+v, want passed", got)
	}
	ev := h.evidenceByProtocol(t, domain.ProtocolGemini, domain.ProtocolChat)
	if ev == nil || ev.Status != domain.SupportSupported || ev.ValidUntil.Year() != 2100 {
		t.Fatalf("recovered evidence = %+v, want supported/permanent", ev)
	}
	decisions = h.decisionsSince(t, now.Add(-time.Minute))
	if len(decisions) == 0 || decisions[0].Decision != decisionProbed || decisions[0].Tier != TierRecovery ||
		decisions[0].Reason != domain.ProbePassed {
		t.Fatalf("recovery decision = %+v, want probed/passed/recovery", decisions)
	}
	// 另外两条仍未到期：没有被顺手探掉（每 Key 每轮 1 件）。
	for _, client := range []string{domain.ProtocolMessages, domain.ProtocolResponses} {
		if r := findConversionRow(h.conversionRows(t), "m1", client, domain.ProtocolChat); r == nil || r.Status != domain.ConversionProbeFailed {
			t.Fatalf("other not-due row %s changed: %+v", client, r)
		}
	}
}

// TestConversionProbeDoesNotConsumeDiscoveryDailyLimit 覆盖 plan-m3 §3.2：
// 转换探测不占 discoveryDailyLimit（即使发现额度已用尽、且转换探测处于 discovery 档也能执行），
// 但计入同源 probe 预算。
func TestConversionProbeDoesNotConsumeDiscoveryDailyLimit(t *testing.T) {
	server, calls := conversionTestServer(t, func(path string) (int, string) {
		return http.StatusOK, chatProbeResp
	})
	h := newHarness(t, server.URL, Options{})
	ctx := context.Background()
	h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
	h.enableConversionRoute(t, "m1")
	h.seedPassedConversion(t, "m1", domain.ProtocolGemini, domain.ProtocolChat)
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) {
		cfg.Protocols = []string{domain.ProtocolChat}
		cfg.DiscoveryDailyLimit = 1
	})
	// 今日发现额度已用尽（1/1）。
	if err := h.store.AddOriginRead(ctx, tokenOriginKey(h.token.ID), kindDiscovery, h.clock.Now(), 1); err != nil {
		t.Fatalf("consume discovery budget: %v", err)
	}

	h.run(t)

	if n := len(calls.list()); n != 1 {
		t.Fatalf("conversion discovery probe must not be blocked by discoveryDailyLimit, got %d calls", n)
	}
	row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolMessages, domain.ProtocolChat)
	if row == nil || row.Status != domain.ConversionProbePassed {
		t.Fatalf("conversion row = %+v, want passed", row)
	}
	used, err := h.store.CountOriginReads(ctx, tokenOriginKey(h.token.ID), kindDiscovery, h.clock.StartOfToday())
	if err != nil || used != 1 {
		t.Fatalf("discovery used = %d err=%v, want 1 (conversion probe must not increment it)", used, err)
	}
	siteProbe, err := h.store.CountOriginReads(ctx, siteOriginKey(h.site.ID), kindProbe, h.clock.Now().Add(-time.Minute))
	if err != nil || siteProbe != 1 {
		t.Fatalf("site probe reads = %d err=%v, want 1 (conversion probe uses same-origin probe budget)", siteProbe, err)
	}
}

// TestNativeProbeTakesPriorityAndOneWorkPerKeyPerRound 覆盖 plan-m3 §3.2：
// 每 Key 每轮最多 1 件工作；原生探测优先于转换探测（即使已有转换 pending 行）。
// 原生行必须是归主动探测调度且已到期的行（owner=active）；pending 行归首探队列（FR-POOL-038）。
func TestNativeProbeTakesPriorityAndOneWorkPerKeyPerRound(t *testing.T) {
	server, calls := conversionTestServer(t, func(path string) (int, string) {
		if path == "/v1/chat/completions" {
			return http.StatusOK, chatProbeResp
		}
		return http.StatusNotFound, `{"error":{"message":"not found"}}`
	})
	h := newHarness(t, server.URL, Options{})
	ctx := context.Background()
	h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
	h.enableConversionRoute(t, "m1")
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })
	// 原生 chat 待复测（owner=active、next_at 已到期的 retry 行）。
	past := h.clock.Now().Add(-time.Minute)
	if err := h.store.UpsertProbe(ctx, domain.Probe{
		TokenID: h.token.ID, Model: "m1", Protocol: domain.ProtocolChat,
		Status: domain.ProbeRetry, Owner: domain.ProbeOwnerActive, NextAt: &past,
	}); err != nil {
		t.Fatalf("seed due native probe: %v", err)
	}

	h.run(t)

	list := calls.list()
	if len(list) != 1 {
		t.Fatalf("calls = %d, want 1 (one work per key per round)", len(list))
	}
	if list[0].Path != "/v1/chat/completions" {
		t.Fatalf("first work path = %q, want native chat probe before conversion", list[0].Path)
	}
	native, err := h.store.GetProbe(ctx, h.token.ID, "m1", domain.ProtocolChat)
	if err != nil || native.Status != domain.ProbePassed {
		t.Fatalf("native probe = %+v err=%v, want passed", native, err)
	}
	// 转换 pending 行仍在等（本轮 1 件已被原生占用）。
	rows := h.conversionRows(t)
	if len(rows) != 3 {
		t.Fatalf("conversion rows = %d, want 3 pending", len(rows))
	}
	for _, row := range rows {
		if row.Status != domain.ConversionProbePending || row.TestedAt != nil {
			t.Fatalf("conversion row was probed in native round: %+v", row)
		}
	}
}

// TestConversionProbeManualTierRetestsFailedRow 覆盖 manual 档：人工触发不受 next_at 约束，
// 未到期的失败行也会被重探；通过后撤销旧的 unsupported 证据（FR-POOL-027）。
func TestConversionProbeManualTierRetestsFailedRow(t *testing.T) {
	server, calls := conversionTestServer(t, func(path string) (int, string) {
		return http.StatusOK, chatProbeResp
	})
	h := newHarness(t, server.URL, Options{})
	ctx := context.Background()
	h.seedNativeEvidence(t, "m1", domain.ProtocolChat)
	h.enableConversionRoute(t, "m1")
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolChat} })

	now := h.clock.Now()
	tested := now.Add(-time.Hour)
	next := now.Add(24 * time.Hour)
	for _, client := range []string{domain.ProtocolMessages, domain.ProtocolResponses, domain.ProtocolGemini} {
		if err := h.store.UpsertConversionProbe(ctx, domain.ConversionProbe{
			TokenID: h.token.ID, Model: "m1", ClientProtocol: client, UpstreamProtocol: domain.ProtocolChat,
			Status: domain.ConversionProbeFailed, TestedAt: &tested, NextAt: &next, FailCount: 1, ErrorCode: errUpstreamBadRequest,
		}); err != nil {
			t.Fatalf("seed failed conversion row: %v", err)
		}
		if err := h.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: h.token.ID, Model: "m1", ClientProtocol: client, UpstreamProtocol: domain.ProtocolChat,
			Feature: "basic", Status: domain.SupportUnsupported, TestedAt: tested, ValidUntil: next,
			ErrorCode: errUpstreamBadRequest, Source: domain.EvidenceSourceConversionProbe, SiteID: h.site.ID,
		}); err != nil {
			t.Fatalf("seed unsupported conversion evidence: %v", err)
		}
	}

	// 普通轮次：未到期 → 什么都不做。
	h.run(t)
	if n := len(calls.list()); n != 0 {
		t.Fatalf("not-due rows should be skipped, got %d calls", n)
	}
	// 人工触发：manual 档跨过 next_at，重探最久未测的未通过行（排序第一条 gemini→chat）。
	h.worker.Trigger()
	h.run(t)
	if n := len(calls.list()); n != 1 {
		t.Fatalf("manual trigger should probe one conversion chain, got %d calls", n)
	}
	rows := h.conversionRows(t)
	probed := 0
	for i := range rows {
		if rows[i].Status == domain.ConversionProbePassed {
			probed++
			if rows[i].ClientProtocol != domain.ProtocolGemini || rows[i].UpstreamProtocol != domain.ProtocolChat {
				t.Fatalf("unexpected manual-picked row: %+v", rows[i])
			}
		}
	}
	if probed != 1 {
		t.Fatalf("passed conversion rows = %d, want 1: %+v", probed, rows)
	}
	ev := h.evidenceByProtocol(t, domain.ProtocolGemini, domain.ProtocolChat)
	if ev == nil || ev.Status != domain.SupportSupported || ev.ValidUntil.Year() != 2100 {
		t.Fatalf("manual pass must revoke old unsupported evidence: %+v", ev)
	}
	decisions := h.decisionsSince(t, now.Add(-time.Minute))
	if len(decisions) == 0 || decisions[0].Decision != decisionProbed || decisions[0].Tier != TierManual {
		t.Fatalf("manual decision = %+v, want probed/manual", decisions)
	}
}

// TestManualTriggerRunsConversionBeforeNativePassedRevalidation 回归 Lead 协调的场景（e2e 会踩到）：
// Worker.Trigger 后 1 分钟 manual 窗口内，原生只剩"已 passed 的复审"而存在转换 pending 时，
// 必须优先做转换探测，而不是反复复测已通过的原生探测（否则转换证据在 manual 窗口内被饿死）。
func TestManualTriggerRunsConversionBeforeNativePassedRevalidation(t *testing.T) {
	server, calls := conversionTestServer(t, func(path string) (int, string) {
		switch path {
		case "/v1/messages":
			return http.StatusOK, messagesProbeResp
		case "/v1/chat/completions":
			return http.StatusOK, chatProbeResp
		}
		return http.StatusNotFound, `{"error":{"message":"not found"}}`
	})
	h := newHarness(t, server.URL, Options{})
	ctx := context.Background()
	h.seedNativeEvidence(t, "m1", domain.ProtocolMessages)
	h.enableConversionRoute(t, "m1")
	h.setPoolConfig(t, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{domain.ProtocolMessages} })

	now := h.clock.Now()
	old := now.Add(-30 * time.Minute)
	valid := now.Add(24 * time.Hour)
	due := now.Add(16 * time.Hour)
	// 原生 messages 已通过且远未到复审窗口：manual 旧行为会无条件挑它复测。
	if err := h.store.UpsertProbe(ctx, domain.Probe{
		TokenID: h.token.ID, Model: "m1", Protocol: domain.ProtocolMessages,
		Status: domain.ProbePassed, TestedAt: &old, ValidUntil: &valid, DueAt: &due, NextAt: &due,
	}); err != nil {
		t.Fatalf("seed passed native probe: %v", err)
	}

	h.worker.Trigger()
	h.run(t)

	list := calls.list()
	if len(list) != 1 {
		t.Fatalf("calls = %d, want 1 (one work per key per manual round)", len(list))
	}
	if list[0].Path != "/v1/messages" {
		t.Fatalf("manual work path = %q, want /v1/messages (conversion C=chat → P=messages)", list[0].Path)
	}
	// 转换 pending（chat→messages 按排序最前）被选中并通过。
	row := findConversionRow(h.conversionRows(t), "m1", domain.ProtocolChat, domain.ProtocolMessages)
	if row == nil || row.Status != domain.ConversionProbePassed {
		t.Fatalf("chat→messages conversion row = %+v, want passed", row)
	}
	// 原生已通过行没有被 manual 复审：tested_at 保持旧值，说明本轮确实是转换工作。
	native, err := h.store.GetProbe(ctx, h.token.ID, "m1", domain.ProtocolMessages)
	if err != nil || native.Status != domain.ProbePassed || native.TestedAt == nil || !native.TestedAt.Equal(old) {
		t.Fatalf("native passed probe must not be re-probed while conversion pending: %+v err=%v", native, err)
	}
	decisions := h.decisionsSince(t, now.Add(-time.Minute))
	if len(decisions) == 0 || decisions[0].Decision != decisionProbed || decisions[0].Tier != TierManual ||
		decisions[0].Reason != domain.ProbePassed {
		t.Fatalf("manual conversion decision = %+v, want probed/passed/manual", decisions)
	}
}

// TestChooseConversionWorkTiers 单测非 manual 档的转换探测选择（plan-m3 §3.2）：
// recovery（failed/retry 且 next_at 到期）> discovery（pending）；未到期/已通过不选。
func TestChooseConversionWorkTiers(t *testing.T) {
	now := time.Now().UTC()
	past := now.Add(-time.Minute)
	future := now.Add(24 * time.Hour)

	row := func(status, client string, tested, next *time.Time) domain.ConversionProbe {
		return domain.ConversionProbe{
			TokenID: 1, Model: "m", ClientProtocol: client, UpstreamProtocol: domain.ProtocolChat,
			Status: status, TestedAt: tested, NextAt: next,
		}
	}
	pendingChat := row(domain.ConversionProbePending, domain.ProtocolChat, nil, nil)
	failedDue := row(domain.ConversionProbeFailed, domain.ProtocolMessages, &past, &past)
	retryDue := row(domain.ConversionProbeRetry, domain.ProtocolResponses, &past, &past)
	failedFuture := row(domain.ConversionProbeFailed, domain.ProtocolGemini, &past, &future)
	passedOld := row(domain.ConversionProbePassed, domain.ProtocolGemini, &past, nil)

	cases := []struct {
		name   string
		rows   []domain.ConversionProbe
		tier   string
		skip   string
		client string
	}{
		{name: "empty queue", rows: nil, skip: reasonQueueEmpty},
		{name: "discovery for pending", rows: []domain.ConversionProbe{pendingChat}, tier: TierDiscovery, client: domain.ProtocolChat},
		{name: "recovery beats discovery", rows: []domain.ConversionProbe{pendingChat, failedDue}, tier: TierRecovery, client: domain.ProtocolMessages},
		{name: "retry due is recovery", rows: []domain.ConversionProbe{pendingChat, retryDue}, tier: TierRecovery, client: domain.ProtocolResponses},
		{name: "future failure not selected", rows: []domain.ConversionProbe{failedFuture}, skip: reasonNotDue},
		{name: "passed row not revalidated", rows: []domain.ConversionProbe{passedOld}, skip: reasonNotDue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			work, skip := chooseConversionWork(tc.rows, now)
			if tc.skip != "" {
				if work != nil || skip != tc.skip {
					t.Fatalf("want skip %q, got work=%+v skip=%q", tc.skip, work, skip)
				}
				return
			}
			if work == nil {
				t.Fatalf("expected work, got skip=%q", skip)
			}
			if work.tier != tc.tier {
				t.Fatalf("tier = %q, want %q", work.tier, tc.tier)
			}
			if work.clientProtocol != tc.client {
				t.Fatalf("clientProtocol = %q, want %q", work.clientProtocol, tc.client)
			}
			if work.probe.Protocol != domain.ProtocolChat || work.probe.Model != "m" || work.probe.TokenID != 1 {
				t.Fatalf("probe = %+v, want model=m protocol=chat token=1", work.probe)
			}
		})
	}
}

// TestChooseManualWorkOrder 单测 manual 档（Worker.Trigger 后 1 分钟）的合并排序（plan-m3 §3.2）：
//
//	原生失败到期 → 转换 pending/失败到期 → 原生已通过复审 → 未到期失败行兜底。
//	原生 pending 行归首探队列（FR-POOL-038），manual 档也不碰它。
//
// 关键回归：原生只剩"已通过复审"时，转换 pending/失败到期必须优先，否则 Trigger 后 1 分钟内
// 转换探测会被原生已通过探测饿死（e2e 开启 allowConversion 后即踩到）。
func TestChooseManualWorkOrder(t *testing.T) {
	now := time.Now().UTC()
	past := now.Add(-time.Minute)
	future := now.Add(24 * time.Hour)

	probe := func(status, protocol string, tested, next *time.Time) domain.Probe {
		return domain.Probe{TokenID: 1, Model: "m", Protocol: protocol, Status: status, TestedAt: tested, NextAt: next}
	}
	conv := func(status, client string, tested, next *time.Time) domain.ConversionProbe {
		return domain.ConversionProbe{
			TokenID: 1, Model: "m", ClientProtocol: client, UpstreamProtocol: domain.ProtocolChat,
			Status: status, TestedAt: tested, NextAt: next,
		}
	}
	nativePending := probe(domain.ProbePending, domain.ProtocolMessages, nil, nil)
	nativeFailedDue := probe(domain.ProbeFailed, domain.ProtocolResponses, &past, &past)
	nativeFailedFuture := probe(domain.ProbeFailed, domain.ProtocolGemini, &past, &future)
	nativePassed := probe(domain.ProbePassed, domain.ProtocolChat, &past, &future)
	convPending := conv(domain.ConversionProbePending, domain.ProtocolMessages, nil, nil)
	convFailedDue := conv(domain.ConversionProbeFailed, domain.ProtocolResponses, &past, &past)
	convFailedFuture := conv(domain.ConversionProbeFailed, domain.ProtocolGemini, &past, &future)
	convPassed := conv(domain.ConversionProbePassed, domain.ProtocolGemini, &past, nil)

	type want struct {
		native   bool   // true=原生工作；false=转换工作（client 非空）
		protocol string // 原生工作的协议
		client   string // 转换工作的客户端协议
	}
	cases := []struct {
		name   string
		probes []domain.Probe
		convs  []domain.ConversionProbe
		want   want
		skip   string
	}{
		{name: "empty queue", skip: reasonQueueEmpty},
		{
			name: "native pending stays in first queue so conversion pending wins",
			probes: []domain.Probe{nativePending},
			convs:  []domain.ConversionProbe{convPending}, want: want{client: domain.ProtocolMessages},
		},
		{
			name: "native failed due beats conversion pending", probes: []domain.Probe{nativeFailedDue},
			convs: []domain.ConversionProbe{convPending}, want: want{native: true, protocol: domain.ProtocolResponses},
		},
		{
			name: "conversion pending beats native passed revalidation", probes: []domain.Probe{nativePassed},
			convs: []domain.ConversionProbe{convPending}, want: want{client: domain.ProtocolMessages},
		},
		{
			name: "conversion failed due beats native passed revalidation", probes: []domain.Probe{nativePassed},
			convs: []domain.ConversionProbe{convFailedDue}, want: want{client: domain.ProtocolResponses},
		},
		{
			name: "native failed not due does not starve conversion pending", probes: []domain.Probe{nativeFailedFuture},
			convs: []domain.ConversionProbe{convPending}, want: want{client: domain.ProtocolMessages},
		},
		{
			name: "native passed picked when conversions only failed not due", probes: []domain.Probe{nativePassed},
			convs: []domain.ConversionProbe{convFailedFuture}, want: want{native: true, protocol: domain.ProtocolChat},
		},
		{
			name: "all passed: native passed chosen", probes: []domain.Probe{nativePassed},
			convs: []domain.ConversionProbe{convPassed}, want: want{native: true, protocol: domain.ProtocolChat},
		},
		{
			name: "fallback native failed not due when nothing due", probes: []domain.Probe{nativeFailedFuture},
			convs: []domain.ConversionProbe{convFailedFuture}, want: want{native: true, protocol: domain.ProtocolGemini},
		},
		{
			name:  "fallback conversion failed not due when no native rows",
			convs: []domain.ConversionProbe{convFailedFuture}, want: want{client: domain.ProtocolGemini},
		},
		{
			name:  "only passed conversions and no native rows",
			convs: []domain.ConversionProbe{convPassed}, skip: reasonNotDue,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			work, skip := chooseManualWork(tc.probes, tc.convs, now)
			if tc.skip != "" {
				if work != nil || skip != tc.skip {
					t.Fatalf("want skip %q, got work=%+v skip=%q", tc.skip, work, skip)
				}
				return
			}
			if work == nil {
				t.Fatalf("expected work, got skip=%q", skip)
			}
			if work.tier != TierManual {
				t.Fatalf("tier = %q, want manual", work.tier)
			}
			if tc.want.native {
				if work.clientProtocol != "" {
					t.Fatalf("clientProtocol = %q, want native work", work.clientProtocol)
				}
				if work.probe.Protocol != tc.want.protocol {
					t.Fatalf("native protocol = %q, want %q", work.probe.Protocol, tc.want.protocol)
				}
				return
			}
			if work.clientProtocol != tc.want.client {
				t.Fatalf("clientProtocol = %q, want %q", work.clientProtocol, tc.want.client)
			}
			if work.probe.Protocol != domain.ProtocolChat {
				t.Fatalf("conversion probe protocol = %q, want chat (upstream P)", work.probe.Protocol)
			}
		})
	}
}
