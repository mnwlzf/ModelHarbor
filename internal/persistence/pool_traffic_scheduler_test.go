package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// 真实流量是比合成探针更强的证据：最近窗口内有过成功请求的（Key × 模型 × 上游协议）
// 不需要再探，调度器只把那次探测推迟到「最后一次成功 + 窗口」，流量一停自动恢复。
// 这一组用例只覆盖调度侧（modelpool.go），判据来自 model_pool_traffic 的 rollup。

// schedulerDecision 读这个 Key 最后一条调度决策。
func schedulerDecision(t *testing.T, s *Store, token int64) (string, string) {
	t.Helper()
	var decision, reason string
	require.NoError(t, s.DB.QueryRow(`SELECT decision,reason FROM model_pool_probe_decisions WHERE token_id=? ORDER BY at DESC,id DESC LIMIT 1`, token).Scan(&decision, &reason))
	return decision, reason
}

// schedulerSetPoolRow 重写一条池行的调度列。流量闸只在「证据仍然有效」时生效
// （valid_until > now，park 不会让路由候选被摘掉），所以需要闸门生效的用例必须让
// validUntil 落在 future。credential 也一起写成当前凭证：凭证不匹配的池行属于
// 「这不是本凭证的证据」，stale 档会照常挑中它，与流量无关。
func schedulerSetPoolRow(t *testing.T, s *Store, token int64, model, status string, testedAt, validUntil, nextAt time.Time) {
	t.Helper()
	_, err := s.DB.Exec(`UPDATE model_pool_probes SET status=?,tested_at=?,valid_until=?,next_at=?,due_at=?,credential=(SELECT credential FROM account_tokens WHERE id=?) WHERE token_id=? AND model=? AND protocol='chat'`, status, testedAt.Unix(), validUntil.Unix(), nextAt.Unix(), nextAt.Unix(), token, token, model)
	require.NoError(t, err)
}

// schedulerNextAt 读一条池行计划的下一次探测时间。
func schedulerNextAt(t *testing.T, s *Store, token int64, model string) int64 {
	t.Helper()
	var next int64
	require.NoError(t, s.DB.QueryRow(`SELECT next_at FROM model_pool_probes WHERE token_id=? AND model=? AND protocol='chat'`, token, model).Scan(&next))
	return next
}

func schedulerPoolRow(t *testing.T, s *Store, token int64, model string) (status string, tested, valid, next int64) {
	t.Helper()
	require.NoError(t, s.DB.QueryRow(`SELECT status,tested_at,valid_until,next_at FROM model_pool_probes WHERE token_id=? AND model=? AND protocol='chat'`, token, model).Scan(&status, &tested, &valid, &next))
	return
}

// 冷启动档：证据过了 cold-warm 年龄、仍然有效、且刚被真实流量证明的通道不探测；
// 决策原因必须写明是流量（traffic_fresh），并且推迟真的落库（next_at 被推到
// 最后一次成功 + 窗口）。推进一个窗口 + 1 分钟后流量不再证明任何事，探测自动恢复。
func TestTrafficFreshParksColdWarmProbeUntilTrafficStops(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"busy"}, now))
	poolPass(t, s, token, "busy", "chat", now)
	// 证据超过 cold-warm 年龄（到点该重探），但仍在自己的有效期内：park 它不会
	// 让路由候选被摘掉，所以流量闸才可以生效。
	schedulerSetPoolRow(t, s, token, "busy", "passed", now.Add(-coldWarmAge-time.Hour), now.Add(time.Hour), now.Add(-time.Minute))
	// 一分钟前这条链路刚被一次真实请求成功使用过。
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "busy", Protocol: "chat", At: now.Add(-time.Minute), Succeeded: true, HTTPStatus: 200}))

	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now)
	require.False(t, ok, "a channel real traffic just proved was probed anyway: %+v", job)
	decision, reason := schedulerDecision(t, s, token)
	require.Equal(t, "skipped", decision)
	require.Equal(t, "traffic_fresh", reason, "the skip was not attributed to live traffic")

	// 推迟必须落库：行被停在最后一次成功 + 窗口，闸门才能自愈，而不是每个 tick
	// 都重新算出同一批候选。
	require.EqualValues(t, now.Add(-time.Minute).Add(10*time.Minute).Unix(), schedulerNextAt(t, s, token, "busy"), "the parked row was not moved to last_success + window")

	// 一个窗口之后那次成功不再证明任何事，被推迟的探测在下一个 tick 就跑。
	resumed := now.Add(10*time.Minute + time.Second)
	job, ok = reserveProbeOnce(t, s, token, poolTestOrigin, resumed)
	require.True(t, ok, "the deferred probe never ran after traffic stopped: %+v", job)
	require.Equal(t, "busy", job.Model)
	require.Equal(t, TierRevalidation, job.Tier, "the deferred probe must run in the scheduled band")
}

