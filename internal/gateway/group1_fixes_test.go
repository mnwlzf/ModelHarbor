package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// P0-2: the rate window is counted inside the admission transaction, so a burst
// of concurrent requests cannot all observe the pre-burst count.
func TestConcurrentAdmissionsRespectRpm(t *testing.T) {
	e, _, route, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("admission contacted upstream") }, 1)
	ctx := context.Background()
	p, _, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "rpm-race", RouteIDs: []int64{route.ID}, MaxRpm: 1})
	require.NoError(t, err)
	var admitted int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			request := domain.ProxyRequest{ID: fmt.Sprintf("rpm-%d", i), KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			if err := e.Admit(ctx, p, request); err == nil {
				atomic.AddInt32(&admitted, 1)
			}
		}(i)
	}
	wg.Wait()
	require.EqualValues(t, 1, admitted, "admitted %d requests with MaxRpm=1", admitted)
}

// P0-4: until_at is RFC3339Nano with variable-arity fractions. A live cooldown
// carrying fractional seconds must block, and an expired whole-second one must
// not: both were misclassified by a string comparison.
func TestAttemptRecheckComparesCooldownInstants(t *testing.T) {
	e, _, route, tokens := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("recheck contacted upstream") }, 1)
	ctx := context.Background()
	p, _, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "cooldown", RouteIDs: []int64{route.ID}})
	require.NoError(t, err)
	channel := route.Channels[0]
	record := func(tag string) error {
		t.Helper()
		request := domain.ProxyRequest{ID: tag, KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		request.AttemptCount = 1
		require.NoError(t, e.Store.BeginProxyRequest(ctx, request))
		attempt := domain.ProxyAttempt{RequestID: tag, Sequence: 1, AccountID: channel.AccountID, TokenID: tokens[0], ChannelID: channel.ID, UpstreamModel: channel.UpstreamModel, Protocol: "chat", UpstreamProtocol: "chat", Status: "running"}
		return e.Store.RecordAttemptStart(ctx, request, attempt, 0)
	}
	scope := "channel:" + itoa(channel.ID)
	setCooldown := func(until string) {
		t.Helper()
		if _, err := e.Store.DB.Exec(`INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?) ON CONFLICT(scope) DO UPDATE SET until_at=excluded.until_at`, scope, until, "upstream_temporary_failure"); err != nil {
			require.NoError(t, err)
		}
	}
	setCooldown(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	if err := record("expired-whole-second"); err != nil {
		require.NoError(t, err, "expired whole-second cooldown still blocked: %v", err)
	}
	setCooldown(time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano))
	if err := record("live-fractional"); !isStale(err) {
		require.True(t, isStale(err), "live fractional cooldown accepted: %v", err)
	}
}

// P1-7: Gemini ends content at finishReason but its usageMetadata arrives in a
// trailing frame, and FINISH_REASON_UNSPECIFIED must not end the stream.
func TestGeminiStreamKeepsTrailingUsageAndIgnoresUnspecifiedFinish(t *testing.T) {
	body := strings.Join([]string{
		`data: {"candidates":[{"content":{"parts":[{"text":"he"}]},"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`,
		`data: {"candidates":[{"content":{"parts":[{"text":"llo"}]},"finishReason":"STOP"}]}`,
		`data: {"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2}}`,
		"",
	}, "\n\n")
	result := relayForTest(t, "gemini", true, body)
	require.EqualValues(t, "succeeded", result.Status, "status=%s code=%s", result.Status, result.Code)
	require.EqualValues(t, "", result.Code, "status=%s code=%s", result.Status, result.Code)
	require.NotNil(t, result.Usage.Output, "trailing usage dropped: %+v", result.Usage)
	require.EqualValues(t, 2, *result.Usage.Output, "trailing usage dropped: %+v", result.Usage)
}

// P1-11: a JSON null candidate passed the non-stream envelope check and turned
// into an empty successful reply.
func TestNullGeminiCandidateIsRejected(t *testing.T) {
	result := relayForTest(t, "gemini", false, `{"candidates":[null]}`)
	require.EqualValues(t, "upstream_invalid_envelope", result.Code, "code=%s status=%s", result.Code, result.Status)
}

func relayForTest(t *testing.T, protocol string, stream bool, body string) RelayResult {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	payload := map[string]json.RawMessage{"model": json.RawMessage(`"public"`)}
	if stream {
		payload["stream"] = json.RawMessage(`true`)
	}
	return Relay(context.Background(), server.Client(), httptest.NewRecorder(), server.URL, "key", protocol, "public", payload, stream, protocol)
}

