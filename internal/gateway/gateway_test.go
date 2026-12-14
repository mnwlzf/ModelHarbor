package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
	"modelharbor/internal/requestauth"
)

// TestNonStreamSuccess 覆盖非流式主链路：鉴权 → 规划 → 预占 → 转发 → 结算 → 落库
// （FR-RT-032/033/035、FR-PROTO-008）。
func TestNonStreamSuccess(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{})
	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	payload := decodeChatSuccess(t, rec)
	if got := payload["model"]; got != testPublicModel {
		t.Fatalf("响应 model = %v, want 公开模型名 %q（FR-PROTO-008）", got, testPublicModel)
	}
	usage, _ := payload["usage"].(map[string]any)
	if usage == nil || usage["prompt_tokens"] != float64(3) || usage["completion_tokens"] != float64(5) {
		t.Fatalf("usage 未原样透传: %v", payload["usage"])
	}

	// 上游收到的是上游模型名与注入的凭证（不落日志、不回客户端）。
	sent := upstream.LastRequest()
	if sent.Path != "/v1/chat/completions" {
		t.Fatalf("上游路径 = %q", sent.Path)
	}
	if sent.Authorization != "Bearer "+testGoodUpstreamKey {
		t.Fatalf("上游 Authorization 未由适配器注入: %q", sent.Authorization)
	}
	if !strings.Contains(string(sent.Body), `"model":"`+testUpstreamModel+`"`) {
		t.Fatalf("上游请求体未改写为上游模型名: %s", sent.Body)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q, want succeeded", record.Status)
	}
	if record.ReservedMicro == nil || *record.ReservedMicro <= 0 {
		t.Fatalf("reserved_micro 未预占: %v", record.ReservedMicro)
	}
	// 3 prompt × 1_000_000/1e6 + 5 completion × 2_000_000/1e6 = 13 微单位。
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13", record.SettledMicro)
	}
	if record.Data.Usage == nil || record.Data.Usage.PromptTokens == nil || *record.Data.Usage.PromptTokens != 3 {
		t.Fatalf("请求详情未保存 usage: %+v", record.Data.Usage)
	}
	if record.Data.CostSource != costSourceRateDerived {
		t.Fatalf("costSource = %q, want %q", record.Data.CostSource, costSourceRateDerived)
	}
	if len(record.Data.Decision.Candidates) != 1 || record.Data.Decision.Candidates[0].Reason != domain.ReasonEligible {
		t.Fatalf("请求详情候选快照缺少原因码: %+v", record.Data.Decision.Candidates)
	}

	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("尝试数 = %d, want 1", len(attempts))
	}
	if attempts[0].Status != attemptSucceeded || attempts[0].Data.Usage == nil {
		t.Fatalf("尝试未记录成功与 usage: %+v", attempts[0])
	}
	if attempts[0].TokenID != env.tokens[0].ID || attempts[0].ChannelID != env.tokens[0].ChannelID {
		t.Fatalf("尝试未记录上游 Key/渠道: %+v", attempts[0])
	}
}

