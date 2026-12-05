package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// The stored status must match the status handed to the client for every
// mapped outcome, including capability gates that never reach an upstream.
func TestDownstreamStatusMapping(t *testing.T) {
	cases := []struct {
		code     string
		upstream int
		want     int
	}{
		{"request_capability_unverified", 503, http.StatusBadRequest},
		{"upstream_request_rejected", 400, http.StatusBadRequest},
		{"protocol_conversion_unsupported", 503, http.StatusBadRequest},
		{"upstream_rate_limited", 429, http.StatusTooManyRequests},
		{"key_rpm_limit", 0, http.StatusTooManyRequests},
		{"upstream_auth_rejected", 401, http.StatusBadGateway},
		{"no_eligible_upstream", 503, http.StatusServiceUnavailable},
		{"routing_unavailable", 0, http.StatusServiceUnavailable},
		{"unmapped_code", 418, 418},
	}
	for _, tc := range cases {
		if got := downstreamStatus(tc.code, tc.upstream); got != tc.want {
			t.Fatalf("%s(%d) => %d want %d", tc.code, tc.upstream, got, tc.want)
		}
	}
}

// A rejected upstream request never produced tokens, so its reservation must be
// released instead of lingering as an unknown charge against the key budget.
func TestUpstreamRejectionReleasesReservation(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"invalid request"}}`)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("client status=%d body=%s", w.Code, w.Body.String())
	}
	detail := lastDetail(t, e)
	if detail.Request.ReservedMicro != 0 {
		t.Fatalf("reservation not released: %d", detail.Request.ReservedMicro)
	}
	if detail.Request.CostMicro == nil || *detail.Request.CostMicro != 0 {
		t.Fatalf("cost should settle at zero: %+v", detail.Request.CostMicro)
	}
	if detail.Request.CostSource != "explicit_rejection" {
		t.Fatalf("cost source=%q", detail.Request.CostSource)
	}
	// The stored status must equal the status the client received.
	if detail.Request.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("recorded status=%d", detail.Request.HTTPStatus)
	}
}

func TestUpstreamStatusMapsToClientStatus(t *testing.T) {
	cases := []struct {
		name     string
		upstream int
		retry    string
		client   int
	}{
		{name: "bad request", upstream: http.StatusBadRequest, client: http.StatusBadRequest},
		{name: "rate limited", upstream: http.StatusTooManyRequests, retry: "7", client: http.StatusTooManyRequests},
		{name: "server error", upstream: http.StatusInternalServerError, client: http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.retry != "" {
					w.Header().Set("Retry-After", tc.retry)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.upstream)
				_, _ = io.WriteString(w, `{"error":{"message":"upstream"}}`)
			}, 1)
			w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
			if w.Code != tc.client {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.client, w.Body.String())
			}
			if tc.client == http.StatusTooManyRequests && w.Header().Get("Retry-After") == "" {
				t.Fatal("429 without Retry-After")
			}
		})
	}
}

// Tool JSON schemas declare property names; declaring `file_id` or an image
// property is not the same as using a stateful or multimodal feature.
func TestToolSchemaDefinitionsDoNotRejectRequest(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	body := `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}],` +
		`"tools":[{"type":"function","function":{"name":"lookup","description":"d",` +
		`"parameters":{"type":"object","properties":{"file_id":{"type":"string"},"image":{"type":"image"}}}}}]}`
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != http.StatusOK {
		t.Fatalf("schema definition rejected: %d %s", w.Code, w.Body.String())
	}
}

func TestRecentAcceptedCountEnforcesRpm(t *testing.T) {
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	_, key, err := e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "rpm", RouteIDs: []int64{route.ID}, MaxRpm: 1, MaxInflight: 0})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != http.StatusOK {
		t.Fatalf("first request=%d %s", w.Code, w.Body.String())
	}
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != http.StatusTooManyRequests {
		t.Fatalf("rpm not enforced: %d %s", w.Code, w.Body.String())
	}
}

// Zero means unlimited: concurrent admissions must not be blocked by the
// default limits and must not leak the in-flight counter.
func TestUnlimitedInflightDoesNotLeak(t *testing.T) {
	e, secret, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	p, err := e.Store.AuthenticateDownstream(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxRpm, p.MaxInflight = 0, 0
	for i := 0; i < 5; i++ {
		r := domain.ProxyRequest{ID: "unlimited-" + string(rune('a'+i)), KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if err := e.Admit(ctx, p, r); err != nil {
			t.Fatalf("admit %d: %v", i, err)
		}
	}
	for i := 0; i < 5; i++ {
		e.ReleaseKey(p.ID)
	}
	e.mu.Lock()
	remaining := e.keyInflight[p.ID]
	e.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("inflight leaked: %d", remaining)
	}
}

func TestModelsListingSkipsIneligibleChannels(t *testing.T) {
	e, key, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	listModels := func() string {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("models=%d %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if body := listModels(); !strings.Contains(body, "public") {
		t.Fatalf("eligible model missing: %s", body)
	}
	for _, token := range tokens {
		if err := e.Store.SetTokenModelsEnabled(ctx, token, []string{"actual"}, false); err != nil {
			t.Fatal(err)
		}
	}
	if body := listModels(); strings.Contains(body, "public") {
		t.Fatalf("disabled model still listed: %s", body)
	}
}

// A chat request that omits its output limit must reach the model unchanged;
// injecting max_tokens broke reasoning models that only accept
// max_completion_tokens.
func TestChatWithoutOutputLimitIsNotRewritten(t *testing.T) {
	payloads := make(chan map[string]json.RawMessage, 1)
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		_ = json.Unmarshal(raw, &body)
		payloads <- body
		success(w)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("request=%d %s", w.Code, w.Body.String())
	}
	body := <-payloads
	for _, name := range []string{"max_tokens", "max_completion_tokens"} {
		if body[name] != nil {
			t.Fatalf("gateway invented %s: %s", name, body[name])
		}
	}
}

// Requests that never reached an upstream must not exhaust a key's RPM window.
func TestNoCandidateRequestDoesNotConsumeRpm(t *testing.T) {
	e, _, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	want := int64(999999)
	_, key, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "no-candidate", MaxRpm: 1, MaxInflight: 0, TokenIDs: []int64{want}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("first request=%d %s", w.Code, w.Body.String())
	}
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code == http.StatusTooManyRequests {
		t.Fatalf("no-candidate request consumed RPM: %d %s", w.Code, w.Body.String())
	}
	// A request that did reach an upstream still counts.
	_, successKey, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "attempted", MaxRpm: 1, MaxInflight: 0})
	if err != nil {
		t.Fatal(err)
	}
	if w := invoke(e, successKey, "/v1/chat/completions", body); w.Code != http.StatusOK {
		t.Fatalf("successful request=%d %s", w.Code, w.Body.String())
	}
	if w := invoke(e, successKey, "/v1/chat/completions", body); w.Code != http.StatusTooManyRequests {
		t.Fatalf("RPM not enforced after an attempt: %d %s", w.Code, w.Body.String())
	}
}

// Unknown models are a client address error, while a known but disabled model
// entry is a permission outcome.
func TestModelLookupDistinguishesUnknownAndDisabled(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	body := `{"model":"%s","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
	w := invoke(e, key, "/v1/chat/completions", fmt.Sprintf(body, "missing-model"))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "model_not_found") {
		t.Fatalf("unknown model=%d %s", w.Code, w.Body.String())
	}
	if _, err := e.Store.DB.ExecContext(context.Background(), "UPDATE routes SET enabled=0,version=version+1 WHERE id=?", route.ID); err != nil {
		t.Fatal(err)
	}
	w = invoke(e, key, "/v1/chat/completions", fmt.Sprintf(body, "public"))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "model_disabled") {
		t.Fatalf("disabled model=%d %s", w.Code, w.Body.String())
	}
}

