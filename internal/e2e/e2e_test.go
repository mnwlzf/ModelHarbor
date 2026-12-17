// Package e2e 跑通 M0 主链路：接入 → 目录 → 探测 → 自动路由 → 分发 Key → 转发 → 日志。
// 它使用 internal/app 的真实装配路径与 mock 上游，不启动外部进程。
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
	"modelharbor/internal/modelpool"
	"modelharbor/internal/secure"
)

const adminToken = "e2e-admin-token-0123456789abcdef"

type env struct {
	app  *app.App
	base string
	mock *mockupstream.Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	mock := mockupstream.New(mockupstream.Options{
		Models:     []string{"deepseek-v4-pro", "qwen-max"},
		RequireKey: "sk-upstream",
	})
	t.Cleanup(mock.Close)

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Address:      "127.0.0.1:0",
		DataDir:      t.TempDir(),
		AdminToken:   adminToken,
		BusinessZone: "Asia/Shanghai",
		Location:     loc,
		LogLevel:     slog.LevelError,
		// 与默认值一致；测试显式写出，避免零值把 SSE 上限变成 0。
		SSEMaxLineBytes:  1 << 20,
		SSEMaxEventBytes: 1 << 20,
		SSEMaxEventLines: 4096,
		// M2 账单对账：e2e 用 0 延迟与短轮间隔，便于在测试内手动驱动 RunOnce（FR-BILL-003）。
		BillingTickInterval:         10 * time.Millisecond,
		BillingFirstReadDelay:       0,
		BillingPageInterval:         0,
		BillingPageJitter:           0,
		BillingRoundInterval:        100 * time.Millisecond,
		BillingAccountBudgetPerHour: 100,
		BillingOriginBudgetPerHour:  100,
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	application, err := app.Build(cfg, "e2e", logger)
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

// relaxFirstQueueLimits 放宽首探队列的站点同源上限（FR-POOL-038 / DEC-014）。
// e2e 在测试内手动驱动 First.RunOnce，而首探每 Key 每轮只探 1 件；默认 4 次/分会让
// "2 模型 × 3 协议" 的 pending 在 30 秒内探不完。这里只调测试环境的调度参数，
// 不改任何判定、预算表或断言。
func (e *env) relaxFirstQueueLimits(t *testing.T) {
	t.Helper()
	var out domain.ProbeSettings
	mustOK(t, e.admin(t, http.MethodPut, "/api/v1/admin/settings/probe", map[string]any{
		"firstSiteRatePerMinute": 60,
		"firstSiteRatePerHour":   600,
	}, &out), nil)
	if out.FirstSiteRatePerMinute != 60 || out.FirstSiteRatePerHour != 600 {
		t.Fatalf("probe settings not applied: %+v", out)
	}
}

func (e *env) admin(t *testing.T, method, path string, body any, out any) int {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+adminToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: decode %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode
}

func (e *env) gateway(t *testing.T, method, path, secret string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func mustOK(t *testing.T, status int, body []byte) {
	t.Helper()
	if status/100 != 2 {
		t.Fatalf("status = %d body = %s", status, body)
	}
}

func TestMainChain(t *testing.T) {
	e := newEnv(t)

	// 1) 站点 → 账号 → 上游 Key（三层接入，FR-UP-001/009/026）。
	var siteResp struct {
		Site domain.Site `json:"site"`
	}
	mustOK(t, e.admin(t, http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "e2e", "platform": "sub2api", "baseUrl": e.mock.URL(), "enabled": true,
	}, &siteResp), nil)
	if siteResp.Site.ID == 0 {
		t.Fatal("site id missing")
	}

	var accountResp struct {
		Account domain.Account `json:"account"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/sites/%d/accounts", siteResp.Site.ID),
		map[string]any{"name": "main", "credential": "sk-upstream", "enabled": true}, &accountResp), nil)
	if accountResp.Account.ID == 0 {
		t.Fatal("account id missing")
	}

	var tokenResp struct {
		Token domain.UpstreamToken `json:"token"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/tokens", accountResp.Account.ID),
		map[string]any{"name": "key-1", "credential": "sk-upstream", "enabled": true}, &tokenResp), nil)
	tokenID := tokenResp.Token.ID
	if tokenID == 0 {
		t.Fatal("token id missing")
	}

	// 2) 计费设置（M0 需要显式确认 balance 模式，FR-POOL-002）。
	validUntil := time.Now().Add(24 * time.Hour).UTC()
	mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/tokens/%d/gateway", tokenID), map[string]any{
		"billingMode": "balance", "billingValidUntil": validUntil, "concurrency": 0, "rpmLimit": 0, "manualRate": 1.0,
	}, nil), nil)

	// 3) 目录刷新：目录只表示"允许探测"（FR-POOL-001）。
	var modelsResp struct {
		Models []domain.TokenModel `json:"models"`
	}
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/tokens/%d/models", tokenID), nil, &modelsResp), nil)
	if len(modelsResp.Models) != 2 {
		t.Fatalf("catalog models = %d, want 2 (%+v)", len(modelsResp.Models), modelsResp.Models)
	}

	// 4) 人工触发探测：主动探测只建 pending 并入首探队列（FR-POOL-038），
	//    首探队列每 Key 每轮探 1 件，直到自动生成路由与渠道（FR-POOL-003）。
	mustOK(t, e.admin(t, http.MethodPost, fmt.Sprintf("/api/v1/admin/tokens/%d/probe-reset", tokenID), nil, nil), nil)
	ctx := context.Background()
	var routes []domain.Route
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
		routes = routesResp.Routes
		// 每个模型都要有 channel，且 chat 证据已通过（主链路用 chat 验收）。
		probes, _ := e.app.Store.ListProbesByToken(ctx, tokenID)
		chatPassed := map[string]bool{}
		for _, p := range probes {
			if p.Protocol == domain.ProtocolChat && p.Status == domain.ProbePassed {
				chatPassed[p.Model] = true
			}
		}
		ready := len(routes) == 2
		for _, r := range routes {
			if len(r.Channels) == 0 || !chatPassed[r.Name] {
				ready = false
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("routes not ready in 30s: %+v", routes)
		}
		time.Sleep(100 * time.Millisecond)
	}

	evidenceRows, _ := e.app.Store.ListProtocolEvidence(ctx, tokenID)
	probeRows, _ := e.app.Store.ListProbesByToken(ctx, tokenID)
	// 4b) 首探归独立队列（FR-POOL-038）：chat 证据来自 tier=first 的事件，
	//     给出结论的证据行交回主动探测（owner=active）；主动探测不再有 discovery 档。
	events, _ := e.app.Store.ListProbeEvents(ctx, tokenID, 100)
	firstPassed := map[string]bool{}
	for _, ev := range events {
		if ev.Tier == "discovery" {
			t.Fatalf("active probe must not run discovery tier anymore: %+v", ev)
		}
		if ev.Tier == modelpool.TierFirst && ev.Protocol == domain.ProtocolChat && ev.Status == domain.ProbePassed {
			firstPassed[ev.Model] = true
		}
	}
	for _, r := range routes {
		if !firstPassed[r.Name] {
			t.Fatalf("chat evidence for %q did not come from the first queue: %+v", r.Name, events)
		}
	}
	for _, p := range probeRows {
		if p.Status == domain.ProbePassed && p.Owner != domain.ProbeOwnerActive {
			t.Fatalf("passed probe must graduate to owner=active: %+v", p)
		}
	}
	for _, r := range routes {
		t.Logf("route=%s channels=%+v", r.Name, r.Channels)
	}
	t.Logf("evidence=%+v", evidenceRows)
	t.Logf("probes=%+v", probeRows)

	// 5) 为渠道配置最终单价（本地记账微单位/百万 token），否则有预算的请求会被排除。
	for _, route := range routes {
		var gatewaySettings domain.RouteGatewaySettings
		mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), nil, &gatewaySettings), nil)
		channels := make([]map[string]any, 0, len(route.Channels))
		for _, ch := range route.Channels {
			channels = append(channels, map[string]any{
				"channelId": ch.ID, "inputPriceMicro": 1_000_000, "outputPriceMicro": 2_000_000,
			})
		}
		mustOK(t, e.admin(t, http.MethodPut, fmt.Sprintf("/api/v1/admin/routes/%d/gateway", route.ID), map[string]any{
			"strategy": "priority", "maxAttempts": 3, "timeoutSeconds": 60,
			"allowConversion": false, "channels": channels, "version": gatewaySettings.Version,
		}, nil), nil)
	}

	// 6) 签发分发 Key：完整密钥只返回一次（FR-DK-001）。
	var keyResp struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	budget := int64(100_000_000)
	mustOK(t, e.admin(t, http.MethodPost, "/api/v1/admin/downstream-keys", map[string]any{
		"name": "e2e-key", "enabled": true, "budgetMicro": budget,
		"scope": map[string]any{"mode": "all"},
	}, &keyResp), nil)
	secret := keyResp.Secret
	if !strings.HasPrefix(secret, "sk-") || len(secret) < 20 {
		t.Fatalf("secret shape invalid: %q", secret)
	}
	if keyResp.Key.ID == 0 || keyResp.Key.Version == 0 {
		t.Fatalf("key response missing lifecycle fields: %+v", keyResp.Key)
	}

	// 只存哈希 + 密文：密文可解密回明文，但数据库列不等于明文（NFR-SEC-004）。
	if got, err := e.app.Store.GetKeyByHash(ctx, secure.Hash(secret)); err != nil || got.ID != keyResp.Key.ID {
		t.Fatalf("key hash lookup failed: %+v %v", got, err)
	}
	cipher, err := e.app.Store.GetKeySecret(ctx, keyResp.Key.ID)
	if err != nil || cipher == secret {
		t.Fatalf("key secret storage invalid: %q %v", cipher, err)
	}
	if plain, err := e.app.Vault.Decrypt(cipher); err != nil || plain != secret {
		t.Fatalf("key secret decrypt failed: %v", err)
	}

	// 7) /v1/models 命中目录快照，只返回有静态资格的模型（FR-PROTO-004）。
	resp, raw := e.gateway(t, http.MethodGet, "/v1/models", secret, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models = %d %s", resp.StatusCode, raw)
	}
	if !bytes.Contains(raw, []byte("deepseek-v4-pro")) || !bytes.Contains(raw, []byte("qwen-max")) {
		t.Fatalf("visible models missing: %s", raw)
	}

	// 8) 非流式 chat：候选规划 → 预占 → 上游 → 结算 → 落库。
	resp, raw = e.gateway(t, http.MethodPost, "/v1/chat/completions", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_tokens": 16,
		"messages": []map[string]any{{"role": "user", "content": "Reply with 42"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat non-stream = %d %s", resp.StatusCode, raw)
	}
	var chat struct {
		Model string `json:"model"`
		Usage *struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &chat); err != nil {
		t.Fatal(err)
	}
	if chat.Model != "deepseek-v4-pro" {
		t.Fatalf("response model = %q, want public model name", chat.Model)
	}
	if chat.Usage == nil || chat.Usage.PromptTokens == 0 {
		t.Fatalf("usage missing: %s", raw)
	}
	if resp.Header.Get("x-request-id") == "" {
		t.Fatal("x-request-id missing")
	}

	// 9) 流式 chat：SSE 中继。
	streamResp, streamBody := e.gateway(t, http.MethodPost, "/v1/chat/completions", secret, map[string]any{
		"model": "deepseek-v4-pro", "stream": true, "max_tokens": 16,
		"messages": []map[string]any{{"role": "user", "content": "Stream please"}},
	})
	if streamResp.StatusCode != http.StatusOK {
		t.Fatalf("chat stream = %d %s", streamResp.StatusCode, streamBody)
	}
	if ct := streamResp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("stream content-type = %q", ct)
	}
	if !bytes.Contains(streamBody, []byte("data:")) || !bytes.Contains(streamBody, []byte("[DONE]")) {
		t.Fatalf("stream body not SSE: %s", streamBody)
	}

	// 10) 其它同协议原生入口（M0 不做跨协议转换）。
	resp, raw = e.gateway(t, http.MethodPost, "/v1/messages", secret, map[string]any{
		"model": "deepseek-v4-pro", "max_tokens": 16,
		"messages": []map[string]any{{"role": "user", "content": "hello"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("messages = %d %s", resp.StatusCode, raw)
	}
	if !bytes.Contains(raw, []byte("deepseek-v4-pro")) {
		t.Fatalf("messages response missing public model: %s", raw)
	}

	// count_tokens 未实现：404 + messages 唯一错误信封（FR-PROTO-025/039）。
	resp, raw = e.gateway(t, http.MethodPost, "/v1/messages/count_tokens", secret, map[string]any{})
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(raw, []byte(`"type":"error"`)) {
		t.Fatalf("count_tokens = %d %s", resp.StatusCode, raw)
	}

	// 11) 请求日志：状态、usage、候选原因码、尝试链、费用（FR-RT-032）。
	var requestsResp struct {
		Items []domain.RequestRecord `json:"items"`
		Total int                    `json:"total"`
	}
	mustOK(t, e.admin(t, http.MethodGet, "/api/v1/admin/requests?page=1&pageSize=20", nil, &requestsResp), nil)
	if requestsResp.Total < 3 {
		t.Fatalf("request log total = %d, want >= 3", requestsResp.Total)
	}
	var chatRequest *domain.RequestRecord
	for i := range requestsResp.Items {
		rec := &requestsResp.Items[i]
		if rec.Data.Model == "deepseek-v4-pro" && rec.Data.Protocol == domain.ProtocolChat &&
			!rec.Data.Stream && rec.Status == domain.RequestSucceeded {
			chatRequest = rec
			break
		}
	}
	if chatRequest == nil {
		t.Fatalf("succeeded non-stream request not found in log: %+v", requestsResp.Items)
	}
	if chatRequest.SettledMicro == nil || *chatRequest.SettledMicro <= 0 {
		t.Fatalf("settledMicro = %v, want positive (known price + upstream usage)", chatRequest.SettledMicro)
	}
	if chatRequest.Data.Usage == nil || chatRequest.Data.Usage.PromptTokens == nil {
		t.Fatalf("request data usage missing: %+v", chatRequest.Data)
	}
	if len(chatRequest.Data.Decision.Candidates) == 0 {
		t.Fatalf("decision candidates missing: %+v", chatRequest.Data.Decision)
	}
	eligible := false
	for _, c := range chatRequest.Data.Decision.Candidates {
		if c.Reason == domain.ReasonEligible {
			eligible = true
			break
		}
	}
	if !eligible {
		t.Fatalf("no eligible candidate recorded: %+v", chatRequest.Data.Decision.Candidates)
	}

	detail := domain.RequestRecord{}
	mustOK(t, e.admin(t, http.MethodGet, fmt.Sprintf("/api/v1/admin/requests/%d", chatRequest.ID), nil, &detail), nil)
	if len(detail.Attempts) == 0 {
		t.Fatal("request detail attempts missing")
	}
	if detail.Attempts[0].Data.UpstreamProtocol != domain.ProtocolChat {
		t.Fatalf("attempt upstream protocol = %q", detail.Attempts[0].Data.UpstreamProtocol)
	}

	// 预算口径：已结算 + 未结算预留必须大于 0，且不超过预算。
	committed, err := e.app.Store.SumKeyCommittedMicro(ctx, keyResp.Key.ID)
	if err != nil || committed <= 0 || committed > budget {
		t.Fatalf("committed micro = %d (budget %d), err=%v", committed, budget, err)
	}

	// 12) 流量证据：成功真实请求写入 (Key, 模型) 粒度的最近成功时间，
	//     主动探测按该时间做流量延迟（FR-POOL-039）。
	last, err := e.app.Store.LastTokenSuccess(ctx, tokenID)
	if err != nil || last == nil {
		t.Fatalf("traffic evidence missing: %v %v", last, err)
	}
	modelLast, err := e.app.Store.LastModelSuccess(ctx, tokenID, "deepseek-v4-pro")
	if err != nil || modelLast == nil {
		t.Fatalf("per-model traffic evidence missing: %v %v", modelLast, err)
	}
	if other, err := e.app.Store.LastModelSuccess(ctx, tokenID, "qwen-max"); err != nil || other != nil {
		t.Fatalf("untouched model must have no traffic evidence: %v %v", other, err)
	}
}
