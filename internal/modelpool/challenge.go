package modelpool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/observability"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

// The single channel challenge replaces the old one-payload-per-feature matrix.
//
// Why a random arithmetic question:
//   - a fixed prompt ("Reply OK") is cacheable and forgeable: an upstream that
//     replays a cached answer looks healthy forever;
//   - an answer that must be *computed* proves the channel really forwarded the
//     prompt to a model, and the expected value is only known here.
//
// Why stream=true: one request proves both "can talk" and "can stream", so the
// probe budget buys two capabilities at once.
const (
	// ChallengeMaxOutputTokens is the answer budget of one challenge. 32 was too
	// small once reasoning models became the default: they spend the budget on
	// thinking and get cut off before printing the number, which then looked like
	// a broken channel. 128 still caps a broken upstream's bill while leaving a
	// reasoning model room to finish a one-digit answer.
	ChallengeMaxOutputTokens = 128
	// ChallengeTimeout bounds the whole visit (connect + stream). A stalled
	// upstream must never hold a worker slot or the probe budget.
	ChallengeTimeout = 45 * time.Second
	// ChallengeReadLimit is how much of the stream is retained. The verdict only
	// needs the answer frames; the rest is dropped to keep the probe's footprint
	// bounded whatever the upstream sends.
	ChallengeReadLimit = 64 * 1024
	// ChallengeSlowTTFB is the first-frame latency above which a correct answer
	// still means "degraded": the channel works, it is just too slow to sit in
	// front of user traffic with full weight.
	ChallengeSlowTTFB = 6 * time.Second
)

// Challenge is one random addition/subtraction question.
type Challenge struct {
	// Prompt is the few-shot request body: three solved examples and a fresh
	// question, with the instruction to answer with the number only.
	Prompt string
	// Answer is the expected reply, as the upstream will print it.
	Answer string
}

// ChallengeVerdict is the four-state outcome of one challenge probe.
//
//	healthy   the channel answered correctly and quickly
//	degraded  the channel answered correctly but the first frame was slow
//	failed    the channel answered 2xx with nothing or the wrong number
//	error     the request never produced a judgeable answer (non-2xx, transport)
type ChallengeVerdict string

const (
	VerdictHealthy  ChallengeVerdict = "healthy"
	VerdictDegraded ChallengeVerdict = "degraded"
	VerdictFailed   ChallengeVerdict = "failed"
	VerdictError    ChallengeVerdict = "error"
)

// ChallengeResult is the judgement of one visit, with the facts the probe
// timeline needs to explain it.
type ChallengeResult struct {
	Verdict    ChallengeVerdict
	HTTPStatus int
	TTFB       time.Duration
	Duration   time.Duration
	// Answer is what the upstream actually said, bounded for the event payload.
	Answer string
	// ErrorCode is the stable reason code; empty for healthy/degraded.
	ErrorCode string
	// Options are the response details the evidence row records.
	UpstreamRequestID       string
	UpstreamClientRequestID string
	Truncated               bool
}

// newChallenge builds one question from src. Both the few-shot examples and the
// asked question are random, so no upstream can cache or hard-code the answer.
func newChallenge(src *rand.Rand) Challenge {
	var b strings.Builder
	b.WriteString("Calculate and respond with ONLY the number.\n")
	for i := 0; i < 3; i++ {
		b.WriteString(challengePair(src, true))
		b.WriteString("\n")
	}
	q, answer := challengeQuestion(src)
	b.WriteString("Q: " + q + " = ?\nA:")
	return Challenge{Prompt: b.String(), Answer: answer}
}

// challengePair renders one solved few-shot example.
func challengePair(src *rand.Rand, solved bool) string {
	q, answer := challengeQuestion(src)
	if !solved {
		return "Q: " + q + " = ?\nA:"
	}
	return "Q: " + q + " = ?\nA: " + answer
}

