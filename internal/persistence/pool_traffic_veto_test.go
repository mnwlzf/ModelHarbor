package persistence

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	trafficVetoModel    = "shared"
	trafficVetoProtocol = "chat"
)

// trafficVetoBase is a fixed whole-second instant: model_pool_traffic stores unix
// seconds, so every timestamp below is unambiguous.
var trafficVetoBase = time.Unix(1_700_000_000, 0)

// trafficVetoChannel creates the (token, model, protocol) row a scheduler visit
// works on and passes its probe at the base instant, then returns that visit's
// PoolWork. The row therefore starts as status='passed' with tested_at=base.
func trafficVetoChannel(t *testing.T, s *Store, token int64) PoolWork {
	t.Helper()
	ctx := context.Background()
	_, err := s.RefreshTokenModels(ctx, token, []string{trafficVetoModel}, true)
	require.NoError(t, err)
	poolSetup(t, s, token, trafficVetoProtocol)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{trafficVetoModel}, trafficVetoBase))
	poolPass(t, s, token, trafficVetoModel, trafficVetoProtocol, trafficVetoBase)
	w := poolJob(t, s, token)
	w.Model, w.Protocol = trafficVetoModel, trafficVetoProtocol
	return w
}

// trafficVetoRecord writes one business attempt into the traffic rollup.
func trafficVetoRecord(t *testing.T, s *Store, token int64, at time.Time, succeeded bool, httpStatus int, code string) {
	t.Helper()
	require.NoError(t, s.RecordPoolTraffic(context.Background(), PoolTraffic{
		TokenID: token, Model: trafficVetoModel, Protocol: trafficVetoProtocol,
		At: at, Succeeded: succeeded, HTTPStatus: httpStatus, ErrorCode: code,
	}))
}

// trafficVetoVerdict runs the veto inside a real transaction, the same shape the
// commit path hands it.
func trafficVetoVerdict(t *testing.T, s *Store, w PoolWork, status, code string, now time.Time) (string, string) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	return trafficVetoPoolFailure(ctx, tx, w, status, code, now)
}

// trafficVetoRegression runs the read-only regression band and reports what it
// selected ("" when nothing was picked).
func trafficVetoRegression(t *testing.T, s *Store, token int64, now time.Time, window time.Duration) (string, string) {
	t.Helper()
	ctx := context.Background()
	w := poolJob(t, s, token)
	tx, err := s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback()) }()
	require.NoError(t, reserveTrafficRegression(ctx, tx, &w, now, window))
	return w.Model, w.Protocol
}

// ---------------------------------------------------------------------------
// 一、流量否决探针失败
// ---------------------------------------------------------------------------

// 探针期间真实流量还在成功 → 这次失败不是通道的结论，降级 retry 且清空错误码。
func TestTrafficVetoDowngradesFailureDuringProbeWithSuccess(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	w := trafficVetoChannel(t, s, token)
	started := trafficVetoBase.Add(10 * time.Minute)
	w.StartedAt = started.Unix()
	trafficVetoRecord(t, s, token, started.Add(3*time.Second), true, 200, "")

	status, code := trafficVetoVerdict(t, s, w, "failed", "probe_answer_unreadable", started.Add(9*time.Second))
	require.Equal(t, "retry", status, "探针期间有成功真实流量时，失败必须降级为 retry 才能保住路由候选")
	require.Empty(t, code, "降级必须清空错误码")
}

// 探针期间没有成功流量（这里连流量行都没有）→ 探针结论成立，保持 failed。
func TestTrafficVetoKeepsFailureWithoutSuccessTraffic(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	w := trafficVetoChannel(t, s, token)
	started := trafficVetoBase.Add(10 * time.Minute)
	w.StartedAt = started.Unix()

	status, code := trafficVetoVerdict(t, s, w, "failed", "probe_answer_empty", started.Add(9*time.Second))
	require.Equal(t, "failed", status)
	require.Equal(t, "probe_answer_empty", code)

	// 只有真实失败流量、没有任何成功，也不能否决。
	trafficVetoRecord(t, s, token, started.Add(2*time.Second), false, 502, "upstream_http_error")
	status, code = trafficVetoVerdict(t, s, w, "failed", "probe_answer_empty", started.Add(9*time.Second))
	require.Equal(t, "failed", status)
	require.Equal(t, "probe_answer_empty", code)
}

