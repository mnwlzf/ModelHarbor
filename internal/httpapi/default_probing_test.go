package httpapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// A freshly added key starts with automatic discovery and probing enabled, so a
// new account validates its models without an operator hunting for a toggle.
func TestCreatedKeyEnablesProbingByDefault(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	if w := post(h, "/api/v1/admin/accounts/"+itoa(account)+"/tokens", `{"name":"k","apiKey":"sk-call-secret"}`); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, "create=%d %s", w.Code, w.Body.String())
	}
	tokens, err := store.AccountTokens(ctx, account)
	require.NoError(t, err, "tokens=%d err=%v", len(tokens), err)
	require.EqualValues(t, 1, len(tokens), "tokens=%d err=%v", len(tokens), err)
	cfg, err := store.PoolConfig(ctx, tokens[0].ID)
	require.NoError(t, err)
	require.True(t, cfg.Enabled, "new key not probed by default: %+v", cfg)
	require.True(t, cfg.AutoProbe, "new key not probed by default: %+v", cfg)
}

// A site can opt out; keys created there stay idle until an operator enables them.
func TestSiteCanOptOutOfDefaultProbing(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	off := false
	err = store.UpdateSiteConfiguration(ctx, site, "site", "https://example.test", domain.SiteOptions{AutoProbeDefault: &off})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	if w := post(h, "/api/v1/admin/accounts/"+itoa(account)+"/tokens", `{"name":"k","apiKey":"sk-call-secret"}`); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, "create=%d %s", w.Code, w.Body.String())
	}
	tokens, err := store.AccountTokens(ctx, account)
	require.NoError(t, err, "tokens=%d err=%v", len(tokens), err)
	require.EqualValues(t, 1, len(tokens), "tokens=%d err=%v", len(tokens), err)
	cfg, err := store.PoolConfig(ctx, tokens[0].ID)
	require.NoError(t, err)
	require.False(t, cfg.Enabled, "opted-out site still probes: %+v", cfg)
	require.False(t, cfg.AutoProbe, "opted-out site still probes: %+v", cfg)
}