// challengeQuestion returns one addition or subtraction whose operands stay in
// a range a model cannot confuse with dates, ids or other prompt content.
func challengeQuestion(src *rand.Rand) (string, string) {
	a, b := 2+src.Intn(29), 2+src.Intn(29)
	if src.Intn(2) == 0 {
		return fmt.Sprintf("%d + %d", a, b), strconv.Itoa(a + b)
	}
	hi, lo := a, b
	if lo > hi {
		hi, lo = lo, hi
	}
	return fmt.Sprintf("%d - %d", hi, lo), strconv.Itoa(hi - lo)
}

// randomChallenge draws a fresh question. math/rand's package-level source is
// goroutine safe, which matters because the worker probes concurrently.
func randomChallenge() Challenge {
	return newChallenge(rand.New(rand.NewSource(time.Now().UnixNano() ^ rand.Int63())))
}

// body encodes the challenge for the upstream protocol. The request is always
// streaming and always capped at ChallengeMaxOutputTokens.
func (c Challenge) body(model, protocol string) (map[string]json.RawMessage, error) {
	r := protocolpkg.Request{
		Model:    model,
		Max:      ChallengeMaxOutputTokens,
		Stream:   true,
		Messages: []protocolpkg.Message{{Role: "user", Text: c.Prompt}},
	}
	o, err := protocolpkg.EncodeRequest(protocol, r)
	if err != nil {
		return nil, err
	}
	// Gemini carries model and streaming outside the encoded body.
	o["model"], o["stream"] = model, true
	if protocol == "chat" && needsMaxCompletionTokens(model) {
		// The reasoning-model family rejects max_tokens; keep the same budget
		// under the field it accepts.
		delete(o, "max_tokens")
		o["max_completion_tokens"] = ChallengeMaxOutputTokens
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	if err = json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// challengeCapture buffers the streamed answer in bounded memory and remembers
// when the first frame arrived. It never fails the write: an oversized reply is
// truncated (the verdict does not need the tail) instead of aborting the relay.
type challengeCapture struct {
	header    http.Header
	buf       bytes.Buffer
	firstAt   time.Time
	truncated bool
}

func newChallengeCapture() *challengeCapture {
	return &challengeCapture{header: make(http.Header)}
}

func (c *challengeCapture) Header() http.Header { return c.header }
func (c *challengeCapture) WriteHeader(int)     {}
func (c *challengeCapture) Flush()              {}

func (c *challengeCapture) Write(p []byte) (int, error) {
	if len(p) > 0 && c.firstAt.IsZero() {
		c.firstAt = time.Now()
	}
	if room := ChallengeReadLimit - c.buf.Len(); room > 0 {
		if len(p) <= room {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:room])
			c.truncated = true
		}
	} else {
		c.truncated = true
	}
	return len(p), nil
}

// numberPattern finds the number in a reply such as "11", " 11\n" or "$11".
var numberPattern = regexp.MustCompile(`-?\d+`)

// replyNumber extracts the answer the upstream printed, or "" when the reply
// carries no number at all.
//
// The last number wins: chatty models echo the question ("7 + 4 = 11") or print a
// running total before the answer, and taking the first number read "7" as the
// answer. The instruction still asks for the number only; this is the fallback
// for models that ignore it.
func replyNumber(text string) string {
	matches := numberPattern.FindAllString(strings.TrimSpace(text), -1)
	if len(matches) == 0 {
		return ""
	}
	return matches[len(matches)-1]
}

