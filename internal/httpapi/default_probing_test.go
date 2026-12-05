package httpapi

import (
	"context"
	"testing"

	"modelharbor/internal/domain"
)

// A freshly added key starts with automatic discovery and probing enabled, so a
// new account validates its models without an operator hunting for a toggle.
func TestCreatedKeyEnablesProbingByDefault(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if w := post(h, "/api/v1/admin/accounts/"+itoa(account)+"/tokens", `{"name":"k","apiKey":"sk-call-secret"}`); w.Code != 201 {
		t.Fatalf("create=%d %s", w.Code, w.Body.String())
	}
	tokens, err := store.AccountTokens(ctx, account)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens=%d err=%v", len(tokens), err)
	}
	cfg, err := store.PoolConfig(ctx, tokens[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || !cfg.AutoProbe {
		t.Fatalf("new key not probed by default: %+v", cfg)
	}
}

// A site can opt out; keys created there stay idle until an operator enables them.
func TestSiteCanOptOutOfDefaultProbing(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	off := false
	if err = store.UpdateSiteConfiguration(ctx, site, "site", "https://example.test", domain.SiteOptions{AutoProbeDefault: &off}); err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if w := post(h, "/api/v1/admin/accounts/"+itoa(account)+"/tokens", `{"name":"k","apiKey":"sk-call-secret"}`); w.Code != 201 {
		t.Fatalf("create=%d %s", w.Code, w.Body.String())
	}
	tokens, err := store.AccountTokens(ctx, account)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens=%d err=%v", len(tokens), err)
	}
	cfg, err := store.PoolConfig(ctx, tokens[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled || cfg.AutoProbe {
		t.Fatalf("opted-out site still probes: %+v", cfg)
	}
}