// TestStreamSuccessChat 覆盖 chat 流式：SSE 行转发、[DONE]、模型名回写（FR-PROTO-020）。
func TestStreamSuccessChat(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	rec := env.post(t, "/v1/chat/completions", validChatStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("流式响应缺少 [DONE]: %s", body)
	}
	if !strings.Contains(body, `"model":"`+testPublicModel+`"`) {
		t.Fatalf("流式响应未回写公开模型名: %s", body)
	}
	if strings.Contains(body, testUpstreamModel) {
		t.Fatalf("流式响应泄漏上游模型名: %s", body)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q, want succeeded", record.Status)
	}
	if !record.Data.Stream {
		t.Fatalf("请求详情未记录 stream=true")
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 || attempts[0].Status != attemptSucceeded {
		t.Fatalf("尝试记录 = %+v, want 1 succeeded", attempts)
	}
}

// TestStreamSuccessMessagesUsage 覆盖 messages 流式的 usage 累积与结算（FR-RT-036）。
func TestStreamSuccessMessagesUsage(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	rec := env.post(t, "/v1/messages", validMessagesStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "event: message_stop") {
		t.Fatalf("流式响应缺少 message_stop: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), testUpstreamModel) {
		t.Fatalf("messages 流式响应泄漏上游模型名（message.model 未回写）: %s", rec.Body.String())
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q, want succeeded", record.Status)
	}
	if record.Data.Usage == nil || record.Data.Usage.PromptTokens == nil ||
		*record.Data.Usage.PromptTokens != 3 || *record.Data.Usage.CompletionTokens != 5 {
		t.Fatalf("SSE usage 未被累积: %+v", record.Data.Usage)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13", record.SettledMicro)
	}
}

// TestFailoverOn401 覆盖 FR-RT-021：第一个上游 Key 401 → token 冷却、换候选、第二个成功。
func TestFailoverOn401(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{RequireKey: testGoodUpstreamKey})
	// 把第一个候选的凭证换成错误的上游 Key。
	badCipher, err := env.vault.Encrypt(testBadUpstreamKey)
	if err != nil {
		t.Fatalf("encrypt bad key: %v", err)
	}
	if err := env.store.UpdateToken(env.ctx, env.tokens[0].ID, "token-1", badCipher); err != nil {
		t.Fatalf("update bad token: %v", err)
	}
	second := env.addToken(t, testGoodUpstreamKey, 1)

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 after failover; body=%s", rec.Code, rec.Body.String())
	}
	if upstream.LastRequest().Authorization != "Bearer "+testGoodUpstreamKey {
		t.Fatalf("第二次尝试未使用第二个上游 Key: %q", upstream.LastRequest().Authorization)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q", record.Status)
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 2 {
		t.Fatalf("尝试数 = %d, want 2", len(attempts))
	}
	if attempts[0].Status != attemptFailed || attempts[0].Data.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("第一次尝试未记 401 失败: %+v", attempts[0])
	}
	if attempts[1].Status != attemptSucceeded || !attempts[1].Data.Switched {
		t.Fatalf("第二次尝试未标记切换: %+v", attempts[1])
	}
	if attempts[1].TokenID != second.ID {
		t.Fatalf("第二次尝试指向错误的上游 Key: %d", attempts[1].TokenID)
	}
	// FR-RT-032：请求快照必须带尝试链（requests 列表 switched 过滤/概览依赖它）。
	if got := len(record.Data.Attempts); got != 2 {
		t.Fatalf("请求快照 data.attempts = %d, want 2", got)
	}
	summary, err := env.store.SummarizeRequests(env.ctx, domain.RequestFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("summarize requests: %v", err)
	}
	if summary.Switched != 1 {
		t.Fatalf("请求概览 switched = %d, want 1", summary.Switched)
	}

	cooldowns := env.cooldowns(t)
	scope := "token:" + itoa(env.tokens[0].ID)
	if _, ok := cooldowns[scope]; !ok {
		t.Fatalf("401 未写 token 冷却 %q: %+v", scope, cooldowns)
	}
	for _, item := range cooldowns {
		if strings.HasPrefix(item.Scope, "account:") {
			t.Fatalf("401 不应冷却整个账号: %+v", item)
		}
	}
}

// Test5xxNotReplayed 覆盖 R4/FR-RT-021：5xx 不重放、通道冷却 15 秒、结果未知、保留预留。
func Test5xxNotReplayed(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{ChatStatus: http.StatusInternalServerError})
	env.addToken(t, testGoodUpstreamKey, 1) // 有第二个候选也不允许重放

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	envelope := decodeChatError(t, rec)
	if envelope.Error.Code != domain.ReasonUpstreamExecutionStopped {
		t.Fatalf("errorCode = %q, want %q", envelope.Error.Code, domain.ReasonUpstreamExecutionStopped)
	}

	record := env.onlyRequest(t)
	if record.Status != domain.RequestUnknown {
		t.Fatalf("请求状态 = %q, want outcome_unknown", record.Status)
	}
	if record.SettledMicro != nil {
		t.Fatalf("未知结果不应结算: settled=%v", *record.SettledMicro)
	}
	if record.ReservedMicro == nil {
		t.Fatalf("未知结果必须保留预留（FR-RT-028）")
	}
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("5xx 被重放了：尝试数 = %d", len(attempts))
	}
	if attempts[0].Status != attemptUnknown {
		t.Fatalf("尝试状态 = %q, want outcome_unknown", attempts[0].Status)
	}

	cooldowns := env.cooldowns(t)
	scope := "channel:" + itoa(env.tokens[0].ChannelID)
	cooldown, ok := cooldowns[scope]
	if !ok {
		t.Fatalf("5xx 未写通道冷却 %q: %+v", scope, cooldowns)
	}
	delta := time.Until(cooldown.UntilAt)
	if delta > 16*time.Second || delta < 10*time.Second {
		t.Fatalf("通道冷却时长 = %v, want ~15s", delta)
	}
	if cooldown.Reason != CooldownReasonUnavailable {
		t.Fatalf("冷却原因 = %q", cooldown.Reason)
	}
}

