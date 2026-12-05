package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

func TestIdentitySequencesSurviveDeleteRestartAndProtectCooldownNamespace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ids.db")
	vault, _ := secure.New(make([]byte, 32))
	ctx := context.Background()
	s, err := Open(path, vault)
	require.NoError(t, err)
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "http://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "k", "secret", true)
	require.NoError(t, err)
	route, err := s.CreateRoute(ctx, domain.Route{Name: "r", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m"}}})
	require.NoError(t, err)
	channel := currentRoute(t, s, route).Channels[0].ID
	_, err = s.DB.Exec(`INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?)`, "account:1", time.Now().Add(time.Hour).Format(time.RFC3339Nano), "test")
	require.NoError(t, err)
	_, err = s.DeleteSiteCascade(ctx, site)
	require.NoError(t, err)
	s.DB.Close()
	s, err = Open(path, vault)
	require.NoError(t, err)
	defer s.DB.Close()
	site2, err := s.CreateSite(ctx, domain.Site{Name: "s2", Platform: "sub2api", BaseURL: "http://example.test", Enabled: true})
	require.NoError(t, err)
	account2, err := s.CreateAccount(ctx, domain.Account{SiteID: site2, Name: "a2", Enabled: true}, "")
	require.NoError(t, err)
	token2, err := s.CreateAccountToken(ctx, account2, "k2", "secret2", true)
	require.NoError(t, err)
	route2, err := s.CreateRoute(ctx, domain.Route{Name: "r2", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: token2, UpstreamModel: "m"}}})
	require.NoError(t, err)
	channel2 := currentRoute(t, s, route2).Channels[0].ID
	if site2 <= site || account2 <= account || token2 <= token || channel2 <= channel {
		t.Fatalf("identity reused: %d>%d %d>%d %d>%d route %d", site2, site, account2, account, token2, token, channel2)
	}
	if _, reason, err := s.Cooldown(ctx, "account:1"); err != nil || reason != "" {
		t.Fatal("replacement account inherited cooldown", reason, err)
	}
	err = s.SetCooldown(ctx, "account:1", "late-request-failed", time.Now().Add(time.Hour))
	require.NoError(t, err)
	if _, reason, err := s.Cooldown(ctx, "account:1"); err != nil || reason != "" {
		t.Fatal("late request recreated deleted-resource cooldown", reason, err)
	}
}
