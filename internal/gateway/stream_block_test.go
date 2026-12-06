package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

// geminiStreamWire builds an SSE body from data payloads, each terminated by a
// blank line, the way the Gemini SSE endpoint frames a stream.
func geminiStreamWire(payloads ...string) string {
	var b strings.Builder
	for _, payload := range payloads {
		b.WriteString("data: ")
		b.WriteString(payload)
		b.WriteString("\n\n")
	}
	return b.String()
}

// S1: a prompt-level block inside a stream is the same content decision as the
// non-streaming case, but the 200 + SSE headers are already committed when the
// frame arrives. It used to be an "unrecognized" frame: the stream ended as
// upstream_stream_incomplete, the caller got 502, the channel was cooled for 15s
// and the pre-charge stayed as an unknown cost. It must instead settle at zero
// cost, leave the channel in rotation and report the block in-band.
func TestGeminiPromptBlockInStreamSettlesAtZeroCost(t *testing.T) {
	var calls atomic.Int32
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, geminiStreamWire(`{"promptFeedback":{"blockReason":"SAFETY"}}`))
			return
		}
		_, _ = io.WriteString(w, geminiStreamWire(`{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`))
	}, 1)
	useGeminiProtocol(t, e, route)
	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

	w := invoke(e, key, "/v1beta/models/public:streamGenerateContent?alt=sse", body)
	// The response was committed before the block was visible, so the status is
	// 200 and the block can only be reported in-band.
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "内容被上游安全策略拦截", "readable message missing: %s", w.Body.String())
	require.Contains(t, w.Body.String(), "content_blocked", "content block code missing: %s", w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "upstream_stream_incomplete"), "block reported as an incomplete stream: %s", w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "Upstream stream ended unexpectedly"), "block reported as a stream failure: %s", w.Body.String())

	d := lastDetail(t, e)
	require.EqualValues(t, "rejected", d.Request.Status, "%+v", d.Request)
	require.EqualValues(t, "content_blocked", d.Request.ErrorCode, "%+v", d.Request)
	// Nothing was generated, so the pre-charge is released instead of being kept
	// as an unknown cost.
	require.Zero(t, d.Request.ReservedMicro, "the pre-charge was kept: %+v", d.Request)
	require.NotNil(t, d.Request.CostMicro, "cost stayed unknown: %+v", d.Request)
	require.Zero(t, *d.Request.CostMicro, "%+v", d.Request)
	require.EqualValues(t, "explicit_rejection", d.Request.CostSource, "%+v", d.Request)
	require.EqualValues(t, "rejected", d.Attempts[0].Status, "%+v", d.Attempts[0])
	require.EqualValues(t, http.StatusOK, d.Attempts[0].HTTPStatus, "%+v", d.Attempts[0])

	// The channel is healthy: no cooldown was written and the next request is
	// served by it.
	until, _, err := e.Store.Cooldown(context.Background(), fmt.Sprintf("channel:%d", route.Channels[0].ID))
	require.NoError(t, err)
	require.Empty(t, until, "a content block cooled the channel")
	next := invoke(e, key, "/v1beta/models/public:streamGenerateContent?alt=sse", body)
	require.EqualValues(t, http.StatusOK, next.Code, "status=%d body=%s", next.Code, next.Body.String())
	require.Contains(t, next.Body.String(), "OK", next.Body.String())
	require.EqualValues(t, int32(2), calls.Load(), "the channel was not reused")
}

// S1: an empty candidate list next to the block reason is the same prompt-level
// block inside a stream, not an invalid envelope.
func TestGeminiPromptBlockWithEmptyCandidatesInStreamSettlesAtZeroCost(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, geminiStreamWire(`{"candidates":[],"promptFeedback":{"blockReason":"OTHER","blockReasonMessage":"blocked"}}`))
	}, 1)
	useGeminiProtocol(t, e, route)
	w := invoke(e, key, "/v1beta/models/public:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "内容被上游安全策略拦截", w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, "content_blocked", d.Request.ErrorCode, "%+v", d.Request)
	require.Zero(t, d.Request.ReservedMicro, "%+v", d.Request)
	require.NotNil(t, d.Request.CostMicro, "%+v", d.Request)
	require.Zero(t, *d.Request.CostMicro, "%+v", d.Request)
	until, _, err := e.Store.Cooldown(context.Background(), fmt.Sprintf("channel:%d", route.Channels[0].ID))
	require.NoError(t, err)
	require.Empty(t, until, "a content block cooled the channel")
}

