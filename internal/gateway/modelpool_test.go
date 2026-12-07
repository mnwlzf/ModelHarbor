package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

// An expired cooldown is the scheduling signal for the pool worker's limited
// recovery probe. The planner keeps the candidate out of rotation while that
// recovery is pending, but §3.7 forbids turning "everything is cooling" into a
// 503: with no other candidate the healthiest excluded one is admitted as the
// degraded fallback.
func TestExpiredCooldownWithPendingRecoveryKeepsBusinessTrafficOut(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("planning contacted upstream") }, 1)
	ctx := context.Background()
	token, now := tokens[0], time.Now()
	cfg, err := e.Store.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.Enabled, cfg.AutoProbe, cfg.Protocols = true, true, []string{"chat"}
	require.NoError(t, e.Store.SetPoolConfig(ctx, token, cfg))
	// Only a model that ever worked can be re-probed; that row is what makes the
	// recovery "pending" for this key.
	_, err = e.Store.DB.ExecContext(ctx, `INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at) VALUES(?,?,?,?,?,?,?)`,
		token, "actual", "chat", "passed", now.Unix(), now.Add(time.Hour).Unix(), now.Unix())
	require.NoError(t, err)
	require.NoError(t, e.Store.SetCooldown(ctx, fmt.Sprintf("channel:%d", route.Channels[0].ID), "upstream_temporary_failure", now.Add(-time.Minute)))
	pending, err := e.Store.AutomaticRecovery(ctx, token, "actual", "chat")
	require.NoError(t, err)
	require.True(t, pending, "test did not enter the recovery path")

	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(`{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`), &payload))
	request, err := protocolpkg.PrepareRequest("chat", payload)
	require.NoError(t, err)
	cfgRoute := *route.Gateway
	d := planWith(t, e, route, cfgRoute, request)
	c := candidateByToken(t, d, token)
	require.True(t, d.Degraded, "all-cooling route returned an empty decision: %+v", d)
	require.True(t, c.Eligible, "all-cooling fallback not admitted: %+v", c)
	require.EqualValues(t, "all_cooling_fallback", c.Reason, "all-cooling fallback not marked: %+v", c)
	require.Len(t, c.Cooldowns, 1, "fallback lost the cooldown it bypassed: %+v", c)
	require.EqualValues(t, "upstream_temporary_failure", c.Cooldowns[0].Reason, "fallback lost the cooldown it bypassed: %+v", c)

	// Without an opted-in recovery the expired row is only a scheduling hint, and
	// ordinary traffic is admitted again — no degradation involved.
	cfg, err = e.Store.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.AutoProbe = false
	require.NoError(t, e.Store.SetPoolConfig(ctx, token, cfg))
	pending, err = e.Store.AutomaticRecovery(ctx, token, "actual", "chat")
	require.NoError(t, err)
	require.False(t, pending)
	d = planWith(t, e, route, cfgRoute, request)
	c = candidateByToken(t, d, token)
	require.True(t, c.Eligible, "expired cooldown still blocked traffic without a recovery: %+v", c)
	require.False(t, d.Degraded, "healthy route reported as degraded: %+v", d)
}

