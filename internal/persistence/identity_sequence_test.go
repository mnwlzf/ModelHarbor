package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

func TestIdentitySequencesSurviveDeleteRestartAndProtectCooldownNamespace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ids.db")
	vault, _ := secure.New(make([]byte, 32))
	ctx := context.Background()
	s, err := Open(path, vault)
	if err != nil {
		t.Fatal(err)
	}
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "http://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "k", "secret", true)
	if err != nil {
		t.Fatal(err)
	}
	route, err := s.CreateRoute(ctx, domain.Route{Name: "r", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m"}}})
	if err != nil {
		t.Fatal(err)
	}
	channel := currentRoute(t, s, route).Channels[0].ID
	if _, err = s.DB.Exec(`INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?)`, "account:1", time.Now().Add(time.Hour).Format(time.RFC3339Nano), "test"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DeleteSiteCascade(ctx, site); err != nil {
		t.Fatal(err)
	}
	s.DB.Close()
	s, err = Open(path, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	site2, err := s.CreateSite(ctx, domain.Site{Name: "s2", Platform: "sub2api", BaseURL: "http://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account2, err := s.CreateAccount(ctx, domain.Account{SiteID: site2, Name: "a2", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	token2, err := s.CreateAccountToken(ctx, account2, "k2", "secret2", true)
	if err != nil {
		t.Fatal(err)
	}
	route2, err := s.CreateRoute(ctx, domain.Route{Name: "r2", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: token2, UpstreamModel: "m"}}})
	if err != nil {
		t.Fatal(err)
	}
	channel2 := currentRoute(t, s, route2).Channels[0].ID
	if site2 <= site || account2 <= account || token2 <= token || channel2 <= channel {
		t.Fatalf("identity reused: %d>%d %d>%d %d>%d route %d", site2, site, account2, account, token2, token, channel2)
	}
	if _, reason, err := s.Cooldown(ctx, "account:1"); err != nil || reason != "" {
		t.Fatal("replacement account inherited cooldown", reason, err)
	}
	if err = s.SetCooldown(ctx, "account:1", "late-request-failed", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, reason, err := s.Cooldown(ctx, "account:1"); err != nil || reason != "" {
		t.Fatal("late request recreated deleted-resource cooldown", reason, err)
	}
}
