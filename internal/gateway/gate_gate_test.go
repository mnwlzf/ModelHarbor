package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/observability"
	protocolpkg "modelharbor/internal/protocol"
)

// gateEventSink records the events the engine emits instead of writing them to the
// observability store.
type gateEventSink struct {
	mu     sync.Mutex
	events []observability.Event
}

func (c *gateEventSink) WriteBatch(_ context.Context, events []observability.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, events...)
	return nil
}

func (c *gateEventSink) ofKind(kind string) []observability.Event {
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

func captureObservability(t *testing.T) *gateEventSink {
	t.Helper()
	sink := &gateEventSink{}
	observability.Register(sink)
	t.Cleanup(func() { observability.Close() })
	return sink
}

func flushObservability(t *testing.T) {
	t.Helper()
	require.NoError(t, observability.Flush(context.Background()))
}

func chatPayload(t *testing.T, body string) *protocolpkg.PreparedRequest {
	t.Helper()
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	request, err := protocolpkg.PrepareRequest("chat", payload)
	require.NoError(t, err)
	return request
}

// A key whose candidate has never been probed is admitted (unknown → allowed). The
// pre-redesign gate is still available as gate.policy=strict, where the same route
// reports no eligible upstream.
func TestUnprovenCandidateIsAdmittedUnlessPolicyIsStrict(t *testing.T) {
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	_, err := e.Store.DB.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=?`, tokens[0])
	require.NoError(t, err)
	body := `{"model":"public","messages":[{"role":"user","content":"hello"}]}`
	w := invoke(e, key, "/v1/chat/completions", body)
	require.EqualValues(t, http.StatusOK, w.Code, "unproven key refused: %d %s", w.Code, w.Body.String())
	detail := lastDetail(t, e)
	require.False(t, detail.Request.Decision.Degraded, "a plain admission reported as degraded: %+v", detail.Request.Decision)

	require.NoError(t, e.Store.SetGatePolicy(ctx, "strict"))
	w = invoke(e, key, "/v1/chat/completions", body)
	require.EqualValues(t, http.StatusServiceUnavailable, w.Code, "strict admitted an unproven key: %d %s", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "no_eligible_upstream")
	// The reason that blocked the route is the old one, not a new code.
	c := candidateByToken(t, planWith(t, e, route, *route.Gateway, nil), tokens[0])
	require.False(t, c.Eligible, "strict admitted an unproven candidate: %+v", c)
	require.EqualValues(t, "model_probe_required", c.Reason, "strict admitted an unproven candidate: %+v", c)
}

// Capability evidence only vetoes: a fresh failure excludes the path, a stale one
// does not.
func TestFreshCapabilityFailureExcludesCandidate(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	snapshot, err := e.Store.ProtocolSnapshot(ctx, tokens[0])
	require.NoError(t, err)
	require.NoError(t, e.Store.SaveProtocolEvidence(ctx, tokens[0], "actual", "chat", "chat", "streaming", "failed", "upstream_request_rejected", "business_request", snapshot, time.Now(), time.Hour))
	request := chatPayload(t, `{"model":"public","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	d := planWith(t, e, route, *route.Gateway, request)
	failed := candidateByToken(t, d, tokens[0])
	require.False(t, failed.Eligible, "a current capability failure was admitted: %+v", failed)
	require.EqualValues(t, "evidence_failed", failed.Reason, "capability failure reason lost: %+v", failed)
	require.True(t, candidateByToken(t, d, tokens[1]).Eligible, "a healthy path was excluded: %+v", d.Candidates)
	require.False(t, d.Degraded, "evidence failures must not trigger the health fallback: %+v", d)

	// The same failure, aged out of its window, stops vetoing.
	_, err = e.Store.DB.ExecContext(ctx, `UPDATE protocol_evidence SET valid_until=? WHERE token_id=? AND feature='streaming'`, time.Now().Add(-time.Hour).Unix(), tokens[0])
	require.NoError(t, err)
	d = planWith(t, e, route, *route.Gateway, request)
	require.True(t, candidateByToken(t, d, tokens[0]).Eligible, "an expired capability failure still vetoed: %+v", d.Candidates)
}

// §3.7: when every candidate is cooling, the healthiest one is admitted with
// Degraded=true and the durable attempt re-check honours that verdict instead of
// refusing the request a second time.
func TestAllCoolingFallbackAdmitsHealthiestCandidate(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		success(w)
	}, 2)
	ctx := context.Background()
	for _, c := range route.Channels {
		require.NoError(t, e.Store.SetCooldown(ctx, fmt.Sprintf("channel:%d", c.ID), "upstream_temporary_failure", time.Now().Add(time.Minute)))
	}
	d := planWith(t, e, route, *route.Gateway, nil)
	require.True(t, d.Degraded, "all-cooling route returned no decision: %+v", d)
	eligible := 0
	for _, c := range d.Candidates {
		if c.Eligible {
			eligible++
			require.EqualValues(t, "all_cooling_fallback", c.Reason, "fallback candidate not marked: %+v", c)
			require.NotEmpty(t, c.CooldownUntil, "fallback forgot the cooldown it bypassed: %+v", c)
		}
	}
	require.EqualValues(t, 1, eligible, "fallback admitted more than one candidate: %+v", d.Candidates)
	chosen := e.Select(d, true)
	require.NotNil(t, chosen)
	require.EqualValues(t, tokens[0], chosen.Channel.TokenID, "fallback ignored route priority: %+v", d.Candidates)

	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "degraded fallback was refused downstream: %d %s", w.Code, w.Body.String())
	mu.Lock()
	calls := append([]string{}, seen...)
	mu.Unlock()
	require.Equal(t, []string{"Bearer upstream-secret-1"}, calls, "the degraded attempt did not reach the cooling channel")
	detail := lastDetail(t, e)
	require.True(t, detail.Request.Decision.Degraded, "degraded fallback was not persisted: %+v", detail.Request.Decision)
	require.EqualValues(t, "succeeded", detail.Request.Status, "degraded fallback did not succeed: %+v", detail.Request)
}