// 探针开始之前的成功流量不算证据；同一秒内的成功也无法区分先后。
func TestTrafficVetoIgnoresSuccessBeforeProbeStart(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	w := trafficVetoChannel(t, s, token)
	started := trafficVetoBase.Add(10 * time.Minute)
	w.StartedAt = started.Unix()
	trafficVetoRecord(t, s, token, started.Add(-time.Second), true, 200, "")

	status, code := trafficVetoVerdict(t, s, w, "failed", "upstream_http_error", started.Add(9*time.Second))
	require.Equal(t, "failed", status, "探针开始前的成功流量不能否决这次失败")
	require.Equal(t, "upstream_http_error", code)

	t.Run("same second is not proof", func(t *testing.T) {
		s, _, _, token, _ := modelStore(t)
		w := trafficVetoChannel(t, s, token)
		started := trafficVetoBase.Add(10 * time.Minute)
		w.StartedAt = started.Unix()
		trafficVetoRecord(t, s, token, started, true, 200, "")
		status, code := trafficVetoVerdict(t, s, w, "failed", "upstream_http_error", started.Add(9*time.Second))
		require.Equal(t, "failed", status)
		require.Equal(t, "upstream_http_error", code)
	})
}

// 鉴权/模型/目录级失败是真实的上游拒绝，业务流量成功也不能解释。代码表只有
// ClassifyProbeFailure + catalogFailure 两个来源（探针路径把 401/403 折叠成
// upstream_auth_rejected，402 → billing_required，400/404/415/422 →
// upstream_request_rejected），这里逐个钉住。
func TestTrafficVetoKeepsAccountAndModelRejections(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	w := trafficVetoChannel(t, s, token)
	started := trafficVetoBase.Add(10 * time.Minute)
	w.StartedAt = started.Unix()
	// 探针期间确实有成功流量：否决条件本身成立，只有代码表能拦住降级。
	trafficVetoRecord(t, s, token, started.Add(time.Second), true, 200, "")
	now := started.Add(5 * time.Second)

	for _, code := range []string{
		"upstream_auth_rejected", // 401/403
		"billing_required",       // 402
		"upstream_request_rejected",
		"model_missing",
		"model_disabled",
		"probe_feature_not_observed",
		"upstream_rate_limited",
		"account_unavailable",
		"catalog_invalid",
		"catalog_unavailable",
	} {
		status, got := trafficVetoVerdict(t, s, w, "failed", code, now)
		require.Equal(t, "failed", status, "code %q 属于真实上游拒绝，不允许被流量否决", code)
		require.Equal(t, code, got)
	}
}

// 只有 failed 需要否决；其它状态原样返回（retry 本来就在路由准入里，passed /
// unsupported 与失败无关）。
func TestTrafficVetoLeavesOtherStatusesAlone(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	w := trafficVetoChannel(t, s, token)
	started := trafficVetoBase.Add(10 * time.Minute)
	w.StartedAt = started.Unix()
	trafficVetoRecord(t, s, token, started.Add(time.Second), true, 200, "")

	for _, status := range []string{"passed", "retry", "unsupported"} {
		gotStatus, gotCode := trafficVetoVerdict(t, s, w, status, "any_code", started.Add(5*time.Second))
		require.Equal(t, status, gotStatus)
		require.Equal(t, "any_code", gotCode)
	}
}

