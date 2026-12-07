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
	require.EqualValues(t, 128, ChallengeMaxOutputTokens, "推理模型需要足够的输出预算才能打印答案")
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
	// 推理模型把输出预算花在思考上，被截断时往往已经算出一个中间值。
	truncated := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"29\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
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
		{name: "wrong number", status: 200, ttfb: 900 * time.Millisecond, body: wrong, verdict: VerdictDegraded, errorCode: "probe_answer_mismatch", wantAnswer: "12"},
		{name: "truncated by the output cap", status: 200, ttfb: 900 * time.Millisecond, body: truncated, verdict: VerdictDegraded, errorCode: "probe_answer_truncated", wantAnswer: "29"},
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
	}
	// A slow answer is still usable evidence; a wrong one is not.
	require.Equal(t, "passed", probeStatus(VerdictDegraded))
	require.Equal(t, "passed", probeStatus(VerdictHealthy))
	require.Equal(t, "failed", probeStatus(VerdictFailed))
	require.Equal(t, "retry", probeStatus(VerdictError))
}

// 渠道状态只回答"这条渠道还能不能用"。一个模型的回答不合预期属于模型级证据，
// 不足以把同一 Key 下所有模型一起摘出轮转——真实数据里 gpt-6-sol 答错一次就把
// 整条 chat 渠道标成 failed，正是这条规则要防的事。
func TestChannelStateIgnoresContentLevelFailures(t *testing.T) {
	require.Empty(t, channelState(VerdictFailed), "a wrong answer must not migrate the channel state")
	require.Equal(t, "healthy", channelState(VerdictHealthy))
	require.Equal(t, "degraded", channelState(VerdictDegraded))

	contentFailure := ChallengeResult{Verdict: VerdictFailed, HTTPStatus: 200, ErrorCode: "probe_answer_mismatch"}
	require.False(t, channelFailureIsFatal(contentFailure), "内容级失败不是渠道级失败")
	require.False(t, channelFailureIsFatal(ChallengeResult{Verdict: VerdictFailed, HTTPStatus: 200, ErrorCode: "probe_answer_truncated"}))

	for _, fatal := range []ChallengeResult{
		{Verdict: VerdictError, HTTPStatus: 401, ErrorCode: "upstream_auth_rejected"},
		{Verdict: VerdictError, HTTPStatus: 503, ErrorCode: "upstream_http_error"},
		{Verdict: VerdictError, ErrorCode: "request_deadline_exceeded"},
	} {
		require.True(t, channelFailureIsFatal(fatal), "渠道级失败必须迁移状态：%+v", fatal)
	}
	// 429 是"现在很忙"，不是"渠道坏了"：闸门由冷却与限速处理，别把状态翻成 failed。
	require.False(t, channelFailureIsFatal(ChallengeResult{Verdict: VerdictError, HTTPStatus: 429, ErrorCode: "upstream_rate_limited"}))
}

// 模型经常把题目复述一遍再作答，取第一个数字会把题面当成答案。
func TestReplyNumberTakesTheLastNumber(t *testing.T) {
	require.Equal(t, "11", replyNumber("7 + 4 = 11"))
	require.Equal(t, "11", replyNumber(" 11\n"))
	require.Equal(t, "-3", replyNumber("the answer is -3"))
	require.Equal(t, "", replyNumber("no digits here"))
}

// A reply that never stops is cut off at the read limit instead of growing the
// probe's memory footprint.
func TestChallengeCaptureIsBounded(t *testing.T) {	capture := newChallengeCapture()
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
	// 答错是"模型答得不好"，不是"渠道坏了"：判 degraded、不迁移渠道状态。
	require.NoError(t, worker.Tick(ctx, now.Add(time.Minute)))
	flushEvents(t)
	results := sink.byKind(observability.KindProbeResult)
	require.Len(t, results, 1, "the probe did not publish probe.result: %v", results)
	require.Equal(t, "degraded", results[0].Outcome)
	require.Equal(t, "probe_answer_mismatch", results[0].Reason)
	require.Equal(t, "discovery", results[0].Trigger)
	require.EqualValues(t, 200, results[0].HTTPStatus)
	states := sink.byKind(observability.KindChannelState)
	require.Empty(t, states, "一个模型答错不应把整条渠道标成 failed：%v", states)
}

// 渠道级失败（凭证被拒）仍然要迁移状态，并在恢复后迁回来。
func TestChallengePublishesChannelStateOnCredentialFailure(t *testing.T) {
	sink := captureEvents(t)
	var unauthorized atomic.Bool
	unauthorized.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"m"}]}`)
			return
		}
		if unauthorized.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"message":"invalid key"}}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		answer, challenge := challengeExpectedAnswer(raw)
		if !challenge {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
			return
		}
		writeChallengeStream(w, "chat", answer)
	}))
	defer upstream.Close()

	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "events-auth.db"), vault)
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
	require.NoError(t, worker.Tick(ctx, now.Add(time.Minute)))
	flushEvents(t)
	results := sink.byKind(observability.KindProbeResult)
	require.Len(t, results, 1, "the probe did not publish probe.result: %v", results)
	require.Equal(t, "error", results[0].Outcome)
	require.Equal(t, "upstream_auth_rejected", results[0].Reason)
	states := sink.byKind(observability.KindChannelState)
	require.Len(t, states, 1, "凭证被拒必须迁移渠道状态：%v", states)
	require.Equal(t, "failed", states[0].Outcome)
	require.Equal(t, "auth_rejected", states[0].Reason)

	// 凭证修好后，恢复探测通过，状态迁回 healthy。
	unauthorized.Store(false)
	require.NoError(t, worker.Tick(ctx, now.Add(20*time.Minute)))
	flushEvents(t)
	results = sink.byKind(observability.KindProbeResult)
	require.Len(t, results, 2, "the recovery probe published no result: %v", results)
	require.Equal(t, "healthy", results[1].Outcome)
	require.Equal(t, "recovery", results[1].Trigger)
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
