package protocol

import (
	"testing"

	"modelharbor/internal/domain"
)

// TestKindForPath 锁定 MH-SPEC-06 §2 的固定路径（R1）：只认这四条转发路径。
func TestKindForPath(t *testing.T) {
	cases := []struct {
		path string
		want Kind
	}{
		{"/v1/chat/completions", KindChat},
		{"/v1/chat/completions?foo=1", KindChat},
		{"/v1/chat/completions/", KindChat},
		{"/v1/messages", KindMessages},
		{"/v1/messages/", KindMessages},
		{"/v1/responses", KindResponses},
		{"/v1beta/models/gemini-2.5-pro:generateContent", KindGemini},
		{"/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", KindGemini},
		// 非转发端点：模型列表、count_tokens、缺 /v1 的路径都不属于四协议。
		{"/v1/models", ""},
		{"/v1beta/models", ""},
		{"/v1/messages/count_tokens", ""},
		{"/responses", ""},
		{"/v1/chat", ""},
		{"/", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := KindForPath(c.path); got != c.want {
			t.Errorf("KindForPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestParseGeminiPath(t *testing.T) {
	cases := []struct {
		path       string
		wantModel  string
		wantStream bool
		wantOK     bool
	}{
		{"/v1beta/models/gemini-2.5-pro:generateContent", "gemini-2.5-pro", false, true},
		{"/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", "gemini-2.5-pro", true, true},
		{"/v1beta/models/gemini-2.5-pro:streamGenerateContent", "gemini-2.5-pro", true, true},
		{"/v1beta/models/publishers/google/models/gemini:generateContent", "publishers/google/models/gemini", false, true},
		{"/v1beta/models/gemini-2.5-pro", "", false, false},
		{"/v1beta/models/:generateContent", "", false, false},
		{"/v1beta/models/gemini-2.5-pro:", "", false, false},
		{"/v1beta/models/gemini-2.5-pro:countTokens", "", false, false},
		{"/v1/chat/completions", "", false, false},
	}
	for _, c := range cases {
		model, stream, ok := ParseGeminiPath(c.path)
		if model != c.wantModel || stream != c.wantStream || ok != c.wantOK {
			t.Errorf("ParseGeminiPath(%q) = (%q,%v,%v), want (%q,%v,%v)",
				c.path, model, stream, ok, c.wantModel, c.wantStream, c.wantOK)
		}
	}
}

// TestKindMatchesDomain 保证 Kind 与 domain 的协议枚举不会各写一份、越走越远。
func TestKindMatchesDomain(t *testing.T) {
	pairs := map[Kind]string{
		KindChat:      domain.ProtocolChat,
		KindMessages:  domain.ProtocolMessages,
		KindResponses: domain.ProtocolResponses,
		KindGemini:    domain.ProtocolGemini,
	}
	for kind, want := range pairs {
		if string(kind) != want {
			t.Errorf("Kind %q != domain %q", kind, want)
		}
	}
}
