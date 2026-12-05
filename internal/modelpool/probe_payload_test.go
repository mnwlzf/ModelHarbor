package modelpool

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func probeLimit(t *testing.T, payload map[string]json.RawMessage, name string) int64 {
	t.Helper()
	raw := payload[name]
	var n int64
	require.NotNil(t, raw, "missing %s in %v", name, payload)
	require.Nil(t, json.Unmarshal(raw, &n), "missing %s in %v", name, payload)
	return n
}

// The old 32-token basic probe made reasoning models stop with
// finish_reason=length before producing any visible text.
func TestBasicProbeLeavesRoomForReasoningTokens(t *testing.T) {
	plain := probePayload("some-model", "chat")
	if n := probeLimit(t, plain, "max_tokens"); n < 1024 {
		require.GreaterOrEqual(t, n, 1024, "plain chat probe budget=%d", n)
	}
	reasoning := probePayload("o3-mini", "chat")
	require.Nil(t, reasoning["max_tokens"], "reasoning chat probe still sends max_tokens")
	if n := probeLimit(t, reasoning, "max_completion_tokens"); n < 1024 {
		require.GreaterOrEqual(t, n, 1024, "reasoning chat probe budget=%d", n)
	}
	if n := probeLimit(t, probePayload("some-model", "messages"), "max_tokens"); n < 1024 {
		require.GreaterOrEqual(t, n, 1024, "messages probe budget=%d", n)
	}
	if n := probeLimit(t, probePayload("some-model", "responses"), "max_output_tokens"); n < 1024 {
		require.GreaterOrEqual(t, n, 1024, "responses probe budget=%d", n)
	}
	gemini := probePayload("gemini-2.5-pro", "gemini")
	var config map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(gemini["generationConfig"], &config))
	if n := probeLimit(t, config, "maxOutputTokens"); n < 1024 {
		require.GreaterOrEqual(t, n, 1024, "gemini probe budget=%d", n)
	}
}
