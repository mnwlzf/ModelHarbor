package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

func planWith(t *testing.T, e *Engine, route domain.Route, cfg domain.RouteGatewaySettings, request *protocolpkg.PreparedRequest) domain.GatewayDecision {
	t.Helper()
	d, err := e.Plan(context.Background(), domain.KeyPolicy{Enabled: true, RouteIDs: []int64{route.ID}}, route, cfg, "chat", 1, 1, nil, request)
	require.NoError(t, err)
	return d
}

func candidateByToken(t *testing.T, d domain.GatewayDecision, token int64) domain.GatewayCandidate {
	t.Helper()
	for _, c := range d.Candidates {
		if c.Channel.TokenID == token {
			return c
		}
	}
	require.FailNowf(t, "", "token %d missing from decision %+v", token, d.Candidates)
	return domain.GatewayCandidate{}
}

func TestSoftCapabilitiesGateOnlyOnFailedTraffic(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("planning contacted upstream") }, 2)
	ctx := context.Background()
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(`{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"web_search_options":{}}`), &payload))
	request, err := protocolpkg.PrepareRequest("chat", payload)
	require.NoError(t, err)
	require.True(t, request.Requirements.WebSearch, "web_search_options was not projected: %+v", request.Requirements)
	cfg := *route.Gateway
	// No evidence is the normal state for a soft dimension: it must never block.
	d := planWith(t, e, route, cfg, request)
	for _, c := range d.Candidates {
		require.True(t, c.Eligible, "unverified soft capability blocked a path: %+v", c)
	}
	fail := func(token int64, at time.Time) {
		t.Helper()
		snapshot, err := e.Store.ProtocolSnapshot(ctx, token)
		require.NoError(t, err)
		err = e.Store.SaveProtocolEvidence(ctx, token, "actual", "chat", "chat", "web_search", "failed", "upstream_request_rejected", "business_request", snapshot, at, time.Hour)
		require.NoError(t, err)
	}
	fail(tokens[0], time.Now())
	d = planWith(t, e, route, cfg, request)
	if c := candidateByToken(t, d, tokens[0]); c.Eligible || c.Reason != "request_capability_failed" {
		require.False(t, c.Eligible, "rejected path still eligible: %+v", c)
		require.EqualValues(t, "request_capability_failed", c.Reason, "rejected path still eligible: %+v", c)
	}
	if c := candidateByToken(t, d, tokens[1]); !c.Eligible {
		require.True(t, c.Eligible, "clean path was blocked by another key's verdict: %+v", c)
	}
	// The verdict expires so a channel fixed on the provider side can recover.
	fail(tokens[1], time.Now().Add(-persistence.SoftCapabilityWindow-time.Hour))
	d = planWith(t, e, route, cfg, request)
	if c := candidateByToken(t, d, tokens[1]); !c.Eligible {
		require.True(t, c.Eligible, "stale rejection kept a path out of rotation: %+v", c)
	}
}

// P1-9: a single unrelated client parameter error (400) must not erase a
// capability that real traffic already proved on this chain. A 415 still names
// the requested representation, so it must keep blocking.
func TestUnrelatedBodyRejectionDoesNotErasePassedSoftCapability(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("observation contacted upstream") }, 1)
	ctx := context.Background()
	token := tokens[0]
	snapshot, err := e.Store.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	v := persistence.BusinessObservation{TokenID: token, KeyID: 91, Model: "actual", Client: "chat", Upstream: "chat", Snapshot: snapshot, Requested: []string{"basic", "web_search"}}
	status := func() string {
		t.Helper()
		ev, err := e.Store.ProtocolEvidence(ctx, token, "actual", "chat", "chat", "web_search")
		require.NoError(t, err)
		return ev.Status
	}
	usable := func() domain.GatewayCandidate {
		t.Helper()
		var payload map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(`{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"web_search_options":{}}`), &payload))
		request, err := protocolpkg.PrepareRequest("chat", payload)
		require.NoError(t, err)
		cfg := *route.Gateway
		return candidateByToken(t, planWith(t, e, route, cfg, request), token)
	}

	e.observeBusiness(ctx, v, RelayResult{Status: "succeeded", HTTPStatus: 200}, 10)
	require.EqualValues(t, "passed", status())
	// An unrelated 400 (bad temperature, oversized max_tokens, ...) says
	// nothing about hosted search: the proof and the path stay usable.
	e.observeBusiness(ctx, v, RelayResult{Status: "upstream_error", Code: "upstream_request_rejected", HTTPStatus: 400}, 10)
	require.EqualValues(t, "passed", status(), "unrelated 400 erased a proven soft capability")
	require.True(t, usable().Eligible, "unrelated 400 blocked a proven soft capability: %+v", usable())
	// 415 explicitly rejects the requested representation, so a real capability
	// rejection must still land as failed and block the chain.
	e.observeBusiness(ctx, v, RelayResult{Status: "upstream_error", Code: "upstream_http_error", HTTPStatus: 415}, 10)
	require.EqualValues(t, "failed", status(), "explicit capability rejection was suppressed")
	c := usable()
	require.False(t, c.Eligible, "explicit capability rejection left the path eligible: %+v", c)
	require.EqualValues(t, "request_capability_failed", c.Reason, "explicit capability rejection left the path eligible: %+v", c)
}

