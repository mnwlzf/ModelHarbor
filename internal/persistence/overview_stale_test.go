package persistence

import (
	"context"
	"testing"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// The model pool page must never list a model that no key can serve: a stale
// route left behind after its catalog row disappeared, and a non-text model that
// is never probed or routed, both have to stay hidden.
func TestOverviewHidesStaleRoutesAndNonTextModels(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	_, err := s.RefreshTokenModels(ctx, token, []string{"normal-model", "stale-model", "gpt-image-2"}, true)
	require.NoError(t, err)
	// A route survives its catalog row: the model is no longer held by any key.
	_, err = s.CreateRoute(ctx, domain.Route{Name: "stale-model", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "stale-model"}}})
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `DELETE FROM token_models WHERE token_id=? AND name='stale-model'`, token)
	require.NoError(t, err)

	overview, err := s.ModelPoolOverview(ctx, 1, 50, "")
	require.NoError(t, err)
	names := map[string]bool{}
	for _, m := range overview.Models {
		names[m.Name] = true
	}
	require.True(t, names["normal-model"], "servable model hidden: %+v", names)
	require.False(t, names["stale-model"], "stale route listed with no holder: %+v", names)
	require.False(t, names["gpt-image-2"], "non-text model listed: %+v", names)
	require.EqualValues(t, 1, overview.Total, "total=%d, want 1 (%+v)", overview.Total, names)
	// The routing page uses the same reachability set.
	reachable, err := s.ReachableModels(ctx)
	require.NoError(t, err)
	if !reachable["normal-model"] || reachable["stale-model"] || reachable["gpt-image-2"] {
		t.Fatalf("reachable set wrong: %+v", reachable)
	}
}
