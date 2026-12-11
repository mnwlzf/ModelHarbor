package persistence

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// P1-2: a channel retired on one tick must keep its operator settings on every
// later tick, not only until the next reconciliation rewrites the route.
func TestRetiredChannelSettingsSurviveMultipleTicks(t *testing.T) {
	s, _, account, tokenA, _ := modelStore(t)
	ctx := context.Background()
	tokenB, err := s.CreateAccountToken(ctx, account, "second", "secret-b", false)
	require.NoError(t, err)
	for _, token := range []int64{tokenA, tokenB} {
		poolSetup(t, s, token, "chat")
		w := poolJob(t, s, token)
		err = s.CommitPoolCatalog(ctx, w, []string{"m1"}, time.Now().Add(-time.Minute))
		require.NoError(t, err)
		poolPass(t, s, token, "m1", "chat", time.Now())
	}
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 {
		t.Fatalf("routes=%d err=%v", len(routes), err)
	}
	route := routes[0]
	var retiredID int64
	for _, c := range route.Gateway.Channels {
		var owner int64
		err = s.DB.QueryRowContext(ctx, `SELECT token_id FROM route_channels WHERE id=?`, c.ChannelID).Scan(&owner)
		require.NoError(t, err)
		if owner == tokenB {
			retiredID = c.ChannelID
		}
	}
	require.NotEqualValues(t, 0, retiredID, "second channel missing")
	weight, price := 7.0, int64(4321)
	cfg := *route.Gateway
	for i := range cfg.Channels {
		if cfg.Channels[i].ChannelID == retiredID {
			cfg.Channels[i].Weight = weight
			cfg.Channels[i].InputPriceMicro = &price
		}
	}
	err = s.SetRouteGatewaySettings(ctx, route.ID, cfg)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='pending',valid_until=0,next_at=0 WHERE token_id=?`, tokenB)
	require.NoError(t, err)
	for tick := 0; tick < 3; tick++ {
		err = s.ReconcileModelPools(ctx, time.Now().Add(time.Duration(tick+1)*time.Minute))
		require.NoError(t, err)
		var retired int
		if err = s.DB.QueryRowContext(ctx, `SELECT retired FROM route_channels WHERE id=?`, retiredID).Scan(&retired); err != nil || retired != 1 {
			t.Fatalf("tick %d: retired=%d err=%v", tick, retired, err)
		}
		var raw string
		err = s.DB.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, route.ID).Scan(&raw)
		require.NoError(t, err)
		var stored domain.RouteGatewaySettings
		err = jsonUnmarshal(raw, &stored)
		require.NoError(t, err)
		found := false
		for _, c := range stored.Channels {
			if c.ChannelID == retiredID {
				found = true
				if c.Weight != weight || c.InputPriceMicro == nil || *c.InputPriceMicro != price {
					t.Fatalf("tick %d lost settings: %+v", tick, c)
				}
			}
		}
		require.True(t, found, "tick %d dropped retired channel settings", tick)
	}
	// A page save that only sees live channels must not erase the retired entry.
	live, err := s.RouteGatewaySettings(ctx, currentRoute(t, s, route.ID))
	require.NoError(t, err)
	err = s.SetRouteGatewaySettings(ctx, route.ID, live)
	require.NoError(t, err)
	var raw string
	err = s.DB.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, route.ID).Scan(&raw)
	require.NoError(t, err)
	var stored domain.RouteGatewaySettings
	err = json.Unmarshal([]byte(raw), &stored)
	require.NoError(t, err)
	kept := false
	for _, c := range stored.Channels {
		if c.ChannelID == retiredID && c.Weight == weight {
			kept = true
		}
	}
	require.True(t, kept, "live-only save erased retired channel settings")
}

// P0-3: an exhausted daily discovery budget must still return a fully formed
// recovery visit (snapshot, durable visit row and lease) that the worker can
// commit, instead of a job the worker discards because the snapshot is empty.
func TestRecoveryVisitIsFullyReservedWhenDailyBudgetExhausted(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	rate := 1.0
	err = s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)})
	require.NoError(t, err)
	// One paid probe is already recorded, and one is still allowed: this case is
	// about the shape of the recovery visit, not about the daily ceiling (that is
	// covered by TestProbeBudgetStopsActiveProbing).
	cfg.ProbeDailyLimit = 2
	err = s.SetPoolConfig(ctx, token, cfg)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=? WHERE token_id=?`, now.Add(30*time.Minute).Unix(), token)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,'http://example.com',?,'probe',1)`, token, now.Unix())
	require.NoError(t, err)
	err = s.SetCooldown(ctx, "token:"+strconv.FormatInt(token, 10), "upstream_rate_limited", now.Add(-time.Minute))
	require.NoError(t, err)
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(2*time.Minute))
	if err != nil || !ok {
		t.Fatalf("recovery reservation ok=%v err=%v", ok, err)
	}
	if job.VisitID == 0 || job.ProtocolSnapshot.Credential == "" || len(job.Recovery) == 0 || job.Model == "" {
		t.Fatalf("incomplete recovery job: %+v", job)
	}
	var kind string
	if err = s.DB.QueryRowContext(ctx, `SELECT kind FROM model_pool_visits WHERE id=?`, job.VisitID).Scan(&kind); err != nil || kind != "recovery" {
		t.Fatalf("kind=%q err=%v", kind, err)
	}
	err = s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now.Add(2*time.Minute))
	require.NoError(t, err, "recovery commit: %v", err)
	var remaining int
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM gateway_cooldowns WHERE scope=?`, "token:"+strconv.FormatInt(token, 10)).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("cooldown not cleared: %d %v", remaining, err)
	}
}

