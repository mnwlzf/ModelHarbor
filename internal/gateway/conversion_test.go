package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
	"modelharbor/internal/protocol"
	"modelharbor/internal/routing"

	_ "modernc.org/sqlite"
)

// 本文件覆盖 M3 网关转换执行（docs/plan-m3.md §5 / FR-PROTO-013/014/020、
// FR-POOL-024/026/032、FR-RT-011/013/016/021/035/036）：
//   - 转换非流式/流式成功（请求构造、响应转换、usage 结算、runtime 证据、attempt 字段）；
//   - 转换失败不重放并记录诊断码（请求侧未发上游 / 响应侧 502 / 流式错误事件）；
//   - 404/405 按上游协议写 unsupported 证据并按 (channel, upstreamProtocol) 去重；
//   - 原生路径字节不变、不写转换证据、流量按上游协议；
//   - 规划输入（RequestBody/Attempted/TokenInflight）与 planErrorCode 映射。
//
// 为了隔离 T3 规划器、聚焦网关执行，这些用例用 stubPlanner 直接给出候选；
// 规划器自身的转换准入/排序/策略由 internal/routing 的测试覆盖。

const (
	chatNonStreamJSON = `{"id":"chatcmpl-1","object":"chat.completion","model":"upstream-model",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}}`

	messagesNonStreamJSON = `{"id":"msg_1","type":"message","role":"assistant","model":"upstream-model",` +
		`"content":[{"type":"text","text":"pong"}],"stop_reason":"end_turn","stop_sequence":null,` +
		`"usage":{"input_tokens":3,"output_tokens":5}}`

	// chatStreamSSE 是 chat 上游的标准 SSE：两个文本增量、终止块、usage 块、[DONE]。
	chatStreamSSE = "data: {\"id\":\"chatcmpl-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hello\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"chatcmpl-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\" world\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"chatcmpl-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"chatcmpl-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":5,\"total_tokens\":8}}\n\n" +
		"data: [DONE]\n\n"

	// messagesStreamSSE 是 messages 上游的标准 SSE：message_start → 文本 → message_delta(usage) → message_stop。
	messagesStreamSSE = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_stream\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"upstream-model\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":3,\"output_tokens\":0}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":5}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	// chatStreamWithoutDone 是缺少终止标记的 chat 流（断流）。
	chatStreamWithoutDone = "data: {\"id\":\"chatcmpl-cut\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"partial\"},\"finish_reason\":null}]}\n\n"

	// chatStreamUpstreamError：先有 usage 的正常块，随后是上游错误事件（无 [DONE]）。
	chatStreamUpstreamError = "data: {\"id\":\"chatcmpl-err\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"partial\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"chatcmpl-err\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":5,\"total_tokens\":8}}\n\n" +
		"data: {\"error\":{\"message\":\"upstream boom secret\",\"type\":\"server_error\",\"code\":\"server_error\"}}\n\n"
)

// stubPlanner 直接返回固定候选，用于隔离 T3 规划器、聚焦网关执行（plan-m3 §5）。
type stubPlanner struct {
	mu     sync.Mutex
	plan   routing.Plan
	err    error
	inputs []routing.Input
}

func (s *stubPlanner) Plan(_ context.Context, in routing.Input) (routing.Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputs = append(s.inputs, in)
	return s.plan, s.err
}

func (s *stubPlanner) lastInput() routing.Input {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.inputs) == 0 {
		return routing.Input{}
	}
	return s.inputs[len(s.inputs)-1]
}

// installPlan 用固定候选替换网关的规划器；candidates 顺序即网关尝试顺序。
func (e *testEnv) installPlan(t *testing.T, planErr error, candidates ...domain.Candidate) *stubPlanner {
	t.Helper()
	route, err := e.store.GetRoute(e.ctx, e.routeID)
	if err != nil {
		t.Fatalf("get route: %v", err)
	}
	stub := &stubPlanner{
		plan: routing.Plan{Route: route, Settings: route.Settings, Candidates: candidates},
		err:  planErr,
	}
	e.gw.planner = stub
	return stub
}

// candidate 构造与 fixture 一致的候选：价格已知、预占非零；converted 由协议对决定。
func (e *testEnv) candidate(tok tokenFixture, client, upstream string) domain.Candidate {
	return domain.Candidate{
		RouteID:          e.routeID,
		ChannelID:        tok.ChannelID,
		TokenID:          tok.ID,
		SiteID:           e.siteID,
		AccountID:        e.accountID,
		PublicModel:      testPublicModel,
		UpstreamModel:    testUpstreamModel,
		ClientProtocol:   client,
		UpstreamProtocol: upstream,
		Converted:        client != upstream,
		Reason:           domain.ReasonEligible,
		InputPriceMicro:  microPtr(testInputPriceMicro),
		OutputPriceMicro: microPtr(testOutputPriceMicro),
		EstimatedMicro:   microPtr(1000),
	}
}

type upstreamRequest struct {
	Path     string
	RawQuery string
	Header   http.Header
	Body     string
}

type upstreamRecorder struct {
	mu       sync.Mutex
	requests []upstreamRequest
}

func (r *upstreamRecorder) add(req upstreamRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, req)
}

func (r *upstreamRecorder) all() []upstreamRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]upstreamRequest(nil), r.requests...)
}

