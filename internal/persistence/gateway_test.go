package persistence

import (
	"context"
	"path/filepath"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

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
		if err = s.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 10 {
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