// P1-9: tool inputs are caller data. Keys such as prompt/container/file_id inside
// a tool call must not be mistaken for stateful server references.
func TestToolInputsAreNotStateReferences(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ok","model":"actual","choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`)
	}, 1)
	cfg, err := e.Store.RouteGatewaySettings(context.Background(), route)
	require.NoError(t, err)
	cfg.AllowConversion = true
	cfg.Channels[0].Protocols = []string{"chat"}
	cfg.Channels[0].Protocol = "chat"
	err = e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg)
	require.NoError(t, err)
	body := `{"model":"public","max_tokens":32,"tools":[{"name":"WebFetch","input_schema":{"type":"object"}}],"messages":[` +
		`{"role":"user","content":"fetch"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"WebFetch","input":{"prompt":"p","container":"c","file_id":"f"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`
	if w := invoke(e, key, "/v1/messages", body); w.Code != http.StatusOK {
		require.EqualValues(t, http.StatusOK, w.Code, "tool input rejected as state reference: %d %s", w.Code, w.Body.String())
	}
	// Gemini carries tool data as functionCall.args / functionResponse.response.
	geminiBody := `{"contents":[` +
		`{"role":"user","parts":[{"text":"fetch"}]},` +
		`{"role":"model","parts":[{"functionCall":{"id":"c1","name":"WebFetch","args":{"prompt":"p","container":"c","file_id":"f"}}}]},` +
		`{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"WebFetch","response":{"prompt":"p2"}}}]}]}`
	if w := invoke(e, key, "/v1beta/models/public:generateContent", geminiBody); w.Code != http.StatusOK {
		require.EqualValues(t, http.StatusOK, w.Code, "gemini tool payload rejected: %d %s", w.Code, w.Body.String())
	}
	// The same shape outside a tool call is still a stateful reference.
	stateful := `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","file_id":"f"}}]}]}`
	if w := invoke(e, key, "/v1/messages", stateful); w.Code != http.StatusBadRequest {
		require.EqualValues(t, http.StatusBadRequest, w.Code, "real file reference accepted: %d %s", w.Code, w.Body.String())
	}
}

// P1-9: Chat's store:true asks the provider to retain the conversation; the
// gateway cannot isolate or address that state.
func TestChatStoreTrueRejected(t *testing.T) {
	e, key, _, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Fatal("stateful request reached upstream") }, 1)
	body := `{"model":"public","max_tokens":10,"store":true,"messages":[{"role":"user","content":"hi"}]}`
	w := invoke(e, key, "/v1/chat/completions", body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "stateful_feature_not_supported"), "status=%d body=%s", w.Code, w.Body.String())
}

// P2: a raw bufio line-limit error must map to the same transport-limit code as
// the wrapped one, and a CR-CR-LF line must still count toward the event limits
// instead of resetting them.
func TestSSELimitAndBlankLineFraming(t *testing.T) {
	if got := streamFailureCode(bufio.ErrTooLong, "fallback"); got != "upstream_stream_line_too_large" {
		require.EqualValues(t, "upstream_stream_line_too_large", got, "bufio.ErrTooLong mapped to %q", got)
	}
	// bufio.ScanLines strips the terminator, so "\r\r\n" arrives as "\r": it is a
	// content line, not an event boundary. A stream made only of those lines must
	// still trip the per-event line cap, which is what an unbounded event looked
	// like when the counters were reset on every such line.
	previous := sseEventMaxLines
	sseEventMaxLines = 16
	t.Cleanup(func() { sseEventMaxLines = previous })
	scanner := newSSEScanner(strings.NewReader(strings.Repeat("\r\r\n", 64)))
	for scanner.Scan() {
	}
	if err := scanner.Err(); !errors.Is(err, ErrSSETransportLimit) {
		require.ErrorIs(t, err, ErrSSETransportLimit, "CR-CR-LF lines bypassed the event line cap")
	}
}

// The RPM rejection must come from the admission transaction, not a stale
// pre-check error string.
func TestRpmAdmissionReturnsPersistenceError(t *testing.T) {
	e, _, route, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("admission contacted upstream") }, 1)
	ctx := context.Background()
	p, _, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "rpm-error", RouteIDs: []int64{route.ID}, MaxRpm: 1})
	require.NoError(t, err)
	request := domain.ProxyRequest{ID: "rpm-first", KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	require.NoError(t, e.Admit(ctx, p, request))
	second := domain.ProxyRequest{ID: "rpm-second", KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := e.Admit(ctx, p, second); err == nil || !strings.Contains(err.Error(), persistence.ErrRPM.Error()) {
		require.Error(t, err, "second admission error=%v", err)
		require.True(t, strings.Contains(err.Error(), persistence.ErrRPM.Error()), "second admission error=%v", err)
	}
}