func (r *upstreamRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

// newRecordingUpstream 起一个记录每次请求（路径/头/体）的上游；respond 决定响应。
func newRecordingUpstream(t *testing.T, respond func(w http.ResponseWriter, r *http.Request, body string)) (*httptest.Server, *upstreamRecorder) {
	t.Helper()
	rec := &upstreamRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.add(upstreamRequest{
			Path: r.URL.Path, RawQuery: r.URL.RawQuery, Header: r.Header.Clone(), Body: string(body),
		})
		respond(w, r, string(body))
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func writeSSE(w http.ResponseWriter, raw string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, raw)
}

func findEvidence(t *testing.T, env *testEnv, tokenID int64, client, upstream, status string) (domain.ProtocolEvidence, bool) {
	t.Helper()
	list, err := env.store.ListProtocolEvidence(env.ctx, tokenID)
	if err != nil {
		t.Fatalf("list protocol evidence: %v", err)
	}
	for _, item := range list {
		if item.ClientProtocol == client && item.UpstreamProtocol == upstream &&
			item.Feature == "basic" && item.Status == status {
			return item, true
		}
	}
	return domain.ProtocolEvidence{}, false
}

// trafficProtocols 直接读取 model_pool_traffic，验证 touchTraffic 写的协议（plan-m3 §5.6）。
func trafficProtocols(t *testing.T, env *testEnv, tokenID int64, model string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(env.dir, "test.db"))
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT protocol FROM model_pool_traffic WHERE token_id=? AND model=? ORDER BY protocol`,
		tokenID, model)
	if err != nil {
		t.Fatalf("query model_pool_traffic: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var proto string
		if err := rows.Scan(&proto); err != nil {
			t.Fatalf("scan model_pool_traffic: %v", err)
		}
		out = append(out, proto)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate model_pool_traffic: %v", err)
	}
	return out
}

// TestConvertedNonStreamMessagesToChat 覆盖 plan-m3 §5.3–§5.7 / FR-PROTO-013/014：
// messages 客户端 → chat 上游的非流式转换：请求体按上游协议转换并改写模型名、
// 路径走 /v1/chat/completions、响应转成 messages 形状且模型名为公开名、usage 按上游
// 协议提取并结算、成功写 runtime 证据、attempt 写全协议/转换/诊断字段、流量记上游协议。
func TestConvertedNonStreamMessagesToChat(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"message":"no such endpoint"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, chatNonStreamJSON)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolMessages, domain.ProtocolChat))

	body := `{"model":"` + testPublicModel + `","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	rec := env.post(t, "/v1/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	// 上游收到的是 chat 协议请求体与 chat 路径（不是客户端的 /v1/messages）。
	sent := upstream.all()
	if len(sent) != 1 {
		t.Fatalf("上游请求数 = %d, want 1", len(sent))
	}
	if sent[0].Path != "/v1/chat/completions" {
		t.Fatalf("上游路径 = %q, want /v1/chat/completions", sent[0].Path)
	}
	if !strings.Contains(sent[0].Body, `"model":"`+testUpstreamModel+`"`) {
		t.Fatalf("上游请求体未写上游模型名: %s", sent[0].Body)
	}
	if !strings.Contains(sent[0].Body, `"messages"`) || !strings.Contains(sent[0].Body, `"hi"`) {
		t.Fatalf("上游请求体不是转换后的 chat 请求: %s", sent[0].Body)
	}
	if ct := sent[0].Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("上游 Content-Type = %q", ct)
	}

	// 客户端拿到 messages 形状、公开模型名与 usage。
	var payload struct {
		Type    string `json:"type"`
		Model   string `json:"model"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode messages response: %v (body=%s)", err, rec.Body.String())
	}
	if payload.Type != "message" || payload.Model != testPublicModel {
		t.Fatalf("响应形状/模型名不对: %+v", payload)
	}
	if len(payload.Content) != 1 || payload.Content[0].Type != "text" || payload.Content[0].Text != "pong" {
		t.Fatalf("响应内容未从 chat 转换: %+v", payload.Content)
	}
	if payload.Usage.InputTokens != 3 || payload.Usage.OutputTokens != 5 {
		t.Fatalf("usage 未按上游协议提取并回写: %+v", payload.Usage)
	}
	if strings.Contains(rec.Body.String(), testUpstreamModel) {
		t.Fatalf("响应泄漏上游模型名: %s", rec.Body.String())
	}

	// 请求与尝试记录：协议字段写全、转换标记、usage 与结算。
	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q, want succeeded", record.Status)
	}
	if record.Data.Protocol != domain.ProtocolMessages {
		t.Fatalf("请求整体 protocol = %q, want messages（仍是客户端协议）", record.Data.Protocol)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13", record.SettledMicro)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("尝试数 = %d, want 1", len(attempts))
	}
	data := attempts[0].Data
	if attempts[0].Status != attemptSucceeded {
		t.Fatalf("尝试状态 = %q, want succeeded", attempts[0].Status)
	}
	if data.ClientProtocol != domain.ProtocolMessages || data.UpstreamProtocol != domain.ProtocolChat || !data.Converted {
		t.Fatalf("尝试协议字段 = client %q / upstream %q / converted %v", data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	if data.DiagnosticCode != "" {
		t.Fatalf("成功尝试不应有诊断码: %q", data.DiagnosticCode)
	}
	if data.Usage == nil || data.Usage.PromptTokens == nil || *data.Usage.PromptTokens != 3 ||
		data.Usage.CompletionTokens == nil || *data.Usage.CompletionTokens != 5 {
		t.Fatalf("尝试 usage = %+v", data.Usage)
	}
	if data.CostMicro == nil || *data.CostMicro != 13 {
		t.Fatalf("尝试 costMicro = %v, want 13", data.CostMicro)
	}
	if !data.UpstreamSent {
		t.Fatalf("成功尝试必须 upstreamSent=true（FR-BILL-001）")
	}

	// runtime 转换证据：(token, model, messages, chat, basic)=supported，永久有效。
	evidence, ok := findEvidence(t, env, tok.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported)
	if !ok {
		t.Fatalf("转换成功未写 runtime 证据 (messages, chat)=supported")
	}
	if evidence.Source != domain.EvidenceSourceRuntime {
		t.Fatalf("证据 source = %q, want runtime", evidence.Source)
	}
	if !evidence.ValidUntil.Equal(time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("转换证据 ValidUntil = %s, want 2100-01-01", evidence.ValidUntil)
	}
	if evidence.Endpoint != "/v1/chat/completions" {
		t.Fatalf("证据 endpoint = %q, want 上游协议路径", evidence.Endpoint)
	}

	// 流量新鲜期按上游协议记（不能记成客户端协议 messages）。
	if got := trafficProtocols(t, env, tok.ID, testUpstreamModel); len(got) != 1 || got[0] != domain.ProtocolChat {
		t.Fatalf("model_pool_traffic 协议 = %v, want [chat]", got)
	}
	if len(env.cooldowns(t)) != 0 {
		t.Fatalf("成功转换不应产生冷却: %+v", env.cooldowns(t))
	}
}

// TestConvertedNonStreamChatToMessagesAnthropicVersion 覆盖 plan-m3 §5.3：
// chat 客户端 → messages 上游：路径走 /v1/messages、缺 anthropic-version 时补
// 2023-06-01（已有则保留客户端值）、响应转回 chat 形状并结算。
func TestConvertedNonStreamChatToMessagesAnthropicVersion(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/messages" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"message":"no such endpoint"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, messagesNonStreamJSON)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolChat, domain.ProtocolMessages))

	// 第一次：客户端自带 anthropic-version，必须原样转发（FR-PROTO-002 白名单）。
	rec := env.postWithHeaders(t, "/v1/chat/completions", validChatBody,
		map[string]string{"anthropic-version": "2024-01-01"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	// 第二次：客户端未带，网关补默认 2023-06-01。
	rec = env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	sent := upstream.all()
	if len(sent) != 2 {
		t.Fatalf("上游请求数 = %d, want 2", len(sent))
	}
	for i, req := range sent {
		if req.Path != "/v1/messages" {
			t.Fatalf("第 %d 次上游路径 = %q, want /v1/messages", i+1, req.Path)
		}
		if !strings.Contains(req.Body, `"model":"`+testUpstreamModel+`"`) {
			t.Fatalf("第 %d 次上游请求体未写上游模型名: %s", i+1, req.Body)
		}
		if !strings.Contains(req.Body, `"messages"`) {
			t.Fatalf("第 %d 次上游请求体不是转换后的 messages 请求: %s", i+1, req.Body)
		}
	}
	if got := sent[0].Header.Get("anthropic-version"); got != "2024-01-01" {
		t.Fatalf("客户端 anthropic-version 未透传: %q", got)
	}
	if got := sent[1].Header.Get("anthropic-version"); got != "2023-06-01" {
		t.Fatalf("缺省 anthropic-version = %q, want 2023-06-01", got)
	}

	// 响应转换回 chat 协议。
	payload := decodeChatSuccess(t, rec)
	if payload["model"] != testPublicModel {
		t.Fatalf("响应 model = %v, want 公开模型名", payload["model"])
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("chat choices = %v, want 1 项", payload["choices"])
	}
	first, _ := choices[0].(map[string]any)
	message, _ := first["message"].(map[string]any)
	if message == nil || message["content"] != "pong" {
		t.Fatalf("响应内容未从 messages 转换: %+v", first)
	}
	usage, _ := payload["usage"].(map[string]any)
	if usage == nil || usage["prompt_tokens"] != float64(3) || usage["completion_tokens"] != float64(5) {
		t.Fatalf("usage 未回写为 chat 口径: %v", payload["usage"])
	}
	if strings.Contains(rec.Body.String(), testUpstreamModel) {
		t.Fatalf("响应泄漏上游模型名: %s", rec.Body.String())
	}

	// 第二次请求的请求/尝试/证据。
	records := env.requests(t)
	if len(records) != 2 {
		t.Fatalf("请求记录数 = %d, want 2", len(records))
	}
	record := records[0]
	if record.ID < records[1].ID {
		record = records[1]
	}
	if record.Status != domain.RequestSucceeded || record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("第二次请求落库不对: status=%q settled=%v", record.Status, record.SettledMicro)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("第二次请求尝试数 = %d, want 1", len(attempts))
	}
	data := attempts[0].Data
	if data.ClientProtocol != domain.ProtocolChat || data.UpstreamProtocol != domain.ProtocolMessages || !data.Converted {
		t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	evidence, ok := findEvidence(t, env, tok.ID, domain.ProtocolChat, domain.ProtocolMessages, domain.SupportSupported)
	if !ok || evidence.Source != domain.EvidenceSourceRuntime {
		t.Fatalf("chat→messages 转换成功未写 runtime 证据: %+v ok=%v", evidence, ok)
	}
	if got := trafficProtocols(t, env, tok.ID, testUpstreamModel); len(got) != 1 || got[0] != domain.ProtocolMessages {
		t.Fatalf("model_pool_traffic 协议 = %v, want [messages]", got)
	}
}

// TestConvertedStreamChatUpstreamToMessages 覆盖 plan-m3 §5.5 / FR-PROTO-020：
// chat 上游流式 → messages 客户端的逐事件转换：文本增量映射、[DONE] 不喂转换器、
// usage 按上游协议累积并结算、End 补 message_stop、成功写 runtime 证据。
func TestConvertedStreamChatUpstreamToMessages(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeSSE(w, chatStreamSSE)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolMessages, domain.ProtocolChat))

	rec := env.post(t, "/v1/messages", validMessagesStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	sent := upstream.all()
	if len(sent) != 1 || sent[0].Path != "/v1/chat/completions" {
		t.Fatalf("上游请求 = %+v, want 1 条 /v1/chat/completions", sent)
	}
	if !strings.Contains(sent[0].Body, `"stream":true`) {
		t.Fatalf("转换后的 chat 上游请求缺少 stream:true: %s", sent[0].Body)
	}
	// 转换流式到 chat 上游必须注入 include_usage，才能拿到 usage 结算（FR-RT-035/036）。
	if !strings.Contains(sent[0].Body, `"stream_options":{"include_usage":true}`) {
		t.Fatalf("转换流式到 chat 上游未注入 stream_options.include_usage=true: %s", sent[0].Body)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"event: message_start",
		"event: content_block_delta",
		"event: message_stop",
		`"text":"Hello"`,
		`"text":" world"`,
		`"model":"` + testPublicModel + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("messages 流式响应缺少 %q: %s", want, body)
		}
	}
	if strings.Contains(body, testUpstreamModel) {
		t.Fatalf("流式响应泄漏上游模型名: %s", body)
	}
	if strings.Contains(body, "[DONE]") {
		t.Fatalf("messages 目标不应输出 [DONE]（上游 [DONE] 不得透传）: %s", body)
	}
	if got := strings.Count(body, "event: message_stop"); got != 1 {
		t.Fatalf("message_stop 出现 %d 次, want 1: %s", got, body)
	}
	if strings.Contains(body, "event: error") || strings.Contains(body, `"error"`) {
		t.Fatalf("正常转换流不应出现错误事件: %s", body)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q, want succeeded", record.Status)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13（按上游 usage 结算）", record.SettledMicro)
	}
	if record.Data.Usage == nil || record.Data.Usage.PromptTokens == nil || *record.Data.Usage.PromptTokens != 3 ||
		record.Data.Usage.CompletionTokens == nil || *record.Data.Usage.CompletionTokens != 5 {
		t.Fatalf("请求 usage = %+v, want 3/5", record.Data.Usage)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 || attempts[0].Status != attemptSucceeded {
		t.Fatalf("尝试记录 = %+v, want 1 succeeded", attempts)
	}
	data := attempts[0].Data
	if data.ClientProtocol != domain.ProtocolMessages || data.UpstreamProtocol != domain.ProtocolChat || !data.Converted {
		t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	if data.Usage == nil || data.Usage.PromptTokens == nil || *data.Usage.PromptTokens != 3 ||
		data.Usage.CompletionTokens == nil || *data.Usage.CompletionTokens != 5 {
		t.Fatalf("尝试 usage = %+v", data.Usage)
	}
	if data.CostMicro == nil || *data.CostMicro != 13 {
		t.Fatalf("尝试 costMicro = %v, want 13", data.CostMicro)
	}
	if data.DiagnosticCode != "" {
		t.Fatalf("成功尝试不应有诊断码: %q", data.DiagnosticCode)
	}

	evidence, ok := findEvidence(t, env, tok.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported)
	if !ok || evidence.Source != domain.EvidenceSourceRuntime {
		t.Fatalf("流式转换成功未写 runtime 证据: %+v ok=%v", evidence, ok)
	}
	if got := trafficProtocols(t, env, tok.ID, testUpstreamModel); len(got) != 1 || got[0] != domain.ProtocolChat {
		t.Fatalf("model_pool_traffic 协议 = %v, want [chat]", got)
	}
}

// TestConvertedStreamMessagesUpstreamToChatSingleDone 覆盖 plan-m3 §2.1/§5.5：
// messages 上游流式 → chat 客户端：message_stop 终止事件喂转换器、End() 只补一次
// `data: [DONE]`、usage 从 message_start/message_delta 累积并结算。
func TestConvertedStreamMessagesUpstreamToChatSingleDone(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/messages" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeSSE(w, messagesStreamSSE)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolChat, domain.ProtocolMessages))

	rec := env.post(t, "/v1/chat/completions", validChatStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	sent := upstream.all()
	if len(sent) != 1 || sent[0].Path != "/v1/messages" {
		t.Fatalf("上游请求 = %+v, want 1 条 /v1/messages", sent)
	}
	if !strings.Contains(sent[0].Body, `"stream":true`) {
		t.Fatalf("转换后的 messages 上游请求缺少 stream:true: %s", sent[0].Body)
	}
	// 只有 chat 上游需要 include_usage；messages 上游不注入（避免未知字段被拒）。
	if strings.Contains(sent[0].Body, "stream_options") {
		t.Fatalf("messages 上游不应注入 stream_options: %s", sent[0].Body)
	}
	if got := sent[0].Header.Get("anthropic-version"); got != "2023-06-01" {
		t.Fatalf("messages 上游缺省 anthropic-version = %q, want 2023-06-01", got)
	}

	body := rec.Body.String()
	if got := strings.Count(body, "data: [DONE]"); got != 1 {
		t.Fatalf("chat 目标 `data: [DONE]` 出现 %d 次, want 1: %s", got, body)
	}
	if !strings.Contains(body, `"content":"Hello"`) {
		t.Fatalf("chat 流式响应缺少文本增量: %s", body)
	}
	if !strings.Contains(body, `"model":"`+testPublicModel+`"`) {
		t.Fatalf("chat 流式响应未回写公开模型名: %s", body)
	}
	if strings.Contains(body, testUpstreamModel) {
		t.Fatalf("流式响应泄漏上游模型名: %s", body)
	}
	if strings.Contains(body, "message_stop") || strings.Contains(body, "event: error") {
		t.Fatalf("chat 目标不应包含 messages 终止事件或错误事件: %s", body)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q, want succeeded", record.Status)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13（3×1 + 5×2）", record.SettledMicro)
	}
	recordUsage := record.Data.Usage
	if recordUsage == nil || recordUsage.PromptTokens == nil || *recordUsage.PromptTokens != 3 ||
		recordUsage.CompletionTokens == nil || *recordUsage.CompletionTokens != 5 {
		t.Fatalf("请求 usage = %+v, want 3/5", recordUsage)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 || attempts[0].Status != attemptSucceeded {
		t.Fatalf("尝试记录 = %+v, want 1 succeeded", attempts)
	}
	data := attempts[0].Data
	if data.ClientProtocol != domain.ProtocolChat || data.UpstreamProtocol != domain.ProtocolMessages || !data.Converted {
		t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	if evidence, ok := findEvidence(t, env, tok.ID, domain.ProtocolChat, domain.ProtocolMessages, domain.SupportSupported); !ok || evidence.Source != domain.EvidenceSourceRuntime {
		t.Fatalf("流式转换成功未写 runtime 证据: %+v ok=%v", evidence, ok)
	}
	if got := trafficProtocols(t, env, tok.ID, testUpstreamModel); len(got) != 1 || got[0] != domain.ProtocolMessages {
		t.Fatalf("model_pool_traffic 协议 = %v, want [messages]", got)
	}
}

// TestGeminiStreamConversionInjectsStreamFlag 覆盖 T1 集成约定 + plan-m3 §5.3/§5.5：
// Gemini 的流式标记在路径上；网关在转换路径副本上注入 stream=true 供桥写出目标
// 协议体，原生 meta.body 不被修改。chat 上游流式 → gemini 客户端。
func TestGeminiStreamConversionInjectsStreamFlag(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeSSE(w, chatStreamSSE)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolGemini, domain.ProtocolChat))

	rec := env.post(t, "/v1beta/models/"+testPublicModel+":streamGenerateContent?alt=sse",
		`{"contents":[{"parts":[{"text":"hi"}]}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	sent := upstream.all()
	if len(sent) != 1 || sent[0].Path != "/v1/chat/completions" {
		t.Fatalf("上游请求 = %+v, want 1 条 /v1/chat/completions", sent)
	}
	if !strings.Contains(sent[0].Body, `"stream":true`) {
		t.Fatalf("Gemini 流式转换未把 stream=true 写入 chat 上游请求: %s", sent[0].Body)
	}
	if !strings.Contains(sent[0].Body, `"stream_options":{"include_usage":true}`) {
		t.Fatalf("Gemini 流式转换到 chat 上游未注入 include_usage: %s", sent[0].Body)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Hello") || !strings.Contains(body, testPublicModel) {
		t.Fatalf("gemini 流式响应缺少文本或公开模型名: %s", body)
	}
	if strings.Contains(body, testUpstreamModel) {
		t.Fatalf("流式响应泄漏上游模型名: %s", body)
	}
	if strings.Contains(body, "event: error") || strings.Contains(body, `"error"`) {
		t.Fatalf("正常转换流不应出现错误事件: %s", body)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q, want succeeded", record.Status)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13", record.SettledMicro)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 || attempts[0].Status != attemptSucceeded {
		t.Fatalf("尝试记录 = %+v, want 1 succeeded", attempts)
	}
	data := attempts[0].Data
	if data.ClientProtocol != domain.ProtocolGemini || data.UpstreamProtocol != domain.ProtocolChat || !data.Converted {
		t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	if evidence, ok := findEvidence(t, env, tok.ID, domain.ProtocolGemini, domain.ProtocolChat, domain.SupportSupported); !ok || evidence.Source != domain.EvidenceSourceRuntime {
		t.Fatalf("gemini→chat 流式转换未写 runtime 证据: %+v ok=%v", evidence, ok)
	}
}

// TestConvertedStreamUpstreamErrorEvent 覆盖 plan-m3 §5.5：
// 上游流内错误事件不喂转换器 → 写客户端协议唯一错误事件（upstream_request_rejected）、
// 请求 failed、settled 按已累积 usage（3/5 → 13）、不重放、不泄漏上游错误原文。
func TestConvertedStreamUpstreamErrorEvent(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeSSE(w, chatStreamUpstreamError)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok0 := env.tokens[0]
	// 第二个候选存在，但已提交的流式错误不得重放。
	tok1 := env.addToken(t, testGoodUpstreamKey, 1)
	env.installPlan(t, nil,
		env.candidate(tok0, domain.ProtocolMessages, domain.ProtocolChat),
		env.candidate(tok1, domain.ProtocolMessages, domain.ProtocolChat),
	)

	rec := env.post(t, "/v1/messages", validMessagesStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("已提交流式响应 status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if got := strings.Count(body, "event: error"); got != 1 {
		t.Fatalf("客户端错误事件出现 %d 次, want 1（单错误形状，FR-PROTO-020）: %s", got, body)
	}
	if !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, `"api_error"`) {
		t.Fatalf("messages 错误事件形状不对: %s", body)
	}
	if !strings.Contains(body, messageFor(codeUpstreamRequestRejected)) {
		t.Fatalf("错误事件缺少稳定文案 %q: %s", messageFor(codeUpstreamRequestRejected), body)
	}
	if strings.Contains(body, "upstream boom secret") {
		t.Fatalf("客户端错误事件泄漏上游错误原文: %s", body)
	}
	if strings.Contains(body, testUpstreamModel) {
		t.Fatalf("流式响应泄漏上游模型名: %s", body)
	}
	if strings.Contains(body, "message_stop") {
		t.Fatalf("上游错误事件后不应再写 message_stop: %s", body)
	}

	if got := upstream.count(); got != 1 {
		t.Fatalf("上游请求数 = %d, want 1（已提交不重放）", got)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestFailed {
		t.Fatalf("请求状态 = %q, want failed", record.Status)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13（按已累积 usage 结算）", record.SettledMicro)
	}
	if record.Data.Usage == nil || record.Data.Usage.PromptTokens == nil || *record.Data.Usage.PromptTokens != 3 {
		t.Fatalf("请求 usage 未保留: %+v", record.Data.Usage)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("尝试数 = %d, want 1", len(attempts))
	}
	if attempts[0].Status != attemptFailed {
		t.Fatalf("尝试状态 = %q, want failed", attempts[0].Status)
	}
	data := attempts[0].Data
	if data.ErrorCode != codeUpstreamRequestRejected || data.ErrorClass != classUpstreamError {
		t.Fatalf("尝试错误分类 = %q / %q", data.ErrorCode, data.ErrorClass)
	}
	if data.Usage == nil || data.Usage.PromptTokens == nil || *data.Usage.PromptTokens != 3 ||
		data.Usage.CompletionTokens == nil || *data.Usage.CompletionTokens != 5 {
		t.Fatalf("尝试 usage = %+v", data.Usage)
	}
	if data.CostMicro == nil || *data.CostMicro != 13 {
		t.Fatalf("尝试 costMicro = %v, want 13", data.CostMicro)
	}
	if data.Converted != true || data.UpstreamProtocol != domain.ProtocolChat || data.ClientProtocol != domain.ProtocolMessages {
		t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	if _, ok := findEvidence(t, env, tok0.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported); ok {
		t.Fatalf("失败的流式转换不应写 supported 证据")
	}
	if got := trafficProtocols(t, env, tok0.ID, testUpstreamModel); len(got) != 0 {
		t.Fatalf("失败尝试不应写流量: %v", got)
	}
}

// TestConvertedStreamUpstreamErrorWithoutUsageKeepsReservation 覆盖 plan-m3 §5.5 + FR-RT-028：
// 上游错误事件且尚未上报 usage → 请求 failed 但 settled=nil（不强写 0）、预留保留；
// 尝试不写 usage/costMicro，客户端仍只见唯一错误事件。
func TestConvertedStreamUpstreamErrorWithoutUsageKeepsReservation(t *testing.T) {
	const chatErrorOnly = "data: {\"error\":{\"message\":\"upstream boom secret\",\"type\":\"server_error\"}}\n\n"
	srv, _ := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeSSE(w, chatErrorOnly)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolMessages, domain.ProtocolChat))

	rec := env.post(t, "/v1/messages", validMessagesStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("已提交流式响应 status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if got := strings.Count(body, "event: error"); got != 1 {
		t.Fatalf("客户端错误事件出现 %d 次, want 1: %s", got, body)
	}
	if strings.Contains(body, "upstream boom secret") {
		t.Fatalf("客户端错误事件泄漏上游错误原文: %s", body)
	}
	if strings.Contains(body, "message_stop") {
		t.Fatalf("上游错误事件后不应再写 message_stop: %s", body)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestFailed {
		t.Fatalf("请求状态 = %q, want failed", record.Status)
	}
	if record.SettledMicro != nil {
		t.Fatalf("无 usage 的上游错误不应结算为 0（应保留预留，FR-RT-028）: %v", *record.SettledMicro)
	}
	if record.ReservedMicro == nil {
		t.Fatalf("无 usage 的上游错误必须保留预留")
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 || attempts[0].Status != attemptFailed {
		t.Fatalf("尝试记录 = %+v, want 1 failed", attempts)
	}
	data := attempts[0].Data
	if data.Usage != nil || data.CostMicro != nil {
		t.Fatalf("无 usage 时尝试不应写 usage/costMicro: %+v / %v", data.Usage, data.CostMicro)
	}
	if data.ErrorCode != codeUpstreamRequestRejected || data.ErrorClass != classUpstreamError {
		t.Fatalf("尝试错误分类 = %q / %q", data.ErrorCode, data.ErrorClass)
	}
}

// TestConvertedStreamMissingTerminalIsIncomplete 覆盖 plan-m3 §5.5 / FR-PROTO-027：
// 上游缺少终止标记（chat 无 [DONE]）→ 断流：写唯一协议错误事件、请求 outcome_unknown、
// 预留保留、不重放（即使还有第二个候选）、不写证据/流量。
func TestConvertedStreamMissingTerminalIsIncomplete(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeSSE(w, chatStreamWithoutDone)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok0 := env.tokens[0]
	tok1 := env.addToken(t, testGoodUpstreamKey, 1)
	env.installPlan(t, nil,
		env.candidate(tok0, domain.ProtocolMessages, domain.ProtocolChat),
		env.candidate(tok1, domain.ProtocolMessages, domain.ProtocolChat),
	)

	rec := env.post(t, "/v1/messages", validMessagesStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("已提交流式响应 status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if got := strings.Count(body, "event: error"); got != 1 {
		t.Fatalf("断流错误事件出现 %d 次, want 1: %s", got, body)
	}
	if !strings.Contains(body, messageFor(domain.ReasonUpstreamStreamIncomplete)) {
		t.Fatalf("断流错误事件缺少稳定文案 %q: %s", messageFor(domain.ReasonUpstreamStreamIncomplete), body)
	}
	if strings.Contains(body, "message_stop") || strings.Contains(body, "[DONE]") {
		t.Fatalf("断流后不应写终止帧: %s", body)
	}
	if strings.Contains(body, testUpstreamModel) {
		t.Fatalf("流式响应泄漏上游模型名: %s", body)
	}

	if got := upstream.count(); got != 1 {
		t.Fatalf("上游请求数 = %d, want 1（断流不重放）", got)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestUnknown {
		t.Fatalf("请求状态 = %q, want outcome_unknown", record.Status)
	}
	if record.SettledMicro != nil {
		t.Fatalf("断流不应结算: %v", *record.SettledMicro)
	}
	if record.ReservedMicro == nil {
		t.Fatalf("断流必须保留预留（FR-RT-028）")
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 || attempts[0].Status != attemptUnknown {
		t.Fatalf("尝试记录 = %+v, want 1 outcome_unknown", attempts)
	}
	if attempts[0].Data.ErrorCode != domain.ReasonUpstreamStreamIncomplete {
		t.Fatalf("尝试 errorCode = %q, want %q", attempts[0].Data.ErrorCode, domain.ReasonUpstreamStreamIncomplete)
	}
	if _, ok := findEvidence(t, env, tok0.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported); ok {
		t.Fatalf("断流不应写 supported 证据")
	}
	if got := trafficProtocols(t, env, tok0.ID, testUpstreamModel); len(got) != 0 {
		t.Fatalf("断流不应写流量: %v", got)
	}
}

// TestConvertedRequestFailureSwitchesCandidate 覆盖 plan-m3 §5.3 / FR-PROTO-014/021：
// 请求侧转换失败（外链图片 data-URL 之外）→ 未发往上游、记 failed 尝试（错误码 +
// 诊断码）、upstreamSent=false、换同渠道的下一条协议路径（原生 messages）。
func TestConvertedRequestFailureSwitchesCandidate(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/messages" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"converted path must not be called"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, messagesNonStreamJSON)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	// 同一渠道两条路径：先转换（messages→chat），后原生（messages→messages）。
	env.installPlan(t, nil,
		env.candidate(tok, domain.ProtocolMessages, domain.ProtocolChat),
		env.candidate(tok, domain.ProtocolMessages, domain.ProtocolMessages),
	)

	// 外链图片：messages→chat 无法转换（media_unsupported，Media=true）。
	body := `{"model":"` + testPublicModel + `","max_tokens":16,"messages":[{"role":"user","content":[` +
		`{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]}`
	rec := env.post(t, "/v1/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（第二条原生路径应成功）; body=%s", rec.Code, rec.Body.String())
	}

	sent := upstream.all()
	if len(sent) != 1 || sent[0].Path != "/v1/messages" {
		t.Fatalf("上游请求 = %+v, want 1 条 /v1/messages（转换失败不得发上游）", sent)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q, want succeeded", record.Status)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 2 {
		t.Fatalf("尝试数 = %d, want 2（转换路径 + 原生路径各一次）", len(attempts))
	}

	first := attempts[0]
	if first.Status != attemptFailed {
		t.Fatalf("第一次尝试状态 = %q, want failed", first.Status)
	}
	fd := first.Data
	if fd.ErrorCode != domain.ReasonMediaConversionUnsupported {
		t.Fatalf("请求侧转换失败 errorCode = %q, want %q", fd.ErrorCode, domain.ReasonMediaConversionUnsupported)
	}
	if fd.ErrorClass != classProtocol {
		t.Fatalf("请求侧转换失败 errorClass = %q, want %q", fd.ErrorClass, classProtocol)
	}
	if fd.DiagnosticCode != "request_conversion_media_unsupported" {
		t.Fatalf("诊断码 = %q, want request_conversion_media_unsupported", fd.DiagnosticCode)
	}
	if fd.UpstreamSent {
		t.Fatalf("请求侧转换失败不得标记 upstreamSent")
	}
	if fd.StartedAt != nil || fd.FinishedAt != nil {
		t.Fatalf("请求侧转换失败不得记上游时间: %v/%v", fd.StartedAt, fd.FinishedAt)
	}
	if fd.ClientProtocol != domain.ProtocolMessages || fd.UpstreamProtocol != domain.ProtocolChat || !fd.Converted {
		t.Fatalf("第一次 attempt 协议字段 = client %q / upstream %q / converted %v",
			fd.ClientProtocol, fd.UpstreamProtocol, fd.Converted)
	}

	second := attempts[1]
	if second.Status != attemptSucceeded || !second.Data.Switched {
		t.Fatalf("第二次尝试 = %+v, want succeeded 且 switched", second)
	}
	if second.Data.Converted || second.Data.UpstreamProtocol != domain.ProtocolMessages ||
		second.Data.ClientProtocol != domain.ProtocolMessages {
		t.Fatalf("第二次 attempt 协议字段 = client %q / upstream %q / converted %v",
			second.Data.ClientProtocol, second.Data.UpstreamProtocol, second.Data.Converted)
	}
	if !second.Data.UpstreamSent {
		t.Fatalf("第二次尝试应标记 upstreamSent=true")
	}

	// 转换未成功：不得写 (messages, chat)=supported 的 runtime 证据。
	if ev, ok := findEvidence(t, env, tok.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported); ok && ev.Source == domain.EvidenceSourceRuntime {
		t.Fatalf("请求侧转换失败不应写 runtime 证据: %+v", ev)
	}
}

// TestConvertedRequestFailureNonMediaCode 覆盖 plan-m3 §2.3：请求侧非媒体
// ConversionError（带签名思考）→ protocol_conversion_unsupported + request_conversion_<code>，
// 唯一候选时上游完全不被调用。
func TestConvertedRequestFailureNonMediaCode(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, chatNonStreamJSON)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolMessages, domain.ProtocolChat))

	// 带签名的思考块：跨协议不可表达（FR-PROTO-016）。
	body := `{"model":"` + testPublicModel + `","max_tokens":16,"messages":[` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"secret-thought","signature":"sig-abc"}]},` +
		`{"role":"user","content":"hi"}]}`
	rec := env.post(t, "/v1/messages", body)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503（无可用候选）; body=%s", rec.Code, rec.Body.String())
	}
	if got := upstream.count(); got != 0 {
		t.Fatalf("请求侧转换失败却访问了上游 %d 次", got)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestFailed {
		t.Fatalf("请求状态 = %q, want failed", record.Status)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("尝试数 = %d, want 1", len(attempts))
	}
	data := attempts[0].Data
	if data.ErrorCode != domain.ReasonProtocolUnsupported {
		t.Fatalf("errorCode = %q, want %q", data.ErrorCode, domain.ReasonProtocolUnsupported)
	}
	if !strings.HasPrefix(data.DiagnosticCode, "request_conversion_") ||
		data.DiagnosticCode == "request_conversion_media_unsupported" {
		t.Fatalf("诊断码 = %q, want request_conversion_<非 media 细码>", data.DiagnosticCode)
	}
	if data.UpstreamSent {
		t.Fatalf("请求侧转换失败不得标记 upstreamSent")
	}
	if strings.Contains(rec.Body.String(), "secret-thought") || strings.Contains(rec.Body.String(), "sig-abc") {
		t.Fatalf("客户端错误信封泄漏请求正文: %s", rec.Body.String())
	}
}

// TestConvertedResponseFailureNotReplayed 覆盖 plan-m3 §5.4 / FR-PROTO-014：
// 非流式响应无法转换（工具参数非法）→ 不重放（即使有第二候选）、尝试与请求均
// outcome_unknown、按已知 usage 结算、客户端收 502 + protocol_conversion_unsupported
// 单一错误信封、诊断码只进尝试记录、错误信封不含上游原文/诊断码。
func TestConvertedResponseFailureNotReplayed(t *testing.T) {
	const unconvertibleChat = `{"id":"chatcmpl-bad","object":"chat.completion","model":"upstream-model",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[` +
		`{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{not-json"}}]},` +
		`"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}}`
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, unconvertibleChat)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok0 := env.tokens[0]
	tok1 := env.addToken(t, testGoodUpstreamKey, 1)
	env.installPlan(t, nil,
		env.candidate(tok0, domain.ProtocolMessages, domain.ProtocolChat),
		env.candidate(tok1, domain.ProtocolMessages, domain.ProtocolChat),
	)

	rec := env.post(t, "/v1/messages", validMessagesBody)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode messages error envelope: %v (body=%s)", err, rec.Body.String())
	}
	if envelope.Type != "error" || envelope.Error.Type != "api_error" {
		t.Fatalf("错误信封形状不对: %+v", envelope)
	}
	if envelope.Error.Message != messageFor(domain.ReasonProtocolUnsupported) {
		t.Fatalf("错误信封文案 = %q, want %q", envelope.Error.Message, messageFor(domain.ReasonProtocolUnsupported))
	}
	for _, leak := range []string{"not-json", testUpstreamModel, "upstream_response_conversion", "tool_arguments_invalid"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("客户端错误信封泄漏 %q: %s", leak, rec.Body.String())
		}
	}

	if got := upstream.count(); got != 1 {
		t.Fatalf("上游请求数 = %d, want 1（响应转换失败不得重放）", got)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestUnknown {
		t.Fatalf("请求状态 = %q, want outcome_unknown", record.Status)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13（已知 usage 照常结算，FR-RT-035）", record.SettledMicro)
	}
	if record.ReservedMicro == nil {
		t.Fatalf("失败也应保留/回填预留信息")
	}
	if record.Data.ErrorCode != domain.ReasonProtocolUnsupported || record.Data.HTTPStatus != http.StatusBadGateway {
		t.Fatalf("请求 errorCode/httpStatus = %q/%d, want %q/502",
			record.Data.ErrorCode, record.Data.HTTPStatus, domain.ReasonProtocolUnsupported)
	}
	if record.Data.Usage == nil || record.Data.Usage.PromptTokens == nil || *record.Data.Usage.PromptTokens != 3 ||
		record.Data.Usage.CompletionTokens == nil || *record.Data.Usage.CompletionTokens != 5 {
		t.Fatalf("请求 usage = %+v, want 3/5", record.Data.Usage)
	}

	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("尝试数 = %d, want 1（响应转换失败不得重放）", len(attempts))
	}
	attempt := attempts[0]
	if attempt.Status != attemptUnknown {
		t.Fatalf("尝试状态 = %q, want outcome_unknown", attempt.Status)
	}
	data := attempt.Data
	if data.ErrorCode != domain.ReasonProtocolUnsupported || data.ErrorClass != classInvalidResponse {
		t.Fatalf("尝试 errorCode/errorClass = %q/%q", data.ErrorCode, data.ErrorClass)
	}
	if data.DiagnosticCode != "upstream_response_conversion_invalid_tool_arguments" {
		t.Fatalf("诊断码 = %q, want upstream_response_conversion_invalid_tool_arguments", data.DiagnosticCode)
	}
	if data.ClientProtocol != domain.ProtocolMessages || data.UpstreamProtocol != domain.ProtocolChat || !data.Converted {
		t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	if data.Usage == nil || data.Usage.PromptTokens == nil || *data.Usage.PromptTokens != 3 ||
		data.Usage.CompletionTokens == nil || *data.Usage.CompletionTokens != 5 {
		t.Fatalf("尝试 usage = %+v", data.Usage)
	}
	if data.CostMicro == nil || *data.CostMicro != 13 {
		t.Fatalf("尝试 costMicro = %v, want 13", data.CostMicro)
	}
	if data.HTTPStatus != http.StatusOK {
		t.Fatalf("尝试 httpStatus = %d, want 上游 200", data.HTTPStatus)
	}
	if len(env.cooldowns(t)) != 0 {
		t.Fatalf("响应转换失败不应冷却渠道: %+v", env.cooldowns(t))
	}
	if got := trafficProtocols(t, env, tok0.ID, testUpstreamModel); len(got) != 0 {
		t.Fatalf("响应转换失败不应写流量: %v", got)
	}
	if ev, ok := findEvidence(t, env, tok0.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportSupported); ok && ev.Source == domain.EvidenceSourceRuntime {
		t.Fatalf("响应转换失败不应写 supported 证据: %+v", ev)
	}
}

// TestConvertedResponseFailureResponsesEnvelopeCarriesCode 覆盖 plan-m3 §5.4 / FR-PROTO-014/025：
// responses 客户端的非流式响应转换失败：客户端收 502 + responses 信封（含稳定 errorCode
// protocol_conversion_unsupported），诊断码只进尝试记录、不进信封。
func TestConvertedResponseFailureResponsesEnvelopeCarriesCode(t *testing.T) {
	const unconvertibleChat = `{"id":"chatcmpl-bad","object":"chat.completion","model":"upstream-model",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[` +
		`{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{not-json"}}]},` +
		`"finish_reason":"tool_calls"}]}`
	srv, _ := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, unconvertibleChat)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolResponses, domain.ProtocolChat))

	base := `{"model":"` + testPublicModel + `","max_output_tokens":16,"input":"hi"}`
	rec := env.post(t, "/v1/responses", base)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode responses error envelope: %v (body=%s)", err, rec.Body.String())
	}
	if envelope.Type != "error" || envelope.Code != domain.ReasonProtocolUnsupported {
		t.Fatalf("responses 错误信封 = %+v, want type=error code=%q", envelope, domain.ReasonProtocolUnsupported)
	}
	if envelope.Message != messageFor(domain.ReasonProtocolUnsupported) {
		t.Fatalf("错误信封文案 = %q, want %q", envelope.Message, messageFor(domain.ReasonProtocolUnsupported))
	}
	if strings.Contains(rec.Body.String(), "upstream_response_conversion") || strings.Contains(rec.Body.String(), "not-json") {
		t.Fatalf("错误信封泄漏诊断码或上游原文: %s", rec.Body.String())
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestUnknown {
		t.Fatalf("请求状态 = %q, want outcome_unknown", record.Status)
	}
	if record.Data.ErrorCode != domain.ReasonProtocolUnsupported || record.Data.HTTPStatus != http.StatusBadGateway {
		t.Fatalf("请求 errorCode/httpStatus = %q/%d", record.Data.ErrorCode, record.Data.HTTPStatus)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 || attempts[0].Status != attemptUnknown {
		t.Fatalf("尝试记录 = %+v, want 1 outcome_unknown", attempts)
	}
	data := attempts[0].Data
	if data.DiagnosticCode != "upstream_response_conversion_invalid_tool_arguments" {
		t.Fatalf("诊断码 = %q, want upstream_response_conversion_invalid_tool_arguments", data.DiagnosticCode)
	}
	if data.ClientProtocol != domain.ProtocolResponses || data.UpstreamProtocol != domain.ProtocolChat || !data.Converted {
		t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
}

// TestConvertedResponseFailureWithoutUsageKeepsReservation 覆盖 plan-m3 §5.4 + FR-RT-028：
// 响应转换失败且上游未报 usage → settled=nil、预留保留、attempt 不写 usage/costMicro；
// 请求仍为 outcome_unknown、客户端仍收 502 单一错误信封。
func TestConvertedResponseFailureWithoutUsageKeepsReservation(t *testing.T) {
	const unconvertibleNoUsage = `{"id":"chatcmpl-bad","object":"chat.completion","model":"upstream-model",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[` +
		`{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{not-json"}}]},` +
		`"finish_reason":"tool_calls"}]}`
	srv, _ := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, unconvertibleNoUsage)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolMessages, domain.ProtocolChat))

	rec := env.post(t, "/v1/messages", validMessagesBody)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestUnknown {
		t.Fatalf("请求状态 = %q, want outcome_unknown", record.Status)
	}
	if record.SettledMicro != nil {
		t.Fatalf("无 usage 的转换失败被结算了: %v", *record.SettledMicro)
	}
	if record.ReservedMicro == nil {
		t.Fatalf("未知费用必须保留预留（FR-RT-028）")
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("尝试数 = %d, want 1", len(attempts))
	}
	data := attempts[0].Data
	if data.Usage != nil || data.CostMicro != nil {
		t.Fatalf("无 usage 时尝试不应写 usage/costMicro: %+v / %v", data.Usage, data.CostMicro)
	}
	if data.DiagnosticCode != "upstream_response_conversion_invalid_tool_arguments" {
		t.Fatalf("诊断码 = %q, want upstream_response_conversion_invalid_tool_arguments", data.DiagnosticCode)
	}
	if got := trafficProtocols(t, env, tok.ID, testUpstreamModel); len(got) != 0 {
		t.Fatalf("响应转换失败不应写流量: %v", got)
	}
}

// TestConverted404WritesUpstreamProtocolEvidence 覆盖 plan-m3 §5.6 / FR-RT-026 / FR-POOL-032：
// 转换候选收到 404/405 → 按**上游协议**写 (token, model, upstream, upstream)=unsupported 30 天、
// 不冷却、换候选；同 (channel, upstreamProtocol) 重复候选只尝试一次。
func TestConverted404WritesUpstreamProtocolEvidence(t *testing.T) {
	for _, upstreamStatus := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		upstreamStatus := upstreamStatus
		t.Run(http.StatusText(upstreamStatus), func(t *testing.T) {
			srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(upstreamStatus)
				_, _ = io.WriteString(w, `{"error":{"message":"no such endpoint"}}`)
			})
			env := newEnv(t, srv.URL, testGoodUpstreamKey)
			tok := env.tokens[0]
			cand := env.candidate(tok, domain.ProtocolMessages, domain.ProtocolChat)
			// 重复候选：同一 (channel, chat) 键只能尝试一次（FR-RT-016）。
			env.installPlan(t, nil, cand, cand)

			rec := env.post(t, "/v1/messages", validMessagesBody)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503 after exhaustion; body=%s", rec.Code, rec.Body.String())
			}
			if got := upstream.count(); got != 1 {
				t.Fatalf("上游请求数 = %d, want 1（同一 (channel, upstreamProtocol) 只尝试一次）", got)
			}
			record := env.onlyRequest(t)
			if record.Status != domain.RequestFailed {
				t.Fatalf("请求状态 = %q, want failed", record.Status)
			}
			attempts := env.attempts(t, record.ID)
			if len(attempts) != 1 {
				t.Fatalf("尝试数 = %d, want 1（重复候选键不得重复尝试）", len(attempts))
			}
			data := attempts[0].Data
			if data.ErrorCode != domain.ReasonProtocolUnsupported || data.ErrorClass != classProtocol {
				t.Fatalf("尝试 errorCode/errorClass = %q/%q", data.ErrorCode, data.ErrorClass)
			}
			if data.HTTPStatus != upstreamStatus {
				t.Fatalf("尝试 httpStatus = %d, want %d", data.HTTPStatus, upstreamStatus)
			}
			if data.ClientProtocol != domain.ProtocolMessages || data.UpstreamProtocol != domain.ProtocolChat || !data.Converted {
				t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
					data.ClientProtocol, data.UpstreamProtocol, data.Converted)
			}
			if len(env.cooldowns(t)) != 0 {
				t.Fatalf("%d 不应冷却（FR-PROTO-037）: %+v", upstreamStatus, env.cooldowns(t))
			}

			// 证据按上游协议：chat 不支持 chat；不得写成 (messages, chat) 转换链不支持。
			evidence, ok := findEvidence(t, env, tok.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportUnsupported)
			if !ok {
				t.Fatalf("%d 未写 (chat, chat)=unsupported 上游协议证据", upstreamStatus)
			}
			if evidence.Source != domain.EvidenceSourceRuntime || evidence.Endpoint != "/v1/chat/completions" {
				t.Fatalf("证据 source/endpoint = %q/%q", evidence.Source, evidence.Endpoint)
			}
			if delta := evidence.ValidUntil.Sub(env.clock.Now()); delta < 29*24*time.Hour || delta > 31*24*time.Hour {
				t.Fatalf("证据有效期 = %v, want ~30d", delta)
			}
			if msgEvidence, ok := findEvidence(t, env, tok.ID, domain.ProtocolMessages, domain.ProtocolChat, domain.SupportUnsupported); ok {
				t.Fatalf("%d 不应写转换链 (messages, chat)=unsupported 证据（应写原生上游协议）: %+v", upstreamStatus, msgEvidence)
			}
		})
	}
}