// TestUnknownUsageKeepsReservation 覆盖 FR-RT-028/FR-DK-030：上游没报 usage →
// settled=nil，预留保留，绝不结算成 0。
func TestUnknownUsageKeepsReservation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-x","object":"chat.completion","model":"upstream-model",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(srv.Close)
	env := newEnv(t, srv.URL, testGoodUpstreamKey)

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q", record.Status)
	}
	if record.SettledMicro != nil {
		t.Fatalf("无 usage 却结算了: %v", *record.SettledMicro)
	}
	if record.ReservedMicro == nil {
		t.Fatalf("无 usage 时预留被释放（应保留，FR-RT-028）")
	}
	if record.Data.Usage != nil {
		t.Fatalf("无 usage 却写入了 usage: %+v", record.Data.Usage)
	}
}

// TestInvalidRequestNotForwarded 覆盖 FR-PROTO-006：非法请求 4xx 且不转发、不耗额度。
func TestInvalidRequestNotForwarded(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{})
	rec := env.post(t, "/v1/chat/completions", `{"model":"`+testPublicModel+`"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != codeInvalidRequest {
		t.Fatalf("errorCode = %q, want %q", code, codeInvalidRequest)
	}
	if len(env.requests(t)) != 0 {
		t.Fatalf("非法请求不应创建请求记录")
	}
	if path := upstream.LastRequest().Path; path != "" {
		t.Fatalf("非法请求被转发到上游: %q", path)
	}
}

// TestUpstream400NoRetry 覆盖 FR-PROTO-028/R8：上游 400 明确拒绝 → 不重试、不冷却。
func TestUpstream400NoRetry(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{ChatStatus: http.StatusBadRequest})
	env.addToken(t, testGoodUpstreamKey, 1)

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 passthrough; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != codeUpstreamRequestRejected {
		t.Fatalf("errorCode = %q, want %q", code, codeUpstreamRequestRejected)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestFailed {
		t.Fatalf("请求状态 = %q, want failed", record.Status)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 0 {
		t.Fatalf("明确拒绝应结算为 0（FR-RT-034）: %v", record.SettledMicro)
	}
	if len(env.attempts(t, record.ID)) != 1 {
		t.Fatalf("400 被重试了")
	}
	if len(env.cooldowns(t)) != 0 {
		t.Fatalf("400 不应冷却（FR-PROTO-037）: %+v", env.cooldowns(t))
	}
}

// Test429CoolsAccountAndExhausts 覆盖 FR-RT-023/R5：429 冷整个账号（默认 60s），
// 候选用尽后返回 candidate_retry_exhausted。
func Test429CoolsAccountAndExhausts(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{ChatStatus: http.StatusTooManyRequests})
	env.addToken(t, testGoodUpstreamKey, 1)

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != domain.ReasonCandidateRetryExhausted {
		t.Fatalf("errorCode = %q, want %q", code, domain.ReasonCandidateRetryExhausted)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestFailed {
		t.Fatalf("请求状态 = %q, want failed", record.Status)
	}
	if got := len(env.attempts(t, record.ID)); got != 2 {
		t.Fatalf("尝试数 = %d, want 2（两个候选各一次）", got)
	}
	scope := "account:" + itoa(env.accountID)
	cooldown, ok := env.cooldowns(t)[scope]
	if !ok {
		t.Fatalf("429 未写账号冷却 %q: %+v", scope, env.cooldowns(t))
	}
	if delta := time.Until(cooldown.UntilAt); delta < 50*time.Second || delta > 70*time.Second {
		t.Fatalf("账号冷却时长 = %v, want ~60s（默认）", delta)
	}
	if cooldown.Reason != CooldownReasonRateLimit {
		t.Fatalf("冷却原因 = %q", cooldown.Reason)
	}
}

// TestStreamNotSSE 覆盖 FR-PROTO-020/FR-PROTO-026：上游 2xx 但不是 SSE →
// 502 upstream_not_sse、结果未知、通道冷却。
func TestStreamNotSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"upstream-model","choices":[]}`))
	}))
	t.Cleanup(srv.Close)
	env := newEnv(t, srv.URL, testGoodUpstreamKey)

	rec := env.post(t, "/v1/chat/completions", validChatStreamBody)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != domain.ReasonUpstreamNotSSE {
		t.Fatalf("errorCode = %q, want %q", code, domain.ReasonUpstreamNotSSE)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestUnknown || record.SettledMicro != nil {
		t.Fatalf("非 SSE 响应应按未知处理: status=%q settled=%v", record.Status, record.SettledMicro)
	}
	if _, ok := env.cooldowns(t)["channel:"+itoa(env.tokens[0].ChannelID)]; !ok {
		t.Fatalf("无效响应未写通道冷却: %+v", env.cooldowns(t))
	}
}

