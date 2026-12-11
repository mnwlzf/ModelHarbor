package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBillingScopePagesExposeExactPositionsWithoutCredentials(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "private-management-secret")
	require.NoError(t, err)
	point := time.Date(2026, 12, 3, 9, 30, 0, 123456789, time.UTC).UnixNano()
	for i := 0; i < 23; i++ {
		_, err = s.DB.Exec(`INSERT INTO billing_tasks(account_id,model,day,page,page_size,total,next_at,checkpoint_time,checkpoint_id,head_time,head_id,tail_time,tail_id,last_error) VALUES(?,?,'2026-12-03',2,20,45,0,?,100,?,200,?,150,?)`, account, fmt.Sprintf("model-%02d", i), point, point+1000, point+500, func() string {
			if i == 0 {
				return "checkpoint_missing"
			}
			return ""
		}())
		require.NoError(t, err)
	}
	seen := map[string]bool{}
	for page := 1; page <= 2; page++ {
		w := request(h, "GET", fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes?page=%d&pageSize=20", account, page), "", true)
		var result persistence.BillingScopePage
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
		require.Nil(t, json.Unmarshal(w.Body.Bytes(), &result), "%v %v", w.Code, w.Body.String())
		require.EqualValues(t, 23, result.Total, "%v %v", w.Code, w.Body.String())
		for _, item := range result.Items {
			require.False(t, seen[item.Model], "duplicate scope")
			seen[item.Model] = true
			require.EqualValues(t, 100, item.CheckpointID, "exact anchor lost %v", item)
			require.EqualValues(t, 200, item.HeadID, "exact anchor lost %v", item)
			require.EqualValues(t, 150, item.TailID, "exact anchor lost %v", item)
			// The anchor is rendered in the business zone; the instant is what must
			// survive, so compare instants instead of literal offsets.
			anchor, parseErr := time.Parse(time.RFC3339Nano, item.CheckpointAt)
			require.NoError(t, parseErr, "exact anchor lost %v", item)
			require.Equal(t, time.Unix(0, point).UTC(), anchor.UTC(), "exact anchor lost %v", item)
			require.False(t, item.Model == "model-00" && item.Status != "boundary_missing", "boundary failure hidden %v", item)
		}
	}
	require.EqualValues(t, 23, len(seen), "missing scope")
	for _, path := range []string{fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes?page=0", account), fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes?pageSize=101", account)} {
		if w := request(h, "GET", path, "", true); w.Code != 400 {
			require.EqualValues(t, 400, w.Code, w.Code)
		}
	}
	if w := request(h, "GET", "/api/v1/admin/accounts/999999/billing-scopes", "", true); w.Code != 404 {
		require.EqualValues(t, 404, w.Code, w.Code)
	}
	if w := request(h, "GET", fmt.Sprintf("/api/v1/admin/accounts/%d/billing-scopes", account), "", false); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, "missing admin auth %v", w.Code)
	}
}

func TestGatewayPreviewSimulatedFailureRespectsScopeAndNeverMutatesConfig(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "t", "secret", false)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, token, []string{"primary", "backup"}, true)
	require.NoError(t, err)
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	for _, model := range []string{"primary", "backup"} {
		err = s.SaveProtocolEvidence(ctx, token, model, "chat", "chat", "basic", "passed", "", "test", snapshot, time.Now(), time.Hour)
		require.NoError(t, err)
	}
	rate := 0.08
	err = s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), MaxKeyInflight: 2, MaxAccountInflight: 2})
	require.NoError(t, err)
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "primary", Priority: 1}, {TokenID: token, UpstreamModel: "backup", Priority: 2}}})
	require.NoError(t, err)
	routes, err := s.Routes(ctx)
	require.NoError(t, err)
	r := routes[0]
	p, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "p", RouteIDs: []int64{id}, MaxRpm: 10, MaxInflight: 1})
	require.NoError(t, err)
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
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
		require.Nil(t, json.Unmarshal(w.Body.Bytes(), &result), "%v %v", w.Code, w.Body.String())
		return result
	}
	result := preview([]int64{r.Channels[0].ID})
	require.NotNil(t, result.Selected, "fallback preview ignored exclusions %v", result)
	require.EqualValues(t, r.Channels[1].ID, result.Selected.Channel.ID, "fallback preview ignored exclusions %v", result)
	require.EqualValues(t, "already_attempted", result.Decision.Candidates[0].Reason, "fallback preview ignored exclusions %v", result)
	result = preview([]int64{r.Channels[0].ID, r.Channels[1].ID})
	require.Nil(t, result.Selected, "excluded candidate still selected")
	for _, excluded := range [][]int64{{99999}, {r.Channels[0].ID, r.Channels[0].ID}} {
		raw, _ := json.Marshal(map[string]any{"keyId": p.ID, "protocol": "chat", "input": 10, "output": 10, "excludedChannelIds": excluded})
		if w := post(h, endpoint, string(raw)); w.Code != 400 {
			require.EqualValues(t, 400, w.Code, "bad exclusion accepted %v", w.Code)
		}
	}
	after, _ := s.Routes(ctx)
	require.EqualValues(t, r.Version, after[0].Version, "preview mutated live route")
	require.False(t, after[0].Channels[0].Disabled, "preview mutated live route")
	var count int
	err = s.DB.QueryRow("SELECT COUNT(*) FROM proxy_requests").Scan(&count)
	require.NoError(t, err, "preview made a generation request %v %v", count, err)
	require.EqualValues(t, 0, count, "preview made a generation request %v %v", count, err)
}
