// Package mockupstream 提供上游测试替身：OpenAI Chat / Anthropic Messages /
// OpenAI Responses / Gemini 四种协议入口、目录端点与 Sub2API 的 usage 账本端点，
// 状态码可按用例覆盖。
//
// 它只用于测试与本地开发（正常包，不参与生产路由）。需求背景见 MH-SPEC-02
// FR-UP-028 与 MH-SPEC-06 §2；错误与状态注入用于验证故障转移（MH-SPEC-05）。
// 2xx 响应带 X-Client-Request-ID 并记入内存账本，供 MH-SPEC-07 的账单对账联调。
package mockupstream

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/domain"
)

const (
	// maxRecordedBody 限制断言用请求体大小，避免测试替身无限占内存。
	maxRecordedBody = 1 << 20
	// maxModelResponseRunes 与真实目录上限一致（FR-UP-028）。
	defaultModelA = "mock-chat"
	defaultModelB = "mock-reasoner"

	// GET /api/v1/usage 的默认分页参数与业务时区（与 MH-SPEC-07 FR-BILL-002 对齐）。
	defaultUsagePage     = 1
	defaultUsagePageSize = 20
	maxUsagePageSize     = 100
	defaultUsageTimezone = "Asia/Shanghai"

	// 记账默认单价：美元/百万 token；rate_multiplier 默认 "1"。
	// 金额一律用 big.Rat 精确计算，不经过 float（AGENTS.md §3）。
	defaultInputPerMillion         = "1.00"
	defaultOutputPerMillion        = "2.00"
	defaultCacheReadPerMillion     = "0.10"
	defaultCacheCreationPerMillion = "1.25"
	defaultRateMultiplier          = "1"
)

// Options 控制替身行为。状态码字段为 0 表示正常 200；>=300 时按该状态返回错误体。
type Options struct {
	Models           []string
	RequireKey       string
	ChatStatus       int
	MessagesStatus   int
	ResponsesStatus  int
	GeminiStatus     int
	ForceStreamError bool
	Usage            *domain.Usage
	// Pricing 是 usage 记账用的固定单价与倍率；零值字段取默认值
	// （input $1.00/M、output $2.00/M、cache_read $0.10/M、cache_creation $1.25/M、倍率 "1"）。
	Pricing Pricing
	// Management 非空时启用 Sub2API 管理面端点（M4；见 management.go）。
	Management *ManagementConfig
}

// Pricing 是 mock 上游记账的固定计费参数（MH-SPEC-07 FR-BILL-002/013）。
// 金额单位是美元/百万 token；零值字段使用默认值。
type Pricing struct {
	InputPerMillion         string
	OutputPerMillion        string
	CacheReadPerMillion     string
	CacheCreationPerMillion string
	RateMultiplier          string
}

// RecordedRequest 是最近一次收到的请求（供测试断言）。
type RecordedRequest struct {
	Method        string
	Path          string
	Authorization string
	Body          []byte
}

// Server 是运行中的测试上游；New 即启动监听，Close 释放。
type Server struct {
	opts      Options
	httpSrv   *httptest.Server
	mux       *http.ServeMux
	routeOnce sync.Once

	mu   sync.Mutex
	last RecordedRequest
	// usageRows 是成功调用（2xx）的内存记账行，按调用顺序追加；seq 同时生成
	// X-Client-Request-ID（mock-<n>）与 usage.id。
	usageRows []usageRecord
	seq       int64
	// M4 管理面：令牌轮换/Key 创建的确定性序号（受 s.mu 保护）。
	managementRefreshSeq int64
	managementKeySeq     int64
}

// usageRecord 是一次成功调用的内存账本行；金额是十进制字符串，未知为 nil。
type usageRecord struct {
	ID                  int64
	RequestID           string
	Model               string
	CreatedAt           time.Time
	InputTokens         int64
	OutputTokens        int64
	TotalTokens         int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	Quota               *int64
	DurationMS          *int64
	InputCost           string
	OutputCost          string
	CacheReadCost       string
	CacheCreationCost   string
	TotalCost           string
	ActualCost          string
	RateMultiplier      string
}