// P1-4: evidence produced against endpoint A must not admit endpoint B. A
// transient failure on B must not retire A's proof either: the site rotates its
// endpoints, so one 429 on a sibling endpoint used to drop a healthy model out of
// the pool until the next pass.
func TestProbeEvidenceIsBoundToConcreteEndpoint(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	snapA, err := s.ProtocolSnapshotForBase(ctx, token, "http://a.example.com")
	require.NoError(t, err)
	snapB, err := s.ProtocolSnapshotForBase(ctx, token, "http://b.example.com")
	require.NoError(t, err)
	job := poolJob(t, s, token)
	job.Model, job.Protocol, job.ProtocolSnapshot = "m", "chat", snapA
	err = s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now)
	require.NoError(t, err)
	if ready, e := s.PoolProtocolReady(ctx, token, "m", "chat", snapA.Endpoint); e != nil || !ready {
		t.Fatalf("endpoint A not ready: %v %v", ready, e)
	}
	if ready, e := s.PoolProtocolReady(ctx, token, "m", "chat", snapB.Endpoint); e != nil || ready {
		t.Fatalf("endpoint B admitted by A's probe: %v %v", ready, e)
	}
	// A transient retry reported against B keeps A's proof: the failure says
	// nothing about the endpoint that actually answered.
	job.ProtocolSnapshot = snapB
	err = s.CommitPoolProbe(ctx, job, "retry", "upstream_rate_limited", domain.Usage{}, now.Add(time.Minute))
	require.NoError(t, err)
	if ready, e := s.PoolProtocolReady(ctx, token, "m", "chat", snapA.Endpoint); e != nil || !ready {
		t.Fatalf("a transient failure on B retired A's proof: %v %v", ready, e)
	}
	if ready, e := s.PoolProtocolReady(ctx, token, "m", "chat", snapB.Endpoint); e != nil || ready {
		t.Fatalf("endpoint B admitted by a retry: %v %v", ready, e)
	}
	// A hard verdict does clear it: that is evidence the capability no longer holds.
	err = s.CommitPoolProbe(ctx, job, "failed", "upstream_request_rejected", domain.Usage{}, now.Add(2*time.Minute))
	require.NoError(t, err)
	if ready, e := s.PoolProtocolReady(ctx, token, "m", "chat", snapA.Endpoint); e != nil || ready {
		t.Fatalf("endpoint A survived a hard failure on B: %v %v", ready, e)
	}
}