// TestConvertedStreamConversionFailureNotReplayed 覆盖 plan-m3 §5.5 / FR-PROTO-014/020：
// 已提交后的流式转换拒绝（chat 上游 reasoning_content → gemini 目标不可表达）：
// 不重放、写客户端协议唯一错误事件（protocol_conversion_unsupported）、请求与尝试
// outcome_unknown、settled=settle(cand, usage)（无 usage → nil 保留预留）、记录诊断码。
func TestConvertedStreamConversionFailureNotReplayed(t *testing.T) {
	// chat 上游先发明文思考增量：Gemini 目标无法承载（FR-PROTO-016），Push 返回
	// reasoning_unsupported。不带 usage，验证 settled=nil 保留预留（FR-RT-028）。
	const chatReasoningStream = "data: {\"id\":\"chatcmpl-reason\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"secret-thought\"},\"finish_reason\":null}]}\n\n" +
		"data: [DONE]\n\n"
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeSSE(w, chatReasoningStream)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok0 := env.tokens[0]
	tok1 := env.addToken(t, testGoodUpstreamKey, 1)
	env.installPlan(t, nil,
		env.candidate(tok0, domain.ProtocolGemini, domain.ProtocolChat),
		env.candidate(tok1, domain.ProtocolGemini, domain.ProtocolChat),
	)

	rec := env.post(t, "/v1beta/models/"+testPublicModel+":streamGenerateContent?alt=sse",
		`{"contents":[{"parts":[{"text":"hi"}]}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("已提交流式响应 status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"error"`) {
		t.Fatalf("流式转换失败未写客户端错误事件: %s", body)
	}
	if !strings.Contains(body, `"status":"UNAVAILABLE"`) || !strings.Contains(body, messageFor(domain.ReasonProtocolUnsupported)) {
		t.Fatalf("gemini 错误事件形状/文案不对: %s", body)
	}
	if strings.Contains(body, "secret-thought") {
		t.Fatalf("错误事件泄漏思考正文: %s", body)
	}
	if strings.Contains(body, testUpstreamModel) {
		t.Fatalf("错误事件泄漏上游模型名: %s", body)
	}
	// 只应有一条错误事件（FR-PROTO-020 单形状）：统计 data: {"error" 出现次数。
	if got := strings.Count(body, `data: {"error"`); got != 1 {
		t.Fatalf("客户端错误事件出现 %d 次, want 1: %s", got, body)
	}

	if got := upstream.count(); got != 1 {
		t.Fatalf("上游请求数 = %d, want 1（已提交后转换失败不得重放）", got)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestUnknown {
		t.Fatalf("请求状态 = %q, want outcome_unknown", record.Status)
	}
	if record.SettledMicro != nil {
		t.Fatalf("无 usage 时不应结算: %v", *record.SettledMicro)
	}
	if record.ReservedMicro == nil {
		t.Fatalf("流式转换失败必须保留预留（FR-RT-028）")
	}
	if record.Data.ErrorCode != domain.ReasonProtocolUnsupported {
		t.Fatalf("请求 errorCode = %q, want %q", record.Data.ErrorCode, domain.ReasonProtocolUnsupported)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("尝试数 = %d, want 1（转换失败不得重放）", len(attempts))
	}
	if attempts[0].Status != attemptUnknown {
		t.Fatalf("尝试状态 = %q, want outcome_unknown", attempts[0].Status)
	}
	data := attempts[0].Data
	if data.ErrorCode != domain.ReasonProtocolUnsupported || data.ErrorClass != classInvalidResponse {
		t.Fatalf("尝试 errorCode/errorClass = %q/%q", data.ErrorCode, data.ErrorClass)
	}
	if data.DiagnosticCode != "upstream_response_conversion_unsupported_reasoning" {
		t.Fatalf("诊断码 = %q, want upstream_response_conversion_unsupported_reasoning", data.DiagnosticCode)
	}
	if data.ClientProtocol != domain.ProtocolGemini || data.UpstreamProtocol != domain.ProtocolChat || !data.Converted {
		t.Fatalf("attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	if data.Usage != nil || data.CostMicro != nil {
		t.Fatalf("无 usage 时尝试不应写 usage/costMicro: %+v / %v", data.Usage, data.CostMicro)
	}
	if len(env.cooldowns(t)) != 0 {
		t.Fatalf("转换失败不应冷却渠道: %+v", env.cooldowns(t))
	}
	if got := trafficProtocols(t, env, tok0.ID, testUpstreamModel); len(got) != 0 {
		t.Fatalf("流式转换失败不应写流量: %v", got)
	}
	if ev, ok := findEvidence(t, env, tok0.ID, domain.ProtocolGemini, domain.ProtocolChat, domain.SupportSupported); ok && ev.Source == domain.EvidenceSourceRuntime {
		t.Fatalf("流式转换失败不应写 supported 证据: %+v", ev)
	}
}

// TestPlanErrorCodeMapping 覆盖 plan-m3 §5.8 的错误码优先级：media > protocol/evidence > 其余。
func TestPlanErrorCodeMapping(t *testing.T) {
	cand := func(reason string) domain.Candidate { return domain.Candidate{Reason: reason} }
	cases := []struct {
		name       string
		candidates []domain.Candidate
		want       string
	}{
		{"无候选", nil, domain.ReasonNoEligibleUpstream},
		{"仅媒体", []domain.Candidate{cand(domain.ReasonMediaConversionUnsupported)}, domain.ReasonMediaConversionUnsupported},
		{"媒体优先于协议", []domain.Candidate{cand(domain.ReasonProtocolUnsupported), cand(domain.ReasonMediaConversionUnsupported)}, domain.ReasonMediaConversionUnsupported},
		{"协议转换不支持", []domain.Candidate{cand(domain.ReasonProtocolUnsupported)}, domain.ReasonProtocolUnsupported},
		{"转换证据失败", []domain.Candidate{cand(domain.ReasonEvidenceFailed)}, domain.ReasonProtocolUnsupported},
		{"证据失败+协议", []domain.Candidate{cand(domain.ReasonEvidenceFailed), cand(domain.ReasonProtocolUnsupported)}, domain.ReasonProtocolUnsupported},
		{"成本门槛归无可用候选", []domain.Candidate{cand(domain.ReasonCostRequiresKnownPrice), cand(domain.ReasonCostReliabilityBelowFloor)}, domain.ReasonNoEligibleUpstream},
		{"其它排除原因", []domain.Candidate{cand(domain.ReasonCooldownActive), cand(domain.ReasonChannelDisabled)}, domain.ReasonNoEligibleUpstream},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := planErrorCode(routing.Plan{Candidates: tc.candidates})
			if got != tc.want {
				t.Fatalf("planErrorCode = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestPlanFailureMediaReasonReturnsMediaCode 覆盖 plan-m3 §5.8 端到端：
// 规划无可用候选且原因含 media_conversion_unsupported → 503 + media_conversion_unsupported
// （chat 信封可读到稳定 errorCode），不建请求记录、不访问上游。
func TestPlanFailureMediaReasonReturnsMediaCode(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{})
	env.installPlan(t, routing.ErrNoEligible,
		domain.Candidate{Reason: domain.ReasonProtocolUnsupported},
		domain.Candidate{Reason: domain.ReasonMediaConversionUnsupported},
	)
	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != domain.ReasonMediaConversionUnsupported {
		t.Fatalf("errorCode = %q, want %q", code, domain.ReasonMediaConversionUnsupported)
	}
	if len(env.requests(t)) != 0 {
		t.Fatalf("规划失败不应创建请求记录")
	}
	if path := upstream.LastRequest().Path; path != "" {
		t.Fatalf("规划失败不应访问上游: %q", path)
	}
}

// TestPlanFailureEvidenceFailedReturnsProtocolCode 覆盖 plan-m3 §5.8：
// 候选原因含 evidence_failed（转换证据失败）→ protocol_conversion_unsupported。
func TestPlanFailureEvidenceFailedReturnsProtocolCode(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	env.installPlan(t, routing.ErrNoEligible, domain.Candidate{Reason: domain.ReasonEvidenceFailed})
	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != domain.ReasonProtocolUnsupported {
		t.Fatalf("errorCode = %q, want %q", code, domain.ReasonProtocolUnsupported)
	}
}

// TestNativePathBytesUnchanged 覆盖 plan-m3 §5.3 / DEC-001 D2 / FR-PROTO-009/010：
// 原生候选不走 ConvertRequest/ConvertResponse：请求体只改模型名（其余字节含空白与
// 扩展字段不变）、响应字节原样透传、不写转换 runtime 证据、流量记客户端协议。
func TestNativePathBytesUnchanged(t *testing.T) {
	const nativeResponse = `{"id":"chatcmpl-native","object":"chat.completion","model":"public-model",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":5}}`
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, nativeResponse)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolChat, domain.ProtocolChat))

	// 请求体带空白、扩展字段与额外参数：原生路径只能改 model，其余必须原样。
	body := `{ "model" : "` + testPublicModel + `", "messages":[{"role":"user","content":"hi"}],` +
		`"temperature":0.2, "x_extra": {"keep": true} }`
	rec := env.post(t, "/v1/chat/completions", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != nativeResponse {
		t.Fatalf("原生响应字节被改写:\n got=%s\nwant=%s", rec.Body.String(), nativeResponse)
	}

	sent := upstream.all()
	if len(sent) != 1 {
		t.Fatalf("上游请求数 = %d, want 1", len(sent))
	}
	if sent[0].Path != "/v1/chat/completions" {
		t.Fatalf("上游路径 = %q", sent[0].Path)
	}
	wantBody := string(protocol.RewriteModel(protocol.KindChat, []byte(body), testUpstreamModel))
	if sent[0].Body != wantBody {
		t.Fatalf("原生请求体字节被改变:\n got=%s\nwant=%s", sent[0].Body, wantBody)
	}
	if !strings.Contains(sent[0].Body, `"x_extra": {"keep": true}`) {
		t.Fatalf("原生请求体扩展字段/空白未保留: %s", sent[0].Body)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q", record.Status)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("尝试数 = %d, want 1", len(attempts))
	}
	data := attempts[0].Data
	if data.Converted || data.UpstreamProtocol != domain.ProtocolChat || data.ClientProtocol != domain.ProtocolChat {
		t.Fatalf("原生 attempt 协议字段 = client %q / upstream %q / converted %v",
			data.ClientProtocol, data.UpstreamProtocol, data.Converted)
	}
	if data.DiagnosticCode != "" {
		t.Fatalf("原生尝试不应有诊断码: %q", data.DiagnosticCode)
	}
	// 原生成功不应把 (chat, chat) 证据改写成 runtime（夹具里是 probe）。
	if ev, ok := findEvidence(t, env, tok.ID, domain.ProtocolChat, domain.ProtocolChat, domain.SupportSupported); !ok {
		t.Fatalf("夹具的 (chat, chat) 证据丢失")
	} else if ev.Source != "probe" {
		t.Fatalf("原生路径改写了协议证据 source = %q, want probe（只有转换成功才写 runtime）", ev.Source)
	}
	if got := trafficProtocols(t, env, tok.ID, testUpstreamModel); len(got) != 1 || got[0] != domain.ProtocolChat {
		t.Fatalf("model_pool_traffic 协议 = %v, want [chat]", got)
	}
}

// TestNativeChatStreamDoesNotInjectStreamUsage 覆盖 Lead 计费闭环决策：
// 原生 chat 流式路径不注入 stream_options.include_usage（保持客户端语义与请求字节
// 不变，plan-m3 §5.3 / DEC-001 D2）；客户端自带的 stream_options 原样透传。
func TestNativeChatStreamDoesNotInjectStreamUsage(t *testing.T) {
	srv, upstream := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeSSE(w, chatStreamSSE)
	})
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolChat, domain.ProtocolChat))

	if rec := env.post(t, "/v1/chat/completions", validChatStreamBody); rec.Code != http.StatusOK {
		t.Fatalf("第一个原生流式请求 status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	clientBody := `{"model":"` + testPublicModel + `","stream":true,` +
		`"stream_options":{"include_usage":false,"custom":1},` +
		`"messages":[{"role":"user","content":"hi"}]}`
	if rec := env.post(t, "/v1/chat/completions", clientBody); rec.Code != http.StatusOK {
		t.Fatalf("第二个原生流式请求 status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	sent := upstream.all()
	if len(sent) != 2 {
		t.Fatalf("上游请求数 = %d, want 2", len(sent))
	}
	wantFirst := string(protocol.RewriteModel(protocol.KindChat, []byte(validChatStreamBody), testUpstreamModel))
	if sent[0].Body != wantFirst {
		t.Fatalf("原生流式请求体被改写:\n got=%s\nwant=%s", sent[0].Body, wantFirst)
	}
	if strings.Contains(sent[0].Body, "stream_options") {
		t.Fatalf("原生 chat 流式不应注入 stream_options: %s", sent[0].Body)
	}
	wantSecond := string(protocol.RewriteModel(protocol.KindChat, []byte(clientBody), testUpstreamModel))
	if sent[1].Body != wantSecond {
		t.Fatalf("原生流式请求体（含客户端 stream_options）被改写:\n got=%s\nwant=%s", sent[1].Body, wantSecond)
	}
	if strings.Contains(sent[1].Body, `"include_usage":true`) {
		t.Fatalf("原生 chat 流式不得把客户端 include_usage=false 改成 true: %s", sent[1].Body)
	}
	if !strings.Contains(sent[1].Body, `"include_usage":false`) {
		t.Fatalf("原生 chat 流式未保留客户端 stream_options: %s", sent[1].Body)
	}
}

// TestConvertedChatStreamMergesStreamOptions 覆盖 Lead 计费闭环决策：
// 转换流式到 chat 上游时在请求体副本上合并 stream_options.include_usage=true，
// 保留已有 stream_options 其它键；非流式不注入；原生不注入。
func TestConvertedChatStreamMergesStreamOptions(t *testing.T) {
	converted := domain.Candidate{
		PublicModel: testPublicModel, UpstreamModel: testUpstreamModel,
		ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
		Converted: true,
	}
	clientBody := `{"model":"` + testPublicModel + `","stream":true,` +
		`"stream_options":{"include_usage":false,"custom":1},` +
		`"messages":[{"role":"user","content":"hi"}]}`
	meta := requestMeta{kind: protocol.KindChat, model: testPublicModel, stream: true, body: []byte(clientBody)}
	req, err := buildUpstreamRequest(meta, converted, http.Header{})
	if err != nil {
		t.Fatalf("buildUpstreamRequest(converted stream): %v", err)
	}
	if req.Path != "/v1/chat/completions" {
		t.Fatalf("上游路径 = %q", req.Path)
	}
	var payload struct {
		Model         string         `json:"model"`
		Stream        bool           `json:"stream"`
		StreamOptions map[string]any `json:"stream_options"`
	}
	if err := json.Unmarshal(req.Body, &payload); err != nil {
		t.Fatalf("decode 上游请求体: %v (body=%s)", err, req.Body)
	}
	if payload.Model != testUpstreamModel || !payload.Stream {
		t.Fatalf("上游请求体 model/stream = %q/%v", payload.Model, payload.Stream)
	}
	if payload.StreamOptions["include_usage"] != true {
		t.Fatalf("转换流式未把 include_usage 置为 true: %s", req.Body)
	}
	if payload.StreamOptions["custom"] != float64(1) {
		t.Fatalf("合并 stream_options 时丢失其它键: %s", req.Body)
	}
	if string(meta.body) != clientBody {
		t.Fatalf("buildUpstreamRequest 修改了原生 meta.body: %s", meta.body)
	}

	// 非流式转换：不注入 stream_options。
	nonStreamBody := `{"model":"` + testPublicModel + `","messages":[{"role":"user","content":"hi"}]}`
	nonStreamMeta := requestMeta{kind: protocol.KindChat, model: testPublicModel, body: []byte(nonStreamBody)}
	req, err = buildUpstreamRequest(nonStreamMeta, converted, http.Header{})
	if err != nil {
		t.Fatalf("buildUpstreamRequest(converted non-stream): %v", err)
	}
	if strings.Contains(string(req.Body), "stream_options") {
		t.Fatalf("非流式转换不应注入 stream_options: %s", req.Body)
	}

	// 原生流式：不注入，保持 RewriteModel 字节结果。
	native := converted
	native.Converted = false
	req, err = buildUpstreamRequest(meta, native, http.Header{})
	if err != nil {
		t.Fatalf("buildUpstreamRequest(native stream): %v", err)
	}
	want := string(protocol.RewriteModel(protocol.KindChat, []byte(clientBody), testUpstreamModel))
	if string(req.Body) != want {
		t.Fatalf("原生流式请求体被改写:\n got=%s\nwant=%s", req.Body, want)
	}
}

// TestInjectChatStreamUsageEdgeCases 覆盖注入辅助函数的防御分支：
// 无 stream_options 时新增、非对象/null 时重建、非法 JSON 时原样返回。
func TestInjectChatStreamUsageEdgeCases(t *testing.T) {
	t.Run("无 stream_options 新增", func(t *testing.T) {
		body := []byte(`{"model":"upstream-model","stream":true,"messages":[]}`)
		got := injectChatStreamUsage(body)
		if !strings.Contains(string(got), `"stream_options":{"include_usage":true}`) {
			t.Fatalf("未新增 stream_options: %s", got)
		}
	})
	t.Run("非对象重建", func(t *testing.T) {
		body := []byte(`{"model":"upstream-model","stream":true,"stream_options":"legacy"}`)
		got := injectChatStreamUsage(body)
		if !strings.Contains(string(got), `"stream_options":{"include_usage":true}`) {
			t.Fatalf("非对象 stream_options 未重建: %s", got)
		}
	})
	t.Run("null 重建", func(t *testing.T) {
		body := []byte(`{"model":"upstream-model","stream":true,"stream_options":null}`)
		got := injectChatStreamUsage(body)
		if !strings.Contains(string(got), `"stream_options":{"include_usage":true}`) {
			t.Fatalf("null stream_options 未重建: %s", got)
		}
	})
	for _, invalid := range []string{`not-json`, `[]`, `null`} {
		body := []byte(invalid)
		if got := injectChatStreamUsage(body); string(got) != invalid {
			t.Fatalf("非法请求体 %q 被改写: %q", invalid, got)
		}
	}
}

// TestConversionRequestBodyGeminiStreamCarrier 覆盖 T1 集成约定（plan-m3 §5.3）：
// Gemini 的流式标记在路径上；仅在转换路径的请求体副本上注入布尔 stream 供桥写出
// 目标协议体，原生 meta.body 不被修改；非 Gemini 源原样返回。
func TestConversionRequestBodyGeminiStreamCarrier(t *testing.T) {
	original := `{"contents":[{"parts":[{"text":"hi"}]}]}`

	meta := requestMeta{kind: protocol.KindGemini, stream: true, body: []byte(original)}
	got, err := conversionRequestBody(meta)
	if err != nil {
		t.Fatalf("conversionRequestBody(stream=true): %v", err)
	}
	if !strings.Contains(string(got), `"stream":true`) {
		t.Fatalf("gemini 流式副本缺少 stream:true: %s", got)
	}
	if !strings.Contains(string(got), `"contents"`) {
		t.Fatalf("gemini 流式副本丢失原请求字段: %s", got)
	}
	if string(meta.body) != original {
		t.Fatalf("conversionRequestBody 修改了原生 meta.body: %s", meta.body)
	}

	meta.stream = false
	got, err = conversionRequestBody(meta)
	if err != nil {
		t.Fatalf("conversionRequestBody(stream=false): %v", err)
	}
	if !strings.Contains(string(got), `"stream":false`) {
		t.Fatalf("gemini 非流副本缺少 stream:false: %s", got)
	}

	// 非 Gemini 源：原样返回，不注入、不重编码。
	chatBody := `{ "model" : "m", "messages":[] }`
	meta = requestMeta{kind: protocol.KindChat, stream: true, body: []byte(chatBody)}
	got, err = conversionRequestBody(meta)
	if err != nil {
		t.Fatalf("conversionRequestBody(chat): %v", err)
	}
	if string(got) != chatBody {
		t.Fatalf("非 gemini 源请求体被改写: %s", got)
	}
}

// TestPlanInputCarriesConversionFacts 覆盖 plan-m3 §5.1 / §4.1：
// 规划输入带真实请求体、非空 Attempted（map[string]bool，key=CandidateKey）与
// TokenInflight（Capacity.TokenLoads，含不限并发的在途 token）。
func TestPlanInputCarriesConversionFacts(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	tok := env.tokens[0]
	env.installPlan(t, nil, env.candidate(tok, domain.ProtocolChat, domain.ProtocolChat))
	// 预占一个在途名额（并发上限 0=不限也计入 TokenLoads），规划时应能看到。
	if !env.gw.capacity.AcquireToken(tok.ID, 0) {
		t.Fatalf("预占上游 Key 并发失败")
	}
	t.Cleanup(func() { env.gw.capacity.ReleaseToken(tok.ID) })

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	stub, ok := env.gw.planner.(*stubPlanner)
	if !ok {
		t.Fatalf("planner 不是 stubPlanner")
	}
	in := stub.lastInput()
	if string(in.RequestBody) != validChatBody {
		t.Fatalf("Input.RequestBody = %q, want 真实请求体 %q", string(in.RequestBody), validChatBody)
	}
	if in.Attempted == nil {
		t.Fatalf("Input.Attempted 应为非 nil map")
	}
	if len(in.Attempted) != 0 {
		t.Fatalf("首次规划 Input.Attempted 应为空: %+v", in.Attempted)
	}
	if in.TokenInflight == nil || in.TokenInflight[tok.ID] != 1 {
		t.Fatalf("Input.TokenInflight = %+v, want token %d 在途 1", in.TokenInflight, tok.ID)
	}
	if in.BusyTokens == nil {
		t.Fatalf("Input.BusyTokens 应为非 nil map")
	}
	if in.ClientProtocol != domain.ProtocolChat || in.Model != testPublicModel {
		t.Fatalf("Input 客户端协议/模型 = %q/%q", in.ClientProtocol, in.Model)
	}
	if got := len(env.attempts(t, env.onlyRequest(t).ID)); got != 1 {
		t.Fatalf("尝试数 = %d, want 1", got)
	}
}