// 真实流量刚失败（失败晚于最后成功、且还没被任何探测确认过）值得一次确认探测，而且
// 它排在 cold-warm 档之前：真实失败比「证据快过期」更值得检查。
func TestTrafficRegressionOutranksColdWarmBand(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"regressed", "idle"}, now))
	poolPass(t, s, token, "regressed", "chat", now)
	poolPass(t, s, token, "idle", "chat", now)
	at := now.Add(10 * time.Minute)
	// 两条通道都到了 cold-warm 档……
	for _, model := range []string{"regressed", "idle"} {
		schedulerSetPoolRow(t, s, token, model, "passed", now.Add(-coldWarmAge-time.Hour), at.Add(time.Hour), at.Add(-time.Minute))
	}
	// ……但只有 regressed 还多了一条「最近的尝试是失败」的真实流量，而它最后一次
	// 成功就在四分钟前（窗口内），cold-warm 档本来也会把它当成忙碌通道跳过。
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "regressed", Protocol: "chat", At: at.Add(-4 * time.Minute), Succeeded: true, HTTPStatus: 200}))
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "regressed", Protocol: "chat", At: at.Add(-2 * time.Minute), Succeeded: false, HTTPStatus: 503, ErrorCode: "upstream_http_error"}))

	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, at)
	require.True(t, ok, "the real-traffic regression was not confirmed by a probe: %+v", job)
	require.Equal(t, "regressed", job.Model, "the cold-warm candidate outran the real-traffic regression")
	require.Equal(t, TierRevalidation, job.Tier, "a confirmation probe must run in the scheduled band")
}

// 从未探测但刚有成功流量的模型不触发 discovery。真实守卫是 L1（一次成功真实流量把
// 池行续成 passed 并把 valid_until 抬到 now+validity），这里直接构造那个状态，测试
// 不依赖 L1 的并行改动。额外再加一层纵深防御：即使某行仍然带着 tested_at=0，只要
// 真实流量正在服务它，也不该花一次发现探测。
func TestTrafficFreshNeverTriggersDiscoveryProbe(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"renewed"}, now))
	// 已经被真实流量续期：这是一次真实的通过，不是待发现的新模型。
	schedulerSetPoolRow(t, s, token, "renewed", "passed", now.Add(-time.Minute), now.Add(24*time.Hour), now.Add(16*time.Hour))
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "renewed", Protocol: "chat", At: now.Add(-time.Minute), Succeeded: true, HTTPStatus: 200}))

	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now)
	require.False(t, ok, "a model real traffic just proved was probed: %+v", job)
	decision, reason := schedulerDecision(t, s, token)
	require.Equal(t, "skipped", decision)
	// 队列本来就是空的（这行还没到点）：原因必须还是 queue_empty，不能把语义混成
	// 「因为流量而跳过」。
	require.Equal(t, "queue_empty", reason, "an empty queue must stay queue_empty")
	var visits int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_visits WHERE token_id=? AND kind IN ('probe','revalidation','recovery','manual')`, token).Scan(&visits))
	require.Zero(t, visits, "discovery ran on a traffic-proven model")

	// 纵深防御：行还带着 tested_at=0（还没被探过、也没被续期），但流量正在服务它，
	// 而且它确实到点了——仍然不该花一次发现探测。
	_, err := s.DB.Exec(`UPDATE model_pool_probes SET status='pending',tested_at=0,valid_until=?,next_at=0,due_at=0 WHERE token_id=? AND model='renewed' AND protocol='chat'`, now.Add(time.Hour).Unix(), token)
	require.NoError(t, err)
	job, ok = reserveProbeOnce(t, s, token, poolTestOrigin, now)
	require.False(t, ok, "a pending row served by live traffic still earned a discovery visit: %+v", job)
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_visits WHERE token_id=? AND kind IN ('probe','revalidation','recovery','manual')`, token).Scan(&visits))
	require.Zero(t, visits, "discovery ran on a traffic-proven model")
}

// 手动探测（操作员优先级窗口）绕过一切闸，包括流量闸：它不被流量挡，也不因为
// 「最近有成功流量」被换到别处。
func TestManualProbeBypassesTrafficGate(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)
	schedulerSetPoolRow(t, s, token, "m", "passed", now.Add(-coldWarmAge-time.Hour), now.Add(time.Hour), now.Add(-time.Minute))
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(-time.Minute), Succeeded: true, HTTPStatus: 200}))
	// 操作员刚点了「现在探测」：打开优先级窗口（ResetTokenProbes 打开的是同一个）。
	_, err := s.DB.Exec(`UPDATE model_pool_config SET manual_until=? WHERE token_id=?`, now.Add(manualProbeWindow).Unix(), token)
	require.NoError(t, err)

	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now)
	require.True(t, ok, "the manual trigger was parked by live traffic: %+v", job)
	require.Equal(t, "m", job.Model)
	require.Equal(t, TierManual, job.Tier, "a manual trigger must stay in the manual tier")
}