// TestStreamIncompleteWritesErrorEvent 覆盖 FR-PROTO-027：提交后断流 →
// 写唯一的终止错误事件、请求 outcome_unknown、保留预留、不重放。
func TestStreamIncompleteWritesErrorEvent(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{ForceStreamError: true})
	env.addToken(t, testGoodUpstreamKey, 1)

	rec := env.post(t, "/v1/chat/completions", validChatStreamBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("已提交的流式响应状态 = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, domain.ReasonUpstreamStreamIncomplete) {
		t.Fatalf("断流未写终止错误事件: %s", body)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestUnknown {
		t.Fatalf("断流后请求状态 = %q, want outcome_unknown", record.Status)
	}
	if record.SettledMicro != nil {
		t.Fatalf("断流不应结算: %v", *record.SettledMicro)
	}
	if got := len(env.attempts(t, record.ID)); got != 1 {
		t.Fatalf("断流后重放了：尝试数 = %d", got)
	}
}

// TestAllCoolingFallback 覆盖 FR-RT-018：所有候选都在冷却时降级兜底放行，
// 候选原因标 all_cooling_fallback 且决策 degraded=true。
func TestAllCoolingFallback(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	// 让唯一渠道处于通道冷却中（冷却在规划期生效）。
	if err := env.store.SetCooldown(env.ctx, "channel:"+itoa(env.tokens[0].ChannelID),
		env.clock.Now().Add(30*time.Second), CooldownReasonUnavailable); err != nil {
		t.Fatalf("set cooldown: %v", err)
	}
	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（全冷却兜底）; body=%s", rec.Code, rec.Body.String())
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("请求状态 = %q", record.Status)
	}
	if !record.Data.Decision.Degraded {
		t.Fatalf("全冷却兜底未标记 degraded: %+v", record.Data.Decision)
	}
	var sawFallback bool
	for _, cand := range record.Data.Decision.Candidates {
		if cand.Reason == domain.ReasonAllCoolingFallback {
			sawFallback = true
		}
	}
	if !sawFallback {
		t.Fatalf("候选缺少 all_cooling_fallback 原因码: %+v", record.Data.Decision.Candidates)
	}
}

