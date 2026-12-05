package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

func planWith(t *testing.T, e *Engine, route domain.Route, cfg domain.RouteGatewaySettings, request *protocolpkg.PreparedRequest) domain.GatewayDecision {
	t.Helper()
	d, err := e.Plan(context.Background(), domain.KeyPolicy{Enabled: true, RouteIDs: []int64{route.ID}}, route, cfg, "chat", 1, 1, nil, request)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func candidateByToken(t *testing.T, d domain.GatewayDecision, token int64) domain.GatewayCandidate {
	t.Helper()
	for _, c := range d.Candidates {
		if c.Channel.TokenID == token {
			return c
		}
	}
	t.Fatalf("token %d missing from decision %+v", token, d.Candidates)
	return domain.GatewayCandidate{}
}

func TestSoftCapabilitiesGateOnlyOnFailedTraffic(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("planning contacted upstream") }, 2)
	ctx := context.Background()
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"web_search_options":{}}`), &payload); err != nil {
		t.Fatal(err)
	}
	request, err := protocolpkg.PrepareRequest("chat", payload)
	if err != nil {
		t.Fatal(err)
	}
	if !request.Requirements.WebSearch {
		t.Fatalf("web_search_options was not projected: %+v", request.Requirements)
	}
	cfg := *route.Gateway
	// No evidence is the normal state for a soft dimension: it must never block.
	d := planWith(t, e, route, cfg, request)
	for _, c := range d.Candidates {
		if !c.Eligible {
			t.Fatalf("unverified soft capability blocked a path: %+v", c)
		}
	}
	fail := func(token int64, at time.Time) {
		t.Helper()
		snapshot, err := e.Store.ProtocolSnapshot(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		if err = e.Store.SaveProtocolEvidence(ctx, token, "actual", "chat", "chat", "web_search", "failed", "upstream_request_rejected", "business_request", snapshot, at, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	fail(tokens[0], time.Now())
	d = planWith(t, e, route, cfg, request)
	if c := candidateByToken(t, d, tokens[0]); c.Eligible || c.Reason != "request_capability_failed" {
		t.Fatalf("rejected path still eligible: %+v", c)
	}
	if c := candidateByToken(t, d, tokens[1]); !c.Eligible {
		t.Fatalf("clean path was blocked by another key's verdict: %+v", c)
	}
	// The verdict expires so a channel fixed on the provider side can recover.
	fail(tokens[1], time.Now().Add(-softCapabilityWindow-time.Hour))
	d = planWith(t, e, route, cfg, request)
	if c := candidateByToken(t, d, tokens[1]); !c.Eligible {
		t.Fatalf("stale rejection kept a path out of rotation: %+v", c)
	}
}

func TestObserveBusinessRecordsSoftCapabilityTraffic(t *testing.T) {
	e, _, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("observation contacted upstream") }, 1)
	ctx := context.Background()
	token := tokens[0]
	snapshot, err := e.Store.ProtocolSnapshot(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	v := persistence.BusinessObservation{TokenID: token, KeyID: 91, Model: "actual", Client: "chat", Upstream: "chat", Snapshot: snapshot, Requested: []string{"basic", "multimodal"}}
	check := func(status, code string, httpStatus int) {
		t.Helper()
		ev, err := e.Store.ProtocolEvidence(ctx, token, "actual", "chat", "chat", "multimodal")
		if err != nil || ev.Status != status || ev.ErrorCode != code || ev.HTTPStatus != httpStatus {
			t.Fatalf("multimodal = %q/%q/http %d, want %q/%q/http %d (%v)", ev.Status, ev.ErrorCode, ev.HTTPStatus, status, code, httpStatus, err)
		}
	}
	// An explicit body rejection is attributable to the capability requested.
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
		t.Fatalf("unrequested dimension gained evidence: %+v (%v)", ev, err)
	}
}
