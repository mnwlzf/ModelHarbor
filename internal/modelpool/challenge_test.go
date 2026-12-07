package modelpool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// captureSink records the events the probe pipeline publishes, so a test can
// assert on the observation contract instead of on internal state.
type captureSink struct {
	mu     sync.Mutex
	events []observability.Event
}

func (c *captureSink) WriteBatch(_ context.Context, events []observability.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, events...)
	return nil
}

func (c *captureSink) byKind(kind string) []observability.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []observability.Event{}
	for _, e := range c.events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// captureEvents installs a sink for the duration of one test.
func captureEvents(t *testing.T) *captureSink {
	t.Helper()
	sink := &captureSink{}
	observability.Register(sink)
	t.Cleanup(func() {
		_ = observability.Flush(context.Background())
		observability.Close()
	})
	return sink
}

// flushEvents waits until the sink has received every queued event.
func flushEvents(t *testing.T) {
	t.Helper()
	require.NoError(t, observability.Flush(context.Background()))
}

// challengeBody decodes one encoded challenge body.
func challengeBody(t *testing.T, payload map[string]json.RawMessage) map[string]any {
	t.Helper()
	var out = map[string]any{}
	for k, v := range payload {
		var decoded any
		require.NoError(t, json.Unmarshal(v, &decoded), "field %s", k)
		out[k] = decoded
	}
	return out
}

// The probe request is fixed in exactly four ways: a random arithmetic
// question, stream=true, max_tokens=32 and the "number only" instruction. Every
// upstream protocol must carry all four.
func TestChallengeBodyIsRandomStreamedAndTiny(t *testing.T) {
	src := rand.New(rand.NewSource(7))
	first := newChallenge(src)
	second := newChallenge(src)
	require.NotEqual(t, first.Prompt, second.Prompt, "the challenge is not random")
	require.NotEqual(t, first.Answer, second.Answer)

	for _, protocol := range []string{"chat", "messages", "responses", "gemini"} {
		payload, err := first.body("model-x", protocol)
		require.NoError(t, err, protocol)
		body := challengeBody(t, payload)
		require.EqualValues(t, true, body["stream"], "%s: stream must be true", protocol)
		require.EqualValues(t, "model-x", body["model"], "%s: model", protocol)
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		answer, ok := challengeExpectedAnswer(raw)
		require.True(t, ok, "%s: challenge prompt missing", protocol)
		require.Equal(t, first.Answer, answer, "%s: prompt does not ask the answer the verdict expects", protocol)
		encoded := string(raw)
		require.Contains(t, encoded, "ONLY the number", "%s: instruction missing", protocol)
		if protocol == "chat" || protocol == "messages" {
			require.EqualValues(t, ChallengeMaxOutputTokens, body["max_tokens"], "%s: max_tokens", protocol)
		}
		if protocol == "responses" {
			require.EqualValues(t, ChallengeMaxOutputTokens, body["max_output_tokens"], "%s: max_output_tokens", protocol)
		}
		if protocol == "gemini" {
			config, ok := body["generationConfig"].(map[string]any)
			require.True(t, ok, "gemini generationConfig missing")
			require.EqualValues(t, ChallengeMaxOutputTokens, config["maxOutputTokens"], "gemini maxOutputTokens")
		}
	}
	require.EqualValues(t, 32, ChallengeMaxOutputTokens)
	require.EqualValues(t, 45*time.Second, ChallengeTimeout)
	require.EqualValues(t, 64*1024, ChallengeReadLimit)
	require.EqualValues(t, 6*time.Second, ChallengeSlowTTFB)
}

