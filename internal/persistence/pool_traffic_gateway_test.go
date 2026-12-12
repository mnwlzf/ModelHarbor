package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// trafficSaveFixture persists attempts the way the gateway does: every
// proxy_attempts row needs a parent proxy_requests row (the foreign key is
// enforced), while the sequence number only has to be unique per request.
type trafficSaveFixture struct {
	s        *Store
	request  string
	sequence int
}

func newTrafficSaveFixture(t *testing.T, s *Store) *trafficSaveFixture {
	t.Helper()
	ctx := context.Background()
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "traffic", MaxRpm: 100, MaxInflight: 10})
	require.NoError(t, err)
	request := domain.ProxyRequest{ID: "req-traffic", KeyID: key.ID, RouteID: 1, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	require.NoError(t, s.BeginProxyRequest(ctx, request))
	return &trafficSaveFixture{s: s, request: request.ID}
}

// save writes one finished attempt. UpstreamModel/Protocol/UpstreamProtocol are
// the rollup identity, so they are fixed here and only the outcome varies.
func (f *trafficSaveFixture) save(t *testing.T, token int64, status, upstreamProtocol string, httpStatus int, reason string, finished time.Time) {
	t.Helper()
	if upstreamProtocol == "" {
		upstreamProtocol = "chat"
	}
	f.sequence++
	require.NoError(t, f.s.SaveAttempt(context.Background(), domain.ProxyAttempt{
		RequestID: f.request, Sequence: f.sequence, TokenID: token, ChannelID: 1,
		UpstreamModel: "shared", Protocol: "chat", UpstreamProtocol: upstreamProtocol,
		Status: status, HTTPStatus: httpStatus, Reason: reason,
		StartedAt: finished.Add(-time.Second).Format(time.RFC3339Nano), FinishedAt: finished.Format(time.RFC3339Nano),
	}))
}

