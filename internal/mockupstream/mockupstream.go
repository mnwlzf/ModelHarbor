// Package mockupstream 提供上游测试替身：OpenAI Chat / Anthropic Messages /
// OpenAI Responses / Gemini 四种协议入口与目录端点，状态码可按用例覆盖。
//
// 它只用于测试与本地开发（正常包，不参与生产路由）。需求背景见 MH-SPEC-02
// FR-UP-028 与 MH-SPEC-06 §2；错误与状态注入用于验证故障转移（MH-SPEC-05）。
package mockupstream

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	var req chatRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	model := s.resolveModel(req.Model)
	usage := s.usage()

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
			"prompt_tokens":     int64Or(usage.PromptTokens, 3),
			"completion_tokens": int64Or(usage.CompletionTokens, 5),
			"total_tokens":      int64Or(usage.TotalTokens, 8),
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
	var req messagesRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	model := s.resolveModel(req.Model)
	usage := s.usage()
	inputTokens := int64Or(usage.PromptTokens, 3)
	outputTokens := int64Or(usage.CompletionTokens, 5)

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
	var req responsesRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	model := s.resolveModel(req.Model)
	usage := s.usage()
	inputTokens := int64Or(usage.PromptTokens, 3)
	outputTokens := int64Or(usage.CompletionTokens, 5)
	totalTokens := int64Or(usage.TotalTokens, 8)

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
	usage := s.usage()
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
			"promptTokenCount":     int64Or(usage.PromptTokens, 3),
			"candidatesTokenCount": int64Or(usage.CompletionTokens, 5),
			"totalTokenCount":      int64Or(usage.TotalTokens, 8),
		},
		"modelVersion": model,
	}

	switch {
	case action == "generateContent":
		s.writeJSON(w, http.StatusOK, payload)
	case strings.HasPrefix(action, "streamGenerateContent"):
		s.startSSE(w)
		s.writeSSE(w, "", payload)
	default:
		http.NotFound(w, r)
	}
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
