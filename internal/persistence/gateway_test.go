package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

func gatewayInt(v int64) *int64 { return &v }

func TestAccountConcurrencyZeroDoesNotImposeLimit(t *testing.T) {
	ctx := context.Background()
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "limits.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	site, err := s.CreateSite(ctx, domain.Site{Name: "limits", Platform: "sub2api", BaseURL: "https://limits.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateAccountToken(ctx, account, "a", "a-secret", false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateAccountToken(ctx, account, "b", "b-secret", false)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		got, err := s.AccountConcurrencyLimit(ctx, account)
		if err != nil || got != want {
			t.Fatalf("got %d want %d: %v", got, want, err)
		}
	}
	check(2)
	if err = s.SetTokenGatewaySettings(ctx, a, domain.TokenGatewaySettings{MaxAccountInflight: 0}); err != nil {
		t.Fatal(err)
	}
	check(2)
	if err = s.SetTokenGatewaySettings(ctx, b, domain.TokenGatewaySettings{MaxAccountInflight: 0}); err != nil {
		t.Fatal(err)
	}
	check(0)
	if err = s.SetTokenGatewaySettings(ctx, b, domain.TokenGatewaySettings{MaxAccountInflight: 7}); err != nil {
		t.Fatal(err)
	}
	check(7)
	if err = s.SetTokenGatewaySettings(ctx, a, domain.TokenGatewaySettings{MaxAccountInflight: 3}); err != nil {
		t.Fatal(err)
	}
	check(3)
}

func TestProxyRequestPageIncludesLastAttemptSummaryWithoutChangingStoredRequest(t *testing.T) {
	ctx := context.Background()
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "attempt-summary.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site-summary", Platform: "sub2api", BaseURL: "https://summary.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account-summary", Enabled: true}, "manage")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "token-summary", "call", true)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "project-summary", MaxRpm: 5, MaxInflight: 2})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	request := domain.ProxyRequest{ID: "summary-request", KeyID: key.ID, KeyName: "project-summary", RouteID: 1, Model: "public-model", Protocol: "chat", Stream: true, Status: "succeeded", StartedAt: now.Format(time.RFC3339Nano), FinishedAt: now.Add(time.Second).Format(time.RFC3339Nano), DurationMs: 1000, Usage: domain.Usage{Input: gatewayInt(100), Output: gatewayInt(12), Source: "upstream_reported"}}
	request.Status = "running"
	if err = s.BeginProxyRequest(ctx, request); err != nil {
		t.Fatal(err)
	}
	first := int64(200)
	attempt := domain.ProxyAttempt{RequestID: request.ID, Sequence: 1, SiteID: site, AccountID: account, TokenID: token, SiteName: "site-summary", AccountName: "account-summary", TokenName: "token-summary", UpstreamModel: "upstream-model", UpstreamProtocol: "chat", Protocol: "chat", Status: "succeeded", StartedAt: request.StartedAt, FinishedAt: request.FinishedAt, DurationMs: 800, TTFTMs: &first, Usage: domain.Usage{Input: gatewayInt(100), Output: gatewayInt(12), CacheRead: gatewayInt(0), CacheWrite: gatewayInt(0), Source: "upstream_reported"}}
	previous := attempt
	previous.SiteName = "previous-provider"
	previous.AccountName = "previous-account"
	previous.Status = "upstream_error"
	if err = s.SaveAttempt(ctx, previous); err != nil {
		t.Fatal(err)
	}
	attempt.Sequence = 2
	if err = s.SaveAttempt(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	request.AttemptCount = 2
	request.Status = "succeeded"
	if err = s.FinishProxyRequest(ctx, request, 0, 0); err != nil {
		t.Fatal(err)
	}
	page, err := s.ProxyRequestPage(ctx, 1, 20, 0, "", RequestFilter{})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	row := page.Items[0]
	if row.LastAttempt == nil || row.LastAttempt.SiteName != "site-summary" || row.LastAttempt.AccountName != "account-summary" || row.LastAttempt.UpstreamModel != "upstream-model" || row.LastAttempt.TTFTMs == nil || *row.LastAttempt.TTFTMs != 200 {
		t.Fatal(row.LastAttempt)
	}
	if row.ID != request.ID || row.Model != "public-model" || row.Usage.Output == nil || *row.Usage.Output != 12 {
		t.Fatal("request list fields were overwritten", row)
	}
	var summaryStored int
	if err = s.DB.QueryRow(`SELECT json_extract(data,'$.lastAttempt') IS NOT NULL FROM proxy_requests WHERE id=?`, request.ID).Scan(&summaryStored); err != nil || summaryStored != 0 {
		t.Fatal("computed summary duplicated in stored log", summaryStored, err)
	}
}

func TestSchema3UpgradeKeepsCredentialsModelsAndRoutes(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "v3.db")
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(file, vault)
	if err != nil {
		t.Fatal(err)
	}
	site, err := s.CreateSite(ctx, domain.Site{Name: "原站点", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{Name: "原账号", SiteID: site, Enabled: true}, "manage")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "原 Key", "call", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RefreshTokenModels(ctx, token, []string{"upstream"}, true); err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: token, UpstreamModel: "upstream"}}})
	if err != nil {
		t.Fatal(err)
	}
	// Remove all post-v3 tables in this isolated fixture.
	for _, table := range []string{"schema_migrations", "account_sessions", "account_management", "billing_options", "billing_matches", "billing_ledger", "billing_pending", "billing_tasks", "billing_reads", "billing_gates", "proxy_attempts", "proxy_requests", "downstream_keys", "token_gateway_settings", "route_gateway_settings", "gateway_cooldowns"} {
		if _, err = s.DB.Exec("DROP TABLE " + table); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.DB.Exec("ALTER TABLE sites DROP COLUMN options"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec("PRAGMA user_version=3"); err != nil {
		t.Fatal(err)
	}
	s.DB.Close()
	for i := 0; i < 2; i++ {
		s, err = Open(file, vault)
		if err != nil {
			t.Fatal(err)
		}
		var version int
		if err = s.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 14 {
			t.Fatal(version, err)
		}
		_, a, k, secret, err := s.TokenCredential(ctx, token)
		if err != nil || secret != "call" || a.ID != account || k.Name != "原 Key" {
			t.Fatal("credentials changed", err)
		}
		if secret, err = s.AccountManagementCredential(ctx, account); err != nil || secret != "manage" {
			t.Fatal("management credential changed", err)
		}
		model, err := s.ModelSetting(ctx, token, "upstream")
		if err != nil || !model.Enabled || !model.Available {
			t.Fatal("model changed", err)
		}
		routes, err := s.Routes(ctx)
		if err != nil || len(routes) != 1 || routes[0].ID != id || routes[0].Channels[0].TokenID != token {
			t.Fatal("route changed", err)
		}
		s.DB.Close()
	}
}