func TestModelPoolDynamicGrantStillAppliesSourceRateAndProtocolRestrictions(t *testing.T) {
	e, _, manual, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	now := time.Now()
	// This test supplies its own observations, not the manual-route fixture's.
	if _, err := e.Store.DB.ExecContext(ctx, "DELETE FROM protocol_evidence"); err != nil {
		require.NoError(t, err)
	}
	for i, token := range tokens {
		cfg, err := e.Store.PoolConfig(ctx, token)
		require.NoError(t, err)
		cfg.Enabled = true
		cfg.Protocols = []string{"chat", "messages"}
		err = e.Store.SetPoolConfig(ctx, token, cfg)
		require.NoError(t, err)
		cfg, err = e.Store.PoolConfig(ctx, token)
		require.NoError(t, err)
		w := persistence.PoolWork{TokenID: token, Version: cfg.Version, Config: cfg}
		err = e.Store.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, token).Scan(&w.SealedKey)
		require.NoError(t, err)
		err = e.Store.CommitPoolCatalog(ctx, w, []string{"actual"}, now)
		require.NoError(t, err)
		w.CatalogVersion = 1
		w.Model = "actual"
		w.Protocol = []string{"chat", "messages"}[i]
		err = e.Store.CommitPoolProbe(ctx, w, "passed", "", domain.Usage{}, now)
		require.NoError(t, err)
	}
	routes, err := e.Store.Routes(ctx)
	require.NoError(t, err)
	var pool domain.Route
	for _, r := range routes {
		if r.Managed {
			pool = r
		}
	}
	require.NotEqualValues(t, 0, pool.ID, "managed pool missing")
	policy := domain.KeyPolicy{Enabled: true, FollowModelPool: true}
	d, err := e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	// Balanced admission (the default): only a fresh failure excludes a capability,
	// so an unproven protocol is "unknown, allowed" rather than unavailable.
	require.True(t, d.Candidates[0].Eligible, "probed protocol excluded %v", d)
	require.True(t, d.Candidates[1].Eligible, "unproven protocol excluded under the balanced policy %v", d)
	// The pre-redesign gate is still reachable as gate.policy=strict, and it is
	// what refuses an unverified advanced capability.
	require.NoError(t, e.Store.SetGatePolicy(ctx, "strict"))
	for _, body := range []string{
		`{"model":"actual","messages":[{"role":"user","content":"hi"}],"max_tokens":5,"stream":true}`,
		`{"model":"actual","messages":[{"role":"user","content":"hi"}],"max_tokens":5,"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`,
	} {
		var payload map[string]json.RawMessage
		err = json.Unmarshal([]byte(body), &payload)
		require.NoError(t, err)
		request, err := protocolpkg.PrepareRequest("chat", payload)
		require.NoError(t, err)
		limited, err := e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil, request)
		require.NoError(t, err)
		require.Nil(t, e.Select(limited, false), "basic probe authorized an unverified feature %v", limited)
		require.True(t, strings.Contains(limited.Candidates[0].Reason, "capability_unverified"), "basic probe authorized an unverified feature %v", limited)
	}
	require.NoError(t, e.Store.SetGatePolicy(ctx, "balanced"))
	d, err = e.Plan(ctx, policy, manual, *manual.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.True(t, d.Candidates[0].Eligible, "manual route must use the same per-key protocol evidence %v", d)
	require.True(t, d.Candidates[1].Eligible, "an unproven manual path is admitted under the balanced policy %v", d)
	policy.TokenIDs = []int64{tokens[1]}
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.EqualValues(t, "upstream_key_not_allowed", d.Candidates[0].Reason, "source restriction bypass %v", d)
	if selected := e.Select(d, false); selected == nil || selected.Channel.TokenID != tokens[1] {
		require.FailNowf(t, "", "source restriction bypass: selected %+v from %v", selected, candidateDiagnostics(d.Candidates))
	}
	policy.TokenIDs = nil
	limit := 0.5
	policy.MaxRate = &limit
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.EqualValues(t, "effective_rate_above_maximum", d.Candidates[0].Reason, "rate restriction bypass %v", d)
	policy.MaxRate = nil
	budget := int64(100)
	policy.BudgetMicro = &budget
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.EqualValues(t, "budget_requires_known_price", d.Candidates[0].Reason, "unknown pool pricing bypassed budget %v", d)
	policy.BudgetMicro = nil
	// Expired evidence is "unknown", not "unavailable": the balanced policy admits
	// it, gate.policy=strict still refuses the same route snapshot.
	_, err = e.Store.DB.Exec(`UPDATE model_pool_probes SET valid_until=?`, now.Add(-time.Second).Unix())
	require.NoError(t, err)
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.True(t, d.Candidates[0].Eligible, "expired pool evidence blocked the balanced policy %v", d)
	require.NoError(t, e.Store.SetGatePolicy(ctx, "strict"))
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	raw, _ := json.Marshal(d)
	require.EqualValues(t, "model_probe_required", d.Candidates[0].Reason, "stale probe admitted under strict %v", string(raw))
}