// The four verdicts, each with the fact that distinguishes it.
func TestChallengeVerdicts(t *testing.T) {
	answer := "11"
	correct := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"11\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	wrong := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"12\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	empty := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"   \"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	cases := []struct {
		name       string
		status     int
		ttfb       time.Duration
		body       []byte
		code       string
		verdict    ChallengeVerdict
		errorCode  string
		wantAnswer string
	}{
		{name: "correct and fast", status: 200, ttfb: 900 * time.Millisecond, body: correct, verdict: VerdictHealthy},
		{name: "correct but slow", status: 200, ttfb: ChallengeSlowTTFB, body: correct, verdict: VerdictDegraded},
		{name: "correct but far too slow", status: 200, ttfb: 20 * time.Second, body: correct, verdict: VerdictDegraded},
		{name: "wrong number", status: 200, ttfb: 900 * time.Millisecond, body: wrong, verdict: VerdictFailed, errorCode: "probe_answer_mismatch", wantAnswer: "12"},
		{name: "empty answer", status: 200, ttfb: 900 * time.Millisecond, body: empty, verdict: VerdictFailed, errorCode: "probe_answer_empty"},
		{name: "unreadable stream", status: 200, ttfb: 900 * time.Millisecond, body: []byte("not an event stream"), verdict: VerdictFailed, errorCode: "probe_answer_unreadable"},
		{name: "server error", status: 503, code: "upstream_http_error", verdict: VerdictError, errorCode: "upstream_http_error"},
		{name: "auth rejected", status: 401, code: "upstream_auth_rejected", verdict: VerdictError, errorCode: "upstream_auth_rejected"},
		{name: "rate limited", status: 429, code: "upstream_rate_limited", verdict: VerdictError, errorCode: "upstream_rate_limited"},
		{name: "transport failure", status: 0, code: "request_deadline_exceeded", verdict: VerdictError, errorCode: "request_deadline_exceeded"},
	}
	for _, c := range cases {
		got := evaluateChallenge(answer, c.status, c.ttfb, c.body, "chat", c.code, false, c.ttfb+time.Millisecond)
		require.Equal(t, c.verdict, got.Verdict, c.name)
		require.Equal(t, c.errorCode, got.ErrorCode, c.name)
		if c.wantAnswer != "" {
			require.Equal(t, c.wantAnswer, got.Answer, c.name)
		}
		if c.verdict == VerdictDegraded {
			require.Empty(t, got.ErrorCode, "a slow channel is not an error")
		}
	}
	// A slow answer is still usable evidence; a wrong one is not.
	require.Equal(t, "passed", probeStatus(VerdictDegraded))
	require.Equal(t, "passed", probeStatus(VerdictHealthy))
	require.Equal(t, "failed", probeStatus(VerdictFailed))
	require.Equal(t, "retry", probeStatus(VerdictError))
}

// A reply that never stops is cut off at the read limit instead of growing the
// probe's memory footprint.
func TestChallengeCaptureIsBounded(t *testing.T) {
	capture := newChallengeCapture()
	chunk := make([]byte, 4096)
	for i := 0; i < 40; i++ {
		n, err := capture.Write(chunk)
		require.NoError(t, err)
		require.Equal(t, len(chunk), n, "a truncated capture must not fail the relay")
	}
	require.True(t, capture.truncated, "the capture did not report truncation")
	require.LessOrEqual(t, capture.buf.Len(), ChallengeReadLimit)
	require.False(t, capture.firstAt.IsZero(), "the first frame time was not recorded")
}

// Every probe publishes probe.result, and a state migration publishes
// channel.state; both carry the contract's outcome/reason/trigger enums.
func TestChallengePublishesProbeResultAndChannelState(t *testing.T) {
	sink := captureEvents(t)
	var wrong atomic.Bool
	wrong.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"m"}]}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		answer, challenge := challengeExpectedAnswer(raw)
		if !challenge {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
			return
		}
		if wrong.Load() {
			answer = "99999"
		}
		writeChallengeStream(w, "chat", answer)
	}))
	defer upstream.Close()

	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "events.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx, now := context.Background(), time.Now().Truncate(time.Second)
	site, err := s.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "key", "upstream-secret", true)
	require.NoError(t, err)
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339)}))
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.Enabled, cfg.AutoProbe, cfg.Protocols = true, true, []string{"chat"}
	cfg.RefreshMinutes = 1440
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))

	worker := New(s)
	require.NoError(t, worker.Tick(ctx, now))
	// A wrong answer is a failed probe, not an error.
	require.NoError(t, worker.Tick(ctx, now.Add(time.Minute)))
	flushEvents(t)
	results := sink.byKind(observability.KindProbeResult)
	require.Len(t, results, 1, "the probe did not publish probe.result: %v", results)
	require.Equal(t, "failed", results[0].Outcome)
	require.Equal(t, "probe_answer_mismatch", results[0].Reason)
	require.Equal(t, "discovery", results[0].Trigger)
	require.EqualValues(t, 200, results[0].HTTPStatus)
	states := sink.byKind(observability.KindChannelState)
	require.Len(t, states, 1, "the failed probe did not publish channel.state: %v", states)
	require.Equal(t, "failed", states[0].Outcome)
	require.Equal(t, "probe_failed", states[0].Reason)

	// The channel recovers on a later probe: the migration is reported and the
	// evidence turns usable again.
	wrong.Store(false)
	require.NoError(t, worker.Tick(ctx, now.Add(20*time.Minute)))
	flushEvents(t)
	results = sink.byKind(observability.KindProbeResult)
	require.Len(t, results, 2, "the second probe published no result: %v", results)
	require.Equal(t, "healthy", results[1].Outcome)
	require.Empty(t, results[1].Reason)
	require.Equal(t, "recovery", results[1].Trigger)
	require.Greater(t, results[1].TokensIn, int64(0), "the probe did not report its token usage")
	states = sink.byKind(observability.KindChannelState)
	require.Len(t, states, 2, "the recovery migration was not published: %v", states)
	require.Equal(t, "healthy", states[1].Outcome)
	require.Equal(t, "recovered_probe", states[1].Reason)
}

