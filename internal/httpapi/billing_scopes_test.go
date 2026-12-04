package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"testing"
	"time"
)

func TestBillingScopePagesExposeExactPositionsWithoutCredentials(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "private-management-secret")
	if err != nil {
		t.Fatal(err)
	}
	point := time.Date(2026, 12, 3, 9, 30, 0, 123456789, time.UTC).UnixNano()
	for i := 0; i < 23; i++ {
		if _, err = s.DB.Exec(`INSERT INTO billing_tasks(account_id,model,day,page,page_size,total,next_at,checkpoint_time,checkpoint_id,head_time,head_id,tail_time,tail_id,last_error) VALUES(?,?,'2026-12-03',2,20,45,0,?,100,?,200,?,150,?)`, account, fmt.Sprintf("model-%02d", i), point, point+1000, point+500, func() string {
			if i == 0 {
				return "checkpoint_missing"
			}
			return ""
		}()); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for page := 1; page <= 2; page++ {
		w := request(h, "GET", fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes?page=%d&pageSize=20", account, page), "", true)
		var result persistence.BillingScopePage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Total != 23 {
			t.Fatal(w.Code, w.Body.String())
		}
		for _, item := range result.Items {
			if seen[item.Model] {
				t.Fatal("duplicate scope")
			}
			seen[item.Model] = true
			if item.CheckpointID != 100 || item.HeadID != 200 || item.TailID != 150 || item.CheckpointAt != "2026-12-03T09:30:00.123456789Z" {
				t.Fatal("exact anchor lost", item)
			}
			if item.Model == "model-00" && item.Status != "boundary_missing" {
				t.Fatal("boundary failure hidden", item)
			}
		}
	}
	if len(seen) != 23 {
		t.Fatal("missing scope")
	}
	for _, path := range []string{fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes?page=0", account), fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes?pageSize=101", account)} {
		if w := request(h, "GET", path, "", true); w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
	if w := request(h, "GET", "/api/v1/admin/accounts/999999/billing-scopes", "", true); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := request(h, "GET", fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes", account), "", false); w.Code != 401 {
		t.Fatal("missing admin auth", w.Code)
	}
}

func TestGatewayPreviewSimulatedFailureRespectsScopeAndNeverMutatesConfig(t *testing.T) {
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
	token, err := s.CreateAccountToken(ctx, account, "t", "secret", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RefreshTokenModels(ctx, token, []string{"primary", "backup"}, true); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"primary", "backup"} {
		if err = s.SaveProtocolEvidence(ctx, token, model, "chat", "chat", "basic", "passed", "", "test", snapshot, time.Now(), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	rate := 0.08
	if err = s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), MaxKeyInflight: 2, MaxAccountInflight: 2}); err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "primary", Priority: 1}, {TokenID: token, UpstreamModel: "backup", Priority: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := s.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := routes[0]
	p, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "p", RouteIDs: []int64{id}, MaxRpm: 10, MaxInflight: 1})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := fmt.Sprintf("/api/v1/admin/routes/%d/gateway-preview", id)
	preview := func(excluded []int64) struct {
		Decision domain.GatewayDecision
		Selected *domain.GatewayCandidate
	} {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"keyId": p.ID, "protocol": "chat", "input": 10, "output": 10, "excludedChannelIds": excluded})
		w := post(h, endpoint, string(raw))
		var result struct {
			Decision domain.GatewayDecision
			Selected *domain.GatewayCandidate
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return result
	}
	result := preview([]int64{r.Channels[0].ID})
	if result.Selected == nil || result.Selected.Channel.ID != r.Channels[1].ID || result.Decision.Candidates[0].Reason != "already_attempted" {
		t.Fatal("fallback preview ignored exclusions", result)
	}
	result = preview([]int64{r.Channels[0].ID, r.Channels[1].ID})
	if result.Selected != nil {
		t.Fatal("excluded candidate still selected")
	}
	for _, excluded := range [][]int64{{99999}, {r.Channels[0].ID, r.Channels[0].ID}} {
		raw, _ := json.Marshal(map[string]any{"keyId": p.ID, "protocol": "chat", "input": 10, "output": 10, "excludedChannelIds": excluded})
		if w := post(h, endpoint, string(raw)); w.Code != 400 {
			t.Fatal("bad exclusion accepted", w.Code)
		}
	}
	after, _ := s.Routes(ctx)
	if after[0].Version != r.Version || after[0].Channels[0].Disabled {
		t.Fatal("preview mutated live route")
	}
	var count int
	if err = s.DB.QueryRow("SELECT COUNT(*) FROM proxy_requests").Scan(&count); err != nil || count != 0 {
		t.Fatal("preview made a generation request", count, err)
	}
}