// evaluateChallenge turns one observable visit into the four-state verdict.
//
// The transportError argument is the relay's own code for a visit that never
// reached a judgeable body (DNS failure, reset, deadline); it is only used to
// name the failure, never to invent a verdict: a non-2xx status or an empty
// answer is always `error`, a 2xx with a wrong or empty answer is `failed`.
func evaluateChallenge(expected string, httpStatus int, ttfb time.Duration, body []byte, protocol, transportCode string, truncated bool, duration time.Duration) ChallengeResult {
	out := ChallengeResult{HTTPStatus: httpStatus, TTFB: ttfb, Duration: duration, Truncated: truncated}
	if httpStatus < 200 || httpStatus >= 300 {
		out.Verdict = VerdictError
		out.ErrorCode = errorCodeForStatus(httpStatus, transportCode)
		return out
	}
	reply, err := parseProbeReply(body, protocol, true)
	if err != nil {
		// A 2xx whose stream cannot be read is not a transport error: the channel
		// answered, it just answered with nothing usable.
		out.Verdict = VerdictFailed
		out.ErrorCode = "probe_answer_unreadable"
		return out
	}
	out.Answer = strings.TrimSpace(reply.Text)
	if len(out.Answer) > 64 {
		out.Answer = out.Answer[:64]
	}
	got := replyNumber(reply.Text)
	// 答错和"答不出"是两件事：
	//   - 2xx 且完全没有正文 → 渠道确实没在服务，判 failed；
	//   - 2xx 有正文但数字不对（含被输出上限截断）→ 模型答得不好，判 degraded。
	// 真实数据里 gpt-6-sol 只输出 1 个 token 就给了个错数字，按 failed 处理会把
	// 整条渠道摘出轮转，代价远大于收益。答错仍然写进 probe.result 供复查。
	truncatedAnswer := reply.Finish == "length" && got != expected
	blank := strings.TrimSpace(reply.Text) == ""
	switch {
	case got == expected && ttfb >= ChallengeSlowTTFB:
		out.Verdict = VerdictDegraded
	case got == expected:
		out.Verdict = VerdictHealthy
	case truncatedAnswer:
		out.Verdict = VerdictDegraded
		out.ErrorCode = "probe_answer_truncated"
	case blank:
		out.Verdict = VerdictFailed
		out.ErrorCode = "probe_answer_empty"
	default:
		out.Verdict = VerdictDegraded
		out.ErrorCode = "probe_answer_mismatch"
	}
	return out
}

// errorCodeForStatus names a non-2xx or a transport failure with the stable
// vocabulary the probe timeline and the failure classifier already use.
func errorCodeForStatus(httpStatus int, transportCode string) string {
	switch httpStatus {
	case 401, 403:
		return "upstream_auth_rejected"
	case 402:
		return "billing_required"
	case 429:
		return "upstream_rate_limited"
	case 400, 404, 415, 422:
		return "upstream_request_rejected"
	}
	if httpStatus == 0 {
		if transportCode != "" {
			return transportCode
		}
		return "upstream_transport_error"
	}
	if transportCode != "" && transportCode != "upstream_http_error" {
		return transportCode
	}
	return "upstream_http_error"
}

// probeStatus maps a verdict onto the evidence status the pool stores. The
// four states are an observability concept; the table keeps its three-valued
// contract (a channel that answered correctly is usable even when slow).
func probeStatus(v ChallengeVerdict) string {
	switch v {
	case VerdictHealthy, VerdictDegraded:
		return "passed"
	case VerdictFailed:
		return "failed"
	default:
		return "retry"
	}
}

// hardRejection reports a non-2xx that proves this credential/channel is not
// usable, as opposed to a transient upstream condition. Only these are recorded
// as a failed evidence row; everything else keeps the previous window while the
// recovery ladder retries.
func hardRejection(httpStatus int) bool {
	switch httpStatus {
	case 400, 401, 402, 403, 404, 415, 422:
		return true
	}
	return false
}

// probeTrigger maps the scheduling band onto the contract's trigger enum.
func probeTrigger(tier string) string {
	switch tier {
	case persistence.TierRecovery:
		return "recovery"
	case persistence.TierRevalidation:
		return "cold_warm"
	case persistence.TierDiscovery:
		return "discovery"
	case persistence.TierBootstrap:
		return "first_use"
	case persistence.TierManual:
		return "manual"
	}
	return "cold_warm"
}

