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

	"github.com/stretchr/testify/require"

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
			require.EqualValues(t, tc.want, got, "%s(%d) => %d want %d", tc.code, tc.upstream, got, tc.want)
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
	require.EqualValues(t, http.StatusBadRequest, w.Code, "client status=%d body=%s", w.Code, w.Body.String())
	detail := lastDetail(t, e)
	require.EqualValues(t, 0, detail.Request.ReservedMicro, "reservation not released: %d", detail.Request.ReservedMicro)
	require.NotNil(t, detail.Request.CostMicro, "cost should settle at zero: %+v", detail.Request.CostMicro)
	require.EqualValues(t, 0, *detail.Request.CostMicro, "cost should settle at zero: %+v", detail.Request.CostMicro)
	require.EqualValues(t, "explicit_rejection", detail.Request.CostSource, "cost source=%q", detail.Request.CostSource)
	// The stored status must equal the status the client received.
	require.EqualValues(t, http.StatusBadRequest, detail.Request.HTTPStatus, "recorded status=%d", detail.Request.HTTPStatus)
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
			require.EqualValues(t, tc.client, w.Code, "status=%d want=%d body=%s", w.Code, tc.client, w.Body.String())
			require.False(t, tc.client == http.StatusTooManyRequests && w.Header().Get("Retry-After") == "", "429 without Retry-After")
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
		require.EqualValues(t, http.StatusOK, w.Code, "schema definition rejected: %d %s", w.Code, w.Body.String())
	}
}

func TestRecentAcceptedCountEnforcesRpm(t *testing.T) {
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	_, key, err := e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "rpm", RouteIDs: []int64{route.ID}, MaxRpm: 1, MaxInflight: 0})
	require.NoError(t, err)
	body := `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != http.StatusOK {
		require.EqualValues(t, http.StatusOK, w.Code, "first request=%d %s", w.Code, w.Body.String())
	}
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != http.StatusTooManyRequests {
		require.EqualValues(t, http.StatusTooManyRequests, w.Code, "rpm not enforced: %d %s", w.Code, w.Body.String())
	}
}

// Zero means unlimited: concurrent admissions must not be blocked by the
// default limits and must not leak the in-flight counter.
func TestUnlimitedInflightDoesNotLeak(t *testing.T) {
	e, secret, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	p, err := e.Store.AuthenticateDownstream(ctx, secret)
	require.NoError(t, err)
	p.MaxRpm, p.MaxInflight = 0, 0
	for i := 0; i < 5; i++ {
		r := domain.ProxyRequest{ID: "unlimited-" + string(rune('a'+i)), KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if err := e.Admit(ctx, p, r); err != nil {
			require.NoError(t, err, "admit %d: %v", i, err)
		}
	}
	for i := 0; i < 5; i++ {
		e.ReleaseKey(p.ID)
	}
	e.mu.Lock()
	remaining := e.keyInflight[p.ID]
	e.mu.Unlock()
	require.EqualValues(t, 0, remaining, "inflight leaked: %d", remaining)
}

func TestModelsListingSkipsIneligibleChannels(t *testing.T) {
	e, key, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	listModels := func() string {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		require.EqualValues(t, http.StatusOK, w.Code, "models=%d %s", w.Code, w.Body.String())
		return w.Body.String()
	}
	if body := listModels(); !strings.Contains(body, "public") {
		require.True(t, strings.Contains(body, "public"), "eligible model missing: %s", body)
	}
	for _, token := range tokens {
		require.NoError(t, e.Store.SetTokenModelsEnabled(ctx, token, []string{"actual"}, false))
	}
	if body := listModels(); strings.Contains(body, "public") {
		require.False(t, strings.Contains(body, "public"), "disabled model still listed: %s", body)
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
	require.EqualValues(t, http.StatusOK, w.Code, "request=%d %s", w.Code, w.Body.String())
	body := <-payloads
	for _, name := range []string{"max_tokens", "max_completion_tokens"} {
		require.Nil(t, body[name], "gateway invented %s: %s", name, body[name])
	}
}

// Requests that never reached an upstream must not exhaust a key's RPM window.
func TestNoCandidateRequestDoesNotConsumeRpm(t *testing.T) {
	e, _, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	want := int64(999999)
	_, key, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "no-candidate", MaxRpm: 1, MaxInflight: 0, TokenIDs: []int64{want}})
	require.NoError(t, err)
	body := `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != http.StatusServiceUnavailable {
		require.EqualValues(t, http.StatusServiceUnavailable, w.Code, "first request=%d %s", w.Code, w.Body.String())
	}
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code == http.StatusTooManyRequests {
		require.NotEqualValues(t, http.StatusTooManyRequests, w.Code, "no-candidate request consumed RPM: %d %s", w.Code, w.Body.String())
	}
	// A request that did reach an upstream still counts.
	_, successKey, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "attempted", MaxRpm: 1, MaxInflight: 0})
	require.NoError(t, err)
	if w := invoke(e, successKey, "/v1/chat/completions", body); w.Code != http.StatusOK {
		require.EqualValues(t, http.StatusOK, w.Code, "successful request=%d %s", w.Code, w.Body.String())
	}
	if w := invoke(e, successKey, "/v1/chat/completions", body); w.Code != http.StatusTooManyRequests {
		require.EqualValues(t, http.StatusTooManyRequests, w.Code, "RPM not enforced after an attempt: %d %s", w.Code, w.Body.String())
	}
}