// TrafficFreshMinutes = -1 是文档化的关闭开关：回到旧的调度行为，同一份「刚有
// 成功流量」的证据不再挡任何探测。
func TestTrafficGateOffRestoresProbeScheduling(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	cfg.TrafficFreshMinutes = -1
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)
	schedulerSetPoolRow(t, s, token, "m", "passed", now.Add(-coldWarmAge-time.Hour), now.Add(time.Hour), now.Add(-time.Minute))
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(-time.Minute), Succeeded: true, HTTPStatus: 200}))

	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now)
	require.True(t, ok, "the gate switch-off did not restore the old schedule: %+v", job)
	require.Equal(t, "m", job.Model)
	require.Equal(t, TierRevalidation, job.Tier)
	// 关闭的闸不做任何推迟：计划时间没有被流量改写。
	require.EqualValues(t, now.Add(-time.Minute).Unix(), schedulerNextAt(t, s, token, "m"), "a switched-off gate still parked the row")
}

// 能力维度的流量闸按 feature 判：(client, upstream, feature) 各自独立，chat 维度的
// 真实流量不能替 tools 的证据说话。这里 tools 被真实流量证明过，streaming 只有合成
// 探针证据，两者都过了半衰期；复检必须落到 streaming。
func TestTrafficFreshCapabilityIsPerFeature(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	// 窗口放宽到 120 分钟：让下面那条 100 分钟前的业务证据仍在窗口内，同时它的
	// 半衰期复检确实到点。
	cfg.TrafficFreshMinutes = 120
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	// SetPoolConfig 会重新排一次目录读取（next_refresh=0）；这个用例只关心能力
	// 维度，先把目录重新落地，免得预约变成一次目录访问。
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))

	validity := 3 * time.Hour
	// tools：100 分钟前被一次真实请求成功证明（半衰期已过，本来是「最久未测」）。
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "passed", "", "business_request", snapshot, now.Add(-100*time.Minute), validity))
	// streaming：只有 95 分钟前的合成探针证据，没有任何真实流量。
	savePassedCapability(t, s, token, snapshot, "streaming", now.Add(-95*time.Minute), validity)
	// 这两个还没到半衰期，必须留在轮次二之外。
	savePassedCapability(t, s, token, snapshot, "tool_roundtrip", now.Add(-10*time.Minute), validity)
	savePassedCapability(t, s, token, snapshot, "streaming_tools", now.Add(-10*time.Minute), validity)

	job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, now)
	require.NoError(t, err)
	require.True(t, ok, "the half-life re-check of another feature was starved: %+v", job)
	require.Equal(t, "m", job.Model)
	require.Equal(t, "streaming", job.Feature, "chat traffic suppressed the wrong capability dimension")
}

// 手动探测同样不被能力维度的流量闸挡住：窗口内刚有 tools 的真实证据，操作员点了
// 「现在探测」之后仍然要复检 tools（同时也证明手动窗口不会把能力档变成空队列）。
func TestManualProbeBypassesCapabilityTrafficGate(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.TrafficFreshMinutes = 120
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))

	validity := 3 * time.Hour
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "passed", "", "business_request", snapshot, now.Add(-100*time.Minute), validity))
	savePassedCapability(t, s, token, snapshot, "streaming", now.Add(-95*time.Minute), validity)
	savePassedCapability(t, s, token, snapshot, "tool_roundtrip", now.Add(-10*time.Minute), validity)
	savePassedCapability(t, s, token, snapshot, "streaming_tools", now.Add(-10*time.Minute), validity)
	// 操作员打开 10 分钟优先窗口（和 ResetTokenProbes 打开的是同一个）。
	_, err = s.DB.Exec(`UPDATE model_pool_config SET manual_until=? WHERE token_id=?`, now.Add(manualProbeWindow).Unix(), token)
	require.NoError(t, err)

	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now)
	require.True(t, ok, "the manual trigger found nothing because traffic parked the capability: %+v", job)
	require.Equal(t, "m", job.Model)
	require.Equal(t, "tools", job.Feature, "a manual run must re-check the traffic-proven capability too")
	require.Equal(t, TierManual, job.Tier)
}

// 接线：探针把这次访问判成失败，但同一链路在探针运行期间仍被真实请求成功使用过
// （失败码是传输/瞬时类，不是鉴权或模型级拒绝）时，落库的状态要降级为 retry，
// 通道不能被一条合成探针的失败摘出路由。
func TestProbeFailureIsDowngradedWhenTrafficProvesTheChannel(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)

	// 探针在 now 开始；真实成功落在它运行期间。
	w := poolJob(t, s, token)
	w.Model, w.Protocol = "m", "chat"
	w.StartedAt = now.Unix()
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(time.Second), Succeeded: true, HTTPStatus: 200}))
	require.NoError(t, s.CommitPoolProbe(ctx, w, "failed", "upstream_http_error", domain.Usage{}, now.Add(2*time.Second)))

	status, _, valid, _ := schedulerPoolRow(t, s, token, "m")
	require.Equal(t, "retry", status, "a probe failure contradicted by live traffic still retired the channel")
	var code string
	require.NoError(t, s.DB.QueryRow(`SELECT error_code FROM model_pool_probes WHERE token_id=? AND model='m' AND protocol='chat'`, token).Scan(&code))
	require.Empty(t, code, "the downgraded verdict kept the synthetic failure code")
	require.Greater(t, valid, now.Add(2*time.Second).Unix(), "the downgrade dropped the still-valid proof")
}
