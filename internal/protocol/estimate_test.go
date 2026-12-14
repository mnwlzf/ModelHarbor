package protocol

import (
	"strings"
	"testing"
)

// TestEstimateInputTokens 锁定 FR-RT-033 的保守口径：字节/4 + 64。
func TestEstimateInputTokens(t *testing.T) {
	body := []byte(strings.Repeat("a", 400))
	if got := EstimateInputTokens(KindChat, body); got != 100+EstimateFixedOverheadTokens {
		t.Errorf("EstimateInputTokens(400B) = %d，想要 %d", got, 100+EstimateFixedOverheadTokens)
	}
	if got := EstimateInputTokens(KindChat, nil); got != EstimateFixedOverheadTokens {
		t.Errorf("EstimateInputTokens(nil) = %d，想要 %d", got, EstimateFixedOverheadTokens)
	}
	// 四个协议同一口径（kind 不影响当前算法）。
	if a, b := EstimateInputTokens(KindChat, body), EstimateInputTokens(KindGemini, body); a != b {
		t.Errorf("不同协议估算不一致: %d vs %d", a, b)
	}
}

// TestOutputLimit 锁定 FR-PROTO-036 / FR-RT-033：未声明时按 4096 预占。
func TestOutputLimit(t *testing.T) {
	cases := []struct {
		name string
		kind Kind
		body string
		want int64
	}{
		{"chat max_tokens", KindChat, `{"max_tokens":128}`, 128},
		{"chat max_completion_tokens", KindChat, `{"max_completion_tokens":256}`, 256},
		{"chat 两个都给取 max_tokens", KindChat, `{"max_tokens":128,"max_completion_tokens":256}`, 128},
		{"chat 未给", KindChat, `{"messages":[]}`, DefaultOutputLimit},
		{"chat 给 0 视为未给", KindChat, `{"max_tokens":0}`, DefaultOutputLimit},
		{"chat 给负数视为未给", KindChat, `{"max_tokens":-5}`, DefaultOutputLimit},
		{"chat 非法 JSON", KindChat, `not json`, DefaultOutputLimit},
		{"messages max_tokens", KindMessages, `{"max_tokens":64}`, 64},
		{"responses max_output_tokens", KindResponses, `{"max_output_tokens":32}`, 32},
		{"gemini generationConfig", KindGemini, `{"generationConfig":{"maxOutputTokens":50}}`, 50},
		{"gemini 未给", KindGemini, `{"contents":[]}`, DefaultOutputLimit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := OutputLimit(c.kind, []byte(c.body)); got != c.want {
				t.Errorf("OutputLimit(%q, %s) = %d，想要 %d", c.kind, c.body, got, c.want)
			}
		})
	}
}

// TestDefaultOutputLimitMatchesSpec 把 4096 这个数字钉在规格上。
func TestDefaultOutputLimitMatchesSpec(t *testing.T) {
	if DefaultOutputLimit != 4096 {
		t.Fatalf("DefaultOutputLimit = %d，FR-PROTO-036 要求 4096", DefaultOutputLimit)
	}
}