// usageItem 是 GET /api/v1/usage 的 items 元素，字段名与 Sub2API 对齐
// （参考实现 internal/platform/usage.go 的读取字段）。
type usageItem struct {
	ID                        int64  `json:"id"`
	RequestID                 string `json:"request_id"`
	Model                     string `json:"model"`
	CreatedAt                 string `json:"created_at"`
	InputTokens               int64  `json:"input_tokens"`
	OutputTokens              int64  `json:"output_tokens"`
	TotalTokens               int64  `json:"total_tokens"`
	CacheReadTokens           int64  `json:"cache_read_tokens"`
	CacheCreationTokens       int64  `json:"cache_creation_tokens"`
	Quota                     *int64 `json:"quota"`
	DurationMS                *int64 `json:"duration_ms"`
	ActualCost                string `json:"actual_cost"`
	TotalCost                 string `json:"total_cost"`
	InputCost                 string `json:"input_cost"`
	OutputCost                string `json:"output_cost"`
	CacheReadCost             string `json:"cache_read_cost"`
	CacheCreationCost         string `json:"cache_creation_cost"`
	RateMultiplier            string `json:"rate_multiplier"`
	LongContextBillingApplied bool   `json:"long_context_billing_applied"`
	ServiceTier               string `json:"service_tier"`
	BillingMode               string `json:"billing_mode"`
}

func (r usageRecord) item() usageItem {
	return usageItem{
		ID:                        r.ID,
		RequestID:                 r.RequestID,
		Model:                     r.Model,
		CreatedAt:                 r.CreatedAt.UTC().Format(time.RFC3339Nano),
		InputTokens:               r.InputTokens,
		OutputTokens:              r.OutputTokens,
		TotalTokens:               r.TotalTokens,
		CacheReadTokens:           r.CacheReadTokens,
		CacheCreationTokens:       r.CacheCreationTokens,
		Quota:                     r.Quota,
		DurationMS:                r.DurationMS,
		ActualCost:                r.ActualCost,
		TotalCost:                 r.TotalCost,
		InputCost:                 r.InputCost,
		OutputCost:                r.OutputCost,
		CacheReadCost:             r.CacheReadCost,
		CacheCreationCost:         r.CacheCreationCost,
		RateMultiplier:            r.RateMultiplier,
		LongContextBillingApplied: false,
		ServiceTier:               "",
		BillingMode:               "",
	}
}

// NewHandler 返回一个不监听端口的 mock 上游处理器，供 cmd/mockupstream 或外部
// HTTP 服务器复用；测试通常用 New（自带监听与 URL）。
func NewHandler(opts Options) http.Handler {
	if len(opts.Models) == 0 {
		opts.Models = []string{defaultModelA, defaultModelB}
	}
	s := &Server{opts: opts}
	s.mux = s.buildMux()
	return s.Handler()
}

// New 启动一个 mock 上游；Models 为空时使用两个默认模型。
func New(opts Options) *Server {
	if len(opts.Models) == 0 {
		opts.Models = []string{defaultModelA, defaultModelB}
	}
	s := &Server{opts: opts}
	s.routeOnce.Do(func() { s.mux = s.buildMux() })
	s.httpSrv = httptest.NewServer(s.Handler())
	return s
}

// URL 返回监听地址（可赋给 domain.Site.BaseURL）。
func (s *Server) URL() string {
	if s.httpSrv == nil {
		return ""
	}
	return s.httpSrv.URL
}

// Close 关闭监听。
func (s *Server) Close() {
	if s.httpSrv != nil {
		s.httpSrv.Close()
	}
}

// Handler 返回带请求记录的处理器；也可挂到别的 httptest.Server 上。
func (s *Server) Handler() http.Handler {
	s.routeOnce.Do(func() { s.mux = s.buildMux() })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(io.LimitReader(r.Body, maxRecordedBody))
			_ = r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		s.mu.Lock()
		s.last = RecordedRequest{
			Method:        r.Method,
			Path:          r.URL.Path,
			Authorization: r.Header.Get("Authorization"),
			Body:          body,
		}
		s.mu.Unlock()
		s.mux.ServeHTTP(w, r)
	})
}