// Unknown models are a client address error, while a known but disabled model
// entry is a permission outcome.
func TestModelLookupDistinguishesUnknownAndDisabled(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	body := `{"model":"%s","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
	w := invoke(e, key, "/v1/chat/completions", fmt.Sprintf(body, "missing-model"))
	require.EqualValues(t, http.StatusNotFound, w.Code, "unknown model=%d %s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "model_not_found"), "unknown model=%d %s", w.Code, w.Body.String())
	if _, err := e.Store.DB.ExecContext(context.Background(), "UPDATE routes SET enabled=0,version=version+1 WHERE id=?", route.ID); err != nil {
		require.NoError(t, err)
	}
	w = invoke(e, key, "/v1/chat/completions", fmt.Sprintf(body, "public"))
	require.EqualValues(t, http.StatusForbidden, w.Code, "disabled model=%d %s", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "model_disabled"), "disabled model=%d %s", w.Code, w.Body.String())
}

// Gemini can report reasoning tokens without a candidate token count; the
// output must still be metered.
func TestGeminiThoughtsOnlyUsage(t *testing.T) {
	u := ParseUsage([]byte(`{"usageMetadata":{"promptTokenCount":10,"thoughtsTokenCount":7}}`), "gemini", domain.Usage{})
	require.NotNil(t, u.Output, "thoughts-only usage=%+v", u)
	require.EqualValues(t, 7, *u.Output, "thoughts-only usage=%+v", u)
	require.EqualValues(t, "upstream_reported", u.Source, "thoughts-only usage=%+v", u)
	u = ParseUsage([]byte(`{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3,"thoughtsTokenCount":7}}`), "gemini", domain.Usage{})
	require.NotNil(t, u.Output, "combined usage=%+v", u)
	require.EqualValues(t, 10, *u.Output, "combined usage=%+v", u)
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
		require.NotNil(t, u.CacheWrite, "%s => cache write %v want %d", tc.raw, u.CacheWrite, tc.want)
		require.EqualValues(t, tc.want, *u.CacheWrite, "%s => cache write %v want %d", tc.raw, u.CacheWrite, tc.want)
	}
}

func TestHeaderWaitUsesRouteDeadlineNotAFixedCap(t *testing.T) {
	client := NewHTTPClient()
	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok, "unexpected transport %T", client.Transport)
	require.EqualValues(t, 0, transport.ResponseHeaderTimeout, "fixed header timeout %s", transport.ResponseHeaderTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if got := requestDeadline(ctx); got < 29*time.Minute {
		require.GreaterOrEqual(t, got, 29*time.Minute, "deadline not propagated: %s", got)
	}
}