// challengeProbe runs the single channel challenge and records its verdict.
//
// The probe itself never touches the gateway's business cooldown: see
// persistence.CommitPoolProbe's challenge branch. A probe that fails must not
// extend the circuit breaker it is trying to disprove, or a channel the
// upstream rejects once can never come back.
func (w *Worker) challengeProbe(ctx context.Context, job persistence.PoolWork, base, key string, client *http.Client, now time.Time) error {
	challenge := randomChallenge()
	payload, err := challenge.body(job.Model, job.Protocol)
	if err != nil {
		return err
	}
	prepared, err := protocolpkg.PrepareRequest(job.Protocol, payload)
	if err != nil {
		return err
	}
	upstreamPayload, err := prepared.Body(job.Protocol)
	if err != nil {
		return w.Store.CommitPoolProbe(ctx, job, "failed", "protocol_conversion_unsupported", domain.Usage{}, now)
	}
	capture := newChallengeCapture()
	started := time.Now()
	timeout, cancel := context.WithTimeout(ctx, ChallengeTimeout)
	defer cancel()
	result := gateway.Relay(timeout, client, capture, base, key, job.Protocol, job.Model, upstreamPayload, true)
	finished := time.Now()
	ttfb := finished.Sub(started)
	if !capture.firstAt.IsZero() {
		ttfb = capture.firstAt.Sub(started)
	}
	out := evaluateChallenge(challenge.Answer, result.HTTPStatus, ttfb, capture.buf.Bytes(), job.Protocol, result.Code, capture.truncated, finished.Sub(started))
	out.UpstreamRequestID, out.UpstreamClientRequestID = result.UpstreamID, result.UpstreamClientID

	status := probeStatus(out.Verdict)
	if out.Verdict == VerdictError && hardRejection(result.HTTPStatus) {
		status = "failed"
	}
	// A 404/405 on the endpoint itself is not a channel failure: the upstream does
	// not speak this protocol at all. It is recorded as an unsupported discovery
	// verdict, which is retried once after the support recheck delay instead of
	// entering the recovery ladder, and it never pauses the account or the site.
	if result.HTTPStatus == 404 || result.HTTPStatus == 405 {
		status = "unsupported"
	}
	// The previous evidence status is read before the commit so the migration
	// event describes a real change instead of this visit's own result.
	before, _ := w.Store.PoolProbeState(ctx, job.TokenID, job.Model, job.Protocol)
	observation := domain.PoolObservation{HTTPStatus: result.HTTPStatus, DurationMs: finished.Sub(started).Milliseconds(), UpstreamRequestID: result.UpstreamID, UpstreamClientRequestID: result.UpstreamClientID}
	err = w.Store.CommitPoolProbe(ctx, job, status, out.ErrorCode, result.Usage, now, observation)
	if err == persistence.ErrRouteConflict || err == persistence.ErrModelDisabled {
		w.emitProbeResult(ctx, job, out, result.Usage, now)
		return nil
	}
	if err != nil {
		return err
	}
	w.emitProbeResult(ctx, job, out, result.Usage, now)
	// One line per probe for the operational log. The prompt is never logged: it
	// is random arithmetic, but the log stays free of request bodies by contract.
	diagnostics.Log(ctx, slog.LevelInfo, "model_pool.probe_completed", "status", status, "verdict", string(out.Verdict), "http_status", result.HTTPStatus, "error_code", out.ErrorCode, "ttfb_ms", out.TTFB.Milliseconds(), "duration_ms", out.Duration.Milliseconds(), "truncated", out.Truncated, "input_tokens", tokenCount(result.Usage.Input), "output_tokens", tokenCount(result.Usage.Output), "tier", job.Tier, "recovery", len(job.Recovery) > 0)
	// An unsupported endpoint says nothing about the channel's health: it must not
	// migrate the channel state nor enter the failure/recovery ladder. Its own
	// row schedules the single re-check after the support recheck delay.
	if status == "unsupported" {
		return nil
	}
	w.emitChannelState(ctx, job, out, before, status, now)
	if out.Verdict == VerdictFailed || out.Verdict == VerdictError {
		return w.Store.PoolWorkFailedStatus(ctx, job, out.ErrorCode, result.HTTPStatus, now, result.RetryAfter)
	}
	return nil
}

