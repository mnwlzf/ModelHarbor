package persistence

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"sync"
	"testing"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

func currentRoute(t *testing.T, s *Store, id int64) domain.Route {
	t.Helper()
	routes, err := s.Routes(context.Background())
	require.NoError(t, err)
	for _, r := range routes {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("route %d missing", id)
	return domain.Route{}
}

func TestRouteConcurrentSavesHaveExactlyOneWinner(t *testing.T) {
	s, _, _, key, _ := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a"}}})
	require.NoError(t, err)
	r := currentRoute(t, s, id)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, name := range []string{"first", "second"} {
		wg.Add(1)
		go func(name string) { defer wg.Done(); <-start; v := r; v.Name = name; results <- s.UpdateRoute(ctx, v) }(name)
	}
	close(start)
	wg.Wait()
	close(results)
	wins, conflicts := 0, 0
	for err := range results {
		if err == nil {
			wins++
		} else if errors.Is(err, ErrRouteConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 || currentRoute(t, s, id).Version != r.Version+1 {
		t.Fatal("concurrent stale update overwrote configuration", wins, conflicts)
	}
}

func TestRouteSchema10UpgradeAndFutureSchemaGuard(t *testing.T) {
	s, _, _, key, _ := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "old", Strategy: "stable_first", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a", Priority: 5}}})
	require.NoError(t, err)
	r := currentRoute(t, s, id)
	cfg := *r.Gateway
	cfg.Channels[0].Protocol = "messages"
	cfg.Channels[0].Protocols = []string{"messages"}
	err = s.SetRouteGatewaySettings(ctx, id, cfg)
	require.NoError(t, err)
	// Recreate the previous schema shape while preserving the legacy JSON config.
	for _, q := range []string{"ALTER TABLE routes DROP COLUMN version", "ALTER TABLE routes DROP COLUMN deleted_at", "ALTER TABLE routes DROP COLUMN scheduling_strategy", "ALTER TABLE route_channels DROP COLUMN disabled", "ALTER TABLE route_channels DROP COLUMN position", "ALTER TABLE route_channels DROP COLUMN retired", "PRAGMA user_version=10"} {
		_, err = s.DB.Exec(q)
		require.NoError(t, err)
	}
	var seq int
	var name, path string
	err = s.DB.QueryRow("PRAGMA database_list").Scan(&seq, &name, &path)
	require.NoError(t, err)
	err = s.DB.Close()
	require.NoError(t, err)
	upgraded, err := Open(path, s.Vault)
	require.NoError(t, err)
	t.Cleanup(func() { upgraded.DB.Close() })
	got := currentRoute(t, upgraded, id)
	if got.Enabled || got.Version != 2 || got.Strategy != "stable_first" || got.Channels[0].ID != r.Channels[0].ID || got.Channels[0].Disabled || got.Gateway.Channels[0].Protocol != "messages" {
		t.Fatal("legacy mapping/config lost", got)
	}
	var version int
	if err = upgraded.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 16 {
		t.Fatal("schema guard not advanced", version, err)
	}
	_, err = upgraded.DB.Exec("PRAGMA user_version=17")
	require.NoError(t, err)
	if newer, err := Open(path, s.Vault); err == nil {
		newer.DB.Close()
		t.Fatal("future schema must be rejected before changes")
	}
}

func TestRouteEditPreservesIdentityAndPricesAndRejectsStaleWrites(t *testing.T) {
	s, _, _, key, other := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "balanced", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a", Priority: 10}, {TokenID: other, UpstreamModel: "b", Priority: 10}}})
	require.NoError(t, err)
	original := currentRoute(t, s, id)
	cfg := *original.Gateway
	price := int64(500000)
	cfg.Channels[0].InputPriceMicro = &price
	cfg.Channels[0].Protocol = "messages"
	cfg.Channels[0].Protocols = []string{"messages"}
	err = s.SetRouteGatewaySettings(ctx, id, cfg)
	require.NoError(t, err)
	err = s.UpdateRoute(ctx, original)
	require.True(t, errors.Is(err, ErrRouteConflict), "stale route write: %v", err)
	r := currentRoute(t, s, id)
	oldCfg := *r.Gateway
	r.Name = "renamed"
	r.Strategy = "cost_first"
	r.Channels[0], r.Channels[1] = r.Channels[1], r.Channels[0]
	r.Channels[0].Disabled = true
	err = s.UpdateRoute(ctx, r)
	require.NoError(t, err)
	updated := currentRoute(t, s, id)
	if updated.Version != r.Version+1 || updated.Strategy != "cost_first" || updated.Gateway.Strategy != "cost_first" || updated.Name != "renamed" || updated.Channels[0].ID != original.Channels[1].ID || !updated.Channels[0].Disabled {
		t.Fatalf("edit/order not persisted: %+v", updated)
	}
	if updated.Channels[1].ID != original.Channels[0].ID || updated.Gateway.Channels[1].InputPriceMicro == nil || *updated.Gateway.Channels[1].InputPriceMicro != price || updated.Gateway.Channels[1].Protocol != "messages" {
		t.Fatal("unchanged identity lost configuration")
	}
	err = s.SetRouteGatewaySettings(ctx, id, oldCfg)
	require.True(t, errors.Is(err, ErrRouteConflict), "stale gateway write: %v", err)
	updated.Channels[1].UpstreamModel = "new-model"
	err = s.UpdateRoute(ctx, updated)
	require.NoError(t, err)
	changed := currentRoute(t, s, id)
	if changed.Channels[1].ID == original.Channels[0].ID || changed.Gateway.Channels[1].InputPriceMicro != nil || changed.Gateway.Channels[1].Protocol != "chat" {
		t.Fatal("new identity inherited old price/protocol")
	}
	var retired bool
	if err = s.DB.QueryRow("SELECT retired FROM route_channels WHERE id=?", original.Channels[0].ID).Scan(&retired); err != nil || !retired {
		t.Fatal("removed identity must remain retired", err)
	}
	// Re-adding the same identity recovers its audit ID, but discarded prices do
	// not become current again after an operator has removed that candidate.
	changed.Channels[1].UpstreamModel = "a"
	err = s.UpdateRoute(ctx, changed)
	require.NoError(t, err)
	readded := currentRoute(t, s, id)
	if readded.Channels[1].ID != original.Channels[0].ID || readded.Gateway.Channels[1].InputPriceMicro != nil {
		t.Fatal("re-added identity or price reset incorrect")
	}
}

func TestRouteInvalidEditRollsBackAndDeletionPreservesGrants(t *testing.T) {
	s, _, _, key, _ := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a"}}})
	require.NoError(t, err)
	baseline := currentRoute(t, s, id)
	for _, test := range []struct {
		name   string
		mutate func(*domain.Route)
	}{
		{"empty", func(r *domain.Route) { r.Channels = nil }},
		{"duplicate", func(r *domain.Route) { r.Channels = append(r.Channels, r.Channels[0]) }},
		{"missing-key", func(r *domain.Route) { r.Channels[0].TokenID = 999 }},
		{"negative-priority", func(r *domain.Route) { r.Channels[0].Priority = -1 }},
		{"invalid-strategy", func(r *domain.Route) { r.Strategy = "unknown" }},
		{"invalid-name", func(r *domain.Route) { r.Name = "bad name" }},
		{"too-many", func(r *domain.Route) { r.Channels = make([]domain.Channel, 101) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := baseline
			r.Channels = append([]domain.Channel(nil), baseline.Channels...)
			test.mutate(&r)
			err = s.UpdateRoute(ctx, r)
			require.True(t, errors.Is(err, ErrRouteChannel), "invalid edit: %v", err)
			got := currentRoute(t, s, id)
			require.True(t, reflect.DeepEqual(got, baseline), "rejected edit changed persisted route")
		})
	}
	err = s.SetTokenModelsEnabled(ctx, key, []string{"a"}, false)
	require.NoError(t, err)
	err = s.UpdateRoute(ctx, baseline)
	require.NoError(t, err, "retaining disabled model should be allowed", err)
	r := currentRoute(t, s, id)
	_, err = s.CreateRoute(ctx, domain.Route{Name: "blocked", Strategy: "priority", Enabled: true, Channels: r.Channels})
	require.True(t, errors.Is(err, ErrModelDisabled), "new disabled identity accepted", err)
	p, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "project", RouteIDs: []int64{id}, MaxRpm: 10, MaxInflight: 1})
	require.NoError(t, err)
	// Only automatically maintained routes may be toggled; mark this fixture as
	// managed so the enable/disable path represents production behaviour.
	_, err = s.DB.Exec(`UPDATE routes SET managed=1 WHERE id=?`, id)
	require.NoError(t, err)
	enabled := false
	err = s.ChangeRouteState(ctx, id, r.Version, &enabled)
	require.NoError(t, err)
	err = s.ChangeRouteState(ctx, id, r.Version, nil)
	require.True(t, errors.Is(err, ErrRouteConflict), "stale deletion accepted", err)
	r = currentRoute(t, s, id)
	require.False(t, r.Enabled, "disable not persisted")
	err = s.ChangeRouteState(ctx, id, r.Version, nil)
	require.NoError(t, err)
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 0 {
		t.Fatal("deleted route visible", err)
	}
	_, err = s.RouteGatewaySettings(ctx, r)
	require.True(t, errors.Is(err, sql.ErrNoRows), "deleted settings visible", err)
	err = s.ChangeRouteState(ctx, id, r.Version+1, &enabled)
	require.True(t, errors.Is(err, sql.ErrNoRows), "deleted route restored", err)
	grant, err := s.DownstreamKey(ctx, p.ID)
	if err != nil || len(grant.RouteIDs) != 0 || !grant.Enabled {
		t.Fatal("unbound key changed after route deletion", err)
	}
	_, err = s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "other"}}})
	require.True(t, errors.Is(err, ErrRouteName), "archived name reused", err)
	newID, err := s.CreateRoute(ctx, domain.Route{Name: "new", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "other"}}})
	if err != nil || newID == id {
		t.Fatal("archived id reused", err)
	}
	err = s.migrateRouteLifecycle()
	require.NoError(t, err, "repeat migration", err)
}