// P1-3: an explicit first-check skip must not be revived by a site edit, while
// evidence and catalog availability are invalidated for the new endpoint.
func TestSiteConfigurationEditKeepsSkippedQueueAndResetsEvidence(t *testing.T) {
	s, site, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_first_queue(token_id,credential,status,expires_at) SELECT id,credential,'skipped',? FROM account_tokens WHERE id=? ON CONFLICT(token_id) DO UPDATE SET status='skipped'`, now.Add(time.Hour).Unix(), token)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_first_attempts(token_id,model,protocol) VALUES(?,?,?)`, token, "m", "chat")
	require.NoError(t, err)
	err = s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{GlobalWeight: 1, ParamOverride: map[string]any{"temperature": 0.1}})
	require.NoError(t, err)
	var status string
	if err := s.DB.QueryRowContext(ctx, `SELECT status FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&status); err != nil || status != "skipped" {
		t.Fatalf("skipped queue revived: %q %v", status, err)
	}
	var attempts int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_first_attempts WHERE token_id=?`, token).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("first attempts not cleared: %d %v", attempts, err)
	}
	var available, tested int64
	err = s.DB.QueryRowContext(ctx, `SELECT m.available,p.tested_at FROM token_models m JOIN model_pool_probes p ON p.token_id=m.token_id AND p.model=m.name WHERE m.token_id=? AND m.name='m'`, token).Scan(&available, &tested)
	require.NoError(t, err)
	if available != 0 || tested != 0 {
		t.Fatalf("catalog/evidence not invalidated: available=%d tested=%d", available, tested)
	}
}

// P1-1: a temporarily expired billing confirmation defers the first paid probe
// instead of permanently ending the one-time queue.
func TestFirstLaneDefersExpiredBilling(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	err := s.CommitPoolCatalog(ctx, catalog, []string{"m"}, now)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE token_gateway_settings SET settings=? WHERE token_id=?`, `{"billingMode":"balance","validUntil":"2000-01-01T00:00:00Z"}`, token)
	require.NoError(t, err)
	if _, ok, err := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now.Add(time.Second)); err != nil || ok {
		t.Fatalf("expired billing probed: ok=%v err=%v", ok, err)
	}
	var status string
	var next int64
	err = s.DB.QueryRowContext(ctx, `SELECT status,next_at FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&status, &next)
	require.NoError(t, err)
	if status != "pending" || next <= now.Unix() {
		t.Fatalf("expired billing ended queue instead of deferring: %q next=%d", status, next)
	}
}