// LastRequest 返回最近一次请求的副本（带锁，测试可并发读）。
func (s *Server) LastRequest() RecordedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.last
	out.Body = append([]byte(nil), s.last.Body...)
	return out
}

func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("GET /v1beta/models", s.handleModels)
	mux.HandleFunc("POST /v1/chat/completions", s.handleChat)
	mux.HandleFunc("POST /v1/messages", s.handleMessages)
	mux.HandleFunc("POST /v1/responses", s.handleResponses)
	mux.HandleFunc("/v1beta/models/", s.handleGemini)
	// Sub2API 账单日志端点，供计费对账联调与 e2e 使用（MH-SPEC-07 FR-BILL-002）。
	mux.HandleFunc("GET /api/v1/usage", s.handleUsage)
	// M4 管理面端点（/api/v1/auth/*、/groups/*、/keys*、/v1/sub2api/billing）。
	s.buildManagementMux(mux)
	return mux
}

// ----------------------------- 鉴权 -----------------------------

func bearerToken(r *http.Request) string {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
		return parts[1]
	}
	return ""
}

// authorized 同时接受 Bearer、x-api-key 与 x-goog-api-key（对应 MH-SPEC-06 FR-PROTO-001）。
func (s *Server) authorized(r *http.Request) bool {
	if s.opts.RequireKey == "" {
		return true
	}
	key := bearerToken(r)
	if key == "" {
		key = strings.TrimSpace(r.Header.Get("x-api-key"))
	}
	if key == "" {
		key = strings.TrimSpace(r.Header.Get("x-goog-api-key"))
	}
	if len(key) != len(s.opts.RequireKey) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(key), []byte(s.opts.RequireKey)) == 1
}

// ----------------------------- 模型目录 -----------------------------

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.writeUnauthorized(w)
		return
	}
	data := make([]map[string]string, 0, len(s.opts.Models))
	for _, name := range s.opts.Models {
		data = append(data, map[string]string{"id": name, "object": "model", "owned_by": "mock"})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// ----------------------------- Chat -----------------------------

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.writeUnauthorized(w)
		return
	}
	if s.opts.ChatStatus >= http.StatusMultipleChoices {
		s.writeFailure(w, s.opts.ChatStatus)
		return
	}
	start := time.Now()
	var req chatRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	model := s.resolveModel(req.Model)
	inputTokens, outputTokens, totalTokens := s.resolvedUsage()
	callID, clientID := s.beginCall(w)
	s.recordUsage(callID, clientID, model, inputTokens, outputTokens, totalTokens, time.Since(start))

	if req.Stream {
		s.startSSE(w)
		s.writeSSE(w, "", map[string]any{
			"id":      "chatcmpl-mock",
			"object":  "chat.completion.chunk",
			"created": nowUnix(),
			"model":   model,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]string{"role": "assistant", "content": "pong"},
				"finish_reason": nil,
			}},
		})
		if s.opts.ForceStreamError {
			// 模拟断流：不发送 [DONE]，让网关按 outcome_unknown 处理（FR-PROTO-027）。
			return
		}
		s.writeSSE(w, "", map[string]any{
			"id":      "chatcmpl-mock",
			"object":  "chat.completion.chunk",
			"created": nowUnix(),
			"model":   model,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]string{},
				"finish_reason": "stop",
			}},
		})
		fmt.Fprint(w, "data: [DONE]\n\n")
		s.flush(w)
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		"id":      "chatcmpl-mock",
		"object":  "chat.completion",
		"created": nowUnix(),
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]string{"role": "assistant", "content": "pong"},
			"finish_reason": "stop",
		}},
		"usage": map[string]int64{
			"prompt_tokens":     inputTokens,
			"completion_tokens": outputTokens,
			"total_tokens":      totalTokens,
		},
	})
}

