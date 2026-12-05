package modelpool

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// A single key that cannot be maintained must not abort the whole round for
// every other key.
func TestWorkerTickContinuesAfterOneKeyFails(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "tick.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "http://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "key", "secret", true)
	require.NoError(t, err)
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.Enabled = true
	err = s.SetPoolConfig(ctx, token, cfg)
	require.NoError(t, err)
	// Only this site's address becomes unusable; the worker must log and move on.
	_, err = s.DB.ExecContext(ctx, `UPDATE sites SET base_url='://invalid' WHERE id=?`, site)
	require.NoError(t, err)
	err = New(s).Tick(ctx, time.Now())
	require.NoError(t, err, "maintenance round aborted: %v", err)
}
