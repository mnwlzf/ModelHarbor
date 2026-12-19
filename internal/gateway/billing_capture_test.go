package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
)

// 账单采集所需的尝试事实（MH-SPEC-07 FR-BILL-001/002/006）：
// 真正发往上游的尝试必须记录 upstreamSent / 起止时间 / 上游关联 ID。
func TestAttemptCapturesUpstreamBillingFacts(t *testing.T) {
	var sawClientID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawClientID = r.Header.Get("X-Client-Request-ID")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Client-Request-ID", "client-request-abc-123")
		w.Header().Set("X-Request-ID", "upstream-request-xyz-9")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","model":"upstream-model",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":3,"completion_tokens":5}}`)
	}))
	t.Cleanup(srv.Close)
	// 下游未带 X-Client-Request-ID；网关只捕获上游响应头里的关联 ID。
	env := newEnv(t, srv.URL, testGoodUpstreamKey)
	until := env.clock.Now().Add(time.Hour)
	group, effective := 1.5, 0.8
	if err := env.store.PutTokenSettings(env.ctx, env.tokens[0].ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingValidUntil: &until, GroupRate: &group, EffectiveRate: &effective,
	}); err != nil {
		t.Fatal(err)
	}

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if sawClientID != "" {
		t.Fatalf("downstream correlation header must not be forwarded upstream, got %q", sawClientID)
	}
	record := env.onlyRequest(t)
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("attempts = %d, want 1", len(attempts))
	}
	data := attempts[0].Data
	if data.GroupRate == nil || *data.GroupRate != group {
		t.Fatalf("groupRate = %v, want %v rather than effective rate", data.GroupRate, group)
	}
	if !data.UpstreamSent {
		t.Fatal("successful upstream attempt must be marked upstreamSent=true (FR-BILL-001)")
	}
	if data.UpstreamClientRequestID != "client-request-abc-123" {
		t.Fatalf("upstreamClientRequestId = %q", data.UpstreamClientRequestID)
	}
	if data.UpstreamRequestID != "upstream-request-xyz-9" {
		t.Fatalf("upstreamRequestId = %q", data.UpstreamRequestID)
	}
	if data.StartedAt == nil || data.StartedAt.IsZero() {
		t.Fatal("startedAt missing")
	}
	if data.FinishedAt == nil || data.FinishedAt.IsZero() {
		t.Fatal("finishedAt missing")
	}
	if data.FinishedAt.Before(*data.StartedAt) {
		t.Fatalf("finishedAt %s before startedAt %s", data.FinishedAt, data.StartedAt)
	}
	if d := data.FinishedAt.Sub(*data.StartedAt); d > time.Minute {
		t.Fatalf("attempt duration implausible: %s", d)
	}
	if data.HTTPStatus != http.StatusOK {
		t.Fatalf("httpStatus = %d, want 200", data.HTTPStatus)
	}
	// 关联 ID 不落进请求级公开错误/用量之外的地方由既有测试覆盖；这里只确认尝试数据。
	if record.Status != domain.RequestSucceeded {
		t.Fatalf("request status = %q", record.Status)
	}
}

// 上游明确拒绝（4xx）也要捕获关联 ID 与状态码（供播种判定 not_applicable）。
func TestAttemptCapturesUpstreamFactsOnRejection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Client-Request-ID", "rejected-client-id")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"bad request"}}`)
	}))
	t.Cleanup(srv.Close)
	env := newEnv(t, srv.URL, testGoodUpstreamKey)

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	record := env.onlyRequest(t)
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("attempts = %d, want 1", len(attempts))
	}
	data := attempts[0].Data
	if !data.UpstreamSent || data.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("upstreamSent=%v httpStatus=%d, want true/400", data.UpstreamSent, data.HTTPStatus)
	}
	if data.UpstreamClientRequestID != "rejected-client-id" {
		t.Fatalf("upstreamClientRequestId = %q", data.UpstreamClientRequestID)
	}
	if data.StartedAt == nil || data.FinishedAt == nil {
		t.Fatal("rejected attempt must still record startedAt/finishedAt")
	}
}

// 未发往上游的本地失败（凭证不可用）必须 upstreamSent=false，不进入账单队（FR-BILL-001）。
func TestLocalFailureIsNotMarkedUpstreamSent(t *testing.T) {
	env, upstream := newMockEnv(t, mockupstream.Options{})
	// 把上游 Key 的密文改成无法解密的内容：Planner 仍认它有凭证，但 runAttempt 在 Forward 前失败。
	if err := env.store.UpdateToken(env.ctx, env.tokens[0].ID, "token-1", "not-a-valid-ciphertext"); err != nil {
		t.Fatalf("update token: %v", err)
	}

	rec := env.post(t, "/v1/chat/completions", validChatBody)
	if rec.Code == http.StatusOK {
		t.Fatalf("request must not succeed with undecryptable credential; body=%s", rec.Body.String())
	}
	record := env.onlyRequest(t)
	attempts := env.attempts(t, record.ID)
	if len(attempts) != 1 {
		t.Fatalf("attempts = %d, want 1", len(attempts))
	}
	data := attempts[0].Data
	if data.UpstreamSent {
		t.Fatal("local credential failure must not be marked upstreamSent")
	}
	if data.StartedAt != nil || data.FinishedAt != nil {
		t.Fatalf("local failure must not record upstream times: %v/%v", data.StartedAt, data.FinishedAt)
	}
	if data.UpstreamClientRequestID != "" || data.UpstreamRequestID != "" {
		t.Fatalf("local failure must not carry upstream ids: %q/%q", data.UpstreamClientRequestID, data.UpstreamRequestID)
	}
	if upstream.LastRequest().Path != "" {
		t.Fatalf("no upstream request should be sent, got %q", upstream.LastRequest().Path)
	}
}

// 上游响应头缺失关联 ID：upstreamSent 仍为 true（发了），字段留空；播种会记 unmatchable。
func TestAttemptWithoutCorrelationHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(srv.Close)
	env := newEnv(t, srv.URL, testGoodUpstreamKey)

	if rec := env.post(t, "/v1/chat/completions", validChatBody); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	record := env.onlyRequest(t)
	attempts := env.attempts(t, record.ID)
	data := attempts[0].Data
	if !data.UpstreamSent {
		t.Fatal("upstreamSent should be true after a real upstream call")
	}
	if data.UpstreamClientRequestID != "" || data.UpstreamRequestID != "" {
		t.Fatalf("missing headers must stay empty: %q/%q", data.UpstreamClientRequestID, data.UpstreamRequestID)
	}
}

// 非法/多值关联头一律忽略（避免拼出对不上的关联 ID）。
func TestAttemptRejectsInvalidCorrelationHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("X-Client-Request-ID", "first-id")
		w.Header().Add("X-Client-Request-ID", "second-id")
		w.Header().Set("X-Request-ID", "bad id with space")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(srv.Close)
	env := newEnv(t, srv.URL, testGoodUpstreamKey)

	if rec := env.post(t, "/v1/chat/completions", validChatBody); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	record := env.onlyRequest(t)
	attempts := env.attempts(t, record.ID)
	data := attempts[0].Data
	if data.UpstreamClientRequestID != "" {
		t.Fatalf("multi-value X-Client-Request-ID must be ignored, got %q", data.UpstreamClientRequestID)
	}
	if data.UpstreamRequestID != "" {
		t.Fatalf("invalid X-Request-ID must be ignored, got %q", data.UpstreamRequestID)
	}
	if !data.UpstreamSent {
		t.Fatal("attempt reached upstream, upstreamSent must be true")
	}
}