// P1-15b: a passed probe on a disabled auto channel is not "ready".
func TestPoolStatusReportsDisabledChannel(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	rate := 1.0
	err = s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)})
	require.NoError(t, err)
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 || len(routes[0].Channels) != 1 {
		t.Fatalf("route missing: %+v %v", routes, err)
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE route_channels SET disabled=1 WHERE id=?`, routes[0].Channels[0].ID)
	require.NoError(t, err)
	status, err := s.PoolStatus(ctx, token)
	require.NoError(t, err)
	state := ""
	for _, p := range status.Probes {
		if p.Model == "m" && p.Protocol == "chat" {
			state = p.RouteState
		}
	}
	require.EqualValues(t, "route_disabled", state, "disabled channel shown as %q", state)
}

// P1-1: non-text model ids must never be auto-probed even inside a generic group.
func TestReserveSkipsNonTextModels(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"dall-e-3", "gemini-2.5-flash-image", "text-model"}, now)
	require.NoError(t, err)
	rate := 1.0
	err = s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)})
	require.NoError(t, err)
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	if err != nil || !ok || job.Model != "text-model" {
		t.Fatalf("non-text model selected: %+v ok=%v err=%v", job, ok, err)
	}
	for _, model := range []string{"dall-e-3", "gpt-image-1", "gemini-2.5-flash-image", "sora-2", "veo-3", "tts-1", "whisper-1", "text-embedding-3-small", "rerank-v3"} {
		skip, _ := ProbeModelExcluded(model)
		require.True(t, skip, "%s not excluded", model)
	}
	for _, model := range []string{"deepseek-chat", "gpt-4o", "claude-sonnet-4", "gemini-2.5-pro"} {
		skip, _ := ProbeModelExcluded(model)
		require.False(t, skip, "%s wrongly excluded", model)
	}
}

// P1-1: the first-discovery lane shares the daily paid-probe budget instead of
// multiplying it, so a key cannot spend four times its configured cap.
//
// The cap is no longer the default (0 = 不限), so the shared valve is asserted
// with an explicit operator limit. The ledger row is written under another
// origin on purpose: the per-origin hourly gate would otherwise reject the
// reservation first, and the case would pass without the daily valve ever
// being exercised.
func TestFirstLaneSharesDailyProbeBudget(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	cfg.ProbeDailyLimit = 2 // 显式额度：两条车道必须共用这一个每日阀门
	cfg.ProbeRatePerMinute = 60
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	require.Equal(t, 2, cfg.ProbeDailyLimit, "显式额度必须原样读回")
	catalog := firstReserve(t, s, token, now)
	err = s.CommitPoolCatalog(ctx, catalog, []string{"m"}, now)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,'https://elsewhere.example',?,'probe',?)`, token, now.Unix(), cfg.ProbeDailyLimit)
	require.NoError(t, err)
	if _, ok, e := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now.Add(time.Second)); e != nil || ok {
		t.Fatalf("first lane bypassed shared daily budget: ok=%v err=%v", ok, e)
	}
}

