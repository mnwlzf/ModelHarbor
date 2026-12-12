package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// 流量 rollup 每次尝试只写一行：最新的成功与最新的失败各自保留，乱序完成（慢请求
// 晚到）不能把时间戳往回拨。
func TestRecordPoolTrafficKeepsLatestOutcomes(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)

	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(-5 * time.Minute), Succeeded: true, HTTPStatus: 200}))
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(-2 * time.Minute), Succeeded: false, HTTPStatus: 503, ErrorCode: "upstream_http_error"}))
	// A late report of an older success must not move the success backwards.
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(-9 * time.Minute), Succeeded: true, HTTPStatus: 200}))

	got, err := s.PoolTraffic(ctx, token, "m", "chat")
	require.NoError(t, err)
	require.EqualValues(t, now.Add(-5*time.Minute).Unix(), got.LastSuccessAt, "the newer success was overwritten by an older report")
	require.EqualValues(t, 200, got.LastSuccessHTTP)
	require.EqualValues(t, now.Add(-2*time.Minute).Unix(), got.LastFailureAt)
	require.EqualValues(t, 503, got.LastFailureHTTP)
	require.Equal(t, "upstream_http_error", got.LastErrorCode)

	// A newer success replaces the success timestamp but keeps the failure fact.
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(-time.Minute), Succeeded: true, HTTPStatus: 200}))
	got, err = s.PoolTraffic(ctx, token, "m", "chat")
	require.NoError(t, err)
	require.EqualValues(t, now.Add(-time.Minute).Unix(), got.LastSuccessAt)
	require.EqualValues(t, now.Add(-2*time.Minute).Unix(), got.LastFailureAt, "a success erased the failure fact")

	// Channels are independent: another protocol keeps its own row.
	other, err := s.PoolTraffic(ctx, token, "m", "responses")
	require.NoError(t, err)
	require.Zero(t, other.LastSuccessAt, "an untouched channel gained traffic")
}

// 窗口只接受 0（默认）、-1（关闭）与正数；上限被有效期的三分之一压住，避免把通道
// park 到证据过期、路由候选被摘掉之后。
func TestTrafficWindowDefaultsCapsAndOff(t *testing.T) {
	mk := func(minutes, validity int) domain.ModelPoolConfig {
		return domain.ModelPoolConfig{TrafficFreshMinutes: minutes, ProbeValidityHours: validity}
	}
	require.Equal(t, 10*time.Minute, trafficWindow(mk(0, 24)), "an unset window lost its default")
	require.Equal(t, 10*time.Minute, trafficWindow(mk(DefaultTrafficFreshMinutes, 24)))
	require.Zero(t, trafficWindow(mk(-1, 24)), "a negative window must switch the gate off")
	require.Equal(t, 60*time.Minute, trafficWindow(mk(60, 24)))
	require.Equal(t, 8*time.Hour, trafficWindow(mk(600, 24)), "the window outlived a third of the validity")
	require.Equal(t, 20*time.Minute, trafficWindow(mk(120, 1)), "the cap must follow a short validity")
}

// 配置往返：0 被补成默认值，-1 原样保留（否则操作员关掉一次闸，下次保存又会被读回开）。
func TestPoolConfigKeepsTrafficWindowIntent(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	cfg := poolSetup(t, s, token, "chat")
	cfg.TrafficFreshMinutes = 0
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	got, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	require.EqualValues(t, DefaultTrafficFreshMinutes, got.TrafficFreshMinutes, "an unset window was stored instead of its default")

	cfg = got
	cfg.TrafficFreshMinutes = -1
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	got, err = s.PoolConfig(ctx, token)
	require.NoError(t, err)
	require.EqualValues(t, -1, got.TrafficFreshMinutes, "the explicit off switch was rewritten on save")

	cfg.TrafficFreshMinutes = MaxTrafficFreshMinutes + 1
	require.False(t, ValidPoolConfig(cfg), "an out-of-range window was accepted")
	cfg.TrafficFreshMinutes = -2
	require.False(t, ValidPoolConfig(cfg), "a negative value other than -1 was accepted")
}

// 调度器读的是 rollup 而不是 proxy_attempts：一条成功流量必须让"这条链路刚被证明"
// 的谓词成立，而失败流量不能。
func TestTrafficFreshPredicateSeesOnlySuccess(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)

	predicate, args := trafficFreshCandidateSQL(now, 10*time.Minute)
	check := func(want bool) {
		t.Helper()
		var fresh int
		require.NoError(t, s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM model_pool_probes p WHERE p.token_id=? AND p.model='m' AND p.protocol='chat' AND `+predicate+`)`, append([]any{token}, args...)...).Scan(&fresh))
		require.Equal(t, want, fresh == 1)
	}
	check(false)

	// A failure alone never proves a channel.
	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(-time.Minute), Succeeded: false, HTTPStatus: 500, ErrorCode: "upstream_http_error"}))
	check(false)

	require.NoError(t, s.RecordPoolTraffic(ctx, PoolTraffic{TokenID: token, Model: "m", Protocol: "chat", At: now.Add(-time.Minute), Succeeded: true, HTTPStatus: 200}))
	check(true)

	// Outside the window the traffic no longer proves anything.
	predicate, args = trafficFreshCandidateSQL(now.Add(20*time.Minute), 10*time.Minute)
	check(false)
}