// TestKeyRPMLimit 覆盖 FR-DK-024：Key 级 RPM 超限 → 429 且不建请求记录。
func TestKeyRPMLimit(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	policy, err := env.store.GetKey(env.ctx, env.keyID)
	if err != nil {
		t.Fatalf("get key: %v", err)
	}
	policy.MaxRPM = 1
	if _, err := env.store.UpdateKeyPolicy(env.ctx, env.keyID, policy); err != nil {
		t.Fatalf("update key policy: %v", err)
	}

	if rec := env.post(t, "/v1/chat/completions", validChatBody); rec.Code != http.StatusOK {
		t.Fatalf("第一个请求 status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("超出 RPM 的请求 status = %d, want 429; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != domain.ReasonKeyLimitOrBudgetExceeded {
		t.Fatalf("errorCode = %q, want %q", code, domain.ReasonKeyLimitOrBudgetExceeded)
	}
	if got := len(env.requests(t)); got != 1 {
		t.Fatalf("429 不应创建请求记录：记录数 = %d", got)
	}
}

// TestKeyDisabledDuringRequest 覆盖 FR-DK-004/FR-PROTO-001：被吊销的 Key 在
// 鉴权阶段即被拒（403 key_disabled），不建请求记录。
func TestKeyDisabledDuringRequest(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	revoked := true
	if _, err := env.store.SetKeyState(env.ctx, env.keyID, nil, &revoked); err != nil {
		t.Fatalf("revoke key: %v", err)
	}
	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for revoked key; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != requestauth.CodeKeyDisabled {
		t.Fatalf("errorCode = %q, want %q", code, requestauth.CodeKeyDisabled)
	}
	if len(env.requests(t)) != 0 {
		t.Fatalf("鉴权拒绝不应创建请求记录")
	}
}

// TestGeminiNonStream 覆盖 Gemini 原生非流式入口（模型在路径上）。
func TestGeminiNonStream(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{})
	rec := env.post(t, "/v1beta/models/"+testPublicModel+":generateContent",
		`{"contents":[{"parts":[{"text":"hi"}]}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"candidates"`) {
		t.Fatalf("响应不是 Gemini 形状: %s", rec.Body.String())
	}
	if got := upstream.LastRequest().Path; got != "/v1beta/models/"+testUpstreamModel+":generateContent" {
		t.Fatalf("上游路径 = %q", got)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded || record.Data.Protocol != domain.ProtocolGemini {
		t.Fatalf("Gemini 请求未正确落库: status=%q protocol=%q", record.Status, record.Data.Protocol)
	}
}

// TestGeminiStreamUsesAltSSE 覆盖 Gemini 流式路径必须带 alt=sse。
func TestGeminiStreamUsesAltSSE(t *testing.T) {
	var rawQuery string
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, rawQuery = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"pong\"}]}}],\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":5,\"totalTokenCount\":8}}\n\n"))
	}))
	t.Cleanup(srv.Close)
	env := newEnv(t, srv.URL, testGoodUpstreamKey)

	rec := env.post(t, "/v1beta/models/"+testPublicModel+":streamGenerateContent?alt=sse",
		`{"contents":[{"parts":[{"text":"hi"}]}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if path != "/v1beta/models/"+testUpstreamModel+":streamGenerateContent" {
		t.Fatalf("上游路径 = %q", path)
	}
	if rawQuery != "alt=sse" {
		t.Fatalf("上游查询串 = %q, want alt=sse", rawQuery)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("Gemini 流式请求状态 = %q", record.Status)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("Gemini 流式 usage 未结算: %v", record.SettledMicro)
	}
}

// TestModelsVisibility 覆盖 FR-PROTO-004：/v1/models 只返回 Key 可见模型。
func TestModelsVisibility(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	rec := env.get(t, "/v1/models")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Object string `json:"object"`
		Data   []struct {
			ID      string `json:"id"`
			Object  string `json:"object"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	if payload.Object != "list" || len(payload.Data) != 1 {
		t.Fatalf("models payload = %+v", payload)
	}
	if payload.Data[0].ID != testPublicModel || payload.Data[0].Object != "model" || payload.Data[0].OwnedBy != "modelharbor" {
		t.Fatalf("模型项 = %+v", payload.Data[0])
	}
}

// TestGeminiModelsShape 覆盖 /v1beta/models 的 Gemini 形状。
func TestGeminiModelsShape(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	rec := env.get(t, "/v1beta/models")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode gemini models: %v", err)
	}
	if len(payload.Models) != 1 || payload.Models[0].Name != "models/"+testPublicModel {
		t.Fatalf("gemini models payload = %+v", payload)
	}
	if len(payload.Models[0].SupportedGenerationMethods) != 1 ||
		payload.Models[0].SupportedGenerationMethods[0] != "generateContent" {
		t.Fatalf("supportedGenerationMethods = %+v", payload.Models[0].SupportedGenerationMethods)
	}
}

