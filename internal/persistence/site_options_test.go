package persistence

import (
	"context"
	"strings"
	"testing"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// Earlier versions accepted proxy credentials in the site URL and stored them
// verbatim in sites.options. Startup must scrub them so no API listing keeps
// returning the secret.
func TestLegacyProxyCredentialsAreScrubbed(t *testing.T) {
	s, _, _, _, _ := modelStore(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "legacy", Platform: "sub2api", BaseURL: "http://example.com", Enabled: true})
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE sites SET options=? WHERE id=?`, `{"proxyUrl":"http://user:pass@127.0.0.1:8080","globalWeight":1}`, site)
	require.NoError(t, err)
	err = s.stripLegacyProxyCredentials()
	require.NoError(t, err)
	var raw string
	err = s.DB.QueryRowContext(ctx, `SELECT options FROM sites WHERE id=?`, site).Scan(&raw)
	require.NoError(t, err)
	if strings.Contains(raw, "pass") || !strings.Contains(raw, "http://127.0.0.1:8080") {
		t.Fatalf("legacy proxy credentials survived: %s", raw)
	}
}
