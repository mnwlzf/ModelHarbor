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

	"github.com/stretchr/testify/require"
)

func poolSetup(t *testing.T, s *Store, token int64, protocols ...string) domain.ModelPoolConfig {
	t.Helper()
	ctx := context.Background()
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.Enabled, cfg.AutoProbe = true, true
	cfg.Protocols = protocols
	err = s.SetPoolConfig(ctx, token, cfg)
	require.NoError(t, err)
	cfg, err = s.PoolConfig(ctx, token)
	require.NoError(t, err)
	return cfg
}

// poolRate writes an explicit probes-per-minute rate and returns the stored
// configuration. The default configuration carries no limit at all (0 = 不限),
// so a case that exercises the per-origin gate has to switch it on itself.
func poolRate(t *testing.T, s *Store, token int64, rate int) domain.ModelPoolConfig {
	t.Helper()
	ctx := context.Background()
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.ProbeRatePerMinute = rate
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	cfg, err = s.PoolConfig(ctx, token)
	require.NoError(t, err)
	return cfg
}
func poolJob(t *testing.T, s *Store, token int64) PoolWork {
	t.Helper()
	cfg, err := s.PoolConfig(context.Background(), token)
	require.NoError(t, err)
	w := PoolWork{TokenID: token, Config: cfg, Version: cfg.Version}
	err = s.DB.QueryRow(`SELECT p.catalog_version,t.credential,p.lease_visit FROM model_pool_config p JOIN account_tokens t ON t.id=p.token_id WHERE p.token_id=?`, token).Scan(&w.CatalogVersion, &w.SealedKey, &w.VisitID)
	require.NoError(t, err)
	return w
}
func poolPass(t *testing.T, s *Store, token int64, model, protocol string, now time.Time) {
	t.Helper()
	w := poolJob(t, s, token)
	w.Model, w.Protocol = model, protocol
	err := s.CommitPoolProbe(context.Background(), w, "passed", "", domain.Usage{}, now)
	require.NoError(t, err)
}
func TestModelPoolMergeLifecycleAndManualIntent(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, id := range []int64{one, two} {
		poolSetup(t, s, id, "chat", "messages")
		err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"shared"}, now)
		require.NoError(t, err)
	}
	routes, _ := s.Routes(ctx)
	require.EqualValues(t, 0, len(routes), "unprobed catalog published", routes)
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
	err = s.ReconcileModelPools(ctx, now)
	require.NoError(t, err)
	got := currentRoute(t, s, r.ID)
	require.Equal(t, r.Version, got.Version, "unchanged tick bumped version")
	err = s.SetTokenModelsEnabled(ctx, one, []string{"shared"}, false)
	require.NoError(t, err)
	if got := currentRoute(t, s, r.ID); len(got.Channels) != 1 || got.Channels[0].TokenID != two {
		t.Fatal("manual exclusion not removed", got)
	}
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now)
	require.NoError(t, err)
	m, _ := s.ModelSetting(ctx, one, "shared")
	require.False(t, m.Enabled, "refresh overrode manual deny")
	err = s.SetTokenModelsEnabled(ctx, one, []string{"shared"}, true)
	require.NoError(t, err)
	if got := currentRoute(t, s, r.ID); len(got.Channels) != 2 || got.Channels[0].ID != firstID {
		t.Fatal("identity lost on recovery", got)
	}
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, one), nil, now)
	require.NoError(t, err)
	got = currentRoute(t, s, r.ID)
	require.EqualValues(t, 1, len(got.Channels), got)
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now)
	require.NoError(t, err)
	got = currentRoute(t, s, r.ID)
	require.EqualValues(t, 1, len(got.Channels), "reappearing model skipped new probe")
	poolPass(t, s, one, "shared", "chat", now)
	got = currentRoute(t, s, r.ID)
	require.Equal(t, firstID, got.Channels[0].ID, "reappearing identity replaced")
	// A supported protocol does not expire with age; an upstream that stops
	// serving it is what removes the candidate. Revoke the discovery verdict and
	// the route must retire while keeping its identity.
	_, err = s.DB.Exec(`UPDATE model_pool_probes SET status='unsupported',support_status='unsupported',support_until=?,valid_until=0 WHERE model='shared'`, now.Add(30*24*time.Hour).Unix())
	require.NoError(t, err)
	err = s.ReconcileModelPools(ctx, now.Add(25*time.Hour))
	require.NoError(t, err)
	if got := currentRoute(t, s, r.ID); len(got.Channels) != 0 || got.ID != r.ID {
		t.Fatal("withdrawn sources retained or route identity changed", got)
	}
}
func TestModelPoolStaleWritesAndKeyReplacement(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	stale := poolJob(t, s, id)
	_, err = s.RefreshTokenModels(ctx, id, []string{"b"}, true)
	require.NoError(t, err)
	err = s.CommitPoolCatalog(ctx, stale, []string{"a"}, now)
	require.True(t, errors.Is(err, ErrRouteConflict), "stale catalog won", err)
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"b"}, now)
	require.NoError(t, err)
	poolPass(t, s, id, "b", "chat", now)
	stale = poolJob(t, s, id)
	stale.Model, stale.Protocol = "b", "chat"
	sealed, _ := s.Vault.Seal("new-key", "token:"+strconv.FormatInt(id, 10))
	_, err = s.DB.Exec(`UPDATE account_tokens SET credential=? WHERE id=?`, sealed, id)
	require.NoError(t, err)
	snapA, snapErr := s.ProtocolSnapshot(ctx, id)
	require.NoError(t, snapErr)
	if ready, err := s.PoolProtocolReady(ctx, id, "b", "chat", snapA.Endpoint); err != nil || ready {
		t.Fatal("key replacement retained old probe", ready, err)
	}
	err = s.CommitPoolProbe(ctx, stale, "passed", "", domain.Usage{}, now)
	require.True(t, errors.Is(err, ErrRouteConflict), "old credential result accepted", err)
	err = s.ReconcileModelPools(ctx, now)
	require.NoError(t, err)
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
	require.NoError(t, err)
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"manual", "auto"}, now)
	require.NoError(t, err)
	poolPass(t, s, id, "manual", "chat", now)
	poolPass(t, s, id, "auto", "chat", now)
	if got := currentRoute(t, s, manual); !got.Managed || got.Version <= 1 || len(got.Channels) != 1 || got.Channels[0].UpstreamModel != "manual" {
		t.Fatal("legacy route not adopted", got)
	}
	status, err := s.PoolStatus(ctx, id)
	require.NoError(t, err)
	found := false
	for _, p := range status.Probes {
		if p.Model == "manual" && p.RouteState == "name_conflict" {
			found = true
		}
	}
	require.False(t, found, "adopted legacy still conflicts", status)
	routes, _ := s.Routes(ctx)
	var r domain.Route
	for _, v := range routes {
		if v.Managed {
			r = v
		}
	}
	err = s.UpdateRoute(ctx, r)
	require.True(t, errors.Is(err, ErrPoolManaged), err)
	cfg := *r.Gateway
	cfg.Channels[0].Protocols = []string{"messages"}
	cfg.Channels[0].Protocol = "messages"
	err = s.SetRouteGatewaySettings(ctx, r.ID, cfg)
	require.True(t, errors.Is(err, ErrPoolManaged), "manual protocol bypass", err)
	cfg = *currentRoute(t, s, r.ID).Gateway
	cfg.Strategy = "stable_first"
	err = s.SetRouteGatewaySettings(ctx, r.ID, cfg)
	require.NoError(t, err, "strategy customization blocked", err)
	disabled := false
	r = currentRoute(t, s, r.ID)
	err = s.ChangeRouteState(ctx, r.ID, r.Version, &disabled)
	require.NoError(t, err)
	poolPass(t, s, id, "auto", "chat", now)
	require.False(t, currentRoute(t, s, r.ID).Enabled, "refresh reenabled operator-disabled pool")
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
	// 默认配置不设任何上限（rate 0），同一站点的两个 Key 可以同时拿到预约；这个用例要
	// 测的是显式写了频率之后，站点闸门仍然只放行一个。两个 Key 都要写：先拿到预约的
	// 那一个负责写闸门，频率为 0 的那个不会写，后到者就拦不住了。
	cfg = poolRate(t, s, id, 2)
	poolRate(t, s, other, 2)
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
	require.EqualValues(t, 1, wins, "same origin raced", wins)
	// Reset only the simulated abandoned catalog reservation, keep durable counts.
	_, err = s.DB.Exec(`UPDATE model_pool_config SET lease_until=0`)
	require.NoError(t, err)
	w := poolJob(t, s, id)
	err = s.CommitPoolCatalog(ctx, w, []string{"a"}, now)
	require.NoError(t, err)
	if _, ok, e := s.ReservePoolWork(ctx, id, origin, now.Add(2*time.Minute)); e != nil || ok {
		t.Fatal("unverified billing probed", ok, e)
	}
	rate := 1.0
	err = s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "subscription", ValidUntil: now.Add(time.Hour).Format(time.RFC3339), EffectiveRate: &rate})
	require.NoError(t, err)
	if _, ok, e := s.ReservePoolWork(ctx, id, origin, now.Add(2*time.Minute)); e != nil || ok {
		t.Fatal("subscription probed", ok, e)
	}
	err = s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "balance", ValidUntil: now.Add(time.Hour).Format(time.RFC3339), EffectiveRate: &rate})
	require.NoError(t, err)
	cfg.ProbeDailyLimit = 1
	err = s.SetPoolConfig(ctx, id, cfg)
	require.NoError(t, err)
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	job, ok, e := s.ReservePoolWork(ctx, id, origin, now.Add(2*time.Minute))
	if e != nil || !ok || job.Model != "a" {
		t.Fatal(job, ok, e)
	}
	err = s.CommitPoolProbe(ctx, job, "failed", "upstream_auth_rejected", domain.Usage{}, now.Add(2*time.Minute))
	require.NoError(t, err)
	if _, ok, e = s.ReservePoolWork(ctx, id, origin, now.Add(5*time.Minute)); e != nil || ok {
		t.Fatal("daily budget bypass", ok, e)
	}
	latest, e := s.PoolConfig(ctx, id)
	if e != nil || latest.TodayProbeRequests != 1 {
		t.Fatal(latest, e)
	}
	err = s.SetPoolConfig(ctx, id, cfg)
	require.True(t, errors.Is(err, ErrRouteConflict), "stale config accepted", err)
}
func TestModelPoolTemporaryFailureKeepsDiscoveredSupport(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	poolPass(t, s, id, "a", "chat", now)
	w := poolJob(t, s, id)
	w.Model, w.Protocol = "a", "chat"
	err = s.CommitPoolProbe(ctx, w, "retry", "upstream_rate_limited", domain.Usage{}, now.Add(time.Hour))
	require.NoError(t, err)
	// A transient retry says the channel hiccuped, not that the protocol is gone:
	// the discovery verdict survives, and the proof is not extended by the retry.
	var valid int64
	var support string
	require.NoError(t, s.DB.QueryRow(`SELECT valid_until,support_status FROM model_pool_probes WHERE token_id=? AND model='a' AND protocol='chat'`, id).Scan(&valid, &support))
	require.EqualValues(t, domain.SupportPermanentUntil, valid, "retry extended proof")
	require.EqualValues(t, domain.SupportSupported, support, "retry revoked discovered support")
	snapB, snapErr := s.ProtocolSnapshot(ctx, id)
	require.NoError(t, snapErr)
	if ready, e := s.PoolProtocolReady(ctx, id, "a", "chat", snapB.Endpoint); e != nil || !ready {
		t.Fatal(ready, e)
	}
	err = s.ReconcileModelPools(ctx, now.Add(25*time.Hour))
	require.NoError(t, err)
	routes, _ := s.Routes(ctx)
	require.EqualValues(t, 1, len(routes[0].Channels), "a transient retry dropped a discovered protocol")
	// Only an explicit withdrawal removes the candidate.
	_, err = s.DB.Exec(`UPDATE model_pool_probes SET status='unsupported',support_status='unsupported',support_until=?,valid_until=0 WHERE token_id=? AND model='a' AND protocol='chat'`, now.Add(30*24*time.Hour).Unix(), id)
	require.NoError(t, err)
	require.NoError(t, s.ReconcileModelPools(ctx, now.Add(26*time.Hour)))
	routes, _ = s.Routes(ctx)
	require.EqualValues(t, 0, len(routes[0].Channels), "withdrawn protocol still routed")
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a", "a"}, now)
	require.True(t, errors.Is(err, ErrInvalidModels), err)
	model, _ := s.ModelSetting(ctx, id, "a")
	require.True(t, model.Available, "invalid catalog erased data")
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
	err = s.CommitPoolCatalog(ctx, old, []string{"stale"}, now.Add(6*time.Minute))
	require.True(t, errors.Is(err, ErrRouteConflict), "expired lease committed", err)
	err = s.PoolWorkFailed(ctx, old, "stale_error", now.Add(6*time.Minute))
	require.NoError(t, err)
	err = s.CommitPoolCatalog(ctx, fresh, []string{"fresh"}, now.Add(6*time.Minute))
	require.NoError(t, err, "old failure invalidated new worker", err)
	_, err = s.ModelSetting(ctx, id, "stale")
	require.True(t, errors.Is(err, sql.ErrNoRows), "stale model recorded", err)
}