// Gemini can report reasoning tokens without a candidate token count; the
// output must still be metered.
func TestGeminiThoughtsOnlyUsage(t *testing.T) {
	u := ParseUsage([]byte(`{"usageMetadata":{"promptTokenCount":10,"thoughtsTokenCount":7}}`), "gemini", domain.Usage{})
	if u.Output == nil || *u.Output != 7 || u.Source != "upstream_reported" {
		t.Fatalf("thoughts-only usage=%+v", u)
	}
	u = ParseUsage([]byte(`{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3,"thoughtsTokenCount":7}}`), "gemini", domain.Usage{})
	if u.Output == nil || *u.Output != 10 {
		t.Fatalf("combined usage=%+v", u)
	}
}

// Anthropic may report only one ephemeral cache TTL bucket.
func TestAnthropicSingleSidedEphemeralCacheWrite(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
	}{
		{`{"usage":{"input_tokens":20,"output_tokens":2,"cache_creation":{"ephemeral_1h_input_tokens":9}}}`, 9},
		{`{"usage":{"input_tokens":20,"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":4}}}`, 4},
		{`{"usage":{"input_tokens":20,"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":4,"ephemeral_1h_input_tokens":9}}}`, 13},
	}
	for _, tc := range cases {
		u := ParseUsage([]byte(tc.raw), "messages", domain.Usage{})
		if u.CacheWrite == nil || *u.CacheWrite != tc.want {
			t.Fatalf("%s => cache write %v want %d", tc.raw, u.CacheWrite, tc.want)
		}
	}
}

func TestHeaderWaitUsesRouteDeadlineNotAFixedCap(t *testing.T) {
	client := NewHTTPClient()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport %T", client.Transport)
	}
	if transport.ResponseHeaderTimeout != 0 {
		t.Fatalf("fixed header timeout %s", transport.ResponseHeaderTimeout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if got := requestDeadline(ctx); got < 29*time.Minute {
		t.Fatalf("deadline not propagated: %s", got)
	}
}