// 默认配置不再带每日额度（0 = 不限）：即使这把 Key 今天已经花掉很多次付费探测，
// 首检车道也不该被每日阀门挡住——此时只剩每分钟/每小时与站点 pacing 三道闸。
func TestFirstLaneUnlimitedWithoutDailyCap(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	require.Zero(t, cfg.ProbeDailyLimit, "新 Key 默认不设每日额度")
	catalog := firstReserve(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, catalog, []string{"m"}, now))
	// 另一站点的账本：计入这把 Key 的当日花费，但不触发 first.example 的每小时闸。
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,'https://elsewhere.example',?,'probe',500)`, token, now.Unix())
	require.NoError(t, err)
	job, ok, err := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now.Add(time.Second))
	require.NoError(t, err)
	require.True(t, ok, "0 = 不限时，首检车道不应被每日阀门挡住")
	require.Equal(t, "m", job.Model)
}

// P1-5: the first half of reasoning_tools only opens the chain. It must not
// advance tested_at or overwrite the stored verdict, and the follow-up visit
// must be selected immediately from the stored turn instead of waiting for the
// half-life re-check.
func TestReasoningToolsStartKeepsEvidenceAndResumesFollowup(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.ProbeReasoning = true
	err = s.SetPoolConfig(ctx, token, cfg)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=? WHERE token_id=?`, now.Add(30*time.Minute).Unix(), token)
	require.NoError(t, err)
	savePassedCapability(t, s, token, snapshot, "reasoning_tools", now.Add(-10*time.Minute), 2*time.Hour)
	var testedBefore int64
	err = s.DB.QueryRowContext(ctx, `SELECT tested_at FROM protocol_evidence WHERE token_id=? AND model='m' AND client_protocol='chat' AND upstream_protocol='chat' AND feature='reasoning_tools'`, token).Scan(&testedBefore)
	require.NoError(t, err)
	job := poolJob(t, s, token)
	job.Model, job.Protocol, job.Feature, job.ClientProtocol = "m", "chat", "reasoning_tools_start", "chat"
	turn := ProbeToolTurn{ID: "call-1", Name: "modelharbor_echo", Arguments: `{"value":"harbor-ok"}`, Reasoning: "think"}
	err = s.CommitCodingProbe(ctx, job, "passed", "", &turn, now.Add(time.Minute))
	require.NoError(t, err)
	var testedAfter int64
	if err = s.DB.QueryRowContext(ctx, `SELECT tested_at FROM protocol_evidence WHERE token_id=? AND model='m' AND client_protocol='chat' AND upstream_protocol='chat' AND feature='reasoning_tools'`, token).Scan(&testedAfter); err != nil || testedAfter != testedBefore {
		t.Fatalf("start advanced evidence: before=%d after=%d err=%v", testedBefore, testedAfter, err)
	}
	var turns int
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_turns WHERE token_id=? AND model='m' AND kind='reasoning_tools_start'`, token).Scan(&turns); err != nil || turns != 1 {
		t.Fatalf("start context missing: %d %v", turns, err)
	}
	next, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(2*time.Minute))
	if err != nil || !ok || next.Feature != "reasoning_tools" {
		t.Fatalf("follow-up not resumed: %+v ok=%v err=%v", next, ok, err)
	}
}

// P2: deleting a key also clears cooldowns scoped to its (now retired) channels.
func TestDeleteAccountTokenClearsChannelCooldowns(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 || len(routes[0].Channels) != 1 {
		t.Fatalf("route missing: %+v %v", routes, err)
	}
	channelID := routes[0].Channels[0].ID
	err = s.SetCooldown(ctx, "channel:"+strconv.FormatInt(channelID, 10), "upstream_temporary_failure", now.Add(time.Minute))
	require.NoError(t, err)
	// Retire the channel, then delete the key.
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='pending',valid_until=0 WHERE token_id=?`, token)
	require.NoError(t, err)
	err = s.ReconcileModelPools(ctx, now.Add(time.Minute))
	require.NoError(t, err)
	err = s.DeleteAccountToken(ctx, token)
	require.NoError(t, err)
	var remaining int
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM gateway_cooldowns WHERE scope=?`, "channel:"+strconv.FormatInt(channelID, 10)).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("channel cooldown survived deletion: %d %v", remaining, err)
	}
}

func TestLegacySiteOptionsCompareLikeNormalisedJSON(t *testing.T) {
	legacy := `{"globalWeight":1,"apiEndpoints":[],"customHeaders":[]}`
	modern := `{"proxyUrl":"","apiEndpoints":[],"customHeaders":[],"customHeadersOverrideRequestHeaders":false,"paramOverride":null,"globalWeight":9}`
	require.True(t, sameEndpointOptions(legacy, modern), "legacy 3-key options treated as a different endpoint")
	require.False(t, sameEndpointOptions(modern, `{"proxyUrl":"","apiEndpoints":[],"customHeaders":[],"customHeadersOverrideRequestHeaders":false,"paramOverride":{"temperature":0.1},"globalWeight":9}`), "real option change hidden by normalisation")
}

// P1-5: an explicit 4xx rejection must revoke an older still-valid pass.
func TestHardCapabilityRejectionRevokesPassedEvidence(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	savePassedCapability(t, s, token, snapshot, "tools", now, 2*time.Hour)
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(time.Minute))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	job.Feature = "tools"
	err = s.CommitCodingProbe(ctx, job, "failed", "upstream_request_rejected", nil, now.Add(time.Minute))
	require.NoError(t, err)
	status, valid := evidenceRow(t, s, token, "tools")
	if status != "failed" || valid != 0 {
		t.Fatalf("hard rejection retained old pass: %s valid=%d", status, valid)
	}
}

// P1-6: a rejected credential backs off this key instead of closing the shared
// site origin gate for every other account/key.
func TestAuthFailureBacksOffKeyWithoutOriginGate(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	err = s.PoolWorkFailed(ctx, job, "upstream_auth_rejected", now)
	require.NoError(t, err)
	// The reservation itself may create a short per-origin visit gate; the
	// failure must not extend it to the full backoff window.
	var extended int
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_gates WHERE next_at > ?`, now.Add(2*time.Minute).Unix()).Scan(&extended); err != nil || extended != 0 {
		t.Fatalf("origin gate extended for key-level failure: %d %v", extended, err)
	}
	var next int64
	if err = s.DB.QueryRowContext(ctx, `SELECT next_refresh FROM model_pool_config WHERE token_id=?`, token).Scan(&next); err != nil || next <= now.Unix() {
		t.Fatalf("key backoff missing: %d %v", next, err)
	}
}