func trafficRowCount(t *testing.T, s *Store) int {
	t.Helper()
	var rows int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_traffic`).Scan(&rows))
	return rows
}

// 一次成功的业务尝试就是这条链路"此刻可用"的证明：SaveAttempt 必须写出
// last_success_at/last_success_http，供调度器跳过对它的主动探测。
func TestSaveAttemptRecordsPoolTrafficSuccess(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	f := newTrafficSaveFixture(t, s)
	at := time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)

	f.save(t, token, "succeeded", "chat", 200, "", at)

	got, err := s.PoolTraffic(context.Background(), token, "shared", "chat")
	require.NoError(t, err)
	require.EqualValues(t, at.Unix(), got.LastSuccessAt, "成功的业务尝试没有留下 last_success_at")
	require.EqualValues(t, 200, got.LastSuccessHTTP)
	require.Zero(t, got.LastFailureAt, "成功尝试被写成了失败")
	require.Empty(t, got.LastErrorCode)
}

// 上游明确的失败要写出 last_failure_*：它不会让通道被当成"刚被证明过"，但会让
// 调度器提前安排一次确认探测。网关当前用 upstream_error 表达这个结论，同时保留
// failed 这个旧词表，两种写法都必须被认成失败。
func TestSaveAttemptRecordsPoolTrafficFailure(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	f := newTrafficSaveFixture(t, s)
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		status, protocol, reason string
		httpStatus               int
	}{
		{"upstream_error", "chat", "upstream_rate_limited", 429},
		{"failed", "messages", "upstream_http_error", 503},
	}
	for i, tc := range cases {
		finished := at.Add(time.Duration(i) * time.Minute)
		f.save(t, token, tc.status, tc.protocol, tc.httpStatus, tc.reason, finished)

		got, err := s.PoolTraffic(context.Background(), token, "shared", tc.protocol)
		require.NoError(t, err)
		require.EqualValues(t, finished.Unix(), got.LastFailureAt, "%s 没有留下 last_failure_at", tc.status)
		require.EqualValues(t, tc.httpStatus, got.LastFailureHTTP)
		require.Equal(t, tc.reason, got.LastErrorCode, "%s 的错误码丢了", tc.status)
		require.Zero(t, got.LastSuccessAt, "%s 被写成了成功", tc.status)
	}
}

// 只有上游给出的结论才配写进 rollup。running（尝试还没结束）、cancelled /
// interrupted / outcome_unknown（不是上游的判断）、rejected（健康通道上的内容
// 决定）、invalid_request（本地构造失败）、stream_interrupted（下游取消与上游断流
// 无法区分）都不能产生行：宁可不写，也不要写一行会误导调度的失败。
func TestSaveAttemptPoolTrafficSkipsNonUpstreamVerdicts(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	f := newTrafficSaveFixture(t, s)
	at := time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)

	statuses := []string{"running", "cancelled", "interrupted", "outcome_unknown", "rejected", "invalid_request", "stream_interrupted", ""}
	for i, status := range statuses {
		f.save(t, token, status, "chat", 200, "some_reason", at.Add(time.Duration(i)*time.Minute))
	}
	require.Zero(t, trafficRowCount(t, s), "非上游结论的尝试被写进了 model_pool_traffic")

	// 空 token / 空模型也应被忽略而不是写出一行没有归属的证据。
	f.save(t, 0, "succeeded", "chat", 200, "", at.Add(time.Hour))
	require.Zero(t, trafficRowCount(t, s), "缺少 token 的尝试写进了一行")

	got, err := s.PoolTraffic(context.Background(), token, "shared", "chat")
	require.NoError(t, err)
	require.Zero(t, got.LastSuccessAt)
	require.Zero(t, got.LastFailureAt)
}

// rollup 写入失败绝不能改变 SaveAttempt 的语义：proxy_attempts 已经落库，请求主流程
// 依赖的是它，model_pool_traffic 只是调度提示。
func TestSaveAttemptIgnoresPoolTrafficWriteFailure(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	f := newTrafficSaveFixture(t, s)
	at := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)

	_, err := s.DB.Exec(`DROP TABLE model_pool_traffic`)
	require.NoError(t, err)
	f.save(t, token, "succeeded", "chat", 200, "", at) // 不允许因为 rollup 失败而报错

	var status string
	require.NoError(t, s.DB.QueryRow(`SELECT status FROM proxy_attempts WHERE request_id=? AND sequence=?`, f.request, f.sequence).Scan(&status))
	require.Equal(t, "succeeded", status, "尝试本身必须仍然落库")
}

// FinishedAt 缺失/不可解析时用当前时间兜底：结论本身不能因为一个坏时间戳丢掉。
func TestSaveAttemptPoolTrafficFallsBackToNow(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	f := newTrafficSaveFixture(t, s)

	f.sequence++
	require.NoError(t, s.SaveAttempt(context.Background(), domain.ProxyAttempt{
		RequestID: f.request, Sequence: f.sequence, TokenID: token, ChannelID: 1,
		UpstreamModel: "shared", Protocol: "chat", UpstreamProtocol: "chat",
		Status: "succeeded", HTTPStatus: 200, FinishedAt: "not-a-timestamp",
	}))

	got, err := s.PoolTraffic(context.Background(), token, "shared", "chat")
	require.NoError(t, err)
	require.InDelta(t, time.Now().Unix(), got.LastSuccessAt, 5, "坏时间戳没有兜底成当前时间")
}

// 同一 (token, model, upstream protocol) 只有一行：更晚的成功覆盖 last_success_at
// 与 last_success_http，而更早的失败事实仍留在同一行上（两个事实互不覆盖）。
func TestSaveAttemptPoolTrafficKeepsNewestSuccess(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	f := newTrafficSaveFixture(t, s)
	ctx := context.Background()
	first := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	second := first.Add(2 * time.Minute)

	f.save(t, token, "succeeded", "chat", 200, "", first)
	f.save(t, token, "upstream_error", "chat", 502, "upstream_http_error", first.Add(time.Minute))
	f.save(t, token, "succeeded", "chat", 201, "", second)

	require.EqualValues(t, 1, trafficRowCount(t, s), "同一链路写出了多行")
	got, err := s.PoolTraffic(ctx, token, "shared", "chat")
	require.NoError(t, err)
	require.EqualValues(t, second.Unix(), got.LastSuccessAt, "第二次成功没有覆盖 last_success_at")
	require.EqualValues(t, 201, got.LastSuccessHTTP, "第二次成功的 HTTP 状态没有覆盖旧值")
	require.EqualValues(t, first.Add(time.Minute).Unix(), got.LastFailureAt, "成功覆盖掉了失败事实")
	require.Equal(t, "upstream_http_error", got.LastErrorCode)
}
