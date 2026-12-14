package mockupstream

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"modelharbor/internal/domain"
)

func TestModelsAndAuth(t *testing.T) {
	t.Parallel()
	s := New(Options{Models: []string{"m1", "m2"}, RequireKey: "sk-up"})
	defer s.Close()

	resp, err := http.Get(s.URL() + "/v1/models")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401 without key, got %d", resp.StatusCode)
	}

	resp = doJSON(t, http.MethodGet, s.URL()+"/v1/models", "sk-up", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Data) != 2 || payload.Data[0].ID != "m1" || payload.Data[1].ID != "m2" {
		t.Fatalf("models = %#v", payload.Data)
	}
}

func TestChatNonStreamEchoesModelAndUsage(t *testing.T) {
	t.Parallel()
	prompt, completion, total := int64(10), int64(20), int64(30)
	s := New(Options{Usage: &domain.Usage{PromptTokens: &prompt, CompletionTokens: &completion, TotalTokens: &total}})
	defer s.Close()

	resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", `{"model":"deepseek-v4","stream":false}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var chat struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens int64 `json:"prompt_tokens"`
			TotalTokens  int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&chat); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if chat.Model != "deepseek-v4" {
		t.Fatalf("model echo = %q", chat.Model)
	}
	if chat.Choices[0].Message.Content != "pong" {
		t.Fatalf("content = %q", chat.Choices[0].Message.Content)
	}
	if chat.Usage.PromptTokens != 10 || chat.Usage.TotalTokens != 30 {
		t.Fatalf("usage = %#v", chat.Usage)
	}

	last := s.LastRequest()
	if last.Method != http.MethodPost || last.Path != "/v1/chat/completions" {
		t.Fatalf("last request = %#v", last)
	}
	if !strings.Contains(string(last.Body), `"deepseek-v4"`) {
		t.Fatalf("recorded body = %q", last.Body)
	}
}

func TestChatStreamEndsWithDone(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	defer s.Close()

	resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", `{"model":"m","stream":true}`)
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	if !strings.Contains(text, "chat.completion.chunk") {
		t.Fatalf("stream body = %q", text)
	}
	if !strings.Contains(text, "data: [DONE]") {
		t.Fatalf("missing [DONE]: %q", text)
	}
}

// ForceStreamError 模拟断流：没有 [DONE]/终止事件（FR-PROTO-027 outcome_unknown）。
func TestForceStreamErrorTruncates(t *testing.T) {
	t.Parallel()
	s := New(Options{ForceStreamError: true})
	defer s.Close()

	resp := doJSON(t, http.MethodPost, s.URL()+"/v1/chat/completions", "", `{"model":"m","stream":true}`)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "[DONE]") {
		t.Fatalf("unexpected [DONE]: %q", body)
	}
	if !strings.Contains(string(body), "chat.completion.chunk") {
		t.Fatalf("want partial chunk, got %q", body)
	}
}

func TestStatusOverrides(t *testing.T) {
	t.Parallel()
	s := New(Options{ChatStatus: http.StatusTooManyRequests, MessagesStatus: http.StatusUnauthorized, ResponsesStatus: http.StatusBadGateway, GeminiStatus: http.StatusNotFound})
	defer s.Close()

	cases := []struct {
		name   string
		method string
		path   string
		body   string
		want   int
	}{
		{name: "chat", method: http.MethodPost, path: "/v1/chat/completions", body: `{}`, want: http.StatusTooManyRequests},
		{name: "messages", method: http.MethodPost, path: "/v1/messages", body: `{}`, want: http.StatusUnauthorized},
		{name: "responses", method: http.MethodPost, path: "/v1/responses", body: `{}`, want: http.StatusBadGateway},
		{name: "gemini", method: http.MethodPost, path: "/v1beta/models/gemini:generateContent", body: `{}`, want: http.StatusNotFound},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			resp := doJSON(t, tc.method, s.URL()+tc.path, "", tc.body)
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestMessagesNonStreamAndAuth(t *testing.T) {
	t.Parallel()
	s := New(Options{RequireKey: "sk-up"})
	defer s.Close()

	resp := doJSON(t, http.MethodPost, s.URL()+"/v1/messages", "", `{"model":"claude-x"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodPost, s.URL()+"/v1/messages", strings.NewReader(`{"model":"claude-x"}`))
	req.Header.Set("x-api-key", "sk-up")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var msg struct {
		Type    string `json:"type"`
		Model   string `json:"model"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens int64 `json:"input_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&msg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if msg.Type != "message" || msg.Model != "claude-x" || msg.Content[0].Text != "pong" {
		t.Fatalf("messages payload = %#v", msg)
	}
	if msg.Usage.InputTokens != 3 {
		t.Fatalf("usage = %#v", msg.Usage)
	}
}

func TestMessagesStreamEvents(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	defer s.Close()

	resp := doJSON(t, http.MethodPost, s.URL()+"/v1/messages", "", `{"model":"claude-x","stream":true}`)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	for _, want := range []string{"event: message_start", "event: content_block_delta", "event: message_stop"} {
		if !strings.Contains(text, want) {
			t.Fatalf("stream missing %q: %q", want, text)
		}
	}
}

func TestResponsesNonStream(t *testing.T) {
	t.Parallel()
	s := New(Options{})
	defer s.Close()

	resp := doJSON(t, http.MethodPost, s.URL()+"/v1/responses", "", `{"model":"gpt-x"}`)
	defer resp.Body.Close()
	var payload struct {
		Object string `json:"object"`
		Model  string `json:"model"`
		Output []struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Object != "response" || payload.Model != "gpt-x" {
		t.Fatalf("responses payload = %#v", payload)
	}
	if payload.Output[0].Content[0].Text != "pong" {
		t.Fatalf("output = %#v", payload.Output)
	}
}

func TestGeminiGenerateAndStream(t *testing.T) {
	t.Parallel()
	s := New(Options{RequireKey: "sk-up"})
	defer s.Close()

	post := func(path, key string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, s.URL()+path, strings.NewReader(`{"contents":[]}`))
		req.Header.Set("x-goog-api-key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post %s: %v", path, err)
		}
		return resp
	}

	resp := post("/v1beta/models/gemini-2.5-pro:generateContent", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401 without key, got %d", resp.StatusCode)
	}

	resp = post("/v1beta/models/gemini-2.5-pro:generateContent", "sk-up")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var payload struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Candidates) != 1 || payload.Candidates[0].Content.Parts[0].Text != "pong" {
		t.Fatalf("gemini payload = %#v", payload)
	}

	resp2 := post("/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", "sk-up")
	defer resp2.Body.Close()
	body, _ := io.ReadAll(resp2.Body)
	if !strings.Contains(string(body), `"candidates"`) {
		t.Fatalf("gemini stream body = %q", body)
	}
	if last := s.LastRequest(); last.Path != "/v1beta/models/gemini-2.5-pro:streamGenerateContent" {
		t.Fatalf("last path = %q", last.Path)
	}
}

func doJSON(t *testing.T, method, url, key, body string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	return resp
}
