package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"modelharbor/internal/domain"
	"testing"
	"time"
)

func TestRouteHealthAndObservedCooldownResetAPI(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "t", "private-secret", false)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "actual"}}})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := s.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := routes[0]
	channel := r.Channels[0].ID
	scope := fmt.Sprintf("token:%d", token)
	until := time.Now().Add(time.Hour).UTC()
	if err = s.SetCooldown(ctx, scope, "upstream_auth_rejected", until); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/v1/admin/routes/%d", id)
	for _, path := range []string{base + "/health?protocol=bad", base + "/health?protocol=CHAT"} {
		if w := request(h, "GET", path, "", true); w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if w := request(h, "GET", base+"/health", "", false); w.Code != 401 {
		t.Fatal("health lacks admin auth")
	}
	if w := request(h, "POST", base+"/cooldown-reset", "{}", false); w.Code != 401 {
		t.Fatal("reset lacks admin auth")
	}
	w := request(h, "GET", base+"/health?protocol=responses", "", true)
	var health struct {
		Decision domain.GatewayDecision
		Resets   []domain.CooldownReset
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &health) != nil || health.Decision.Protocol != "responses" || len(health.Decision.Candidates) != 1 || len(health.Decision.Candidates[0].Cooldowns) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	cooldown := health.Decision.Candidates[0].Cooldowns[0]
	body := func(version int64, c domain.GatewayCooldown) string {
		raw, _ := json.Marshal(map[string]any{"version": version, "channelId": channel, "cooldown": c})
		return string(raw)
	}
	if w = post(h, base+"/cooldown-reset", "{}"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w = post(h, base+"/cooldown-reset", body(r.Version+1, cooldown)); w.Code != 409 {
		t.Fatal("stale route accepted", w.Code)
	}
	unrelated := cooldown
	unrelated.Scope = "account:99999"
	if w = post(h, base+"/cooldown-reset", body(r.Version, unrelated)); w.Code != 400 {
		t.Fatal("foreign scope accepted", w.Code)
	}
	if err = s.SetCooldown(ctx, scope, "new_failure", until.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if w = post(h, base+"/cooldown-reset", body(r.Version, cooldown)); w.Code != 409 {
		t.Fatal("new failure cleared by stale UI", w.Code)
	}
	cooldown.Until = until.Add(time.Minute).Format(time.RFC3339Nano)
	cooldown.Reason = "new_failure"
	if w = post(h, base+"/cooldown-reset", body(r.Version, cooldown)); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = post(h, base+"/cooldown-reset", body(r.Version, cooldown)); w.Code != 409 {
		t.Fatal("duplicate reset accepted", w.Code)
	}
	w = request(h, "GET", base+"/health", "", true)
	health.Decision = domain.GatewayDecision{}
	if json.Unmarshal(w.Body.Bytes(), &health) != nil || len(health.Resets) != 1 || len(health.Decision.Candidates[0].Cooldowns) != 0 || health.Decision.Candidates[0].Eligible {
		t.Fatal("audit missing or reset enabled unverified billing", w.Body.String())
	}
	var calls int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM proxy_requests`).Scan(&calls); err != nil || calls != 0 {
		t.Fatal("health generated inference traffic", calls, err)
	}
	if err = s.ChangeRouteState(ctx, id, r.Version, nil); err != nil {
		t.Fatal(err)
	}
	if w = request(h, "GET", base+"/health", "", true); w.Code != 404 {
		t.Fatal("archived health visible", w.Code)
	}
	if w = post(h, base+"/cooldown-reset", body(r.Version, cooldown)); w.Code != 404 {
		t.Fatal("archived reset accepted", w.Code)
	}
}