// The worker must not open more than maxConcurrentProbes visits at once: a
// site-wide outage would otherwise turn the recovery lane into a burst.
func TestProbeConcurrencyIsCapped(t *testing.T) {
	slots := newProbeSlots(maxConcurrentProbes)
	ctx := context.Background()
	for i := 0; i < maxConcurrentProbes; i++ {
		require.NoError(t, slots.acquire(ctx))
	}
	require.Equal(t, maxConcurrentProbes, slots.inFlight())
	blocked, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, slots.acquire(blocked), context.DeadlineExceeded, "a fourth probe was admitted")
	slots.release()
	require.NoError(t, slots.acquire(ctx), "releasing a slot did not admit the waiter")
	require.Equal(t, maxConcurrentProbes, slots.inFlight())
}

// maxConcurrentProbes must hold for the real dispatch path too.
func TestWorkerRunsAtMostThreeProbesAtOnce(t *testing.T) {
	var inFlight, peak atomic.Int32
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			body := `{"data":[`
			for i := 0; i < 5; i++ {
				if i > 0 {
					body += ","
				}
				body += fmt.Sprintf(`{"id":"model-%d"}`, i)
			}
			body += `]}`
			io.WriteString(w, body)
			return
		}
		current := inFlight.Add(1)
		for {
			old := peak.Load()
			if current <= old || peak.CompareAndSwap(old, current) {
				break
			}
		}
		<-release
		inFlight.Add(-1)
		raw, _ := io.ReadAll(r.Body)
		if answer, challenge := challengeExpectedAnswer(raw); challenge {
			writeChallengeStream(w, "chat", answer)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	})
	// One server per key: the per-origin pacing gate deliberately serialises the
	// keys that share an origin, so only distinct origins can fill the slots.
	servers := make([]*httptest.Server, 5)
	for i := range servers {
		servers[i] = httptest.NewServer(handler)
		defer servers[i].Close()
	}

	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "concurrency.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx, now := context.Background(), time.Now()
	rate := 1.0
	tokens := []int64{}
	for i := range servers {
		site, e := s.CreateSite(ctx, domain.Site{Name: fmt.Sprintf("mock-%d", i), Platform: "sub2api", BaseURL: servers[i].URL, Enabled: true})
		require.NoError(t, e)
		account, e := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: fmt.Sprintf("a%d", i), Enabled: true}, "")
		require.NoError(t, e)
		token, e := s.CreateAccountToken(ctx, account, fmt.Sprintf("k%d", i), "upstream-secret", true)
		require.NoError(t, e)
		require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339)}))
		cfg, e := s.PoolConfig(ctx, token)
		require.NoError(t, e)
		cfg.Enabled, cfg.AutoProbe, cfg.Protocols = true, true, []string{"chat"}
		cfg.RefreshMinutes = 1440
		require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
		tokens = append(tokens, token)
	}
	worker := New(s)
	// First tick reads every key's catalog (the /v1/models path never blocks).
	require.NoError(t, worker.Tick(ctx, now))
	require.Zero(t, inFlight.Load())

	done := make(chan error, 1)
	go func() { done <- worker.Tick(ctx, now.Add(2*time.Minute)) }()
	// Give the dispatch loop long enough to start every probe it is allowed to.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && inFlight.Load() < int32(maxConcurrentProbes) {
		time.Sleep(10 * time.Millisecond)
	}
	require.EqualValues(t, maxConcurrentProbes, inFlight.Load(), "the worker did not fill its slots")
	time.Sleep(100 * time.Millisecond)
	close(release)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "tick did not finish")
	}
	require.LessOrEqual(t, peak.Load(), int32(maxConcurrentProbes), "concurrency cap exceeded: %d", peak.Load())
	require.Len(t, tokens, 5)
}