// S2: a candidate-level SAFETY stop (the provider did produce a candidate, it is
// just empty) is a normal terminal outcome and must not be reclassified as a
// prompt-level block.
func TestGeminiCandidateSafetyInStreamIsNotAContentBlock(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, geminiStreamWire(`{"candidates":[{"finishReason":"SAFETY","safetyRatings":[{"category":"HARM_CATEGORY_HATE_SPEECH","probability":"HIGH"}]}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":0}}`))
	}, 1)
	useGeminiProtocol(t, e, route)
	w := invoke(e, key, "/v1beta/models/public:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "内容被上游安全策略拦截"), "candidate-level safety reclassified as a prompt block: %s", w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "content_blocked"), "candidate-level safety reclassified as a prompt block: %s", w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, "succeeded", d.Request.Status, "%+v", d.Request)
	require.EqualValues(t, "", d.Request.ErrorCode, "%+v", d.Request)
	require.NotNil(t, d.Request.CostMicro, "%+v", d.Request)
	require.Positive(t, *d.Request.CostMicro, "the reported prompt tokens were not priced: %+v", d.Request)
	until, _, err := e.Store.Cooldown(context.Background(), fmt.Sprintf("channel:%d", route.Channels[0].ID))
	require.NoError(t, err)
	require.Empty(t, until, "a candidate-level safety stop cooled the channel")
}

// S3: an ordinary Gemini stream keeps forwarding frames and settles normally.
func TestNormalGeminiStreamIsUnaffected(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, geminiStreamWire(
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"he"}]}}]}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"llo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`,
		))
	}, 1)
	useGeminiProtocol(t, e, route)
	w := invoke(e, key, "/v1beta/models/public:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"text":"he"`, w.Body.String())
	require.Contains(t, w.Body.String(), `"text":"llo"`, w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), `"error"`), "normal stream reported as an error: %s", w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, "succeeded", d.Request.Status, "%+v", d.Request)
	require.EqualValues(t, "", d.Request.ErrorCode, "%+v", d.Request)
	require.NotNil(t, d.Request.CostMicro, "%+v", d.Request)
	require.Positive(t, *d.Request.CostMicro, "%+v", d.Request)
	until, _, err := e.Store.Cooldown(context.Background(), fmt.Sprintf("channel:%d", route.Channels[0].ID))
	require.NoError(t, err)
	require.Empty(t, until, "a normal stream cooled the channel")
}

// S1 at the relay level: the block is recognized as terminal, the attempt is
// marked explicitly free of cost, and the caller receives the protocol's own
// in-band error event with a readable message.
func TestStreamPromptBlockIsReportedInBand(t *testing.T) {
	result, wire := streamRelayForTest(t, "gemini", geminiStreamWire(`{"promptFeedback":{"blockReason":"SAFETY"}}`))
	require.EqualValues(t, "rejected", result.Status, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	require.EqualValues(t, "content_blocked", result.Code, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	require.True(t, result.Committed, "the stream response is already committed: %+v", result)
	require.True(t, result.NoCost, "the block did not record explicit zero cost: %+v", result)
	require.False(t, result.Retry, "a content block must not authorize another attempt: %+v", result)
	require.Contains(t, wire, "内容被上游安全策略拦截", wire)
	require.Contains(t, wire, `"code":"content_blocked"`, wire)
	require.False(t, strings.Contains(wire, "upstream_stream_incomplete"), wire)
}

// S1: the block is only zero cost when nothing was generated first. A block frame
// after real content is not a zero-output block, so it keeps the existing
// incomplete-stream handling instead of silently discarding the delivered text.
func TestStreamPromptBlockAfterContentIsNotZeroCost(t *testing.T) {
	body := geminiStreamWire(
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"PARTIAL"}]}}]}`,
		`{"promptFeedback":{"blockReason":"SAFETY"}}`,
	)
	result, wire := streamRelayForTest(t, "gemini", body)
	require.False(t, result.NoCost, "a block after content was priced as free: %+v", result)
	require.NotEqualValues(t, "rejected", result.Status, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
	require.EqualValues(t, "upstream_stream_incomplete", result.Code, "status=%s code=%s wire=%s", result.Status, result.Code, wire)
}

// S1: "explicit zero cost" is its own fact. A committed attempt (a streaming
// block, whose 200 + headers already went out) settles at zero only when the
// relay proved the upstream generated nothing; a committed attempt without that
// proof must keep its charge.
func TestExplicitNoCostIsIndependentFromCommitted(t *testing.T) {
	cases := []struct {
		name   string
		result RelayResult
		want   bool
	}{
		{name: "committed block", result: RelayResult{Committed: true, NoCost: true, Status: "rejected", Code: "content_blocked", HTTPStatus: http.StatusOK}, want: true},
		{name: "committed content block without proof", result: RelayResult{Committed: true, Status: "rejected", Code: "content_blocked", HTTPStatus: http.StatusOK}, want: false},
		{name: "committed stream failure", result: RelayResult{Committed: true, Status: "stream_interrupted", Code: "upstream_stream_incomplete", HTTPStatus: http.StatusOK}, want: false},
		{name: "uncommitted rejection", result: RelayResult{Code: "upstream_request_rejected", HTTPStatus: http.StatusBadRequest}, want: true},
		{name: "uncommitted content block", result: RelayResult{NoCost: true, Code: "content_blocked", HTTPStatus: http.StatusOK}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, explicitNoCost(tc.result), "%+v", tc.result)
		})
	}
}
