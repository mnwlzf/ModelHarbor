package persistence

import (
	"context"
	"errors"
	"modelharbor/internal/domain"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAutomaticRouteAdjustmentsSurviveReconcileAndDelete(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, token := range []int64{one, two} {
		poolSetup(t, s, token, "chat")
		err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"shared"}, now)
		require.NoError(t, err)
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
	err := s.AdjustRoute(ctx, r)
	require.NoError(t, err)
	changed := currentRoute(t, s, r.ID)
	if changed.Channels[0].ID != r.Channels[0].ID || !changed.Channels[0].Disabled || changed.Channels[0].Position != 0 || changed.Strategy != "fair_share" || changed.Enabled {
		t.Fatal(changed)
	}
	for _, mutate := range []func(*domain.Route){func(v *domain.Route) { v.Channels = v.Channels[:1] }, func(v *domain.Route) { v.Channels[0].ID = v.Channels[1].ID }, func(v *domain.Route) { v.Channels[0].ID = 99999 }, func(v *domain.Route) { v.Channels[0].Priority = -1 }} {
		bad := changed
		bad.Channels = append([]domain.Channel{}, changed.Channels...)
		mutate(&bad)
		err := s.AdjustRoute(ctx, bad)
		require.True(t, errors.Is(err, ErrRouteChannel), "invalid adjustment", err)
		require.True(t, reflect.DeepEqual(currentRoute(t, s, r.ID), changed), "invalid adjustment mutated route")
	}
	err = s.AdjustRoute(ctx, r)
	require.True(t, errors.Is(err, ErrRouteConflict), err)
	err = s.ReconcileModelPools(ctx, now)
	require.NoError(t, err)
	got := currentRoute(t, s, r.ID)
	require.True(t, reflect.DeepEqual(got, changed), "reconcile reset adjustment", got, changed)
	err = s.SetTokenModelsEnabled(ctx, two, []string{"shared"}, false)
	require.NoError(t, err)
	err = s.SetTokenModelsEnabled(ctx, two, []string{"shared"}, true)
	require.NoError(t, err)
	got = currentRoute(t, s, r.ID)
	if got.Channels[0].ID != changed.Channels[0].ID || !got.Channels[0].Disabled || got.Channels[0].Priority != 3 {
		t.Fatal("recovery lost adjustments", got)
	}
	// A discovered protocol keeps its channel until the upstream withdraws it:
	// support no longer lapses with age, so the test revokes it explicitly.
	_, err = s.DB.Exec(`UPDATE model_pool_probes SET status='unsupported',support_status='unsupported',support_until=?,valid_until=0 WHERE token_id IN (?,?)`, now.Add(30*24*time.Hour).Unix(), one, two)
	require.NoError(t, err)
	err = s.ReconcileModelPools(ctx, now.Add(25*time.Hour))
	require.NoError(t, err)
	empty := currentRoute(t, s, r.ID)
	require.EqualValues(t, 0, len(empty.Channels), "withdrawn pool not empty")
	err = s.AdjustRoute(ctx, empty)
	require.NoError(t, err, "empty automatic pool adjustment rejected", err)
	got = currentRoute(t, s, r.ID)
	err = s.ChangeRouteState(ctx, got.ID, got.Version, nil)
	require.NoError(t, err)
	err = s.ReconcileModelPools(ctx, now)
	require.NoError(t, err)
	all, _ := s.Routes(ctx)
	require.EqualValues(t, 0, len(all), "deleted automatic route resurrected", all)
}

func TestLegacyDisableAndAdoptionPreserveHistory(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "shared", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: two, UpstreamModel: "different"}}})
	require.NoError(t, err)
	old := currentRoute(t, s, id)
	err = s.migrateModelPool()
	require.NoError(t, err)
	disabled := currentRoute(t, s, id)
	if disabled.Enabled || disabled.Version != old.Version+1 {
		t.Fatal(disabled)
	}
	err = s.migrateModelPool()
	require.NoError(t, err)
	require.Equal(t, disabled.Version, currentRoute(t, s, id).Version, "migration not idempotent")
	poolSetup(t, s, one, "chat")
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now)
	require.NoError(t, err)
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
	err = s.ChangeRouteState(ctx, r.ID, r.Version, &enabled)
	require.NoError(t, err)
	err = s.migrateModelPool()
	require.NoError(t, err)
	require.True(t, currentRoute(t, s, id).Enabled, "migration disabled adopted route")
}
