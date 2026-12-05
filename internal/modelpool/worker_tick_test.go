package modelpool

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// A single key that cannot be maintained must not abort the whole round for
// every other key.
func TestWorkerTickContinuesAfterOneKeyFails(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "tick.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "http://example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "key", "secret", true)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := s.PoolConfig(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = true
	if err = s.SetPoolConfig(ctx, token, cfg); err != nil {
		t.Fatal(err)
	}
	// Only this site's address becomes unusable; the worker must log and move on.
	if _, err = s.DB.ExecContext(ctx, `UPDATE sites SET base_url='://invalid' WHERE id=?`, site); err != nil {
		t.Fatal(err)
	}
	if err = New(s).Tick(ctx, time.Now()); err != nil {
		t.Fatalf("maintenance round aborted: %v", err)
	}
}
