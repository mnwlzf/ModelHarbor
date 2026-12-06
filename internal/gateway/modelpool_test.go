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
// recovery probe, not a free pass for business traffic. Plan keeps the candidate
// ineligible while that recovery is pending, so the tolerance in the durable
// attempt re-check (an expired row does not block) cannot skip the recovery.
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
	c := candidateByToken(t, planWith(t, e, route, cfgRoute, request), token)
	require.False(t, c.Eligible, "business traffic bypassed the pending recovery: %+v", c)
	require.EqualValues(t, "upstream_recovery_pending", c.Reason, "business traffic bypassed the pending recovery: %+v", c)

	// Without an opted-in recovery the expired row is only a scheduling hint, and
	// ordinary traffic is admitted again (it is the row's expiry that admits it).
	cfg, err = e.Store.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.AutoProbe = false
	require.NoError(t, e.Store.SetPoolConfig(ctx, token, cfg))
	pending, err = e.Store.AutomaticRecovery(ctx, token, "actual", "chat")
	require.NoError(t, err)
	require.False(t, pending)
	c = candidateByToken(t, planWith(t, e, route, cfgRoute, request), token)
	require.True(t, c.Eligible, "expired cooldown still blocked traffic without a recovery: %+v", c)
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
	require.True(t, d.Candidates[0].Eligible, "unprobed protocol selected %v", d)
	require.False(t, d.Candidates[1].Eligible, "unprobed protocol selected %v", d)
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
	d, err = e.Plan(ctx, policy, manual, *manual.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.True(t, d.Candidates[0].Eligible, "manual route must use the same per-key protocol evidence %v", d)
	require.EqualValues(t, "model_probe_required", d.Candidates[1].Reason, "manual route must use the same per-key protocol evidence %v", d)
	policy.TokenIDs = []int64{tokens[1]}
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	require.EqualValues(t, "upstream_key_not_allowed", d.Candidates[0].Reason, "source restriction bypass %v", d)
	require.Nil(t, e.Select(d, false), "source restriction bypass %v", d)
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
	// Even a stale admitted route snapshot must not bypass expiry/config removal.
	_, err = e.Store.DB.Exec(`UPDATE model_pool_probes SET valid_until=?`, now.Add(-time.Second).Unix())
	require.NoError(t, err)
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	require.NoError(t, err)
	if d.Candidates[0].Reason != "model_probe_required" {
		raw, _ := json.Marshal(d)
		require.EqualValues(t, "model_probe_required", d.Candidates[0].Reason, "stale probe admitted %v", string(raw))
	}
}
