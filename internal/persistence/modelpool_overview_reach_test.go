package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// The routing page must not list a model nobody can reach, and it needs a tab
// for exactly those models. The split is decided by ReadySources, so it has to
// be computed for every catalog model before a page is cut — and both counts
// must describe the whole search result whichever tab asked for them.
func TestModelPoolOverviewSplitsReachableFromUnreachable(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	_, err := s.RefreshTokenModels(ctx, one, []string{"shared", "lonely"}, true)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, two, []string{"shared"}, true)
	require.NoError(t, err)
	for _, id := range []int64{one, two} {
		poolSetup(t, s, id, "chat")
	}
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared", "lonely"}, now))
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, two), []string{"shared"}, now))
	// Only "shared" is ever probed, so it becomes reachable; "lonely" stays
	// without evidence and belongs to the unreachable tab.
	poolPass(t, s, one, "shared", "chat", now)
	poolPass(t, s, two, "shared", "chat", now)
	rate := 1.0
	for _, id := range []int64{one, two} {
		err = s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)})
		require.NoError(t, err)
	}
	names := func(v PoolOverview) []string {
		out := []string{}
		for _, m := range v.Models {
			out = append(out, m.Name)
		}
		return out
	}
	page := func(reach string) PoolOverview {
		t.Helper()
		v, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: reach})
		require.NoError(t, err)
		return v
	}

	all := page(PoolReachAll)
	require.Equal(t, []string{"lonely", "shared"}, names(all), "all keeps both models")
	require.EqualValues(t, 2, all.Total)
	require.EqualValues(t, 1, all.Reachable)
	require.EqualValues(t, 1, all.Unreachable)

	ready := page(PoolReachReady)
	require.Equal(t, []string{"shared"}, names(ready), "the main tab lists only reachable models")
	require.EqualValues(t, 1, ready.Total, "total counts the requested tab")
	require.EqualValues(t, 1, ready.Reachable, "both counts survive on either tab")
	require.EqualValues(t, 1, ready.Unreachable)

	unreachable := page(PoolReachUnreachable)
	require.Equal(t, []string{"lonely"}, names(unreachable))
	require.EqualValues(t, 1, unreachable.Total)
	require.EqualValues(t, 1, unreachable.Reachable)
	require.EqualValues(t, 1, unreachable.Unreachable)
	require.EqualValues(t, 0, unreachable.Models[0].ReadySources)

	// A page beyond the end of a tab stays empty and never leaks the other tab.
	beyond, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 2, Size: 20, Reach: PoolReachUnreachable})
	require.NoError(t, err)
	require.Empty(t, beyond.Models)
	require.NotNil(t, beyond.Models, "an empty page must still serialize as []")
	require.EqualValues(t, 1, beyond.Total)

	// Search narrows both tabs and both counts together.
	searched, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Search: "LONELY", Reach: PoolReachReady})
	require.NoError(t, err)
	require.Empty(t, searched.Models)
	require.EqualValues(t, 0, searched.Total)
	require.EqualValues(t, 0, searched.Reachable)
	require.EqualValues(t, 1, searched.Unreachable)

	_, err = s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: "everything"})
	require.True(t, errors.Is(err, ErrInvalidModels), "an unknown reach must not fall back to all: %v", err)
	_, err = s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachAll, SiteID: -1})
	require.True(t, errors.Is(err, ErrInvalidModels), "a negative site must be rejected: %v", err)
}

// A key that is switched off can no longer reach anything. Its model must leave
// the main tab and stay explainable in the unreachable tab instead of vanishing.
func TestModelPoolOverviewMovesModelsWhenNoKeyCanReachThem(t *testing.T) {
	s, _, _, one, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	_, err := s.RefreshTokenModels(ctx, one, []string{"shared"}, true)
	require.NoError(t, err)
	poolSetup(t, s, one, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now))
	poolPass(t, s, one, "shared", "chat", now)
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, one, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}))
	ready, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachReady})
	require.NoError(t, err)
	require.EqualValues(t, 1, ready.Total)

	// The upstream key is switched off: the catalog row stays, but no key can
	// serve the model any more.
	_, err = s.DB.Exec(`UPDATE account_tokens SET enabled=0 WHERE id=?`, one)
	require.NoError(t, err)
	after, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachReady})
	require.NoError(t, err)
	require.Empty(t, after.Models, "a model no key can reach must leave the main tab")
	require.EqualValues(t, 0, after.Total)
	require.EqualValues(t, 0, after.Reachable)

	hidden, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachUnreachable})
	require.NoError(t, err)
	require.Len(t, hidden.Models, 1, "the model must be explainable, not gone")
	require.Equal(t, "shared", hidden.Models[0].Name)
	require.EqualValues(t, 0, hidden.Models[0].HolderSources)
	require.EqualValues(t, 1, hidden.Total)
	require.EqualValues(t, 1, hidden.Unreachable)
	require.Equal(t, "source_disabled", hidden.Models[0].Sources[0].Protocols[0].RouteState, "the tab must say why")

	// A model the operator excluded on its only key is unreachable too.
	_, err = s.DB.Exec(`UPDATE account_tokens SET enabled=1 WHERE id=?`, one)
	require.NoError(t, err)
	require.NoError(t, s.SetTokenModelsEnabled(ctx, one, []string{"shared"}, false))
	excluded, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachUnreachable})
	require.NoError(t, err)
	require.Len(t, excluded.Models, 1)
	require.Equal(t, "model_disabled", excluded.Models[0].Sources[0].Protocols[0].RouteState)

	// A model the upstream dropped is history and stays out of both tabs.
	_, err = s.DB.Exec(`UPDATE token_models SET available=0 WHERE token_id=? AND name='shared'`, one)
	require.NoError(t, err)
	dropped, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachUnreachable})
	require.NoError(t, err)
	require.Empty(t, dropped.Models, "a model no catalog lists must not resurface")
}

// The site filter must page correctly: it keeps only the models a key of that
// site lists, and both tab counts follow the same filter.
func TestModelPoolOverviewFiltersBySite(t *testing.T) {
	s, site, _, one, _ := modelStore(t)
	ctx := context.Background()
	other, err := s.CreateSite(ctx, domain.Site{Name: "other", Platform: "sub2api", BaseURL: "http://example.org", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: other, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	key, err := s.CreateAccountToken(ctx, account, "remote", "secret", false)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, one, []string{"here"}, true)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, key, []string{"there"}, true)
	require.NoError(t, err)
	for _, id := range []int64{one, key} {
		poolSetup(t, s, id, "chat")
	}
	v, err := s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachAll, SiteID: site})
	require.NoError(t, err)
	require.Len(t, v.Models, 1)
	require.Equal(t, "here", v.Models[0].Name)
	require.EqualValues(t, 1, v.Total)
	require.Len(t, v.Sources, 3, "every key stays listed so the matrix can still explain the others")
	v, err = s.ModelPoolOverviewReach(ctx, PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachAll, SiteID: other})
	require.NoError(t, err)
	require.Len(t, v.Models, 1)
	require.Equal(t, "there", v.Models[0].Name)
}
