package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// P0-2: the rate window is counted inside the admission transaction, so a burst
// of concurrent requests cannot all observe the pre-burst count.
func TestConcurrentAdmissionsRespectRpm(t *testing.T) {
	e, _, route, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("admission contacted upstream") }, 1)
	ctx := context.Background()
	p, _, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "rpm-race", RouteIDs: []int64{route.ID}, MaxRpm: 1})
	if err != nil {
		t.Fatal(err)
	}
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
	if admitted != 1 {
		t.Fatalf("admitted %d requests with MaxRpm=1", admitted)
	}
}

// P0-4: until_at is RFC3339Nano with variable-arity fractions. A live cooldown
// carrying fractional seconds must block, and an expired whole-second one must
// not: both were misclassified by a string comparison.
func TestAttemptRecheckComparesCooldownInstants(t *testing.T) {
	e, _, route, tokens := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("recheck contacted upstream") }, 1)
	ctx := context.Background()
	p, _, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "cooldown", RouteIDs: []int64{route.ID}})
	if err != nil {
		t.Fatal(err)
	}
	channel := route.Channels[0]
	record := func(tag string) error {
		t.Helper()
		request := domain.ProxyRequest{ID: tag, KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		request.AttemptCount = 1
		if err := e.Store.BeginProxyRequest(ctx, request); err != nil {
			t.Fatal(err)
		}
		attempt := domain.ProxyAttempt{RequestID: tag, Sequence: 1, AccountID: channel.AccountID, TokenID: tokens[0], ChannelID: channel.ID, UpstreamModel: channel.UpstreamModel, Protocol: "chat", UpstreamProtocol: "chat", Status: "running"}
		return e.Store.RecordAttemptStart(ctx, request, attempt, 0)
	}
	scope := "channel:" + itoa(channel.ID)
	setCooldown := func(until string) {
		t.Helper()
		if _, err := e.Store.DB.Exec(`INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?) ON CONFLICT(scope) DO UPDATE SET until_at=excluded.until_at`, scope, until, "upstream_temporary_failure"); err != nil {
			t.Fatal(err)
		}
	}
	setCooldown(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	if err := record("expired-whole-second"); err != nil {
		t.Fatalf("expired whole-second cooldown still blocked: %v", err)
	}
	setCooldown(time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano))
	if err := record("live-fractional"); !isStale(err) {
		t.Fatalf("live fractional cooldown accepted: %v", err)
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
	if result.Status != "succeeded" || result.Code != "" {
		t.Fatalf("status=%s code=%s", result.Status, result.Code)
	}
	if result.Usage.Output == nil || *result.Usage.Output != 2 {
		t.Fatalf("trailing usage dropped: %+v", result.Usage)
	}
}

// P1-11: a JSON null candidate passed the non-stream envelope check and turned
// into an empty successful reply.
func TestNullGeminiCandidateIsRejected(t *testing.T) {
	result := relayForTest(t, "gemini", false, `{"candidates":[null]}`)
	if result.Code != "upstream_invalid_envelope" {
		t.Fatalf("code=%s status=%s", result.Code, result.Status)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowConversion = true
	cfg.Channels[0].Protocols = []string{"chat"}
	cfg.Channels[0].Protocol = "chat"
	if err = e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"public","max_tokens":32,"tools":[{"name":"WebFetch","input_schema":{"type":"object"}}],"messages":[` +
		`{"role":"user","content":"fetch"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"WebFetch","input":{"prompt":"p","container":"c","file_id":"f"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`
	if w := invoke(e, key, "/v1/messages", body); w.Code != http.StatusOK {
		t.Fatalf("tool input rejected as state reference: %d %s", w.Code, w.Body.String())
	}
	// Gemini carries tool data as functionCall.args / functionResponse.response.
	geminiBody := `{"contents":[` +
		`{"role":"user","parts":[{"text":"fetch"}]},` +
		`{"role":"model","parts":[{"functionCall":{"id":"c1","name":"WebFetch","args":{"prompt":"p","container":"c","file_id":"f"}}}]},` +
		`{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"WebFetch","response":{"prompt":"p2"}}}]}]}`
	if w := invoke(e, key, "/v1beta/models/public:generateContent", geminiBody); w.Code != http.StatusOK {
		t.Fatalf("gemini tool payload rejected: %d %s", w.Code, w.Body.String())
	}
	// The same shape outside a tool call is still a stateful reference.
	stateful := `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"file","file_id":"f"}}]}]}`
	if w := invoke(e, key, "/v1/messages", stateful); w.Code != http.StatusBadRequest {
		t.Fatalf("real file reference accepted: %d %s", w.Code, w.Body.String())
	}
}

// P1-9: Chat's store:true asks the provider to retain the conversation; the
// gateway cannot isolate or address that state.
func TestChatStoreTrueRejected(t *testing.T) {
	e, key, _, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Fatal("stateful request reached upstream") }, 1)
	body := `{"model":"public","max_tokens":10,"store":true,"messages":[{"role":"user","content":"hi"}]}`
	w := invoke(e, key, "/v1/chat/completions", body)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "stateful_feature_not_supported") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// P2: a raw bufio line-limit error must map to the same transport-limit code as
// the wrapped one, and a CR-CR-LF blank line must still delimit an event.
func TestSSELimitAndBlankLineFraming(t *testing.T) {
	if got := streamFailureCode(bufio.ErrTooLong, "fallback"); got != "upstream_stream_line_too_large" {
		t.Fatalf("bufio.ErrTooLong mapped to %q", got)
	}
	if len(trailingNewline([]byte("\r\r\n"))) == 0 {
		t.Fatal("CR-CR-LF treated as an empty line")
	}
	if len(trailingNewline([]byte("\r\n"))) != 0 {
		t.Fatal("line terminator not stripped")
	}
}

// The RPM rejection must come from the admission transaction, not a stale
// pre-check error string.
func TestRpmAdmissionReturnsPersistenceError(t *testing.T) {
	e, _, route, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("admission contacted upstream") }, 1)
	ctx := context.Background()
	p, _, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "rpm-error", RouteIDs: []int64{route.ID}, MaxRpm: 1})
	if err != nil {
		t.Fatal(err)
	}
	request := domain.ProxyRequest{ID: "rpm-first", KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := e.Admit(ctx, p, request); err != nil {
		t.Fatal(err)
	}
	second := domain.ProxyRequest{ID: "rpm-second", KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := e.Admit(ctx, p, second); err == nil || !strings.Contains(err.Error(), persistence.ErrRPM.Error()) {
		t.Fatalf("second admission error=%v", err)
	}
}
