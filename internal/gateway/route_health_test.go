package gateway

import (
	"context"
	"fmt"
	"modelharbor/internal/domain"
	"net/http"
	"testing"
	"time"
)

func TestCooldownScopesExposeLatestExpiryAndRecoveryKeepsOtherGates(t *testing.T) {
	e, key, route, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Fatal("health test called upstream") }, 2)
	ctx := context.Background()
	r := liveRoute(t, e, route.ID)
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	c := r.Channels[0]
	now := time.Now().UTC()
	untils := []time.Time{now.Add(time.Hour), now.Add(20 * time.Minute), now.Add(15 * time.Second)}
	scopes := []string{fmt.Sprintf("account:%d", c.AccountID), fmt.Sprintf("token:%d", c.TokenID), fmt.Sprintf("channel:%d", c.ID)}
	for i, scope := range scopes {
		if err = e.Store.SetCooldown(ctx, scope, "upstream_rate_limited", untils[i]); err != nil {
			t.Fatal(err)
		}
	}
	plan := func() domain.GatewayDecision {
		t.Helper()
		d, err := e.Plan(ctx, p, r, *r.Gateway, "chat", 1, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := plan()
	a := d.Candidates[0]
	if len(a.Cooldowns) != 3 || a.CooldownUntil != untils[0].Format(time.RFC3339Nano) || a.Eligible {
		t.Fatal("incorrect aggregate cooldown", a)
	}
	if selected := e.Select(d, false); selected == nil || selected.Channel.ID != r.Channels[1].ID {
		t.Fatal("blocked preferred tier prevented fallback")
	}
	if err = e.Store.ResetRouteCooldown(ctx, r.ID, r.Version, c.ID, a.Cooldowns[0]); err != nil {
		t.Fatal(err)
	}
	d = plan()
	if len(d.Candidates[0].Cooldowns) != 2 || d.Candidates[0].Eligible {
		t.Fatal("reset account bypassed other scopes")
	}
	for _, cooldown := range d.Candidates[0].Cooldowns {
		if err = e.Store.ResetRouteCooldown(ctx, r.ID, r.Version, c.ID, cooldown); err != nil {
			t.Fatal(err)
		}
	}
	// Manual candidate disable still wins even after all cooldowns are cleared.
	r.Channels[0].Disabled = true
	d = plan()
	if d.Candidates[0].Eligible || d.Candidates[0].Reason != "channel_disabled" {
		t.Fatal("reset bypassed manual state")
	}
	r.Channels[0].Disabled = false
	d = plan()
	if !d.Candidates[0].Eligible || len(d.Candidates[0].Cooldowns) != 0 {
		t.Fatal("reset did not recover candidate")
	}
	if err = e.Store.SetCooldown(ctx, scopes[0], "expired", now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	d = plan()
	if !d.Candidates[0].Eligible || len(d.Candidates[0].Cooldowns) != 0 {
		t.Fatal("expired cooldown blocked natural recovery")
	}
}
