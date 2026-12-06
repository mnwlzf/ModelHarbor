package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// C1: an upstream 402 means one account ran out of credit. It must authorize a
// failover to a sibling account on the same route (and cool the empty wallet
// account-wide) instead of stopping at the first attempt and answering 502 for
// every request that keeps selecting the same priority channel.
func TestUpstream402FailsOverToSiblingAccount(t *testing.T) {
	var calls atomic.Int32
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = io.WriteString(w, `{"error":"no credit"}`)
			return
		}
		success(w)
	}, 2)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, http.StatusOK, w.Code, "%d %s", w.Code, w.Body.String())
	require.GreaterOrEqual(t, calls.Load(), int32(2), "the request never reached the second account")

	d := lastDetail(t, e)
	require.Len(t, d.Attempts, 2, "attempts: %+v", d.Attempts)
	require.EqualValues(t, "billing_required", d.Attempts[0].Reason, "%+v", d.Attempts[0])
	// The internal record keeps the real upstream status; only the client-facing
	// mapping changes.
	require.EqualValues(t, http.StatusPaymentRequired, d.Attempts[0].HTTPStatus, "%+v", d.Attempts[0])
	require.EqualValues(t, "succeeded", d.Request.Status, "%+v", d.Request)

	// The debtor account is cooled; the healthy sibling account is not.
	ctx := context.Background()
	var debtor, healthy int64
	for _, c := range route.Channels {
		if c.TokenID == tokens[0] {
			debtor = c.AccountID
		} else {
			healthy = c.AccountID
		}
	}
	require.NotZero(t, debtor)
	require.NotZero(t, healthy)
	until, reason, err := e.Store.Cooldown(ctx, fmt.Sprintf("account:%d", debtor))
	require.NoError(t, err)
	require.EqualValues(t, "billing_required", reason, "account cooldown reason: %q", reason)
	require.NotEmpty(t, until)
	// Billing state belongs to the credential, so the key scope must stay free:
	// a token-scoped row would leave a sibling key of the same empty wallet in
	// rotation.
	for _, c := range route.Channels {
		if c.TokenID != tokens[0] {
			continue
		}
		tokenUntil, _, err := e.Store.Cooldown(ctx, fmt.Sprintf("token:%d", c.TokenID))
		require.NoError(t, err)
		require.Empty(t, tokenUntil, "402 wrote a token-scoped cooldown")
	}
	healthyUntil, _, err := e.Store.Cooldown(ctx, fmt.Sprintf("account:%d", healthy))
	require.NoError(t, err)
	require.Empty(t, healthyUntil, "the healthy account was cooled")
}

// The cooldown must actually take the empty wallet out of rotation for the next
// request instead of sending it upstream again.
func TestUpstream402CooldownSkipsTheAccountOnTheNextRequest(t *testing.T) {
	var calls atomic.Int32
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = io.WriteString(w, `{"error":"no credit"}`)
			return
		}
		success(w)
	}, 2)
	body := `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
	require.EqualValues(t, http.StatusOK, invoke(e, key, "/v1/chat/completions", body).Code)
	first := calls.Load()
	require.GreaterOrEqual(t, first, int32(2))

	w := invoke(e, key, "/v1/chat/completions", body)
	require.EqualValues(t, http.StatusOK, w.Code, "%d %s", w.Code, w.Body.String())
	require.EqualValues(t, first+1, calls.Load(), "the cooled account was contacted again")
}

// C4: the client-facing contract must not leak the internal billing literal. The
// internal code stays billing_required in logs and request records, while the
// wire body carries a stable code and a readable message.
func TestUpstreamBillingRequiredBodyIsTranslated(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":"no credit"}`)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, http.StatusBadGateway, w.Code, "%d %s", w.Code, w.Body.String())
	var body struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	require.EqualValues(t, "upstream_billing_unavailable", body.Error.Code, w.Body.String())
	require.EqualValues(t, "gateway_error", body.Error.Type, w.Body.String())
	require.Contains(t, body.Error.Message, "余额不足", w.Body.String())
	require.NotContains(t, w.Body.String(), "billing_required", "internal billing code leaked to the client")
	// The internal record still carries the real reason.
	d := lastDetail(t, e)
	require.EqualValues(t, "billing_required", d.Request.ErrorCode, "%+v", d.Request)
	require.EqualValues(t, http.StatusPaymentRequired, d.Attempts[0].HTTPStatus, "%+v", d.Attempts[0])
	// A 402 attempt produced no token, so its reservation is released instead of
	// staying as an unknown charge.
	require.Zero(t, d.Request.ReservedMicro, "%+v", d.Request)
	require.NotNil(t, d.Request.CostMicro, "%+v", d.Request)
	require.Zero(t, *d.Request.CostMicro, "%+v", d.Request)
}

// A 402 with Retry-After must honour that window instead of the default one.
func TestUpstream402HonoursRetryAfter(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":"no credit"}`)
	}, 1)
	_ = invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	until, reason, err := e.Store.Cooldown(context.Background(), fmt.Sprintf("account:%d", route.Channels[0].AccountID))
	require.NoError(t, err)
	require.EqualValues(t, "billing_required", reason)
	at, err := time.Parse(time.RFC3339Nano, until)
	require.NoError(t, err)
	require.True(t, at.After(time.Now().Add(time.Minute)), "Retry-After was ignored: %s", until)
}