// Structural denials are never converted into a fallback: a route whose only
// candidate is disabled must keep reporting no eligible upstream.
func TestFallbackNeverBypassesPermissionOrConfiguration(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("planning contacted upstream") }, 1)
	ctx := context.Background()
	_, err := e.Store.DB.ExecContext(ctx, `UPDATE route_channels SET disabled=1 WHERE token_id=?`, tokens[0])
	require.NoError(t, err)
	require.NoError(t, e.Store.SetCooldown(ctx, fmt.Sprintf("channel:%d", route.Channels[0].ID), "upstream_temporary_failure", time.Now().Add(time.Minute)))
	routes, err := e.Store.Routes(ctx)
	require.NoError(t, err)
	require.Len(t, routes, 1)
	d, err := e.Plan(ctx, domain.KeyPolicy{Enabled: true, RouteIDs: []int64{routes[0].ID}}, routes[0], *routes[0].Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.False(t, d.Degraded, "a disabled channel was admitted as a fallback: %+v", d)
	require.Nil(t, e.Select(d, false), "a disabled channel was selected: %+v", d)
}

// The capability fuse is one hour by default and configurable as
// capability.softTtl: a channel that rejected `tools` becomes usable again once the
// window runs out, and `unverified` never blocks at all.
func TestFailedCapabilityReopensChannelAfterTheFuseWindow(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	snapshot, err := e.Store.ProtocolSnapshot(ctx, tokens[0])
	require.NoError(t, err)
	toolsRequest := chatPayload(t, `{"model":"public","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`)
	require.NoError(t, e.Store.SaveProtocolEvidence(ctx, tokens[0], "actual", "chat", "chat", "tools", "failed", "upstream_request_rejected", "business_request", snapshot, time.Now(), 24*time.Hour))
	c := candidateByToken(t, planWith(t, e, route, *route.Gateway, toolsRequest), tokens[0])
	require.False(t, c.Eligible, "a fresh tools failure was admitted: %+v", c)
	require.EqualValues(t, "evidence_failed", c.Reason, "a fresh tools failure was admitted: %+v", c)
	// Age the verdict past the one-hour fuse while it keeps its day-long validity.
	_, err = e.Store.DB.ExecContext(ctx, `UPDATE protocol_evidence SET tested_at=? WHERE token_id=? AND feature='tools'`, time.Now().Add(-61*time.Minute).Unix(), tokens[0])
	require.NoError(t, err)
	require.True(t, candidateByToken(t, planWith(t, e, route, *route.Gateway, toolsRequest), tokens[0]).Eligible, "the capability fuse did not reopen the channel")
	// A 15 minute old failure is still inside the default window but outside a
	// configured 10 minute one.
	_, err = e.Store.DB.ExecContext(ctx, `UPDATE protocol_evidence SET tested_at=? WHERE token_id=? AND feature='tools'`, time.Now().Add(-15*time.Minute).Unix(), tokens[0])
	require.NoError(t, err)
	require.False(t, candidateByToken(t, planWith(t, e, route, *route.Gateway, toolsRequest), tokens[0]).Eligible, "a 15 minute old failure was admitted under the one hour fuse")
	require.NoError(t, e.Store.SetSoftCapabilityTTL(ctx, 10*time.Minute))
	require.True(t, candidateByToken(t, planWith(t, e, route, *route.Gateway, toolsRequest), tokens[0]).Eligible, "capability.softTtl was ignored by the planner")
}