// ----------------------------- Messages -----------------------------

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.writeUnauthorized(w)
		return
	}
	if s.opts.MessagesStatus >= http.StatusMultipleChoices {
		s.writeFailure(w, s.opts.MessagesStatus)
		return
	}
	start := time.Now()
	var req messagesRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	model := s.resolveModel(req.Model)
	inputTokens, outputTokens, totalTokens := s.resolvedUsage()
	callID, clientID := s.beginCall(w)
	s.recordUsage(callID, clientID, model, inputTokens, outputTokens, totalTokens, time.Since(start))

	if req.Stream {
		s.startSSE(w)
		s.writeSSE(w, "message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id": "msg_mock", "type": "message", "role": "assistant", "model": model,
				"content": []any{}, "stop_reason": nil,
				"usage": map[string]int64{"input_tokens": inputTokens, "output_tokens": 1},
			},
		})
		s.writeSSE(w, "content_block_start", map[string]any{
			"type": "content_block_start", "index": 0,
			"content_block": map[string]string{"type": "text", "text": ""},
		})
		s.writeSSE(w, "content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]string{"type": "text_delta", "text": "pong"},
		})
		if s.opts.ForceStreamError {
			return
		}
		s.writeSSE(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		s.writeSSE(w, "message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]string{"stop_reason": "end_turn", "stop_sequence": ""},
			"usage": map[string]int64{"output_tokens": outputTokens},
		})
		s.writeSSE(w, "message_stop", map[string]any{"type": "message_stop"})
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		"id":            "msg_mock",
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       []map[string]string{{"type": "text", "text": "pong"}},
		"stop_reason":   "end_turn",
		"stop_sequence": nil,
		"usage":         map[string]int64{"input_tokens": inputTokens, "output_tokens": outputTokens},
	})
}

// ----------------------------- Responses -----------------------------

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.writeUnauthorized(w)
		return
	}
	if s.opts.ResponsesStatus >= http.StatusMultipleChoices {
		s.writeFailure(w, s.opts.ResponsesStatus)
		return
	}
	start := time.Now()
	var req responsesRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	model := s.resolveModel(req.Model)
	inputTokens, outputTokens, totalTokens := s.resolvedUsage()
	callID, clientID := s.beginCall(w)
	s.recordUsage(callID, clientID, model, inputTokens, outputTokens, totalTokens, time.Since(start))

	response := map[string]any{
		"id":         "resp_mock",
		"object":     "response",
		"created_at": nowUnix(),
		"status":     "completed",
		"model":      model,
		"output": []map[string]any{{
			"type":   "message",
			"id":     "msg_mock",
			"role":   "assistant",
			"status": "completed",
			"content": []map[string]any{
				{"type": "output_text", "text": "pong", "annotations": []any{}},
			},
		}},
		"usage": map[string]int64{
			"input_tokens": inputTokens, "output_tokens": outputTokens, "total_tokens": totalTokens,
		},
	}

	if req.Stream {
		s.startSSE(w)
		s.writeSSE(w, "response.created", map[string]any{
			"type": "response.created", "response": map[string]any{"id": "resp_mock", "status": "in_progress"},
		})
		s.writeSSE(w, "response.output_text.delta", map[string]any{
			"type": "response.output_text.delta", "delta": "pong",
		})
		if s.opts.ForceStreamError {
			return
		}
		s.writeSSE(w, "response.completed", map[string]any{
			"type": "response.completed", "response": response,
		})
		return
	}
	s.writeJSON(w, http.StatusOK, response)
}

// ----------------------------- Gemini -----------------------------