// StartedAt 未设置（不是 ReservePoolWork 构造的访问，例如首次探测）时没有可比
// 窗口：不能证明成功发生在探针期间，因此不否决。
func TestTrafficVetoNeedsKnownProbeWindow(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	w := trafficVetoChannel(t, s, token)
	require.Zero(t, w.StartedAt)
	trafficVetoRecord(t, s, token, trafficVetoBase.Add(time.Minute), true, 200, "")

	status, code := trafficVetoVerdict(t, s, w, "failed", "upstream_http_error", trafficVetoBase.Add(2*time.Minute))
	require.Equal(t, "failed", status)
	require.Equal(t, "upstream_http_error", code)
}

// ---------------------------------------------------------------------------
// 二、流量回归探测档
// ---------------------------------------------------------------------------

// 真实流量刚失败、且失败晚于行上的 tested_at（还没被确认过）→ 提前排一次探测。
func TestTrafficRegressionSelectsRecentUnconfirmedFailure(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	trafficVetoChannel(t, s, token)
	failedAt := trafficVetoBase.Add(90 * time.Second)
	trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")

	model, protocol := trafficVetoRegression(t, s, token, failedAt.Add(30*time.Second), 10*time.Minute)
	require.Equal(t, trafficVetoModel, model, "刚失败且未被确认的链路应被选中")
	require.Equal(t, trafficVetoProtocol, protocol)
}

// retry 行同样是路由候选，也应被回归档选中。
func TestTrafficRegressionSelectsRetryRows(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	trafficVetoChannel(t, s, token)
	_, err := s.DB.Exec(`UPDATE model_pool_probes SET status='retry' WHERE token_id=? AND model=? AND protocol=?`, token, trafficVetoModel, trafficVetoProtocol)
	require.NoError(t, err)
	failedAt := trafficVetoBase.Add(90 * time.Second)
	trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")

	model, _ := trafficVetoRegression(t, s, token, failedAt.Add(30*time.Second), 10*time.Minute)
	require.Equal(t, trafficVetoModel, model)
}

// 确认过之后（tested_at 已晚于那次失败）不再重复触发：这就是天然去抖。
func TestTrafficRegressionSkipsConfirmedFailure(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	trafficVetoChannel(t, s, token)
	failedAt := trafficVetoBase.Add(90 * time.Second)
	trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")
	poolPass(t, s, token, trafficVetoModel, trafficVetoProtocol, failedAt.Add(5*time.Minute))

	model, _ := trafficVetoRegression(t, s, token, failedAt.Add(6*time.Minute), 10*time.Minute)
	require.Empty(t, model, "tested_at 已晚于那次失败，回归档不应再次选中")
}

// 404/405 是「上游不支持这个协议」的发现结论，不是通道坏了，不该触发回归探测。
func TestTrafficRegressionSkipsProtocolMissingFailures(t *testing.T) {
	for _, httpStatus := range []int{404, 405} {
		s, _, _, token, _ := modelStore(t)
		trafficVetoChannel(t, s, token)
		failedAt := trafficVetoBase.Add(90 * time.Second)
		trafficVetoRecord(t, s, token, failedAt, false, httpStatus, "upstream_request_rejected")

		model, _ := trafficVetoRegression(t, s, token, failedAt.Add(30*time.Second), 10*time.Minute)
		require.Empty(t, model, "HTTP %d 是协议不存在，不该触发回归探测", httpStatus)
	}
}

// window<=0 是闸关闭的约定。
func TestTrafficRegressionWindowOff(t *testing.T) {
	for _, window := range []time.Duration{0, -time.Minute} {
		s, _, _, token, _ := modelStore(t)
		trafficVetoChannel(t, s, token)
		failedAt := trafficVetoBase.Add(90 * time.Second)
		trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")

		model, _ := trafficVetoRegression(t, s, token, failedAt.Add(30*time.Second), window)
		require.Empty(t, model, "window=%s 时闸关闭", window)
	}
}

