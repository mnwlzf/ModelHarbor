package gateway

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// A fully consumed or zero budget admits nothing, even when the request has no
// known price and would reserve nothing.
func TestZeroBudgetRejectedBeforeUpstream(t *testing.T) {
	var calls int
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		success(w)
	}, 1)
	zero := int64(0)
	_, key, err := e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "zero-budget", RouteIDs: []int64{route.ID}, MaxRpm: 0, MaxInflight: 0, BudgetMicro: &zero})
	require.NoError(t, err)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, http.StatusTooManyRequests, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.EqualValues(t, 0, calls, "upstream contacted despite exhausted budget: %d", calls)
}

// A candidate whose estimate no longer fits the remaining allowance is filtered
// while planning instead of failing after admission.
func TestPlanFiltersCandidateOverRemainingBudget(t *testing.T) {
	var calls int
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		success(w)
	}, 1)
	tiny := int64(1)
	_, key, err := e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "tiny-budget", RouteIDs: []int64{route.ID}, MaxRpm: 0, MaxInflight: 0, BudgetMicro: &tiny})
	require.NoError(t, err)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	// A budget ceiling is a client quota, not an outage: the same condition is a
	// 429 on the attempt path, so the planning path must not answer 503.
	require.EqualValues(t, http.StatusTooManyRequests, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	require.EqualValues(t, 0, calls, "oversized candidate was attempted: %d", calls)
}

// An explicit zero-cost rejection must also release the durable reservation.
func TestExplicitRejectionReleasesDurableReservation(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"rejected"}}`)
	}, 1)
	if w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`); w.Code != http.StatusBadRequest {
		require.EqualValues(t, http.StatusBadRequest, w.Code, "status=%d", w.Code)
	}
	var reserved int
	require.NoError(t, e.Store.DB.QueryRow(`SELECT reserved_micro FROM proxy_requests ORDER BY started_at DESC LIMIT 1`).Scan(&reserved))
	require.EqualValues(t, 0, reserved, "durable reservation not released: %d", reserved)
}

// Eligibility is re-checked inside the attempt transaction, so a candidate that
// became ineligible after planning is refused instead of being sent upstream.
func TestAttemptRecheckRejectsStaleCandidate(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	p, key, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "stale", RouteIDs: []int64{route.ID}, MaxRpm: 0, MaxInflight: 0})
	require.NoError(t, err)
	channel := route.Channels[0]
	now := time.Now().UTC().Format(time.RFC3339Nano)
	request := domain.ProxyRequest{ID: "stale-request", KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: now}
	request.AttemptCount = 1
	require.NoError(t, e.Store.BeginProxyRequest(ctx, request))
	attempt := domain.ProxyAttempt{RequestID: request.ID, Sequence: 1, AccountID: channel.AccountID, TokenID: tokens[0], ChannelID: channel.ID, UpstreamModel: channel.UpstreamModel, Status: "running"}
	// The channel gains a live cooldown after the plan was produced.
	if _, err := e.Store.DB.Exec(`INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?)`,
		"channel:"+itoa(channel.ID), time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano), "upstream_temporary_failure"); err != nil {
		require.NoError(t, err)
	}
	err = e.Store.RecordAttemptStart(ctx, request, attempt, 0)
	require.Error(t, err, "stale candidate accepted")
	require.True(t, isStale(err), "expected stale rejection, got %v", err)
	_ = key
	_ = sql.ErrNoRows
}

func isStale(err error) bool {
	return err != nil && err.Error() == "candidate is no longer eligible"
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	out := ""
	for v > 0 {
		out = string(rune('0'+v%10)) + out
		v /= 10
	}
	return out
}
