package gateway

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

func TestUnboundKeyUsesModelCandidatesAndSourceRestrictions(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	p, secret, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "unbound", TokenIDs: []int64{tokens[1]}})
	require.NoError(t, err)
	require.EqualValues(t, 0, len(p.RouteIDs), "key bound to route %v", p)
	d, err := e.Plan(ctx, p, route, *route.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.False(t, d.Candidates[0].Eligible, "source restrictions not applied: %+v", d.Candidates)
	require.EqualValues(t, "upstream_key_not_allowed", d.Candidates[0].Reason, "source restrictions not applied: %+v", d.Candidates)
	require.True(t, d.Candidates[1].Eligible, "source restrictions not applied: %+v", d.Candidates)
	w := invoke(e, secret, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, 200, w.Code, "unbound request: %d %s", w.Code, w.Body.String())
}

func TestZeroLimitsAllowConcurrentAdmissionsAndUnlimitedUpstream(t *testing.T) {
	e, secret, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	p, err := e.Store.AuthenticateDownstream(ctx, secret)
	require.NoError(t, err)
	p.MaxRpm, p.MaxInflight = 0, 0
	for i := 0; i < 12; i++ {
		r := domain.ProxyRequest{ID: fmt.Sprintf("unlimited-%d", i), KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if err := e.Admit(ctx, p, r); err != nil {
			require.NoError(t, err, "%v %v", i, err)
		}
		defer e.ReleaseKey(p.ID)
	}
	c := domain.GatewayCandidate{Channel: route.Channels[0], TokenSettings: domain.TokenGatewaySettings{MaxKeyInflight: 0}}
	for i := 0; i < 12; i++ {
		require.True(t, e.Acquire(c, 0), "unlimited upstream blocked %v", i)
		defer e.Release(c)
	}
	require.False(t, e.Acquire(c, 1), "positive account cap ignored")
	c.TokenSettings.MaxKeyInflight = 1
	require.False(t, e.Acquire(c, 0), "positive key cap ignored")
}

// Evidence is key scoped, and a key without it is no longer unusable: the balanced
// policy admits the unproven candidate ("unknown, allowed") without disabling the
// key. gate.policy=strict keeps the old refusal for the same candidate.
func TestManualModelRequiresKeyScopedProbe(t *testing.T) {
	e, secret, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	if _, err := e.Store.DB.ExecContext(ctx, "DELETE FROM protocol_evidence WHERE token_id=?", tokens[0]); err != nil {
		require.NoError(t, err)
	}
	p, err := e.Store.AuthenticateDownstream(ctx, secret)
	require.NoError(t, err)
	d, err := e.Plan(ctx, p, route, *route.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.True(t, d.Candidates[0].Eligible, "unproven key excluded under the balanced policy: %+v", d.Candidates)
	require.EqualValues(t, "eligible", d.Candidates[0].Reason, "unproven key excluded under the balanced policy: %+v", d.Candidates)
	require.False(t, d.Degraded, "an admitted route reported as degraded: %+v", d)
	require.True(t, d.Candidates[1].Eligible, "probe gate not key scoped: %+v", d.Candidates)
	var enabled bool
	require.NoError(t, e.Store.DB.QueryRowContext(ctx, "SELECT enabled FROM account_tokens WHERE id=?", tokens[0]).Scan(&enabled))
	require.True(t, enabled, "unprobed model disabled entire key")
	// strict: the same candidate is refused because its evidence is missing.
	require.NoError(t, e.Store.SetGatePolicy(ctx, "strict"))
	d, err = e.Plan(ctx, p, route, *route.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.EqualValues(t, "model_probe_required", d.Candidates[0].Reason, "strict admitted unproven evidence: %+v", d.Candidates)
	require.False(t, d.Candidates[0].Eligible, "strict admitted unproven evidence: %+v", d.Candidates)
	require.True(t, d.Candidates[1].Eligible, "strict rejected the proven key: %+v", d.Candidates)
}
