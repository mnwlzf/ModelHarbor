package protocol

import (
	"strconv"
	"testing"

	"modelharbor/internal/domain"
)

func ptr(v int64) *int64 { return &v }

func usageValues(u *domain.Usage) (prompt, completion, total string, ok bool) {
	if u == nil {
		return "nil", "nil", "nil", false
	}
	format := func(p *int64) string {
		if p == nil {
			return "nil"
		}
		return strconv.FormatInt(*p, 10)
	}
	return format(u.PromptTokens), format(u.CompletionTokens), format(u.TotalTokens), true
}

// TestUsageFromResponse 锁定四种协议非流式 usage 的字段映射（FR-RT-036）。
func TestUsageFromResponse(t *testing.T) {
	cases := []struct {
		name           string
		kind           Kind
		body           string
		wantPrompt     string
		wantCompletion string
		wantTotal      string
	}{
		{
			name: "chat", kind: KindChat,
			body:           `{"id":"c1","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
			wantPrompt:     "10",
			wantCompletion: "5",
			wantTotal:      "15",
		},
		{
			name: "messages", kind: KindMessages,
			body:           `{"id":"m1","usage":{"input_tokens":11,"output_tokens":7}}`,
			wantPrompt:     "11",
			wantCompletion: "7",
			wantTotal:      "nil",
		},
		{
			name: "responses", kind: KindResponses,
			body:           `{"id":"r1","usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}`,
			wantPrompt:     "3",
			wantCompletion: "4",
			wantTotal:      "7",
		},
		{
			name: "gemini", kind: KindGemini,
			body:           `{"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":2,"totalTokenCount":10}}`,
			wantPrompt:     "8",
			wantCompletion: "2",
			wantTotal:      "10",
		},
		// 未知不等于 0：缺的部分保持 nil，而不是补 0。
		{
			name: "chat 只报 prompt", kind: KindChat,
			body:           `{"usage":{"prompt_tokens":10}}`,
			wantPrompt:     "10",
			wantCompletion: "nil",
			wantTotal:      "nil",
		},
		{
			name: "空 usage 对象", kind: KindChat,
			body:           `{"usage":{}}`,
			wantPrompt:     "nil",
			wantCompletion: "nil",
			wantTotal:      "nil",
		},
		{
			name: "没有 usage", kind: KindChat,
			body:           `{"id":"c1"}`,
			wantPrompt:     "nil",
			wantCompletion: "nil",
			wantTotal:      "nil",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := UsageFromResponse(c.kind, []byte(c.body))
			prompt, completion, total, ok := usageValues(u)
			if !ok {
				if c.wantPrompt == "nil" && c.wantCompletion == "nil" && c.wantTotal == "nil" {
					return
				}
				t.Fatalf("想要 usage (%s,%s,%s)，得到 nil", c.wantPrompt, c.wantCompletion, c.wantTotal)
			}
			if prompt != c.wantPrompt || completion != c.wantCompletion || total != c.wantTotal {
				t.Errorf("usage = (%s,%s,%s)，想要 (%s,%s,%s)",
					prompt, completion, total, c.wantPrompt, c.wantCompletion, c.wantTotal)
			}
			if u.Source != UsageSourceUpstream {
				t.Errorf("Source = %q，想要 %q（FR-RT-036）", u.Source, UsageSourceUpstream)
			}
		})
	}

	// 没有任何 usage 字段时返回 nil（调用方保留预留）。
	if u := UsageFromResponse(KindChat, []byte(`{"usage":{}}`)); u != nil {
		t.Errorf("空 usage 应返回 nil，得到 %+v", u)
	}
	if u := UsageFromResponse(KindGemini, []byte(`{"usageMetadata":{}}`)); u != nil {
		t.Errorf("空 usageMetadata 应返回 nil，得到 %+v", u)
	}
	if u := UsageFromResponse(KindChat, []byte(`not json`)); u != nil {
		t.Errorf("非法 JSON 应返回 nil，得到 %+v", u)
	}
}

// TestUsageFromSSE 覆盖四个协议流式事件里的 usage 落点（FR-RT-036）。
func TestUsageFromSSE(t *testing.T) {
	cases := []struct {
		name           string
		kind           Kind
		event          string
		wantPrompt     string
		wantCompletion string
		wantTotal      string
	}{
		{
			name: "chat 最终 usage 块", kind: KindChat,
			event:          "data: {\"id\":\"c1\",\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":8,\"total_tokens\":20}}\n\n",
			wantPrompt:     "12",
			wantCompletion: "8",
			wantTotal:      "20",
		},
		{
			name: "chat 普通 chunk 无 usage", kind: KindChat,
			event:          "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n",
			wantPrompt:     "nil",
			wantCompletion: "nil",
			wantTotal:      "nil",
		},
		{
			name: "messages message_start", kind: KindMessages,
			event:          "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20,\"output_tokens\":1}}}\n\n",
			wantPrompt:     "20",
			wantCompletion: "1",
			wantTotal:      "nil",
		},
		{
			name: "messages message_delta 只报 output", kind: KindMessages,
			event:          "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":42}}\n\n",
			wantPrompt:     "nil",
			wantCompletion: "42",
			wantTotal:      "nil",
		},
		{
			name: "responses response.completed", kind: KindResponses,
			event:          "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":6,\"total_tokens\":11}}}\n\n",
			wantPrompt:     "5",
			wantCompletion: "6",
			wantTotal:      "11",
		},
		{
			name: "gemini usageMetadata chunk", kind: KindGemini,
			event:          "data: {\"candidates\":[],\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":6,\"totalTokenCount\":10}}\n\n",
			wantPrompt:     "4",
			wantCompletion: "6",
			wantTotal:      "10",
		},
		{
			name: "裸 JSON 也接受", kind: KindChat,
			event:          `{"usage":{"prompt_tokens":1,"completion_tokens":2}}`,
			wantPrompt:     "1",
			wantCompletion: "2",
			wantTotal:      "nil",
		},
		{
			name: "DONE 终止标记", kind: KindChat,
			event:          "data: [DONE]\n\n",
			wantPrompt:     "nil",
			wantCompletion: "nil",
			wantTotal:      "nil",
		},
		{
			name: "多行 data 拼接", kind: KindChat,
			event:          "data: {\"usage\":{\"prompt_tokens\":9,\ndata: \"completion_tokens\":1}}\n\n",
			wantPrompt:     "9",
			wantCompletion: "1",
			wantTotal:      "nil",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := UsageFromSSE(c.kind, []byte(c.event))
			prompt, completion, total, ok := usageValues(u)
			if !ok {
				if c.wantPrompt != "nil" || c.wantCompletion != "nil" {
					t.Fatalf("想要 usage (%s,%s,%s)，得到 nil", c.wantPrompt, c.wantCompletion, c.wantTotal)
				}
				return
			}
			if prompt != c.wantPrompt || completion != c.wantCompletion || total != c.wantTotal {
				t.Errorf("usage = (%s,%s,%s)，想要 (%s,%s,%s)",
					prompt, completion, total, c.wantPrompt, c.wantCompletion, c.wantTotal)
			}
		})
	}
}

func TestUsageFromSSEEmpty(t *testing.T) {
	for _, event := range []string{"", "event: ping\n\n", ": keepalive\n\n", "data:\n\n"} {
		if u := UsageFromSSE(KindChat, []byte(event)); u != nil {
			t.Errorf("UsageFromSSE(%q) = %+v，想要 nil", event, u)
		}
	}
}