// `tools` and `reasoning` are no longer gated on missing evidence: a key without
// any capability proof still routes them, which is what makes the in-request
// degradation of the redesign reachable at all.
func TestUnverifiedToolsAndReasoningAreAdmitted(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	_, err := e.Store.DB.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=?`, tokens[0])
	require.NoError(t, err)
	for _, body := range []string{
		`{"model":"public","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`,
		`{"model":"public","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`,
	} {
		c := candidateByToken(t, planWith(t, e, route, *route.Gateway, chatPayload(t, body)), tokens[0])
		require.True(t, c.Eligible, "unverified capability refused the request: %+v", c)
	}
}

// fallbackBetter encodes §3.7's ranking: most recent success, then route priority,
// then score.
func TestFallbackRanking(t *testing.T) {
	now := time.Now()
	candidate := func(id int64, priority int, score float64) domain.GatewayCandidate {
		return domain.GatewayCandidate{Channel: domain.Channel{ID: id, Priority: priority}, Score: score}
	}
	recent, older, fresh := candidate(1, 0, .5), candidate(2, 5, .9), candidate(3, 9, .1)
	lastSuccess := map[int64]time.Time{2: now, 3: now.Add(-time.Hour)}
	require.True(t, fallbackBetter(older, recent, lastSuccess), "recent success must beat route priority")
	require.False(t, fallbackBetter(fresh, older, lastSuccess), "a never-used channel must rank below one that worked")
	// Without any success history, priority decides and score breaks the tie.
	require.True(t, fallbackBetter(recent, older, map[int64]time.Time{}), "priority not used")
	same := candidate(4, 0, .9)
	require.True(t, fallbackBetter(same, candidate(5, 0, .5), map[int64]time.Time{}), "score not used")
}

