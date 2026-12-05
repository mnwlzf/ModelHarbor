package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	protocolpkg "modelharbor/internal/protocol"
)

func TestNativeTierPrecedesPriorityAndPrice(t *testing.T) {
	for _, strategy := range []string{"priority", "round_robin", "stable_first", "cost_first", "balanced", "fair_share"} {
		t.Run(strategy, func(t *testing.T) {
			e := New(nil)
			d := domain.GatewayDecision{Strategy: strategy, Candidates: []domain.GatewayCandidate{
				{Eligible: true, Conversion: true, Channel: domain.Channel{ID: 1, Priority: 0}, ExpectedMicro: ptr(1), SuccessRate: 1},
				{Eligible: true, Channel: domain.Channel{ID: 2, SiteID: 1, AccountID: 1, Priority: 9}, ExpectedMicro: ptr(100), SuccessRate: 1, Settings: domain.ChannelGatewaySettings{Weight: 1}},
			}}
			if c := e.Select(d, false); c == nil || c.Channel.ID != 2 {
				require.NotNil(t, c, "converted candidate beat native: %+v", c)
				require.EqualValues(t, 2, c.Channel.ID, "converted candidate beat native: %+v", c)
			}
			d.Candidates[1].Eligible = false
			if c := e.Select(d, false); c == nil || c.Channel.ID != 1 {
				require.NotNil(t, c, "conversion fallback lost %v", c)
				require.EqualValues(t, 1, c.Channel.ID, "conversion fallback lost %v", c)
			}
		})
	}
}

func TestNativeHeadersAndBodySurviveForwardingWithoutCallerAuth(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("anthropic-beta") != "test-beta" || r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Error("native negotiation headers lost", r.Header)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Private") != "" || r.Header.Get("x-api-key") != "upstream-secret-1" {
			t.Error("incorrect credential/header forwarding")
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["future_option"] == nil || body["model"] != "actual" {
			t.Error("native body lost fields", body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"actual","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}, 1)
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"hi"}],"future_option":{"enabled":true}}`))
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("anthropic-beta", "test-beta")
	r.Header.Set("anthropic-version", "2023-06-01")
	r.Header.Set("Cookie", "private")
	r.Header.Set("X-Private", "private")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
}

func TestProtocolPreflightTriesAnotherEndpointAndPreservesNativeBody(t *testing.T) {
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("planning contacted upstream") }, 1)
	var payload map[string]json.RawMessage
	json.Unmarshal([]byte(`{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":5,"stop":["END"]}`), &payload)
	request, err := protocolpkg.PrepareRequest("chat", payload)
	require.NoError(t, err)
	cfg := *route.Gateway
	cfg.AllowConversion = true
	cfg.Channels[0].Protocols = []string{"responses", "messages"}
	cfg.Channels[0].Protocol = "responses"
	d, err := e.Plan(context.Background(), domain.KeyPolicy{Enabled: true, RouteIDs: []int64{route.ID}}, route, cfg, "chat", 1, 1, nil, request)
	require.NoError(t, err)
	// Responses cannot express stop sequences, while Messages can.
	require.True(t, d.Candidates[0].Eligible, "did not try the second endpoint: %+v", d)
	require.EqualValues(t, "messages", d.Candidates[0].UpstreamProtocol, "did not try the second endpoint: %+v", d)
	require.True(t, d.Candidates[0].Conversion, "did not try the second endpoint: %+v", d)
	cfg.Channels[0].Protocols = []string{"chat", "messages"}
	d, err = e.Plan(context.Background(), domain.KeyPolicy{Enabled: true, RouteIDs: []int64{route.ID}}, route, cfg, "chat", 1, 1, nil, request)
	require.NoError(t, err, "native path lost %v %v", err, d)
	require.False(t, d.Candidates[0].Conversion, "native path lost %v %v", err, d)
}
