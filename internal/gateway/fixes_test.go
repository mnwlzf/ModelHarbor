package gateway

import (
	"context"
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
