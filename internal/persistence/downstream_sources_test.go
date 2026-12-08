package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

func sourcesStore(t *testing.T) *Store {
	t.Helper()
	vault, err := secure.New(make([]byte, 32))
	require.NoError(t, err)
	s, err := Open(filepath.Join(t.TempDir(), "sources.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { s.DB.Close() })
	return s
}

// KeySources must answer the whole tree with per-key model counts in one read: the
// issuance dialog asks for every key at once, so a per-key lookup is not an option.
func TestKeySourcesAggregatesModelCountsInOneRead(t *testing.T) {
	s := sourcesStore(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "自己", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	require.NoError(t, err)
	empty, err := s.CreateSite(ctx, domain.Site{Name: "空站点", Platform: "new-api", BaseURL: "https://empty.example.com", Enabled: false})
	require.NoError(t, err)
	accountA, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "zf", Enabled: true}, "")
	require.NoError(t, err)
	accountB, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "backup", Enabled: false}, "")
	require.NoError(t, err)
	tokenA, err := s.CreateAccountToken(ctx, accountA, "ds", "sk-a", false)
	require.NoError(t, err)
	tokenB, err := s.CreateAccountToken(ctx, accountA, "spare", "sk-b", false)
	require.NoError(t, err)
	tokenC, err := s.CreateAccountToken(ctx, accountB, "backup", "sk-c", false)
	require.NoError(t, err)
	for _, row := range []struct {
		token     int64
		name      string
		enabled   bool
		available bool
	}{
		{tokenA, "m-1", true, true},
		{tokenA, "m-2", true, true},
		{tokenA, "m-3", true, false},
		{tokenA, "m-4", false, true},
		{tokenC, "n-1", true, true},
	} {
		_, err = s.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,?,?,?)`, row.token, row.name, row.enabled, row.available)
		require.NoError(t, err)
	}
	// A disabled key is still a selectable source; only its `enabled` flag changes.
	require.NoError(t, s.ToggleAccountToken(ctx, tokenB, false))

	sites, err := s.KeySources(ctx)
	require.NoError(t, err)
	require.Len(t, sites, 2)
	require.Equal(t, site, sites[0].ID)
	require.Equal(t, "自己", sites[0].Name)
	require.Equal(t, "sub2api", sites[0].Platform)
	require.True(t, sites[0].Enabled)
	require.Len(t, sites[0].Accounts, 2)
	require.Equal(t, accountA, sites[0].Accounts[0].ID)
	require.Equal(t, "zf", sites[0].Accounts[0].Name)
	require.True(t, sites[0].Accounts[0].Enabled)
	require.Len(t, sites[0].Accounts[0].Tokens, 2)
	require.Equal(t, KeySourceToken{ID: tokenA, Name: "ds", Enabled: true, HasKey: true, Models: 4, AvailableModels: 2}, sites[0].Accounts[0].Tokens[0])
	require.Equal(t, KeySourceToken{ID: tokenB, Name: "spare", Enabled: false, HasKey: true, Models: 0, AvailableModels: 0}, sites[0].Accounts[0].Tokens[1])
	require.Equal(t, accountB, sites[0].Accounts[1].ID)
	require.False(t, sites[0].Accounts[1].Enabled)
	require.Equal(t, KeySourceToken{ID: tokenC, Name: "backup", Enabled: true, HasKey: true, Models: 1, AvailableModels: 1}, sites[0].Accounts[1].Tokens[0])

	require.Equal(t, empty, sites[1].ID)
	require.False(t, sites[1].Enabled)
	require.NotNil(t, sites[1].Accounts)
	require.Empty(t, sites[1].Accounts)
}

// DownstreamKeyLastUsed is one aggregate, and it reports RFC3339 without turning a
// missing history into an error or a zero time.
func TestDownstreamKeyLastUsedAggregatesPerKey(t *testing.T) {
	s := sourcesStore(t)
	ctx := context.Background()
	used, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "用过", MaxRpm: 10, MaxInflight: 1})
	require.NoError(t, err)
	unused, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "没用过", MaxRpm: 10, MaxInflight: 1})
	require.NoError(t, err)
	first := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		id     string
		at     time.Time
		status string
	}{
		{"req-a", first, "succeeded"},
		{"req-b", first.Add(time.Hour), "succeeded"},
	} {
		_, err = s.DB.Exec(`INSERT INTO proxy_requests(id,key_id,route_id,started_at,status,reserved_micro,settled_micro,data) VALUES(?,?,?,?,?,?,?,?)`,
			row.id, used.ID, 1, row.at.Format("2006-01-02T15:04:05.000000000Z"), row.status, 0, 0, "{}")
		require.NoError(t, err)
	}

	lastUsed, err := s.DownstreamKeyLastUsed(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"2026-12-01T09:00:00Z"}, []string{lastUsed[used.ID]}, "the newest request wins and is rendered as RFC3339")
	_, recorded := lastUsed[unused.ID]
	require.False(t, recorded, "an unused key is absent, so the caller reports an empty timestamp")
}

// The version guard belongs to the write transaction: a stale echo is refused and
// the stored version advances on every accepted write, while an unversioned write
// keeps the documented last-write-wins behaviour.
func TestUpdateDownstreamKeyPolicyVersionGuard(t *testing.T) {
	s := sourcesStore(t)
	ctx := context.Background()
	created, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "项目", MaxRpm: 10, MaxInflight: 1})
	require.NoError(t, err)
	require.EqualValues(t, 1, created.Version, "a new key is issued versioned")

	updated, err := s.UpdateDownstreamKeyPolicy(ctx, domain.KeyPolicy{ID: created.ID, Name: "v2", Version: 1, MaxRpm: 20})
	require.NoError(t, err)
	require.EqualValues(t, 2, updated.Version)

	_, err = s.UpdateDownstreamKeyPolicy(ctx, domain.KeyPolicy{ID: created.ID, Name: "stale", Version: 1, MaxRpm: 30})
	require.ErrorIs(t, err, ErrKeyVersionConflict)
	stored, err := s.DownstreamKey(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, "v2", stored.Name)
	require.EqualValues(t, 20, stored.MaxRpm)

	legacy, err := s.UpdateDownstreamKeyPolicy(ctx, domain.KeyPolicy{ID: created.ID, Name: "legacy", MaxRpm: 40})
	require.NoError(t, err, "a client that never learned about versions must still save")
	require.EqualValues(t, 3, legacy.Version)
	require.Equal(t, "legacy", legacy.Name)
}

// A scope survives the round trip and is stored as the only model authorization.
func TestDownstreamKeyScopeRoundTrips(t *testing.T) {
	s := sourcesStore(t)
	ctx := context.Background()
	scope := &domain.ModelScope{Mode: domain.ModelScopeAllow, Allow: []string{"deepseek-*"}, Exclude: []string{"*-preview"}}
	created, plain, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "模式", Scope: scope, MaxRpm: 10, MaxInflight: 1})
	require.NoError(t, err)
	require.NotNil(t, created.Scope)
	require.Empty(t, created.Models, "the legacy list is empty while a scope decides access")

	stored, err := s.DownstreamKey(ctx, created.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.Scope)
	require.Equal(t, []string{"deepseek-*"}, stored.Scope.Allow)
	require.True(t, stored.AllowsModel("deepseek-chat"))
	require.False(t, stored.AllowsModel("deepseek-chat-preview"))

	auth, err := s.AuthenticateDownstream(ctx, plain)
	require.NoError(t, err)
	require.NotNil(t, auth.Scope, "authentication must read the scope the policy carries")
	require.True(t, auth.AllowsModel("deepseek-v4-pro"))

	// Switching back to the exact-name list must drop the scope, not merge them.
	dropped, err := s.UpdateDownstreamKeyPolicy(ctx, domain.KeyPolicy{ID: created.ID, Name: "模式", Version: created.Version, Models: []string{"deepseek-chat"}, MaxRpm: 10, MaxInflight: 1})
	require.NoError(t, err)
	require.Nil(t, dropped.Scope)
	require.Equal(t, []string{"deepseek-chat"}, dropped.Models)
}
