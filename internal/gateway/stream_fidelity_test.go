package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// streamRelayForTest drives the native streaming path with a canned SSE body and
// returns both the relay outcome and the bytes the caller actually received.
func streamRelayForTest(t *testing.T, protocol, body string) (RelayResult, string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	recorder := httptest.NewRecorder()
	payload := map[string]json.RawMessage{
		"model":  json.RawMessage(`"public"`),
		"stream": json.RawMessage(`true`),
	}
	result := Relay(context.Background(), server.Client(), recorder, server.URL, "key", protocol, "public", payload, true, protocol)
	return result, recorder.Body.String()
}

// P1-6c: a native Gemini stream names the upstream model in every chunk. Only
// the non-streaming path rewrote modelVersion, so streaming leaked it.
func TestGeminiStreamRewritesModelVersionToPublicModel(t *testing.T) {
	body := strings.Join([]string{
		`data: {"modelVersion":"gemini-3.0-pro-001","candidates":[{"content":{"parts":[{"text":"he"}]}}]}`,
		`data: {"modelVersion":"gemini-3.0-pro-001","candidates":[{"content":{"parts":[{"text":"llo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`,
		"",
	}, "\n\n")
	result, wire := streamRelayForTest(t, "gemini", body)
	require.EqualValues(t, "succeeded", result.Status, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	require.EqualValues(t, "", result.Code, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	require.False(t, strings.Contains(wire, "gemini-3.0-pro-001"), "upstream model leaked into the stream: %s", wire)
	if got := strings.Count(wire, `"modelVersion":"public"`); got != 2 {
		require.EqualValues(t, 2, got, "modelVersion rewritten %d times, want 2: %s", got, wire)
	}
	// Rewriting must not disturb the rest of the event.
	require.True(t, strings.Contains(wire, `"text":"llo"`), "event payload damaged by rewrite: %s", wire)
	require.True(t, strings.Contains(wire, `"finishReason":"STOP"`), "event payload damaged by rewrite: %s", wire)
	require.NotNil(t, result.Usage.Output, "usage lost after rewrite: %+v", result.Usage)
	require.EqualValues(t, 2, *result.Usage.Output, "usage lost after rewrite: %+v", result.Usage)
}

// Consecutive frames using LF, CRLF and CR-CR-LF terminators must each reach the
// caller exactly once, with no duplicated and no dropped events.
func TestGeminiStreamFramesDeliveredExactlyOnce(t *testing.T) {
	body := "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"AAA\"}]}}]}\r\r\n" +
		"\r\n" +
		"event: ping\r\ndata: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"BBB\"}]}}]}\r\n\r\n" +
		"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"CCC\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":3}}\n\n"
	result, wire := streamRelayForTest(t, "gemini", body)
	require.EqualValues(t, "succeeded", result.Status, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	require.EqualValues(t, "", result.Code, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	for _, text := range []string{"AAA", "BBB", "CCC"} {
		if got := strings.Count(wire, `"text":"`+text+`"`); got != 1 {
			require.EqualValues(t, 1, got, "event %s delivered %d times: %s", text, got, wire)
		}
	}
	if got := strings.Count(wire, "data: "); got != 3 {
		require.EqualValues(t, 3, got, "forwarded %d data frames, want 3: %s", got, wire)
	}
}

// The final event is flushed at its blank line inside the loop; the post-loop
// flush must not send it a second time, and a gemini terminal frame must not be
// reported as an incomplete stream.
func TestStreamFlushedFinalEventIsNotSentTwice(t *testing.T) {
	body := `data: {"candidates":[{"content":{"parts":[{"text":"ONCE"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}` + "\n\n"
	result, wire := streamRelayForTest(t, "gemini", body)
	require.EqualValues(t, "succeeded", result.Status, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	require.EqualValues(t, "", result.Code, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	if got := strings.Count(wire, `"text":"ONCE"`); got != 1 {
		require.EqualValues(t, 1, got, "already flushed event sent %d times: %s", got, wire)
	}
	if got := strings.Count(wire, "data: "); got != 1 {
		require.EqualValues(t, 1, got, "forwarded %d data frames, want 1: %s", got, wire)
	}
	require.False(t, strings.Contains(wire, "upstream_stream_incomplete"), "normal gemini completion reported as an error: %s", wire)
	require.False(t, strings.Contains(wire, `"error"`), "normal gemini completion reported as an error: %s", wire)
}

// A stream cut off at the byte budget may hold a syntactically complete but
// unterminated event. It must not be forwarded as if the upstream had finished.
func TestTruncatedStreamDoesNotFlushPendingEvent(t *testing.T) {
	previous := streamByteBudget
	t.Cleanup(func() { streamByteBudget = previous })

	first := `data: {"candidates":`
	second := `data: [{"content":{"parts":[{"text":"HALF"}]}}]}`
	third := `data: {"candidates":[{"content":{"parts":[{"text":"AFTER"}]}}]}`
	// The budget ends one byte into the third line, so the pending event is the
	// first two data lines: valid JSON once joined, but never terminated.
	streamByteBudget = int64(len(first) + len(second) + 2)

	result, wire := streamRelayForTest(t, "gemini", first+"\n"+second+"\n"+third+"\n")
	require.NotEqualValues(t, "succeeded", result.Status, "truncated stream reported as %s/%s", result.Status, result.Code)
	require.EqualValues(t, "upstream_stream_incomplete", result.Code, "truncated stream reported as %s/%s", result.Status, result.Code)
	require.False(t, strings.Contains(wire, "HALF"), "partial event leaked to the caller: %s", wire)
	require.False(t, strings.Contains(wire, "AFTER"), "partial event leaked to the caller: %s", wire)
}

// P1-9: every CRLF line used to undercount by one byte, so a stream whose
// budget was silently exhausted could still satisfy the success condition. A
// terminal frame followed by post-terminal padding must be reported as a
// failure once the reader consumed the whole budget.
func TestStreamByteBudgetCountsCRLFAndFailsWhenExhausted(t *testing.T) {
	previous := streamByteBudget
	t.Cleanup(func() { streamByteBudget = previous })

	terminal := `data: {"candidates":[{"content":{"parts":[{"text":"OK"}]},"finishReason":"STOP"}]}` + "\r\n\r\n"
	padding := strings.Repeat(`data: {"usageMetadata":{"promptTokenCount":1}}`+"\r\n\r\n", 3)
	body := terminal + padding
	// Leave the final CRLF outside the budget: the old len(line)+1 accounting
	// saw one byte less per line and reported this truncated stream as complete.
	streamByteBudget = int64(len(body) - 2)

	result, wire := streamRelayForTest(t, "gemini", body)
	require.NotEqualValues(t, "succeeded", result.Status, "budget-exhausted stream reported as %s/%s wire=%s", result.Status, result.Code, wire)
	require.NotEmpty(t, result.Code, "budget-exhausted stream reported as %s/%s wire=%s", result.Status, result.Code, wire)
}

// A stream whose length is exactly the budget is legal. The reader is given one
// spare byte, so an exhausted `N` means "went past the budget" instead of
// "ended on it"; without it a stream of exactly the budget was reported as
// truncated.
func TestStreamAtExactByteBudgetSucceeds(t *testing.T) {
	previous := streamByteBudget
	t.Cleanup(func() { streamByteBudget = previous })

	body := `data: {"candidates":[{"content":{"parts":[{"text":"OK"}]},"finishReason":"STOP"}]}` + "\n\n"
	streamByteBudget = int64(len(body))

	result, wire := streamRelayForTest(t, "gemini", body)
	require.EqualValues(t, "succeeded", result.Status, "exact-budget stream reported as %s/%s wire=%s", result.Status, result.Code, wire)
	require.Contains(t, wire, "OK")
}

// P1-9: the converted stream had the same CRLF undercount and no truncation
// marker at all, so it could call End() on a stream cut off at the budget.
func TestConvertedStreamByteBudgetCountsCRLFAndFailsWhenExhausted(t *testing.T) {
	previous := convertedStreamByteBudget
	t.Cleanup(func() { convertedStreamByteBudget = previous })

	terminal := `data: {"candidates":[{"content":{"parts":[{"text":"OK"}]},"finishReason":"STOP"}]}` + "\r\n\r\n"
	padding := strings.Repeat(`data: {"usageMetadata":{"promptTokenCount":1}}`+"\r\n\r\n", 3)
	body := terminal + padding
	convertedStreamByteBudget = int64(len(body) - 2)
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	result := relayConvertedStream(context.Background(), httptest.NewRecorder(), response, RelayResult{}, "gemini", "chat", "public", time.Now())
	require.NotEqualValues(t, "succeeded", result.Status, "budget-exhausted converted stream reported as %s/%s", result.Status, result.Code)
	require.NotEmpty(t, result.Code, "budget-exhausted converted stream reported as %s/%s", result.Status, result.Code)
}

// P1-9: a Gemini safety stop without any text is a normal terminal outcome. The
// converted path must forward the content_filter finish, not emit an error that
// also cools the channel down.
func TestConvertedGeminiContentFilterWithoutTextSucceeds(t *testing.T) {
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(`data: {"candidates":[{"finishReason":"SAFETY"}]}` + "\n\n")),
	}
	recorder := httptest.NewRecorder()
	result := relayConvertedStream(context.Background(), recorder, response, RelayResult{}, "gemini", "chat", "public", time.Now())
	require.EqualValues(t, "succeeded", result.Status, "status=%s code=%s wire=%s", result.Status, result.Code, recorder.Body.String())
	require.EqualValues(t, "", result.Code, "status=%s code=%s wire=%s", result.Status, result.Code, recorder.Body.String())
	require.True(t, strings.Contains(recorder.Body.String(), `"finish_reason":"content_filter"`), "filtered finish not forwarded: %s", recorder.Body.String())
}

// P1-9: an earlier event's flat zero must not block a later event that carries
// only the Anthropic TTL breakdown. The buckets are summed, missing one is zero.
func TestParseUsageSumsAnthropicCacheCreationBuckets(t *testing.T) {
	usage := ParseUsage([]byte(`{"type":"message_start","message":{"usage":{"cache_creation_input_tokens":0}}}`), "messages", domain.Usage{})
	require.NotNil(t, usage.CacheWrite)
	require.EqualValues(t, 0, *usage.CacheWrite)
	usage = ParseUsage([]byte(`{"type":"message_delta","usage":{"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":5}}}`), "messages", usage)
	require.NotNil(t, usage.CacheWrite, "detail-only cache creation was dropped: %+v", usage)
	require.EqualValues(t, 8, *usage.CacheWrite, "cache creation buckets were not summed: %+v", usage)
}