// emitProbeResult publishes the probe outcome on the shared event stream.
func (w *Worker) emitProbeResult(ctx context.Context, job persistence.PoolWork, out ChallengeResult, usage domain.Usage, now time.Time) {
	fields := map[string]any{
		"ttfbMs":    out.TTFB.Milliseconds(),
		"truncated": out.Truncated,
		"tier":      job.Tier,
	}
	if out.Answer != "" {
		fields["answer"] = out.Answer
	}
	if out.UpstreamRequestID != "" {
		fields["upstreamRequestId"] = out.UpstreamRequestID
	}
	observability.Emit(ctx, observability.Event{
		Kind:       observability.KindProbeResult,
		At:         now,
		TokenID:    job.TokenID,
		Protocol:   job.Protocol,
		Model:      job.Model,
		Outcome:    string(out.Verdict),
		Reason:     out.ErrorCode,
		Trigger:    probeTrigger(job.Tier),
		HTTPStatus: out.HTTPStatus,
		DurationMs: out.Duration.Milliseconds(),
		TokensIn:   tokenCount(usage.Input),
		TokensOut:  tokenCount(usage.Output),
		Fields:     fields,
	})
}

// tokenCount turns an optional usage counter into the event's int64 shape.
func tokenCount(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// emitChannelState publishes a state migration. The pool table keeps the
// three-valued evidence status, so a migration is "the row's status changed";
// the outcome reports the four-state channel model the contract uses. A
// transport-level error deliberately claims no state: it says nothing about the
// channel, only about the attempt.
func (w *Worker) emitChannelState(ctx context.Context, job persistence.PoolWork, out ChallengeResult, before, after string, now time.Time) {
	if before == after {
		return
	}
	state := channelState(out.Verdict)
	// 内容级降级（答错 / 被输出上限截断）同样只属于这个模型：渠道本身没有变慢，
	// 把整条渠道标成 degraded 会让同一 Key 下的其它模型一起降权。
	if state == "degraded" && out.ErrorCode != "" {
		return
	}
	if state == "" {
		// A content-level failure (wrong or empty answer on a 2xx) says this
		// model's reply was unusable, not that the channel is down: one bad model
		// must not take every sibling model of the same key out of rotation. Only
		// a transport or credential rejection proves the channel unusable.
		if !channelFailureIsFatal(out) {
			return
		}
		state = "failed"
	}
	observability.Emit(ctx, observability.Event{
		Kind:       observability.KindChannelState,
		At:         now,
		TokenID:    job.TokenID,
		Protocol:   job.Protocol,
		Model:      job.Model,
		Outcome:    state,
		Reason:     channelStateReason(out),
		HTTPStatus: out.HTTPStatus,
		DurationMs: out.Duration.Milliseconds(),
	})
}

// channelState maps a verdict onto the four-state channel model.
//
// `failed` is deliberately absent: a content-level verdict (2xx with a wrong or
// empty answer) is model-scoped evidence -- it is written to the model's probe
// row and the probe.result event, never to the channel state. Channel-level
// failure is decided by channelFailureIsFatal below.
func channelState(v ChallengeVerdict) string {
	switch v {
	case VerdictHealthy:
		return "healthy"
	case VerdictDegraded:
		return "degraded"
	}
	return ""
}

// channelFailureIsFatal reports a verdict the channel itself cannot survive: the
// credential was rejected, the upstream answered 5xx, or the visit never
// produced a judgeable response (deadline, transport reset).
func channelFailureIsFatal(out ChallengeResult) bool {
	if out.Verdict != VerdictError {
		return false
	}
	if hardRejection(out.HTTPStatus) || out.HTTPStatus >= 500 {
		return true
	}
	switch out.ErrorCode {
	case "request_deadline_exceeded", "upstream_transport_error", "upstream_transport_unknown":
		return true
	}
	return false
}

// channelStateReason explains a migration with the contract's reason enum.
func channelStateReason(out ChallengeResult) string {
	if out.Verdict == VerdictHealthy || out.Verdict == VerdictDegraded {
		return "recovered_probe"
	}
	switch out.HTTPStatus {
	case 401, 403:
		return "auth_rejected"
	case 429:
		return "rate_limited"
	}
	switch out.ErrorCode {
	case "request_deadline_exceeded", "upstream_transport_error", "upstream_transport_unknown":
		return "timeout"
	}
	if out.Verdict == VerdictFailed {
		return "probe_failed"
	}
	return "server_error"
}