// The gate.decision event must carry the contract's candidate snapshot so a 503 can
// be explained per candidate (docs/probe-observability.md §2.2).
func TestGateDecisionEventCarriesCandidateSnapshot(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	sink := captureObservability(t)
	_, err := e.Store.DB.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=?`, tokens[0])
	require.NoError(t, err)
	require.NoError(t, e.Store.SetCooldown(ctx, fmt.Sprintf("channel:%d", route.Channels[1].ID), "upstream_rate_limited", time.Now().Add(2*time.Minute)))
	cfg := *route.Gateway
	// A streaming request makes the missing capability evidence observable; with no
	// request there is nothing to prove, and the candidate is plain "eligible".
	request := chatPayload(t, `{"model":"public","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	d, err := e.Plan(ctx, domain.KeyPolicy{Enabled: true, RouteIDs: []int64{route.ID}}, route, cfg, "chat", 1, 1, nil, request)
	require.NoError(t, err)
	flushObservability(t)

	events := sink.ofKind(observability.KindGateDecision)
	require.Len(t, events, 1, "gate.decision not emitted once per plan")
	event := events[0]
	require.EqualValues(t, "chosen", event.Outcome, "outcome %+v", event)
	require.EqualValues(t, route.ID, event.Fields["routeId"])
	require.EqualValues(t, route.Version, event.Fields["routeVersion"])
	require.EqualValues(t, d.Strategy, event.Fields["strategy"])
	require.EqualValues(t, d.Model, event.Model)
	require.EqualValues(t, "chat", event.Protocol)
	chosen, ok := event.Fields["chosen"].(map[string]any)
	require.True(t, ok, "chosen candidate missing: %+v", event.Fields)
	require.EqualValues(t, tokens[0], chosen["tokenId"])
	candidates, ok := event.Fields["candidates"].([]map[string]any)
	require.True(t, ok, "candidate snapshot missing: %+v", event.Fields)
	require.Len(t, candidates, 2)
	for _, item := range candidates {
		for _, key := range []string{"channelId", "tokenId", "eligible", "reason", "state"} {
			require.Contains(t, item, key, "candidate snapshot is missing %q: %+v", key, item)
		}
	}
	// The unproven candidate was admitted as the new "unknown, allowed" verdict.
	require.EqualValues(t, true, candidates[0]["eligible"])
	require.EqualValues(t, "unknown_allowed", candidates[0]["reason"])
	require.EqualValues(t, "unknown", candidates[0]["state"])
	// The cooling candidate is reported with the contract code and its deadline.
	require.EqualValues(t, false, candidates[1]["eligible"])
	require.EqualValues(t, "cooldown_active", candidates[1]["reason"])
	require.EqualValues(t, "failed", candidates[1]["state"])
	require.Contains(t, candidates[1], "cooldownUntil")
}

// A degraded fallback is reported as degraded_fallback with the fallback reason.
func TestGateDecisionEventReportsDegradedFallback(t *testing.T) {
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	sink := captureObservability(t)
	require.NoError(t, e.Store.SetCooldown(ctx, fmt.Sprintf("channel:%d", route.Channels[0].ID), "upstream_temporary_failure", time.Now().Add(time.Minute)))
	_, err := e.Plan(ctx, domain.KeyPolicy{Enabled: true, RouteIDs: []int64{route.ID}}, route, *route.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	flushObservability(t)
	events := sink.ofKind(observability.KindGateDecision)
	require.Len(t, events, 1)
	require.EqualValues(t, "degraded_fallback", events[0].Outcome)
	require.EqualValues(t, "all_cooling_fallback", events[0].Reason)
	candidates, ok := events[0].Fields["candidates"].([]map[string]any)
	require.True(t, ok)
	require.EqualValues(t, "all_cooling_fallback", candidates[0]["reason"])
	require.EqualValues(t, true, candidates[0]["eligible"])
}

// A route with no candidate at all still reports no_candidate, so the read side can
// tell "nothing to try" from "everything was filtered".
func TestGateDecisionEventReportsNoCandidate(t *testing.T) {
	e, _, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("planning contacted upstream") }, 1)
	ctx := context.Background()
	sink := captureObservability(t)
	_, err := e.Store.DB.ExecContext(ctx, `UPDATE route_channels SET disabled=1 WHERE token_id=?`, tokens[0])
	require.NoError(t, err)
	routes, err := e.Store.Routes(ctx)
	require.NoError(t, err)
	require.Len(t, routes, 1)
	_, err = e.Plan(ctx, domain.KeyPolicy{Enabled: true, RouteIDs: []int64{routes[0].ID}}, routes[0], *routes[0].Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	flushObservability(t)
	events := sink.ofKind(observability.KindGateDecision)
	require.Len(t, events, 1)
	require.EqualValues(t, "no_candidate", events[0].Outcome)
	require.NotContains(t, events[0].Fields, "chosen")
}