// handleGemini 处理 /v1beta/models/{model}:generateContent 与
// /v1beta/models/{model}:streamGenerateContent?alt=sse。
func (s *Server) handleGemini(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.writeUnauthorized(w)
		return
	}
	if s.opts.GeminiStatus >= http.StatusMultipleChoices {
		s.writeFailure(w, s.opts.GeminiStatus)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v1beta/models/")
	model, action, ok := strings.Cut(rest, ":")
	if !ok || model == "" || action == "" {
		http.NotFound(w, r)
		return
	}
	stream := strings.HasPrefix(action, "streamGenerateContent")
	if action != "generateContent" && !stream {
		http.NotFound(w, r)
		return
	}
	start := time.Now()
	inputTokens, outputTokens, totalTokens := s.resolvedUsage()
	callID, clientID := s.beginCall(w)
	s.recordUsage(callID, clientID, model, inputTokens, outputTokens, totalTokens, time.Since(start))

	payload := map[string]any{
		"candidates": []map[string]any{{
			"content": map[string]any{
				"role":  "model",
				"parts": []map[string]string{{"text": "pong"}},
			},
			"finishReason": "STOP",
			"index":        0,
		}},
		"usageMetadata": map[string]int64{
			"promptTokenCount":     inputTokens,
			"candidatesTokenCount": outputTokens,
			"totalTokenCount":      totalTokens,
		},
		"modelVersion": model,
	}

	if stream {
		s.startSSE(w)
		s.writeSSE(w, "", payload)
		return
	}
	s.writeJSON(w, http.StatusOK, payload)
}

// ----------------------------- usage 记账与端点 -----------------------------

// beginCall 为一次 2xx 调用分配进程内唯一的 id，并在写响应体（含 startSSE 的
// WriteHeader）之前设置 X-Client-Request-ID 响应头。账本用 client:<id> 关联本次调用。
func (s *Server) beginCall(w http.ResponseWriter) (id int64, clientID string) {
	s.mu.Lock()
	s.seq++
	id = s.seq
	s.mu.Unlock()
	clientID = fmt.Sprintf("mock-%d", id)
	w.Header().Set("X-Client-Request-ID", clientID)
	return id, clientID
}

// resolvedUsage 返回响应体与 usage 行共用的 token 数（与实际返回给客户端的一致）。
// 未设置 TotalTokens 时按 input+output 计算。
func (s *Server) resolvedUsage() (input, output, total int64) {
	u := s.usage()
	input = int64Or(u.PromptTokens, 3)
	output = int64Or(u.CompletionTokens, 5)
	if u.TotalTokens != nil {
		total = *u.TotalTokens
	} else {
		total = input + output
	}
	return input, output, total
}

// parsePrice 解析单价/倍率；空值或非法值退回默认值，避免 mock 因配置错误崩溃。
func parsePrice(raw, fallback string) *big.Rat {
	if r, ok := new(big.Rat).SetString(strings.TrimSpace(raw)); ok && r.Sign() >= 0 {
		return r
	}
	r, _ := new(big.Rat).SetString(fallback)
	return r
}

// costs 用 big.Rat 计算四段费用、标准费用与实付费用（禁止 float，AGENTS.md §3）。
// 金额输出与 Sub2API 一致的十进制字符串（去尾零，真实零为 "0"）。
func (s *Server) costs(inputTokens, outputTokens int64) (inputCost, outputCost, cacheReadCost, cacheCreationCost, totalCost, actualCost, rateText string) {
	p := s.opts.Pricing
	million := new(big.Rat).SetInt64(1_000_000)
	perToken := func(tokens int64, price *big.Rat) *big.Rat {
		cost := new(big.Rat).Mul(new(big.Rat).SetInt64(tokens), price)
		return cost.Quo(cost, million)
	}
	in := perToken(inputTokens, parsePrice(p.InputPerMillion, defaultInputPerMillion))
	out := perToken(outputTokens, parsePrice(p.OutputPerMillion, defaultOutputPerMillion))
	// mock 不返回缓存 token，因此两段缓存费用恒为 0（真实 0 才写 0）。
	cacheRead := perToken(0, parsePrice(p.CacheReadPerMillion, defaultCacheReadPerMillion))
	cacheCreation := perToken(0, parsePrice(p.CacheCreationPerMillion, defaultCacheCreationPerMillion))
	total := new(big.Rat).Add(new(big.Rat).Add(in, out), new(big.Rat).Add(cacheRead, cacheCreation))
	rate := parsePrice(p.RateMultiplier, defaultRateMultiplier)
	actual := new(big.Rat).Mul(total, rate)
	return domain.CostText(in), domain.CostText(out), domain.CostText(cacheRead), domain.CostText(cacheCreation),
		domain.CostText(total), domain.CostText(actual), domain.CostText(rate)
}

