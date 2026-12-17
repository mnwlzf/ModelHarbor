package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/app"
	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
)

// messageForProtocolUnsupported 是网关对 protocol_conversion_unsupported 的稳定中文文案
// （internal/gateway/errors.go messageFor；messages 信封按协议不携带 code）。
const messageForProtocolUnsupported = "该链路不支持请求协议"

// newConversionEnv 构造一个"只支持 chat 上游"的隔离环境：mock 的 messages/responses
// 端点返回 404，用来验证跨协议转换的完整链路（MH-SPEC-06 FR-PROTO-013~020）。
func newConversionEnv(t *testing.T) *env {
	t.Helper()
	mock := mockupstream.New(mockupstream.Options{
		Models:          []string{"deepseek-v4-pro"},
		RequireKey:      "sk-upstream",
		MessagesStatus:  http.StatusNotFound,
		ResponsesStatus: http.StatusNotFound,
	})
	t.Cleanup(mock.Close)

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Address:                     "127.0.0.1:0",
		DataDir:                     t.TempDir(),
		AdminToken:                  adminToken,
		BusinessZone:                "Asia/Shanghai",
		Location:                    loc,
		LogLevel:                    slog.LevelError,
		SSEMaxLineBytes:             1 << 20,
		SSEMaxEventBytes:            1 << 20,
		SSEMaxEventLines:            4096,
		BillingTickInterval:         10 * time.Millisecond,
		BillingFirstReadDelay:       0,
		BillingPageInterval:         0,
		BillingPageJitter:           0,
		BillingRoundInterval:        100 * time.Millisecond,
		BillingAccountBudgetPerHour: 100,
		BillingOriginBudgetPerHour:  100,
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	application, err := app.Build(cfg, "e2e-conversion", logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	srv := httptest.NewServer(application.Handler)
	t.Cleanup(srv.Close)
	e := &env{app: application, base: srv.URL, mock: mock}
	e.relaxFirstQueueLimits(t)
	return e
}

// TestProtocolConversionAndStrategies 覆盖 M3 Wave B 的端到端事实：
//   - 只支持 chat 的 mock 上游：未开启转换时 messages 请求返回 protocol_conversion_unsupported；
//   - 开启 allowConversion 后，转换探测生成 (messages/responses/gemini → chat) 证据；
//   - /v1/messages 非流式与流式经转换成功，响应为 messages 形状且 model 为公开名；
//   - 签名思考请求不可转换：明确拒绝且不发往上游；
//   - 请求详情记录 converted / clientProtocol / upstreamProtocol；runtime 证据写入；
//   - /probe-flow/timeline 事件带 clientProtocol、overview 带 conversion 计数；
//   - gateway-preview 带 body 时给出 converted 候选。
func TestProtocolConversionAndStrategies(t *testing.T) {
	e := newConversionEnv(t)
	ctx := context.Background()

	// 1) 接入：站点 → 账号 → 上游 Key → 计费设置 → 目录。
	var siteResp struct {
		Site domain.Site `json:"site"`
	}
	mustOK(t, e.admin(t, http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "conv", "platform": "sub2api", "baseUrl": e.mock.URL(), "enabled": true,
	}, &siteResp), nil)
	var accountResp struct {
		Account domain.Account `json:"account"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/sites/%d/accounts", siteResp.Site.ID),
		map[string]any{"name": "main", "credential": "sk-upstream", "enabled": true}, &accountResp), nil)
	var tokenResp struct {
		Token domain.UpstreamToken `json:"token"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/tokens", accountResp.Account.ID),
		map[string]any{"name": "key-1", "credential": "sk-upstream", "enabled": true}, &tokenResp), nil)
	tokenID := tokenResp.Token.ID
	validUntil := time.Now().Add(24 * time.Hour).UTC()
	mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d/gateway", tokenID), map[string]any{
		"billingMode": "balance", "billingValidUntil": validUntil, "concurrency": 0, "rpmLimit": 0, "manualRate": 1.0,
	}, nil), nil)
	var modelsResp struct {
		Models []domain.TokenModel `json:"models"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/tokens/%d/models", tokenID), nil, &modelsResp), nil)
	if len(modelsResp.Models) != 1 {
		t.Fatalf("catalog models = %d, want 1", len(modelsResp.Models))
	}

	// 2) 原生首探（独立队列，FR-POOL-038）：chat 通过；messages/responses 端点不存在
	//    （404 → unsupported 30 天）。每 Key 每轮只探 1 件，所以要跑多轮。
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/tokens/%d/probe-reset", tokenID), nil, nil), nil)
	var route domain.Route
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := e.app.Worker.RunOnce(ctx); err != nil {
			t.Fatalf("worker run: %v", err)
		}
		if err := e.app.First.RunOnce(ctx); err != nil {
			t.Fatalf("first queue run: %v", err)
		}
		var routesResp struct {
			Routes []domain.Route `json:"routes"`
		}
		mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/routes", nil, &routesResp), nil)
		probes, _ := e.app.Store.ListProbesByToken(ctx, tokenID)
		chatPassed, nativeSettled := false, 0
		for _, p := range probes {
			if p.Protocol == domain.ProtocolChat && p.Status == domain.ProbePassed {
				chatPassed = true
			}
			if p.Status == domain.ProbePassed || p.Status == domain.ProbeFailed {
				nativeSettled++
			}
		}
		if len(routesResp.Routes) == 1 && chatPassed && nativeSettled >= 3 {
			route = routesResp.Routes[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("native probes/routes not ready in 30s: routes=%+v probes=%+v", routesResp.Routes, probes)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(route.Channels) != 1 {
		t.Fatalf("channels = %d, want 1", len(route.Channels))
	}
	if got := route.Channels[0].Settings.Protocols; len(got) != 1 || got[0] != domain.ProtocolChat {
		t.Fatalf("native protocols = %v, want [chat]", got)
	}
	channelID := route.Channels[0].ID

	// 3) 固定价格 + 先不开启转换。
	var gwSettings struct {
		Version  int                         `json:"version"`
		Settings domain.RouteGatewaySettings `json:"settings"`
	}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), nil, &gwSettings), nil)
	mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), map[string]any{
		"strategy": "priority", "maxAttempts": 3, "timeoutSeconds": 60, "allowConversion": false,
		"channels": []map[string]any{
			{"channelId": channelID, "inputPriceMicro": 1_000_000, "outputPriceMicro": 2_000_000},
		},
		"version": gwSettings.Version,
	}, nil), nil)

	// 4) 签发分发 Key（预算足够）。
	var keyResp struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	mustOK(t, e.admin(t, http.MethodPost, "/api/v1/admin/downstream-keys", map[string]any{
		"name": "conv-key", "enabled": true, "budgetMicro": int64(100_000_000),
		"scope": map[string]any{"mode": "all"},
	}, &keyResp), nil)
	secret := keyResp.Secret

	// 5) 未开启转换：/v1/messages 明确拒绝，且不发往上游。
	// messages 的错误信封按协议不带 code（FR-PROTO-025），因此用 responses 信封断言稳定错误码。
	before := e.mock.LastRequest()
	resp, raw := e.gateway(t, http.MethodPost, "/v1/messages", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_tokens": 16,
		"messages": []map[string]any{{"role": "user", "content": "hello"}},
	})
	if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(raw, []byte(`"type":"error"`)) ||
		!bytes.Contains(raw, []byte(messageForProtocolUnsupported)) {
		t.Fatalf("messages without conversion = %d %s, want 503 %s", resp.StatusCode, raw, domain.ReasonProtocolUnsupported)
	}
	resp, raw = e.gateway(t, http.MethodPost, "/v1/responses", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_output_tokens": 16,
		"input": []map[string]any{{"role": "user", "content": []map[string]any{{"type": "input_text", "text": "hello"}}}},
	})
	if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(raw, []byte(`"code":"`+domain.ReasonProtocolUnsupported+`"`)) {
		t.Fatalf("responses without conversion = %d %s, want 503 %s", resp.StatusCode, raw, domain.ReasonProtocolUnsupported)
	}
	if after := e.mock.LastRequest(); after.Path != before.Path || !bytes.Equal(after.Body, before.Body) {
		t.Fatalf("conversion-disabled request reached upstream: %s", after.Path)
	}

	// 6) 开启 allowConversion，按需排期转换探测；等待 messages/responses → chat 证据。
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), nil, &gwSettings), nil)
	mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), map[string]any{
		"strategy": "priority", "maxAttempts": 3, "timeoutSeconds": 60, "allowConversion": true,
		"channels": []map[string]any{
			{"channelId": channelID, "inputPriceMicro": 1_000_000, "outputPriceMicro": 2_000_000},
		},
		"version": gwSettings.Version,
	}, nil), nil)
	e.app.Worker.Trigger()
	deadline = time.Now().Add(30 * time.Second)
	for {
		if err := e.app.Worker.RunOnce(ctx); err != nil {
			t.Fatalf("worker run (conversion): %v", err)
		}
		evidence, _ := e.app.Store.ListProtocolEvidence(ctx, tokenID)
		haveMessages, haveResponses := false, false
		for _, ev := range evidence {
			if ev.Feature != "basic" || !ev.Supported(time.Now()) {
				continue
			}
			if ev.ClientProtocol == domain.ProtocolMessages && ev.UpstreamProtocol == domain.ProtocolChat {
				haveMessages = true
			}
			if ev.ClientProtocol == domain.ProtocolResponses && ev.UpstreamProtocol == domain.ProtocolChat {
				haveResponses = true
			}
		}
		if haveMessages && haveResponses {
			break
		}
		if time.Now().After(deadline) {
			all, _ := e.app.Store.ListProtocolEvidence(ctx, tokenID)
			t.Fatalf("conversion evidence not ready in 30s: %+v", all)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 7) /v1/messages 非流式：chat 上游 + 响应转回 messages。
	resp, raw = e.gateway(t, http.MethodPost, "/v1/messages", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_tokens": 32,
		"messages": []map[string]any{{"role": "user", "content": "hello from messages"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("messages converted non-stream = %d %s", resp.StatusCode, raw)
	}
	var msgResp struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Model   string `json:"model"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &msgResp); err != nil {
		t.Fatalf("messages response decode: %v (%s)", err, raw)
	}
	if msgResp.Type != "message" || msgResp.Role != "assistant" || msgResp.Model != "deepseek-v4-pro" {
		t.Fatalf("messages response shape = %+v (%s)", msgResp, raw)
	}
	text := ""
	for _, block := range msgResp.Content {
		if block.Type == "text" {
			text += block.Text
		}
	}
	if text == "" {
		t.Fatalf("messages response has no text content: %s", raw)
	}

	// 8) /v1/messages 流式：chat SSE 事件 → messages SSE 事件。
	streamResp, streamBody := e.gateway(t, http.MethodPost, "/v1/messages", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_tokens": 32, "stream": true,
		"messages": []map[string]any{{"role": "user", "content": "stream from messages"}},
	})
	if streamResp.StatusCode != http.StatusOK {
		t.Fatalf("messages converted stream = %d %s", streamResp.StatusCode, streamBody)
	}
	if ct := streamResp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("stream content-type = %q", ct)
	}
	if !bytes.Contains(streamBody, []byte("event: message_stop")) || !bytes.Contains(streamBody, []byte("text_delta")) {
		t.Fatalf("converted stream missing messages events: %s", streamBody)
	}
	if !bytes.Contains(streamBody, []byte("deepseek-v4-pro")) {
		t.Fatalf("converted stream missing public model: %s", streamBody)
	}

	// 9) /v1/responses 非流式：同样经转换。
	resp, raw = e.gateway(t, http.MethodPost, "/v1/responses", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_output_tokens": 32,
		"input": []map[string]any{{"role": "user", "content": []map[string]any{{"type": "input_text", "text": "hello from responses"}}}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("responses converted non-stream = %d %s", resp.StatusCode, raw)
	}
	if !bytes.Contains(raw, []byte("deepseek-v4-pro")) || !bytes.Contains(raw, []byte("pong")) {
		t.Fatalf("responses converted body unexpected: %s", raw)
	}

	// 10) 签名思考不可转换：明确拒绝，且不发往上游（不重放、不静默丢字段）。
	before = e.mock.LastRequest()
	resp, raw = e.gateway(t, http.MethodPost, "/v1/messages", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_tokens": 32,
		"messages": []map[string]any{
			{"role": "user", "content": []map[string]any{{"type": "text", "text": "hi"}}},
			{"role": "assistant", "content": []map[string]any{
				{"type": "thinking", "thinking": "hidden", "signature": "sig-abc"},
				{"type": "text", "text": "ok"},
			}},
			{"role": "user", "content": []map[string]any{{"type": "text", "text": "continue"}}},
		},
	})
	if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(raw, []byte(`"type":"error"`)) ||
		!bytes.Contains(raw, []byte(messageForProtocolUnsupported)) {
		t.Fatalf("signed thinking = %d %s, want 503 %s", resp.StatusCode, raw, domain.ReasonProtocolUnsupported)
	}
	if after := e.mock.LastRequest(); after.Path != before.Path || !bytes.Equal(after.Body, before.Body) {
		t.Fatalf("signed thinking request reached upstream: %s", after.Path)
	}

	// 11) 请求详情：转换尝试带 clientProtocol/upstreamProtocol/converted。
	var requestsResp struct {
		Items []domain.RequestRecord `json:"items"`
		Total int                    `json:"total"`
	}
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/requests?page=1&pageSize=50", nil, &requestsResp), nil)
	var converted *domain.RequestRecord
	for i := range requestsResp.Items {
		rec := &requestsResp.Items[i]
		if rec.Data.Model == "deepseek-v4-pro" && rec.Data.Protocol == domain.ProtocolMessages &&
			!rec.Data.Stream && rec.Status == domain.RequestSucceeded {
			converted = rec
			break
		}
	}
	if converted == nil {
		t.Fatalf("converted messages request not found in log: %+v", requestsResp.Items)
	}
	detail := domain.RequestRecord{}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/requests/%d", converted.ID), nil, &detail), nil)
	if len(detail.Attempts) == 0 {
		t.Fatal("converted request detail attempts missing")
	}
	att := detail.Attempts[0].Data
	if !att.Converted || att.ClientProtocol != domain.ProtocolMessages || att.UpstreamProtocol != domain.ProtocolChat {
		t.Fatalf("converted attempt data = %+v", att)
	}
	if detail.SettledMicro == nil || *detail.SettledMicro <= 0 {
		t.Fatalf("converted request settledMicro = %v, want positive (upstream usage + known price)", detail.SettledMicro)
	}

	// 12) runtime 证据：转换成功写入 (messages, chat, basic)=supported。
	evidence, _ := e.app.Store.ListProtocolEvidence(ctx, tokenID)
	runtimeEvidence := false
	for _, ev := range evidence {
		if ev.ClientProtocol == domain.ProtocolMessages && ev.UpstreamProtocol == domain.ProtocolChat &&
			ev.Feature == "basic" && ev.Supported(time.Now()) && ev.Source == domain.EvidenceSourceRuntime {
			runtimeEvidence = true
		}
	}
	if !runtimeEvidence {
		t.Fatalf("runtime conversion evidence missing: %+v", evidence)
	}

	// 13) 探测流水线：overview.conversion 计数、timeline 事件带 clientProtocol。
	var overview struct {
		Conversion struct {
			Total  int `json:"total"`
			Passed int `json:"passed"`
		} `json:"conversion"`
	}
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/probe-flow/overview", nil, &overview), nil)
	if overview.Conversion.Total < 3 || overview.Conversion.Passed < 2 {
		t.Fatalf("overview conversion counts = %+v, want total>=3 passed>=2", overview.Conversion)
	}
	var timeline struct {
		Items []struct {
			Type           string `json:"type"`
			Protocol       string `json:"protocol"`
			ClientProtocol string `json:"clientProtocol"`
		} `json:"items"`
	}
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=100", nil, &timeline), nil)
	foundConversionEvent := false
	for _, item := range timeline.Items {
		if item.Type == "event" && item.Protocol == domain.ProtocolChat && item.ClientProtocol == domain.ProtocolMessages {
			foundConversionEvent = true
			break
		}
	}
	if !foundConversionEvent {
		t.Fatalf("timeline missing conversion event with clientProtocol: %+v", timeline.Items)
	}

	// 14) 预演带 body：转换候选可见且为 eligible（与真实请求同一套算法）。
	var preview struct {
		Candidates []domain.Candidate `json:"candidates"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/routes/%d/gateway-preview", route.ID), map[string]any{
		"keyId": keyResp.Key.ID, "protocol": "messages", "input": 10, "output": 10,
		"body": map[string]any{
			"model": "deepseek-v4-pro", "max_tokens": 16,
			"messages": []map[string]any{{"role": "user", "content": "preview"}},
		},
	}, &preview), nil)
	foundPreview := false
	for _, cand := range preview.Candidates {
		if cand.Reason == domain.ReasonEligible && cand.Converted && cand.UpstreamProtocol == domain.ProtocolChat &&
			cand.ClientProtocol == domain.ProtocolMessages {
			foundPreview = true
			break
		}
	}
	if !foundPreview {
		t.Fatalf("gateway-preview missing eligible converted candidate: %+v", preview.Candidates)
	}
}
