package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// The console buckets models into 可用 / 未验证 / 受阻, but it only receives one
// page of models, so counting the states of that page is a partial statistic as
// soon as the result is longer than the page. The overview therefore counts the
// states of the whole search result itself: the same set Total describes, after
// the reach split and before the page is cut. The keys stay the raw model
// states; grouping them is the console's decision.
func TestModelPoolOverviewCountsStatesOfTheWholeResult(t *testing.T) {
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
	// Only "shared" is probed, so it is ready; "lonely" has no evidence at all
	// and stays pending.
	poolPass(t, s, one, "shared", "chat", now)
	poolPass(t, s, two, "shared", "chat", now)
	rate := 1.0
	for _, id := range []int64{one, two} {
		err = s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)})
		require.NoError(t, err)
	}
	page := func(q PoolOverviewQuery) PoolOverview {
		t.Helper()
		v, err := s.ModelPoolOverviewReach(ctx, q)
		require.NoError(t, err)
		return v
	}
	sum := func(counts map[string]int) int {
		total := 0
		for _, n := range counts {
			total += n
		}
		return total
	}

	all := page(PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachAll})
	require.Equal(t, map[string]int{"ready": 1, "pending": 1}, all.StateCounts)
	require.EqualValues(t, all.Total, sum(all.StateCounts), "the counts must describe the same set as total")

	// One model per page: the counts still describe both, not the page.
	first := page(PoolOverviewQuery{Page: 1, Size: 1, Reach: PoolReachAll})
	require.Len(t, first.Models, 1)
	require.EqualValues(t, 2, first.Total)
	require.Equal(t, map[string]int{"ready": 1, "pending": 1}, first.StateCounts, "a page must not narrow the counts")

	// The reach tab narrows the counts exactly like it narrows total.
	ready := page(PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachReady})
	require.Equal(t, map[string]int{"ready": 1}, ready.StateCounts)
	require.EqualValues(t, 1, ready.Total)
	unreachable := page(PoolOverviewQuery{Page: 1, Size: 20, Reach: PoolReachUnreachable})
	require.Equal(t, map[string]int{"pending": 1}, unreachable.StateCounts)
	require.EqualValues(t, 1, unreachable.Total)

	// A search that matches nothing is an empty object, never null.
	none := page(PoolOverviewQuery{Page: 1, Size: 20, Search: "no-such-model", Reach: PoolReachAll})
	require.EqualValues(t, 0, none.Total)
	require.NotNil(t, none.StateCounts)
	require.Empty(t, none.StateCounts)
	raw, err := json.Marshal(none)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"stateCounts":{}`)

	// The same holds for a store that never listed a model at all.
	blank, _, _, _, _ := modelStore(t)
	empty, err := blank.ModelPoolOverview(ctx, 1, 20, "")
	require.NoError(t, err)
	require.NotNil(t, empty.StateCounts)
	require.Empty(t, empty.StateCounts)
}
