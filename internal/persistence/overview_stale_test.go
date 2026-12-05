package persistence

import (
	"context"
	"testing"

	"modelharbor/internal/domain"
)

// The model pool page must never list a model that no key can serve: a stale
// route left behind after its catalog row disappeared, and a non-text model that
// is never probed or routed, both have to stay hidden.
func TestOverviewHidesStaleRoutesAndNonTextModels(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	if _, err := s.RefreshTokenModels(ctx, token, []string{"normal-model", "stale-model", "gpt-image-2"}, true); err != nil {
		t.Fatal(err)
	}
	// A route survives its catalog row: the model is no longer held by any key.
	if _, err := s.CreateRoute(ctx, domain.Route{Name: "stale-model", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "stale-model"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM token_models WHERE token_id=? AND name='stale-model'`, token); err != nil {
		t.Fatal(err)
	}

	overview, err := s.ModelPoolOverview(ctx, 1, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, m := range overview.Models {
		names[m.Name] = true
	}
	if !names["normal-model"] {
		t.Fatalf("servable model hidden: %+v", names)
	}
	if names["stale-model"] {
		t.Fatalf("stale route listed with no holder: %+v", names)
	}
	if names["gpt-image-2"] {
		t.Fatalf("non-text model listed: %+v", names)
	}
	if overview.Total != 1 {
		t.Fatalf("total=%d, want 1 (%+v)", overview.Total, names)
	}
	// The routing page uses the same reachability set.
	reachable, err := s.ReachableModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reachable["normal-model"] || reachable["stale-model"] || reachable["gpt-image-2"] {
		t.Fatalf("reachable set wrong: %+v", reachable)
	}
}