// recordUsage 追加一行内存账本；只用于 2xx 成功调用（FR-BILL-002/006）。
func (s *Server) recordUsage(id int64, clientID, model string, inputTokens, outputTokens, totalTokens int64, dur time.Duration) {
	inputCost, outputCost, cacheReadCost, cacheCreationCost, totalCost, actualCost, rateText := s.costs(inputTokens, outputTokens)
	ms := dur.Milliseconds()
	rec := usageRecord{
		ID:                  id,
		RequestID:           domain.Sub2APIBillingRequestID(clientID),
		Model:               model,
		CreatedAt:           time.Now().UTC(),
		InputTokens:         inputTokens,
		OutputTokens:        outputTokens,
		TotalTokens:         totalTokens,
		CacheReadTokens:     0,
		CacheCreationTokens: 0,
		Quota:               nil,
		DurationMS:          &ms,
		InputCost:           inputCost,
		OutputCost:          outputCost,
		CacheReadCost:       cacheReadCost,
		CacheCreationCost:   cacheCreationCost,
		TotalCost:           totalCost,
		ActualCost:          actualCost,
		RateMultiplier:      rateText,
	}
	s.mu.Lock()
	s.usageRows = append(s.usageRows, rec)
	s.mu.Unlock()
}

// handleUsage 模拟 Sub2API 的 GET /api/v1/usage（MH-SPEC-07 FR-BILL-002/004），
// 供计费对账联调与 e2e 使用。鉴权与其它端点共用 RequireKey（RequireKey 为空则放行）。
func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.writeUnauthorized(w)
		return
	}
	q := r.URL.Query()

	page, err := usageInt(q.Get("page"), defaultUsagePage)
	if err != nil || page < 1 {
		s.writeBadRequest(w, "invalid page")
		return
	}
	pageSize, err := usageInt(q.Get("page_size"), defaultUsagePageSize)
	if err != nil || pageSize < 1 || pageSize > maxUsagePageSize {
		s.writeBadRequest(w, "invalid page_size")
		return
	}
	if raw := strings.TrimSpace(q.Get("sort_by")); raw != "" && raw != "created_at" {
		s.writeBadRequest(w, "invalid sort_by")
		return
	}
	if raw := strings.TrimSpace(q.Get("sort_order")); raw != "" && raw != "desc" {
		s.writeBadRequest(w, "invalid sort_order")
		return
	}
	loc, err := usageLocation(q.Get("timezone"))
	if err != nil {
		s.writeBadRequest(w, "invalid timezone")
		return
	}
	startDay, hasStart, err := usageDay(q.Get("start_date"), loc)
	if err != nil {
		s.writeBadRequest(w, "invalid start_date")
		return
	}
	endDay, hasEnd, err := usageDay(q.Get("end_date"), loc)
	if err != nil {
		s.writeBadRequest(w, "invalid end_date")
		return
	}
	if hasStart && hasEnd && startDay > endDay {
		s.writeBadRequest(w, "start_date must not be after end_date")
		return
	}
	modelFilter := strings.TrimSpace(q.Get("model"))

	s.mu.Lock()
	records := make([]usageRecord, len(s.usageRows))
	copy(records, s.usageRows)
	s.mu.Unlock()

	filtered := make([]usageRecord, 0, len(records))
	for _, rec := range records {
		if modelFilter != "" && rec.Model != modelFilter {
			continue
		}
		if hasStart || hasEnd {
			// 业务日按请求的 timezone（默认 Asia/Shanghai）对 created_at 取日。
			day := rec.CreatedAt.In(loc).Format("2006-01-02")
			if hasStart && day < startDay {
				continue
			}
			if hasEnd && day > endDay {
				continue
			}
		}
		filtered = append(filtered, rec)
	}
	// 按 created_at DESC, id DESC 排序；created_at 在内存中按 time.Time 比较，
	// 避免 RFC3339Nano 不同小数位数下的字符串排序偏差。
	sort.SliceStable(filtered, func(i, j int) bool {
		if !filtered[i].CreatedAt.Equal(filtered[j].CreatedAt) {
			return filtered[i].CreatedAt.After(filtered[j].CreatedAt)
		}
		return filtered[i].ID > filtered[j].ID
	})

	total := len(filtered)
	start := 0
	if page > 1 {
		if page-1 > total {
			start = total
		} else {
			start = (page - 1) * pageSize
		}
	}
	items := make([]usageItem, 0)
	if start < total {
		end := start + pageSize
		if end > total {
			end = total
		}
		for _, rec := range filtered[start:end] {
			items = append(items, rec.item())
		}
	}
	// 空结果 items 落成 [] 而不是 null：上游解析器要求 data.items 非空数组。
	s.writeJSON(w, http.StatusOK, map[string]any{
		"code": 0,
		"data": map[string]any{
			"items":     items,
			"total":     total,
			"page":      page,
			"page_size": pageSize,
		},
	})
}

