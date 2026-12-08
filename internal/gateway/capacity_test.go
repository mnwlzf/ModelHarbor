package gateway

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

// busyBody is the shape a capacity-limited gateway in front of the model
// returns: it refused the call before any worker picked it up.
const busyBody = `{"error":{"message":"Channel busy: waited 1500ms"}}`

func TestClassifyCapacity(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{name: "channel busy", body: busyBody, want: true},
		{name: "all channels are busy", body: `{"error":{"message":"All channels are busy right now"}}`, want: true},
		{name: "no available channel", body: `no available channel for this model`, want: true},
		{name: "overloaded", body: `{"error":{"message":"upstream overloaded"}}`, want: true},
		{name: "over capacity", body: `{"detail":"worker over capacity"}`, want: true},
		{name: "capacity exceeded", body: `{"error":"capacity exceeded"}`, want: true},
		{name: "queue full", body: `{"error":{"message":"queue full"}}`, want: true},
		// These generic availability phrases do not prove the request never ran;
		// they must stay on the ordinary non-retryable 5xx path.
		{name: "temporarily unavailable", body: `{"error":{"message":"service temporarily unavailable"}}`, want: false},
		{name: "try again later", body: `{"error":{"message":"busy, try again later"}}`, want: false},
		{name: "case insensitive", body: `{"error":{"message":"CHANNEL BUSY: WAITED 900MS"}}`, want: true},
		{name: "newline inside the phrase", body: "Channel\nbusy: waited 1500ms", want: true},
		// A bare "busy" also appears in prompt echoes and ordinary errors, so it
		// must not turn a plain 5xx into a replayable one.
		{name: "bare busy", body: `{"error":{"message":"the requested user is busy"}}`, want: false},
		// 429 has its own retry path and its own Retry-After semantics.
		{name: "rate limit", body: `{"error":{"message":"rate limit exceeded"}}`, want: false},
		{name: "generic server error", body: `{"error":{"message":"internal server error"}}`, want: false},
		{name: "separate json fields", body: `{"channel":"busy"}`, want: false},
		{name: "empty body", body: ``, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, classifyCapacity([]byte(tc.body)), "body=%q", tc.body)
		})
	}
}

// A capacity refusal is the one 5xx that provably executed nothing, so the
// request must fail over instead of stopping at the first busy channel.
func TestCapacityRefusalFailsOverToNextChannel(t *testing.T) {
	var calls atomic.Int32
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, busyBody)
			return
		}
		success(w)
	}, 2)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "calls=%d body=%s", calls.Load(), w.Body.String())
	require.EqualValues(t, 2, calls.Load(), "capacity 502 was not retried: calls=%d body=%s", calls.Load(), w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, "succeeded", d.Request.Status, "%+v", d)
	require.EqualValues(t, 2, len(d.Attempts), "%+v", d)
	require.EqualValues(t, "upstream_capacity_limited", d.Attempts[0].Reason, "%+v", d.Attempts[0])
	// Nothing was generated, so the first attempt must be settled at zero cost
	// instead of lingering as an unknown charge against the key budget.
	require.NotNil(t, d.Attempts[0].CostMicro, "%+v", d.Attempts[0])
	require.EqualValues(t, 0, *d.Attempts[0].CostMicro, "capacity refusal was billed: %+v", d.Attempts[0])
}

// An ordinary 502 may have reached the model, so it stays a single attempt.
func TestPlainUpstreamErrorIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":{"message":"upstream connection reset"}}`)
	}, 2)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusBadGateway, w.Code, "calls=%d body=%s", calls.Load(), w.Body.String())
	require.EqualValues(t, 1, calls.Load(), "a plain 502 was replayed: calls=%d", calls.Load())
	d := lastDetail(t, e)
	require.EqualValues(t, 1, len(d.Attempts), "%+v", d)
	require.EqualValues(t, "upstream_http_error", d.Attempts[0].Reason, "%+v", d.Attempts[0])
}

// When every candidate is out of capacity the client gets a 503 with a
// Retry-After it can act on, not a bare 502.
func TestAllCandidatesCapacityRefusalMapsTo503WithRetryAfter(t *testing.T) {
	var calls atomic.Int32
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"queue full: try again later"}}`)
	}, 3)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusServiceUnavailable, w.Code, "calls=%d body=%s", calls.Load(), w.Body.String())
	require.EqualValues(t, 3, calls.Load(), "not every candidate was tried: calls=%d", calls.Load())
	require.EqualValues(t, "5", w.Header().Get("Retry-After"), "capacity 503 lacks the fallback Retry-After")
	require.Contains(t, w.Body.String(), "上游渠道繁忙，请稍后重试")
	d := lastDetail(t, e)
	require.EqualValues(t, 3, len(d.Attempts), "%+v", d)
	require.EqualValues(t, "upstream_capacity_limited", d.Attempts[2].Reason, "%+v", d.Attempts[2])
	require.EqualValues(t, http.StatusServiceUnavailable, d.Request.HTTPStatus, "%+v", d.Request)
}

// The upstream's own Retry-After is the window the gateway cooled the channel
// for, so the client must be told the same value instead of a made-up one.
func TestCapacityRefusalForwardsUpstreamRetryAfter(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "9")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"queue full: temporarily unavailable"}}`)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusServiceUnavailable, w.Code, "%s", w.Body.String())
	require.EqualValues(t, "9", w.Header().Get("Retry-After"), "upstream Retry-After was ignored")
}

// A 429 keeps its 30s default but honours the upstream's window when sent.
func TestRateLimitRetryAfterPrefersUpstreamValue(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusTooManyRequests, w.Code, "%s", w.Body.String())
	require.EqualValues(t, "60", w.Header().Get("Retry-After"), "upstream Retry-After was ignored")
}

// Once the SSE response is committed downstream, a broken stream is not a
// capacity refusal and must never produce a second upstream call.
func TestCommittedStreamIsNotReplayed(t *testing.T) {
	var calls atomic.Int32
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"id\":\"up\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		// The connection then ends without a finish frame: the downstream
		// response is already committed, so no failover is allowed.
	}, 3)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, 1, calls.Load(), "a committed stream was replayed: status=%d calls=%d", w.Code, calls.Load())
	d := lastDetail(t, e)
	require.EqualValues(t, 1, len(d.Attempts), "a committed stream was replayed: %+v", d.Attempts)
}
