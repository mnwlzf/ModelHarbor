package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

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
		t.Fatal(err)
	}
	for i, token := range tokens {
		cfg, err := e.Store.PoolConfig(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Enabled = true
		cfg.Protocols = []string{"chat", "messages"}
		if err = e.Store.SetPoolConfig(ctx, token, cfg); err != nil {
			t.Fatal(err)
		}
		cfg, err = e.Store.PoolConfig(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		w := persistence.PoolWork{TokenID: token, Version: cfg.Version, Config: cfg}
		if err = e.Store.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, token).Scan(&w.SealedKey); err != nil {
			t.Fatal(err)
		}
		if err = e.Store.CommitPoolCatalog(ctx, w, []string{"actual"}, now); err != nil {
			t.Fatal(err)
		}
		w.CatalogVersion = 1
		w.Model = "actual"
		w.Protocol = []string{"chat", "messages"}[i]
		if err = e.Store.CommitPoolProbe(ctx, w, "passed", "", domain.Usage{}, now); err != nil {
			t.Fatal(err)
		}
	}
	routes, err := e.Store.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var pool domain.Route
	for _, r := range routes {
		if r.Managed {
			pool = r
		}
	}
	if pool.ID == 0 {
		t.Fatal("managed pool missing")
	}
	policy := domain.KeyPolicy{Enabled: true, FollowModelPool: true}
	d, err := e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Candidates[0].Eligible || d.Candidates[1].Eligible {
		t.Fatal("unprobed protocol selected", d)
	}
	for _, body := range []string{
		`{"model":"actual","messages":[{"role":"user","content":"hi"}],"max_tokens":5,"stream":true}`,
		`{"model":"actual","messages":[{"role":"user","content":"hi"}],"max_tokens":5,"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`,
	} {
		var payload map[string]json.RawMessage
		if err = json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatal(err)
		}
		request, err := protocolpkg.PrepareRequest("chat", payload)
		if err != nil {
			t.Fatal(err)
		}
		limited, err := e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil, request)
		if err != nil {
			t.Fatal(err)
		}
		if e.Select(limited, false) != nil || !strings.Contains(limited.Candidates[0].Reason, "capability_unverified") {
			t.Fatal("basic probe authorized an unverified feature", limited)
		}
	}
	d, err = e.Plan(ctx, policy, manual, *manual.Gateway, "chat", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Candidates[0].Eligible || d.Candidates[1].Reason != "model_probe_required" {
		t.Fatal("manual route must use the same per-key protocol evidence", d)
	}
	policy.TokenIDs = []int64{tokens[1]}
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Candidates[0].Reason != "upstream_key_not_allowed" || e.Select(d, false) != nil {
		t.Fatal("source restriction bypass", d)
	}
	policy.TokenIDs = nil
	limit := 0.5
	policy.MaxRate = &limit
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Candidates[0].Reason != "effective_rate_above_maximum" {
		t.Fatal("rate restriction bypass", d)
	}
	policy.MaxRate = nil
	budget := int64(100)
	policy.BudgetMicro = &budget
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Candidates[0].Reason != "budget_requires_known_price" {
		t.Fatal("unknown pool pricing bypassed budget", d)
	}
	policy.BudgetMicro = nil
	// Even a stale admitted route snapshot must not bypass expiry/config removal.
	if _, err = e.Store.DB.Exec(`UPDATE model_pool_probes SET valid_until=?`, now.Add(-time.Second).Unix()); err != nil {
		t.Fatal(err)
	}
	d, err = e.Plan(ctx, policy, pool, *pool.Gateway, "chat", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Candidates[0].Reason != "model_probe_required" {
		raw, _ := json.Marshal(d)
		t.Fatal("stale probe admitted", string(raw))
	}
}