func usageInt(raw string, fallback int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	return strconv.Atoi(raw)
}

func usageLocation(raw string) (*time.Location, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		name = defaultUsageTimezone
	}
	loc, err := time.LoadLocation(name)
	if err != nil && name == defaultUsageTimezone {
		// 最小环境缺少 tzdata 时，Asia/Shanghai 固定 UTC+8（该时区无夏令时）。
		return time.FixedZone("Asia/Shanghai", 8*60*60), nil
	}
	return loc, err
}

// usageDay 解析可选的 YYYY-MM-DD 业务日；空值表示不过滤。非法/不存在的日期
// （如 2026-02-30、2026-13-01）返回错误，由处理器映射为 400。
func usageDay(raw string, loc *time.Location) (string, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, nil
	}
	t, err := time.ParseInLocation("2006-01-02", raw, loc)
	if err != nil || t.Format("2006-01-02") != raw {
		return "", false, fmt.Errorf("invalid date %q", raw)
	}
	return raw, true, nil
}

func (s *Server) writeBadRequest(w http.ResponseWriter, message string) {
	s.writeJSON(w, http.StatusBadRequest, map[string]any{
		"code":    http.StatusBadRequest,
		"message": message,
		"error": map[string]any{
			"message": message,
			"type":    "invalid_request_error",
		},
	})
}

// ----------------------------- 请求体 -----------------------------

type chatRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

type messagesRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

type responsesRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

// ----------------------------- 输出工具 -----------------------------

func (s *Server) resolveModel(requested string) string {
	if model := strings.TrimSpace(requested); model != "" {
		return model
	}
	return s.opts.Models[0]
}

func (s *Server) usage() domain.Usage {
	if s.opts.Usage != nil {
		return *s.opts.Usage
	}
	return domain.Usage{Source: "mock"}
}

func int64Or(value *int64, fallback int64) int64 {
	if value == nil {
		return fallback
	}
	return *value
}

func nowUnix() int64 { return time.Now().Unix() }

func (s *Server) writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) writeUnauthorized(w http.ResponseWriter) {
	s.writeJSON(w, http.StatusUnauthorized, map[string]any{
		"error": map[string]any{"message": "invalid api key", "type": "authentication_error"},
	})
}

func (s *Server) writeFailure(w http.ResponseWriter, status int) {
	s.writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": "mock upstream failure",
			"type":    "upstream_error",
			"code":    status,
		},
	})
}

func (s *Server) startSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	s.flush(w)
}

func (s *Server) writeSSE(w http.ResponseWriter, event string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	if event != "" {
		fmt.Fprintf(w, "event: %s\n", event)
	}
	fmt.Fprintf(w, "data: %s\n\n", raw)
	s.flush(w)
}

func (s *Server) flush(w http.ResponseWriter) {
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}
