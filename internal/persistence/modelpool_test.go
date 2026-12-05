package persistence

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func poolSetup(t *testing.T, s *Store, token int64, protocols ...string) domain.ModelPoolConfig {
	t.Helper()
	ctx := context.Background()
	cfg, err := s.PoolConfig(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.AutoProbe = true, true
	cfg.Protocols = protocols
	if err = s.SetPoolConfig(ctx, token, cfg); err != nil {
		t.Fatal(err)
	}
	cfg, err = s.PoolConfig(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
func poolJob(t *testing.T, s *Store, token int64) PoolWork {
	t.Helper()
	cfg, err := s.PoolConfig(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	w := PoolWork{TokenID: token, Config: cfg, Version: cfg.Version}
	if err = s.DB.QueryRow(`SELECT p.catalog_version,t.credential,p.lease_visit FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id WHERE p.token_id=?`, token).Scan(&w.CatalogVersion, &w.SealedKey, &w.VisitID); err != nil {
		t.Fatal(err)
	}
	return w
}
func poolPass(t *testing.T, s *Store, token int64, model, protocol string, now time.Time) {
	t.Helper()
	w := poolJob(t, s, token)
	w.Model, w.Protocol = model, protocol
	if err := s.CommitPoolProbe(context.Background(), w, "passed", "", domain.Usage{}, now); err != nil {
		t.Fatal(err)
	}
}
func TestModelPoolMergeLifecycleAndManualIntent(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, id := range []int64{one, two} {
		poolSetup(t, s, id, "chat", "messages")
		if err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"shared"}, now); err != nil {
			t.Fatal(err)
		}
	}
	if routes, _ := s.Routes(ctx); len(routes) != 0 {
		t.Fatal("unprobed catalog published", routes)
	}
	poolPass(t, s, one, "shared", "chat", now)
	poolPass(t, s, two, "shared", "messages", now)
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 || !routes[0].Managed || len(routes[0].Channels) != 2 {
		t.Fatal(routes, err)
	}
	r := routes[0]
	firstID := r.Channels[0].ID
	if !reflect.DeepEqual(r.Gateway.Channels[0].Protocols, []string{"chat"}) || !reflect.DeepEqual(r.Gateway.Channels[1].Protocols, []string{"messages"}) {
		t.Fatal("protocol leaked across keys", r.Gateway)
	}
	if err = s.ReconcileModelPools(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := currentRoute(t, s, r.ID); got.Version != r.Version {
		t.Fatal("unchanged tick bumped version")
	}
	if err = s.SetTokenModelsEnabled(ctx, one, []string{"shared"}, false); err != nil {
		t.Fatal(err)
	}
	if got := currentRoute(t, s, r.ID); len(got.Channels) != 1 || got.Channels[0].TokenID != two {
		t.Fatal("manual exclusion not removed", got)
	}
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.ModelSetting(ctx, one, "shared"); m.Enabled {
		t.Fatal("refresh overrode manual deny")
	}
	if err = s.SetTokenModelsEnabled(ctx, one, []string{"shared"}, true); err != nil {
		t.Fatal(err)
	}
	if got := currentRoute(t, s, r.ID); len(got.Channels) != 2 || got.Channels[0].ID != firstID {
		t.Fatal("identity lost on recovery", got)
	}
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, one), nil, now); err != nil {
		t.Fatal(err)
	}
	if got := currentRoute(t, s, r.ID); len(got.Channels) != 1 {
		t.Fatal(got)
	}
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now); err != nil {
		t.Fatal(err)
	}
	if got := currentRoute(t, s, r.ID); len(got.Channels) != 1 {
		t.Fatal("reappearing model skipped new probe")
	}
	poolPass(t, s, one, "shared", "chat", now)
	if got := currentRoute(t, s, r.ID); got.Channels[0].ID != firstID {
		t.Fatal("reappearing identity replaced")
	}
	if err = s.ReconcileModelPools(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := currentRoute(t, s, r.ID); len(got.Channels) != 0 || got.ID != r.ID {
		t.Fatal("expired sources retained or route identity changed", got)
	}
}
func TestModelPoolStaleWritesAndKeyReplacement(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now); err != nil {
		t.Fatal(err)
	}
	stale := poolJob(t, s, id)
	if _, err := s.RefreshTokenModels(ctx, id, []string{"b"}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitPoolCatalog(ctx, stale, []string{"a"}, now); !errors.Is(err, ErrRouteConflict) {
		t.Fatal("stale catalog won", err)
	}
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"b"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, id, "b", "chat", now)
	stale = poolJob(t, s, id)
	stale.Model, stale.Protocol = "b", "chat"
	sealed, _ := s.Vault.Seal("new-key", "token:"+strconv.FormatInt(id, 10))
	if _, err := s.DB.Exec(`UPDATE account_tokens SET credential=? WHERE id=?`, sealed, id); err != nil {
		t.Fatal(err)
	}
	snapA, snapErr := s.ProtocolSnapshot(ctx, id)
	if snapErr != nil {
		t.Fatal(snapErr)
	}
	if ready, err := s.PoolProtocolReady(ctx, id, "b", "chat", snapA.Endpoint); err != nil || ready {
		t.Fatal("key replacement retained old probe", ready, err)
	}
	if err := s.CommitPoolProbe(ctx, stale, "passed", "", domain.Usage{}, now); !errors.Is(err, ErrRouteConflict) {
		t.Fatal("old credential result accepted", err)
	}
	if err := s.ReconcileModelPools(ctx, now); err != nil {
		t.Fatal(err)
	}
	routes, _ := s.Routes(ctx)
	if len(routes) != 1 || len(routes[0].Channels) != 0 {
		t.Fatal(routes)
	}
}
func TestModelPoolConflictAndManagedWrites(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	manual, err := s.CreateRoute(ctx, domain.Route{Name: "manual", Enabled: true, Strategy: "priority", Channels: []domain.Channel{{TokenID: id, UpstreamModel: "manual"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"manual", "auto"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, id, "manual", "chat", now)
	poolPass(t, s, id, "auto", "chat", now)
	if got := currentRoute(t, s, manual); !got.Managed || got.Version <= 1 || len(got.Channels) != 1 || got.Channels[0].UpstreamModel != "manual" {
		t.Fatal("legacy route not adopted", got)
	}
	status, err := s.PoolStatus(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range status.Probes {
		if p.Model == "manual" && p.RouteState == "name_conflict" {
			found = true
		}
	}
	if found {
		t.Fatal("adopted legacy still conflicts", status)
	}
	routes, _ := s.Routes(ctx)
	var r domain.Route
	for _, v := range routes {
		if v.Managed {
			r = v
		}
	}
	if err = s.UpdateRoute(ctx, r); !errors.Is(err, ErrPoolManaged) {
		t.Fatal(err)
	}
	cfg := *r.Gateway
	cfg.Channels[0].Protocols = []string{"messages"}
	cfg.Channels[0].Protocol = "messages"
	if err = s.SetRouteGatewaySettings(ctx, r.ID, cfg); !errors.Is(err, ErrPoolManaged) {
		t.Fatal("manual protocol bypass", err)
	}
	cfg = *currentRoute(t, s, r.ID).Gateway
	cfg.Strategy = "stable_first"
	if err = s.SetRouteGatewaySettings(ctx, r.ID, cfg); err != nil {
		t.Fatal("strategy customization blocked", err)
	}
	disabled := false
	r = currentRoute(t, s, r.ID)
	if err = s.ChangeRouteState(ctx, r.ID, r.Version, &disabled); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, id, "auto", "chat", now)
	if currentRoute(t, s, r.ID).Enabled {
		t.Fatal("refresh reenabled operator-disabled pool")
	}
}
func TestModelPoolReservationBudgetsAndDefaults(t *testing.T) {
	s, _, _, id, other := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	origin := "http://example.com"
	cfg, err := s.PoolConfig(ctx, id)
	if err != nil || cfg.Enabled || cfg.AutoProbe {
		t.Fatal("unsafe defaults", cfg, err)
	}
	if ids, err := s.PoolTokens(ctx); err != nil || len(ids) > 0 {
		t.Fatal(ids, err)
	}
	cfg = poolSetup(t, s, id, "chat")
	poolSetup(t, s, other, "chat")
	start := make(chan struct{})
	results := make(chan bool, 2)
	var wg sync.WaitGroup
	for _, token := range []int64{id, other} {
		wg.Add(1)
		go func(token int64) {
			defer wg.Done()
			<-start
			_, ok, e := s.ReservePoolWork(ctx, token, origin, now)
			if e != nil {
				t.Error(e)
			}
			results <- ok
		}(token)
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for ok := range results {
		if ok {
			wins++
		}
	}
	if wins != 1 {
		t.Fatal("same origin raced", wins)
	}
	// Reset only the simulated abandoned catalog reservation, keep durable counts.
	if _, err = s.DB.Exec(`UPDATE model_pool_config SET lease_until=0`); err != nil {
		t.Fatal(err)
	}
	w := poolJob(t, s, id)
	if err = s.CommitPoolCatalog(ctx, w, []string{"a"}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok, e := s.ReservePoolWork(ctx, id, origin, now.Add(2*time.Minute)); e != nil || ok {
		t.Fatal("unverified billing probed", ok, e)
	}
	rate := 1.0
	if err = s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "subscription", ValidUntil: now.Add(time.Hour).Format(time.RFC3339), EffectiveRate: &rate}); err != nil {
		t.Fatal(err)
	}
	if _, ok, e := s.ReservePoolWork(ctx, id, origin, now.Add(2*time.Minute)); e != nil || ok {
		t.Fatal("subscription probed", ok, e)
	}
	if err = s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "balance", ValidUntil: now.Add(time.Hour).Format(time.RFC3339), EffectiveRate: &rate}); err != nil {
		t.Fatal(err)
	}
	cfg.ProbeDailyLimit = 1
	if err = s.SetPoolConfig(ctx, id, cfg); err != nil {
		t.Fatal(err)
	}
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now); err != nil {
		t.Fatal(err)
	}
	job, ok, e := s.ReservePoolWork(ctx, id, origin, now.Add(2*time.Minute))
	if e != nil || !ok || job.Model != "a" {
		t.Fatal(job, ok, e)
	}
	if err = s.CommitPoolProbe(ctx, job, "failed", "upstream_auth_rejected", domain.Usage{}, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok, e = s.ReservePoolWork(ctx, id, origin, now.Add(5*time.Minute)); e != nil || ok {
		t.Fatal("daily budget bypass", ok, e)
	}
	latest, e := s.PoolConfig(ctx, id)
	if e != nil || latest.TodayProbeRequests != 1 {
		t.Fatal(latest, e)
	}
	if err = s.SetPoolConfig(ctx, id, cfg); !errors.Is(err, ErrRouteConflict) {
		t.Fatal("stale config accepted", err)
	}
}
func TestModelPoolTemporaryFailureRetainsOnlyUnexpiredEvidence(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, id, "a", "chat", now)
	w := poolJob(t, s, id)
	w.Model, w.Protocol = "a", "chat"
	if err := s.CommitPoolProbe(ctx, w, "retry", "upstream_rate_limited", domain.Usage{}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	snapB, snapErr := s.ProtocolSnapshot(ctx, id)
	if snapErr != nil {
		t.Fatal(snapErr)
	}
	if ready, e := s.PoolProtocolReady(ctx, id, "a", "chat", snapB.Endpoint); e != nil || !ready {
		t.Fatal(ready, e)
	}
	if err := s.ReconcileModelPools(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	routes, _ := s.Routes(ctx)
	if len(routes[0].Channels) != 0 {
		t.Fatal("retry extended proof indefinitely")
	}
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a", "a"}, now); !errors.Is(err, ErrInvalidModels) {
		t.Fatal(err)
	}
	if model, _ := s.ModelSetting(ctx, id, "a"); !model.Available {
		t.Fatal("invalid catalog erased data")
	}
}

func TestModelPoolExpiredLeaseCannotCommitOverNewWork(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	old, ok, err := s.ReservePoolWork(ctx, id, "http://example.com", now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	fresh, ok, err := s.ReservePoolWork(ctx, id, "http://example.com", now.Add(6*time.Minute))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err = s.CommitPoolCatalog(ctx, old, []string{"stale"}, now.Add(6*time.Minute)); !errors.Is(err, ErrRouteConflict) {
		t.Fatal("expired lease committed", err)
	}
	if err = s.PoolWorkFailed(ctx, old, "stale_error", now.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err = s.CommitPoolCatalog(ctx, fresh, []string{"fresh"}, now.Add(6*time.Minute)); err != nil {
		t.Fatal("old failure invalidated new worker", err)
	}
	if _, err = s.ModelSetting(ctx, id, "stale"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("stale model recorded", err)
	}
}

func TestModelPoolMigrationRetainsLegacyManualDeny(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	if _, err := s.RefreshTokenModels(ctx, id, []string{"old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE token_models SET enabled=0 WHERE token_id=? AND name='old'; DELETE FROM schema_migrations WHERE name='model_pool_v1'`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateModelPool(); err != nil {
		t.Fatal(err)
	}
	var denied bool
	if err := s.DB.QueryRow(`SELECT manual_disabled=1 FROM token_models WHERE token_id=? AND name='old'`, id).Scan(&denied); err != nil || !denied {
		t.Fatal(denied, err)
	}
	if _, err := s.RefreshTokenModels(ctx, id, []string{"old"}, true); err != nil {
		t.Fatal(err)
	}
	model, err := s.ModelSetting(ctx, id, "old")
	if err != nil || model.Enabled {
		t.Fatal("refresh reversed legacy operator intent", model, err)
	}
}

func TestModelPoolOverviewShowsExistingCatalogAndExplainsReadiness(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	if _, err := s.RefreshTokenModels(ctx, one, []string{"shared", "legacy"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshTokenModels(ctx, two, []string{"shared"}, true); err != nil {
		t.Fatal(err)
	}
	v, err := s.ModelPoolOverview(ctx, 1, 20, "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Total != 2 || len(v.Models) != 2 || len(v.Sources) != 2 {
		t.Fatal(v)
	}
	var shared *PoolModelSummary
	for i := range v.Models {
		if v.Models[i].Name == "shared" {
			shared = &v.Models[i]
		}
	}
	if shared == nil || len(shared.Sources) != 2 || shared.State != "pending" || shared.RouteID != 0 {
		t.Fatal("existing catalog hidden or incorrectly routed", shared)
	}
	for _, src := range shared.Sources {
		if len(src.Protocols) != 1 || src.Protocols[0].RouteState != "pool_disabled" {
			t.Fatal("pool not configured reason missing", src)
		}
	}
	page, err := s.ModelPoolOverview(ctx, 1, 20, "shared")
	if err != nil || page.Total != 1 || len(page.Models) != 1 || page.Models[0].Name != "shared" {
		t.Fatal(page, err)
	}
	if _, err = s.ModelPoolOverview(ctx, 1, 51, ""); !errors.Is(err, ErrInvalidModels) {
		t.Fatal("oversized page accepted", err)
	}
}

func TestPoolStatusBlocksOnBillingAndCooldown(t *testing.T) {
	s, _, _, one, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, one, "chat")
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, one, "shared", "chat", now)
	// A passed probe is not enough to be usable: the key still cannot charge or
	// is cooling down, and the status must say so instead of "ready".
	state := func() string {
		t.Helper()
		status, err := s.PoolStatus(ctx, one)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range status.Probes {
			if p.Model == "shared" && p.Protocol == "chat" {
				return p.RouteState
			}
		}
		t.Fatalf("probe missing from status: %+v", status.Probes)
		return ""
	}
	if got := state(); got != "billing_required" {
		t.Fatalf("unverified billing shown usable: %s", got)
	}
	rate := 1.0
	if err := s.SetTokenGatewaySettings(ctx, one, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "ready" {
		t.Fatalf("billing-ready key not ready: %s", got)
	}
	if err := s.SetCooldown(ctx, "token:"+strconv.FormatInt(one, 10), "upstream_rate_limited", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "upstream_cooldown" {
		t.Fatalf("cooling key shown usable: %s", got)
	}
	// An expired cooldown keeps the key out of service until the paid recovery
	// probe proves it, which is a different state from an active cooldown.
	if _, err := s.DB.Exec(`UPDATE gateway_cooldowns SET until_at=? WHERE scope=?`, now.Add(-time.Minute).UTC().Format(time.RFC3339Nano), "token:"+strconv.FormatInt(one, 10)); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "upstream_recovery_pending" {
		t.Fatalf("expired cooldown shown usable before re-probe: %s", got)
	}
}

func TestModelPoolOverviewSeparatesAvailabilityFromRoutingPermissions(t *testing.T) {
	s, siteID, accountID, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, id := range []int64{one, two} {
		poolSetup(t, s, id, "chat")
		if err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"shared"}, now); err != nil {
			t.Fatal(err)
		}
		poolPass(t, s, id, "shared", "chat", now)
	}
	overview := func() PoolOverview {
		t.Helper()
		v, err := s.ModelPoolOverview(ctx, 1, 20, "")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := overview()
	if len(v.Sources) != 2 || v.Sources[0].SiteID != siteID || v.Sources[0].AccountID != accountID {
		t.Fatal("key management deep-link identity lost", v.Sources)
	}
	if len(v.Models) != 1 || v.Models[0].State != "pending" || v.Models[0].Sources[0].Protocols[0].RouteState != "billing_required" {
		t.Fatal("unknown billing shown ready", v)
	}
	rate := 1.0
	for _, id := range []int64{one, two} {
		if err := s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
	}
	v = overview()
	if v.Models[0].State != "ready" || v.Models[0].ReadySources != 2 || v.ManagedModels != 1 {
		t.Fatal(v)
	}
	route := currentRoute(t, s, v.Models[0].RouteID)
	if v.Models[0].RouteVersion != route.Version || v.Models[0].Strategy != route.Strategy {
		t.Fatal("aggregate route metadata is inconsistent", v.Models[0])
	}
	if err := s.SetTokenModelsEnabled(ctx, one, []string{"shared"}, false); err != nil {
		t.Fatal(err)
	}
	v = overview()
	if v.Models[0].ReadySources != 1 || len(v.Models[0].Sources) != 2 || v.Models[0].Sources[0].Protocols[0].RouteState != "model_disabled" {
		t.Fatal("excluded source hidden", v)
	}
	r := currentRoute(t, s, v.Models[0].RouteID)
	off := false
	if err := s.ChangeRouteState(ctx, r.ID, r.Version, &off); err != nil {
		t.Fatal(err)
	}
	v = overview()
	if v.Models[0].State != "blocked" || v.Models[0].Sources[1].Protocols[0].RouteState != "route_disabled" {
		t.Fatal("disabled route shown usable", v)
	}
}
