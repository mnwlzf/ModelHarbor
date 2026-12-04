package persistence

import (
	"context"
	"errors"
	"modelharbor/internal/domain"
	"reflect"
	"testing"
	"time"
)

func TestAutomaticRouteAdjustmentsSurviveReconcileAndDelete(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, token := range []int64{one, two} {
		poolSetup(t, s, token, "chat")
		if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"shared"}, now); err != nil {
			t.Fatal(err)
		}
		poolPass(t, s, token, "shared", "chat", now)
	}
	routes, _ := s.Routes(ctx)
	r := routes[0]
	r.Channels[0], r.Channels[1] = r.Channels[1], r.Channels[0]
	r.Channels[0].Disabled = true
	r.Channels[0].Priority = 3
	r.Channels[1].Priority = 3
	r.Strategy = "fair_share"
	r.Enabled = false
	if err := s.AdjustRoute(ctx, r); err != nil {
		t.Fatal(err)
	}
	changed := currentRoute(t, s, r.ID)
	if changed.Channels[0].ID != r.Channels[0].ID || !changed.Channels[0].Disabled || changed.Channels[0].Position != 0 || changed.Strategy != "fair_share" || changed.Enabled {
		t.Fatal(changed)
	}
	for _, mutate := range []func(*domain.Route){func(v *domain.Route) { v.Channels = v.Channels[:1] }, func(v *domain.Route) { v.Channels[0].ID = v.Channels[1].ID }, func(v *domain.Route) { v.Channels[0].ID = 99999 }, func(v *domain.Route) { v.Channels[0].Priority = -1 }} {
		bad := changed
		bad.Channels = append([]domain.Channel{}, changed.Channels...)
		mutate(&bad)
		if err := s.AdjustRoute(ctx, bad); !errors.Is(err, ErrRouteChannel) {
			t.Fatal("invalid adjustment", err)
		}
		if !reflect.DeepEqual(currentRoute(t, s, r.ID), changed) {
			t.Fatal("invalid adjustment mutated route")
		}
	}
	if err := s.AdjustRoute(ctx, r); !errors.Is(err, ErrRouteConflict) {
		t.Fatal(err)
	}
	if err := s.ReconcileModelPools(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := currentRoute(t, s, r.ID); !reflect.DeepEqual(got, changed) {
		t.Fatal("reconcile reset adjustment", got, changed)
	}
	if err := s.SetTokenModelsEnabled(ctx, two, []string{"shared"}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTokenModelsEnabled(ctx, two, []string{"shared"}, true); err != nil {
		t.Fatal(err)
	}
	got := currentRoute(t, s, r.ID)
	if got.Channels[0].ID != changed.Channels[0].ID || !got.Channels[0].Disabled || got.Channels[0].Priority != 3 {
		t.Fatal("recovery lost adjustments", got)
	}
	if err := s.ReconcileModelPools(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	empty := currentRoute(t, s, r.ID)
	if len(empty.Channels) != 0 {
		t.Fatal("expired pool not empty")
	}
	if err := s.AdjustRoute(ctx, empty); err != nil {
		t.Fatal("empty automatic pool adjustment rejected", err)
	}
	got = currentRoute(t, s, r.ID)
	if err := s.ChangeRouteState(ctx, got.ID, got.Version, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileModelPools(ctx, now); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.Routes(ctx); len(all) != 0 {
		t.Fatal("deleted automatic route resurrected", all)
	}
}

func TestLegacyDisableAndAdoptionPreserveHistory(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "shared", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: two, UpstreamModel: "different"}}})
	if err != nil {
		t.Fatal(err)
	}
	old := currentRoute(t, s, id)
	if err = s.migrateModelPool(); err != nil {
		t.Fatal(err)
	}
	disabled := currentRoute(t, s, id)
	if disabled.Enabled || disabled.Version != old.Version+1 {
		t.Fatal(disabled)
	}
	if err = s.migrateModelPool(); err != nil {
		t.Fatal(err)
	}
	if currentRoute(t, s, id).Version != disabled.Version {
		t.Fatal("migration not idempotent")
	}
	poolSetup(t, s, one, "chat")
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, one, "shared", "chat", now)
	r := currentRoute(t, s, id)
	if !r.Managed || r.Enabled || len(r.Channels) != 1 || r.Channels[0].TokenID != one || r.Channels[0].UpstreamModel != "shared" || !r.Channels[0].AutoManaged {
		t.Fatal(r)
	}
	var retired bool
	if err = s.DB.QueryRow(`SELECT retired FROM route_channels WHERE id=?`, old.Channels[0].ID).Scan(&retired); err != nil || !retired {
		t.Fatal("historical candidate lost", retired, err)
	}
	enabled := true
	if err = s.ChangeRouteState(ctx, r.ID, r.Version, &enabled); err != nil {
		t.Fatal(err)
	}
	if err = s.migrateModelPool(); err != nil {
		t.Fatal(err)
	}
	if !currentRoute(t, s, id).Enabled {
		t.Fatal("migration disabled adopted route")
	}
}
