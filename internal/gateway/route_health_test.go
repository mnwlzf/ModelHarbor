package gateway

import (
	"context"
	"fmt"
	"modelharbor/internal/domain"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCooldownScopesExposeLatestExpiryAndRecoveryKeepsOtherGates(t *testing.T) {
	e, key, route, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Fatal("health test called upstream") }, 2)
	ctx := context.Background()
	r := liveRoute(t, e, route.ID)
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	require.NoError(t, err)
	c := r.Channels[0]
	now := time.Now().UTC()
	untils := []time.Time{now.Add(time.Hour), now.Add(20 * time.Minute), now.Add(15 * time.Second)}
	scopes := []string{fmt.Sprintf("account:%d", c.AccountID), fmt.Sprintf("token:%d", c.TokenID), fmt.Sprintf("channel:%d", c.ID)}
	for i, scope := range scopes {
		err = e.Store.SetCooldown(ctx, scope, "upstream_rate_limited", untils[i])
		require.NoError(t, err)
	}
	plan := func() domain.GatewayDecision {
		t.Helper()
		d, err := e.Plan(ctx, p, r, *r.Gateway, "chat", 1, 1, nil)
		require.NoError(t, err)
		return d
	}
	d := plan()
	a := d.Candidates[0]
	require.EqualValues(t, 3, len(a.Cooldowns), "incorrect aggregate cooldown %v", a)
	require.EqualValues(t, untils[0].Format(time.RFC3339Nano), a.CooldownUntil, "incorrect aggregate cooldown %v", a)
	require.False(t, a.Eligible, "incorrect aggregate cooldown %v", a)
	if selected := e.Select(d, false); selected == nil || selected.Channel.ID != r.Channels[1].ID {
		require.NotNil(t, selected, "blocked preferred tier prevented fallback")
		require.EqualValues(t, r.Channels[1].ID, selected.Channel.ID, "blocked preferred tier prevented fallback")
	}
	err = e.Store.ResetRouteCooldown(ctx, r.ID, r.Version, c.ID, a.Cooldowns[0])
	require.NoError(t, err)
	d = plan()
	require.EqualValues(t, 2, len(d.Candidates[0].Cooldowns), "reset account bypassed other scopes")
	require.False(t, d.Candidates[0].Eligible, "reset account bypassed other scopes")
	for _, cooldown := range d.Candidates[0].Cooldowns {
		err = e.Store.ResetRouteCooldown(ctx, r.ID, r.Version, c.ID, cooldown)
		require.NoError(t, err)
	}
	// Manual candidate disable still wins even after all cooldowns are cleared.
	r.Channels[0].Disabled = true
	d = plan()
	require.False(t, d.Candidates[0].Eligible, "reset bypassed manual state")
	require.EqualValues(t, "channel_disabled", d.Candidates[0].Reason, "reset bypassed manual state")
	r.Channels[0].Disabled = false
	d = plan()
	require.True(t, d.Candidates[0].Eligible, "reset did not recover candidate")
	require.EqualValues(t, 0, len(d.Candidates[0].Cooldowns), "reset did not recover candidate")
	err = e.Store.SetCooldown(ctx, scopes[0], "expired", now.Add(-time.Second))
	require.NoError(t, err)
	d = plan()
	require.True(t, d.Candidates[0].Eligible, "expired cooldown blocked natural recovery")
	require.EqualValues(t, 0, len(d.Candidates[0].Cooldowns), "expired cooldown blocked natural recovery")
}
