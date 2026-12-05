package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"modelharbor/internal/domain"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRouteHealthAndObservedCooldownResetAPI(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "t", "private-secret", false)
	require.NoError(t, err)
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "actual"}}})
	require.NoError(t, err)
	routes, err := s.Routes(ctx)
	require.NoError(t, err)
	r := routes[0]
	channel := r.Channels[0].ID
	scope := fmt.Sprintf("token:%d", token)
	until := time.Now().Add(time.Hour).UTC()
	err = s.SetCooldown(ctx, scope, "upstream_auth_rejected", until)
	require.NoError(t, err)
	base := fmt.Sprintf("/api/v1/admin/routes/%d", id)
	for _, path := range []string{base + "/health?protocol=bad", base + "/health?protocol=CHAT"} {
		if w := request(h, "GET", path, "", true); w.Code != 400 {
			require.EqualValues(t, 400, w.Code, "%v %v", w.Code, w.Body.String())
		}
	}
	if w := request(h, "GET", base+"/health", "", false); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, "health lacks admin auth")
	}
	if w := request(h, "POST", base+"/cooldown-reset", "{}", false); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, "reset lacks admin auth")
	}
	w := request(h, "GET", base+"/health?protocol=responses", "", true)
	var health struct {
		Decision domain.GatewayDecision
		Resets   []domain.CooldownReset
	}
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	require.Nil(t, json.Unmarshal(w.Body.Bytes(), &health), "%v %v", w.Code, w.Body.String())
	require.EqualValues(t, "responses", health.Decision.Protocol, "%v %v", w.Code, w.Body.String())
	require.EqualValues(t, 1, len(health.Decision.Candidates), "%v %v", w.Code, w.Body.String())
	require.EqualValues(t, 1, len(health.Decision.Candidates[0].Cooldowns), "%v %v", w.Code, w.Body.String())
	cooldown := health.Decision.Candidates[0].Cooldowns[0]
	body := func(version int64, c domain.GatewayCooldown) string {
		raw, _ := json.Marshal(map[string]any{"version": version, "channelId": channel, "cooldown": c})
		return string(raw)
	}
	w = post(h, base+"/cooldown-reset", "{}")
	require.EqualValues(t, 400, w.Code, w.Code)
	w = post(h, base+"/cooldown-reset", body(r.Version+1, cooldown))
	require.EqualValues(t, 409, w.Code, "stale route accepted %v", w.Code)
	unrelated := cooldown
	unrelated.Scope = "account:99999"
	w = post(h, base+"/cooldown-reset", body(r.Version, unrelated))
	require.EqualValues(t, 400, w.Code, "foreign scope accepted %v", w.Code)
	err = s.SetCooldown(ctx, scope, "new_failure", until.Add(time.Minute))
	require.NoError(t, err)
	w = post(h, base+"/cooldown-reset", body(r.Version, cooldown))
	require.EqualValues(t, 409, w.Code, "new failure cleared by stale UI %v", w.Code)
	cooldown.Until = until.Add(time.Minute).Format(time.RFC3339Nano)
	cooldown.Reason = "new_failure"
	w = post(h, base+"/cooldown-reset", body(r.Version, cooldown))
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	w = post(h, base+"/cooldown-reset", body(r.Version, cooldown))
	require.EqualValues(t, 409, w.Code, "duplicate reset accepted %v", w.Code)
	w = request(h, "GET", base+"/health", "", true)
	health.Decision = domain.GatewayDecision{}
	require.Nil(t, json.Unmarshal(w.Body.Bytes(), &health), "audit missing or reset enabled unverified billing %v", w.Body.String())
	require.EqualValues(t, 1, len(health.Resets), "audit missing or reset enabled unverified billing %v", w.Body.String())
	require.EqualValues(t, 0, len(health.Decision.Candidates[0].Cooldowns), "audit missing or reset enabled unverified billing %v", w.Body.String())
	require.False(t, health.Decision.Candidates[0].Eligible, "audit missing or reset enabled unverified billing %v", w.Body.String())
	var calls int
	err = s.DB.QueryRow(`SELECT COUNT(*) FROM proxy_requests`).Scan(&calls)
	require.NoError(t, err, "health generated inference traffic %v %v", calls, err)
	require.EqualValues(t, 0, calls, "health generated inference traffic %v %v", calls, err)
	err = s.ChangeRouteState(ctx, id, r.Version, nil)
	require.NoError(t, err)
	w = request(h, "GET", base+"/health", "", true)
	require.EqualValues(t, 404, w.Code, "archived health visible %v", w.Code)
	w = post(h, base+"/cooldown-reset", body(r.Version, cooldown))
	require.EqualValues(t, 404, w.Code, "archived reset accepted %v", w.Code)
}