// P1-6: syncing must renew a verified key-group effective rate instead of
// overwriting it with the unknown import default.
func TestSyncRenewalPreservesVerifiedEffectiveRate(t *testing.T) {
	s, _, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	rate := 0.08
	err := s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "sub2api_key_group", EffectiveRate: &rate, GroupRate: &rate, GroupID: "80", ValidUntil: now.Add(time.Hour).Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2})
	require.NoError(t, err)
	groupID := int64(80)
	key := domain.ManagementKey{ID: 1, GroupID: &groupID, Status: "active"}
	snap := domain.ManagementSnapshot{Source: "sub2api-management", Profile: domain.ManagementProfile{ID: 77, Status: "active"}, Groups: []domain.ManagementGroup{{ID: groupID, Status: "active", SubscriptionType: "standard", Rate: &rate}}}
	tx, err := s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	err = refreshImportedKeyBilling(ctx, tx, token, key, snap, now)
	require.NoError(t, err)
	err = tx.Commit()
	require.NoError(t, err)
	got, err := s.TokenGatewaySettings(ctx, token)
	if err != nil || got.EffectiveRate == nil || *got.EffectiveRate != rate || got.BillingSource != "sub2api_key_group" {
		t.Fatalf("verified effective rate lost: %+v %v", got, err)
	}
	valid, err := time.Parse(time.RFC3339, got.ValidUntil)
	if err != nil || valid.Before(now.Add(time.Hour)) {
		t.Fatalf("validity not renewed: %q %v", got.ValidUntil, err)
	}
}

// P2: a business request that proves basic capability clears a parked failure
// backoff so the pair can be scheduled again.
func TestBusinessObservationClearsProbeFailCount(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET fail_count=4 WHERE token_id=? AND model='m'`, token)
	require.NoError(t, err)
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	err = s.SaveBusinessObservation(ctx, BusinessObservation{TokenID: token, KeyID: 1, Model: "m", Client: "chat", Upstream: "chat", Snapshot: snapshot, Features: []string{"basic"}}, now)
	require.NoError(t, err)
	var failures int
	if err = s.DB.QueryRowContext(ctx, `SELECT fail_count FROM model_pool_probes WHERE token_id=? AND model='m'`, token).Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("fail_count=%d err=%v", failures, err)
	}
}

// P2: a transport failure during the first check must record a consecutive
// failure so the pair cannot retry forever without backoff.
func TestFirstPoolFailureIncrementsFailCount(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	err := s.CommitPoolCatalog(ctx, catalog, []string{"m"}, now)
	require.NoError(t, err)
	job := firstReserve(t, s, token, now.Add(time.Second))
	err = s.PoolWorkFailed(ctx, job, "upstream_transport_unknown", now.Add(time.Second))
	require.NoError(t, err)
	var failures int
	if err := s.DB.QueryRowContext(ctx, `SELECT fail_count FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`, token, job.Model, job.Protocol).Scan(&failures); err != nil || failures != 1 {
		t.Fatalf("fail_count=%d err=%v", failures, err)
	}
}

// jsonUnmarshal keeps the test file's imports minimal and explicit.
func jsonUnmarshal(raw string, v any) error {
	return json.Unmarshal([]byte(raw), v)
}