// 失败已经落在窗口之外：那只是历史，不该提前探测。
func TestTrafficRegressionSkipsStaleFailure(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	trafficVetoChannel(t, s, token)
	failedAt := trafficVetoBase.Add(90 * time.Second)
	trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")

	model, _ := trafficVetoRegression(t, s, token, failedAt.Add(11*time.Minute), 10*time.Minute)
	require.Empty(t, model)
}

// 最近一次真实结论是成功（失败之后又有成功）：通道已经被流量证明，不需要探测。
func TestTrafficRegressionSkipsWhenLastTrafficSucceeded(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	trafficVetoChannel(t, s, token)
	failedAt := trafficVetoBase.Add(90 * time.Second)
	trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")
	trafficVetoRecord(t, s, token, failedAt.Add(time.Minute), true, 200, "")

	model, _ := trafficVetoRegression(t, s, token, failedAt.Add(2*time.Minute), 10*time.Minute)
	require.Empty(t, model)
}

// 不走路由的行不该被选中：failed 行归恢复档自己的阶梯，模型级禁用则根本不能探。
func TestTrafficRegressionSkipsRowsWithoutRoutingEvidence(t *testing.T) {
	t.Run("failed row belongs to the recovery ladder", func(t *testing.T) {
		s, _, _, token, _ := modelStore(t)
		trafficVetoChannel(t, s, token)
		_, err := s.DB.Exec(`UPDATE model_pool_probes SET status='failed' WHERE token_id=? AND model=? AND protocol=?`, token, trafficVetoModel, trafficVetoProtocol)
		require.NoError(t, err)
		failedAt := trafficVetoBase.Add(90 * time.Second)
		trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")

		model, _ := trafficVetoRegression(t, s, token, failedAt.Add(30*time.Second), 10*time.Minute)
		require.Empty(t, model)
	})

	t.Run("manually disabled model", func(t *testing.T) {
		s, _, _, token, _ := modelStore(t)
		trafficVetoChannel(t, s, token)
		require.NoError(t, s.SetTokenModelsEnabled(context.Background(), token, []string{trafficVetoModel}, false))
		failedAt := trafficVetoBase.Add(90 * time.Second)
		trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")

		model, _ := trafficVetoRegression(t, s, token, failedAt.Add(30*time.Second), 10*time.Minute)
		require.Empty(t, model)
	})
}

// 回归档只是「挑候选」：配置里已经没有的协议必须被 scanProbeCandidate 过滤掉，
// 否则会为一个根本不会路由的协议白花一次探测。
func TestTrafficRegressionRespectsConfiguredProtocols(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	trafficVetoChannel(t, s, token)
	failedAt := trafficVetoBase.Add(90 * time.Second)
	trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")
	ctx := context.Background()
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.Protocols = []string{"messages"}
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))

	model, _ := trafficVetoRegression(t, s, token, failedAt.Add(30*time.Second), 10*time.Minute)
	require.Empty(t, model, "未配置的协议不能被选中")
}

// 只读：回归档只挑候选，绝不改行（next_at 由 CommitPoolProbe 写）。
func TestTrafficRegressionDoesNotWrite(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	trafficVetoChannel(t, s, token)
	failedAt := trafficVetoBase.Add(90 * time.Second)
	trafficVetoRecord(t, s, token, failedAt, false, 502, "upstream_http_error")

	type probeRow struct {
		Status   string
		TestedAt int64
		NextAt   int64
	}
	read := func() probeRow {
		var r probeRow
		require.NoError(t, s.DB.QueryRow(`SELECT status,tested_at,next_at FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`, token, trafficVetoModel, trafficVetoProtocol).Scan(&r.Status, &r.TestedAt, &r.NextAt))
		return r
	}
	before := read()
	model, _ := trafficVetoRegression(t, s, token, failedAt.Add(30*time.Second), 10*time.Minute)
	require.Equal(t, trafficVetoModel, model)
	require.Equal(t, before, read(), "回归档只能挑候选，不能改行")
}
