package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
)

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