func TestModelPoolMigrationRetainsLegacyManualDeny(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	_, err := s.RefreshTokenModels(ctx, id, []string{"old"})
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE token_models SET enabled=0 WHERE token_id=? AND name='old'; DELETE FROM schema_migrations WHERE name='model_pool_v1'`, id)
	require.NoError(t, err)
	err = s.migrateModelPool()
	require.NoError(t, err)
	var denied bool
	if err := s.DB.QueryRow(`SELECT manual_disabled=1 FROM token_models WHERE token_id=? AND name='old'`, id).Scan(&denied); err != nil || !denied {
		t.Fatal(denied, err)
	}
	_, err = s.RefreshTokenModels(ctx, id, []string{"old"}, true)
	require.NoError(t, err)
	model, err := s.ModelSetting(ctx, id, "old")
	if err != nil || model.Enabled {
		t.Fatal("refresh reversed legacy operator intent", model, err)
	}
}

func TestModelPoolOverviewShowsExistingCatalogAndExplainsReadiness(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	_, err := s.RefreshTokenModels(ctx, one, []string{"shared", "legacy"}, true)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, two, []string{"shared"}, true)
	require.NoError(t, err)
	v, err := s.ModelPoolOverview(ctx, 1, 20, "")
	require.NoError(t, err)
	if v.Total != 2 || len(v.Models) != 2 || len(v.Sources) != 2 {
		t.Fatal(v)
	}
	var shared *PoolModelSummary
	for i := range v.Models {
		if v.Models[i].Name == "shared" {
			shared = &v.Models[i]
		}
	}
	// A key whose pool is switched off is blocked, not unverified: the card and the
	// detail modal must not disagree about the same reason.
	if shared == nil || len(shared.Sources) != 2 || shared.State != "blocked" || shared.RouteID != 0 {
		t.Fatal("existing catalog hidden or incorrectly routed", shared)
	}
	for _, src := range shared.Sources {
		// The default discovery set is the three text protocols, so an unconfigured
		// pool shows one blocked cell per protocol.
		if len(src.Protocols) != 3 {
			t.Fatal("protocol discovery set missing", src)
		}
		for _, probed := range src.Protocols {
			if probed.RouteState != "pool_disabled" {
				t.Fatal("pool not configured reason missing", probed)
			}
		}
	}
	page, err := s.ModelPoolOverview(ctx, 1, 20, "shared")
	if err != nil || page.Total != 1 || len(page.Models) != 1 || page.Models[0].Name != "shared" {
		t.Fatal(page, err)
	}
	_, err = s.ModelPoolOverview(ctx, 1, 51, "")
	require.True(t, errors.Is(err, ErrInvalidModels), "oversized page accepted", err)
}

func TestPoolStatusBlocksOnBillingAndCooldown(t *testing.T) {
	s, _, _, one, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, one, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, one), []string{"shared"}, now)
	require.NoError(t, err)
	poolPass(t, s, one, "shared", "chat", now)
	// A passed probe is not enough to be usable: the key still cannot charge or
	// is cooling down, and the status must say so instead of "ready".
	state := func() string {
		t.Helper()
		status, err := s.PoolStatus(ctx, one)
		require.NoError(t, err)
		for _, p := range status.Probes {
			if p.Model == "shared" && p.Protocol == "chat" {
				return p.RouteState
			}
		}
		t.Fatalf("probe missing from status: %+v", status.Probes)
		return ""
	}
	got := state()
	require.EqualValues(t, "billing_required", got, "unverified billing shown usable: %s", got)
	rate := 1.0
	err = s.SetTokenGatewaySettings(ctx, one, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)})
	require.NoError(t, err)
	got = state()
	require.EqualValues(t, "ready", got, "billing-ready key not ready: %s", got)
	err = s.SetCooldown(ctx, "token:"+strconv.FormatInt(one, 10), "upstream_rate_limited", now.Add(time.Minute))
	require.NoError(t, err)
	got = state()
	require.EqualValues(t, "upstream_cooldown", got, "cooling key shown usable: %s", got)
	// An expired cooldown keeps the key out of service until the paid recovery
	// probe proves it, which is a different state from an active cooldown.
	_, err = s.DB.Exec(`UPDATE gateway_cooldowns SET until_at=? WHERE scope=?`, now.Add(-time.Minute).UTC().Format(time.RFC3339Nano), "token:"+strconv.FormatInt(one, 10))
	require.NoError(t, err)
	got = state()
	require.EqualValues(t, "upstream_recovery_pending", got, "expired cooldown shown usable before re-probe: %s", got)
}

func TestModelPoolOverviewSeparatesAvailabilityFromRoutingPermissions(t *testing.T) {
	s, siteID, accountID, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, id := range []int64{one, two} {
		poolSetup(t, s, id, "chat")
		err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"shared"}, now)
		require.NoError(t, err)
		poolPass(t, s, id, "shared", "chat", now)
	}
	overview := func() PoolOverview {
		t.Helper()
		v, err := s.ModelPoolOverview(ctx, 1, 20, "")
		require.NoError(t, err)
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
		err := s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)})
		require.NoError(t, err)
	}
	v = overview()
	if v.Models[0].State != "ready" || v.Models[0].ReadySources != 2 || v.ManagedModels != 1 {
		t.Fatal(v)
	}
	route := currentRoute(t, s, v.Models[0].RouteID)
	if v.Models[0].RouteVersion != route.Version || v.Models[0].Strategy != route.Strategy {
		t.Fatal("aggregate route metadata is inconsistent", v.Models[0])
	}
	err := s.SetTokenModelsEnabled(ctx, one, []string{"shared"}, false)
	require.NoError(t, err)
	v = overview()
	if v.Models[0].ReadySources != 1 || len(v.Models[0].Sources) != 2 || v.Models[0].Sources[0].Protocols[0].RouteState != "model_disabled" {
		t.Fatal("excluded source hidden", v)
	}
	r := currentRoute(t, s, v.Models[0].RouteID)
	off := false
	err = s.ChangeRouteState(ctx, r.ID, r.Version, &off)
	require.NoError(t, err)
	v = overview()
	if v.Models[0].State != "blocked" || v.Models[0].Sources[1].Protocols[0].RouteState != "route_disabled" {
		t.Fatal("disabled route shown usable", v)
	}
}

// Protocol discovery is a one-time, permanent verdict per (key, model, protocol):
// first contact probes every candidate protocol, a pass never expires, and an
// endpoint the upstream does not serve is remembered for 30 days instead of
// entering the recovery ladder.
func TestModelProtocolDiscoveryAndPermanentSupport(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	cfg, err := s.PoolConfig(ctx, id)
	require.NoError(t, err)
	require.Equal(t, []string{"chat", "messages", "responses"}, cfg.Protocols, "new keys must discover all three text protocols")
	cfg.Enabled, cfg.AutoProbe = true, true
	require.NoError(t, s.SetPoolConfig(ctx, id, cfg))
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"m"}, now))
	var rows int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_probes WHERE token_id=? AND model='m'`, id).Scan(&rows))
	require.EqualValues(t, 3, rows, "catalog did not seed every discovery candidate")

	poolPass(t, s, id, "m", "chat", now)
	var support string
	var valid, next int64
	require.NoError(t, s.DB.QueryRow(`SELECT support_status,valid_until,next_at FROM model_pool_probes WHERE token_id=? AND model='m' AND protocol='chat'`, id).Scan(&support, &valid, &next))
	require.Equal(t, domain.SupportSupported, support)
	require.EqualValues(t, domain.SupportPermanentUntil, valid, "a pass must not expire")
	require.EqualValues(t, domain.SupportPermanentUntil, next, "a pass must not schedule a re-check")

	require.NoError(t, s.MarkProtocolUnsupported(ctx, id, "m", "messages", now))
	var status string
	var until int64
	require.NoError(t, s.DB.QueryRow(`SELECT status,support_until FROM model_pool_probes WHERE token_id=? AND model='m' AND protocol='messages'`, id).Scan(&status, &until))
	require.Equal(t, "unsupported", status)
	require.EqualValues(t, now.Add(domain.SupportRecheckDelay).Unix(), until, "unsupported must be retried only after the recheck delay")
	blocked, err := s.ProtocolUnsupported(ctx, id, "m", "messages", now)
	require.NoError(t, err)
	require.True(t, blocked, "the planner veto must see the discovery verdict")

	require.NoError(t, s.ReconcileModelPools(ctx, now))
	routes, err := s.Routes(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, len(routes))
	require.Equal(t, []string{"chat"}, routes[0].Gateway.Channels[0].Protocols, "an absent protocol must not stay a candidate")
}