// TestAuthRequired 覆盖 FR-PROTO-001：无凭证/未知 Key → 401 + 协议错误信封。
func TestAuthRequired(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(validChatBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != domain.CodeUnauthorized {
		t.Fatalf("errorCode = %q, want %q", code, domain.CodeUnauthorized)
	}
}

// TestNoEligibleUpstream 覆盖 FR-RT-015：模型没有路由 → no_eligible_upstream，
// 不建请求记录、不访问上游。
func TestNoEligibleUpstream(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{})
	rec := env.post(t, "/v1/chat/completions",
		`{"model":"unknown-model","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != domain.ReasonNoEligibleUpstream {
		t.Fatalf("errorCode = %q, want %q", code, domain.ReasonNoEligibleUpstream)
	}
	if len(env.requests(t)) != 0 {
		t.Fatalf("无候选不应创建请求记录")
	}
	if path := upstream.LastRequest().Path; path != "" {
		t.Fatalf("无候选却访问了上游: %q", path)
	}
}

// TestProtocolUnsupportedEvidence 覆盖 FR-RT-026/FR-POOL-032：上游 404/405 →
// 记 protocol_evidence unsupported（source=runtime，30 天），不冷却、换候选。
func TestProtocolUnsupportedEvidence(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{ChatStatus: http.StatusNotFound})
	env.addToken(t, testGoodUpstreamKey, 1)

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 after exhaustion; body=%s", rec.Code, rec.Body.String())
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestFailed {
		t.Fatalf("请求状态 = %q, want failed", record.Status)
	}
	if got := len(env.attempts(t, record.ID)); got != 2 {
		t.Fatalf("尝试数 = %d, want 2", got)
	}
	if len(env.cooldowns(t)) != 0 {
		t.Fatalf("404 不应冷却（FR-PROTO-037）: %+v", env.cooldowns(t))
	}

	evidence, err := env.store.ListProtocolEvidence(env.ctx, env.tokens[0].ID)
	if err != nil {
		t.Fatalf("list evidence: %v", err)
	}
	var found bool
	for _, item := range evidence {
		if item.Model == testUpstreamModel && item.ClientProtocol == domain.ProtocolChat &&
			item.Status == domain.SupportUnsupported {
			found = true
			if item.Source != "runtime" {
				t.Fatalf("证据 source = %q, want runtime", item.Source)
			}
			delta := item.ValidUntil.Sub(env.clock.Now())
			if delta < 29*24*time.Hour || delta > 31*24*time.Hour {
				t.Fatalf("证据有效期 = %v, want ~30d", delta)
			}
		}
	}
	if !found {
		t.Fatalf("404 未写 unsupported 协议证据: %+v", evidence)
	}
}

// TestMessagesNonStream 覆盖 Anthropic Messages 入口的非流式成功与模型名回写。
func TestMessagesNonStream(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{})
	rec := env.post(t, "/v1/messages", validMessagesBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Type  string `json:"type"`
		Model string `json:"model"`
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode messages response: %v", err)
	}
	if payload.Type != "message" || payload.Model != testPublicModel {
		t.Fatalf("messages 响应形状/模型名不对: %+v", payload)
	}
	if payload.Usage.InputTokens != 3 || payload.Usage.OutputTokens != 5 {
		t.Fatalf("usage 未透传: %+v", payload.Usage)
	}
	if got := upstream.LastRequest().Path; got != "/v1/messages" {
		t.Fatalf("上游路径 = %q", got)
	}
	record := env.onlyRequest(t)
	if record.Status != domain.RequestSucceeded || record.Data.Protocol != domain.ProtocolMessages {
		t.Fatalf("messages 请求未正确落库: %+v", record.Data)
	}
	if record.SettledMicro == nil || *record.SettledMicro != 13 {
		t.Fatalf("settled_micro = %v, want 13", record.SettledMicro)
	}
}

// TestAuthenticateStorageFailure 覆盖 requestauth 契约：存储故障不能伪装成 401。
func TestAuthenticateStorageFailure(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	if err := env.store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 on storage error; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeChatError(t, rec).Error.Code; code != domain.CodeStorageError {
		t.Fatalf("errorCode = %q, want %q", code, domain.CodeStorageError)
	}
}

// TestCountTokensUnsupported 覆盖 FR-PROTO-039：count_tokens → 404 unsupported_endpoint。
func TestCountTokensUnsupported(t *testing.T) {
	env, _ := newMockEnv(t, mockupstream.Options{})
	rec := env.post(t, "/v1/messages/count_tokens", `{"model":"`+testPublicModel+`","messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode messages envelope: %v", err)
	}
	if envelope.Type != "error" || envelope.Error.Type != "api_error" {
		t.Fatalf("messages 错误信封形状 = %+v", envelope)
	}
}