// softCapabilityCandidate plans the route with a hosted-search request, the one
// soft dimension the conversation validator lets through (media parts are
// rejected before routing).
func softCapabilityCandidate(t *testing.T, e *Engine, route domain.Route, token int64) domain.GatewayCandidate {
	t.Helper()
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(`{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"web_search_options":{}}`), &payload))
	request, err := protocolpkg.PrepareRequest("chat", payload)
	require.NoError(t, err)
	return candidateByToken(t, planWith(t, e, route, *route.Gateway, request), token)
}

// One tenant's malformed body must not take the shared chain out of rotation for
// everybody. Two attributable rejections are the minimum evidence that the
// capability itself is broken, and a later success still heals the chain.
func TestCorroboratedBodyRejectionBlocksSoftCapability(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("observation contacted upstream") }, 1)
	ctx := context.Background()
	token := tokens[0]
	snapshot, err := e.Store.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	v := persistence.BusinessObservation{TokenID: token, KeyID: 91, Model: "actual", Client: "chat", Upstream: "chat", Snapshot: snapshot, Requested: []string{"basic", "web_search"}}
	reject := func() {
		t.Helper()
		e.observeBusiness(ctx, v, RelayResult{Status: "upstream_error", Code: "upstream_request_rejected", HTTPStatus: 400}, 12)
	}
	reject()
	if c := softCapabilityCandidate(t, e, route, token); !c.Eligible {
		t.Fatalf("a single 400 blocked the shared chain: %+v", c)
	}
	reject()
	c := softCapabilityCandidate(t, e, route, token)
	require.False(t, c.Eligible, "corroborated rejection left the path eligible: %+v", c)
	require.EqualValues(t, "request_capability_failed", c.Reason, "corroborated rejection left the path eligible: %+v", c)
	e.observeBusiness(ctx, v, RelayResult{Status: "succeeded", HTTPStatus: 200}, 10)
	if c := softCapabilityCandidate(t, e, route, token); !c.Eligible {
		t.Fatalf("a proven request did not heal the chain: %+v", c)
	}
}

func TestObserveBusinessRecordsSoftCapabilityTraffic(t *testing.T) {
	e, _, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("observation contacted upstream") }, 1)
	ctx := context.Background()
	token := tokens[0]
	snapshot, err := e.Store.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	v := persistence.BusinessObservation{TokenID: token, KeyID: 91, Model: "actual", Client: "chat", Upstream: "chat", Snapshot: snapshot, Requested: []string{"basic", "multimodal"}}
	check := func(status, code string, httpStatus int) {
		t.Helper()
		ev, err := e.Store.ProtocolEvidence(ctx, token, "actual", "chat", "chat", "multimodal")
		require.NoError(t, err, "multimodal = %q/%q/http %d, want %q/%q/http %d (%v)", ev.Status, ev.ErrorCode, ev.HTTPStatus, status, code, httpStatus, err)
		require.EqualValues(t, status, ev.Status, "multimodal = %q/%q/http %d, want %q/%q/http %d (%v)", ev.Status, ev.ErrorCode, ev.HTTPStatus, status, code, httpStatus, err)
		require.EqualValues(t, code, ev.ErrorCode, "multimodal = %q/%q/http %d, want %q/%q/http %d (%v)", ev.Status, ev.ErrorCode, ev.HTTPStatus, status, code, httpStatus, err)
		require.EqualValues(t, httpStatus, ev.HTTPStatus, "multimodal = %q/%q/http %d, want %q/%q/http %d (%v)", ev.Status, ev.ErrorCode, ev.HTTPStatus, status, code, httpStatus, err)
	}
	// A body rejection is attributable to the capability the request asked for,
	// but a single one is not proof: the evidence row is shared by every tenant
	// routed through this chain, so the first 400 is recorded as the
	// state machine's non-blocking `retry` verdict instead of a 24h failure.
	e.observeBusiness(ctx, v, RelayResult{Status: "upstream_error", Code: "upstream_request_rejected", HTTPStatus: 400}, 12)
	check("retry", "upstream_request_rejected", 400)
	// The second attributable rejection corroborates it and becomes the verdict.
	e.observeBusiness(ctx, v, RelayResult{Status: "upstream_error", Code: "upstream_request_rejected", HTTPStatus: 400}, 12)
	check("failed", "upstream_request_rejected", 400)
	// A completed request proves it again, and keeps its usage observation.
	n := int64(4)
	e.observeBusiness(ctx, v, RelayResult{Status: "succeeded", HTTPStatus: 200, Usage: domain.Usage{Input: &n, Source: "upstream"}}, 34)
	check("passed", "", 200)
	// Timeouts and server faults say nothing about the capability.
	e.observeBusiness(ctx, v, RelayResult{Status: "outcome_unknown"}, 5)
	e.observeBusiness(ctx, v, RelayResult{Status: "upstream_error", Code: "upstream_http_error", HTTPStatus: 500}, 5)
	check("passed", "", 200)
	// No soft dimension requested: nothing is written for a dimension we never sent.
	other := v
	other.Requested = []string{"basic"}
	e.observeBusiness(ctx, other, RelayResult{Status: "succeeded", HTTPStatus: 200}, 8)
	if ev, err := e.Store.ProtocolEvidence(ctx, token, "actual", "chat", "chat", "web_search"); err != nil || ev.Status != "unverified" {
		require.NoError(t, err, "unrequested dimension gained evidence: %+v (%v)", ev, err)
		require.EqualValues(t, "unverified", ev.Status, "unrequested dimension gained evidence: %+v (%v)", ev, err)
	}
}
