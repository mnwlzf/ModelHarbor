package persistence

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"modelharbor/internal/domain"
)

// 真实流量证据（model_pool_traffic）是探测调度的第二个来源：一次成功的业务请求
// 就是这条（Key × 模型 × 上游协议）链路此刻可用的最强证明——它比一条合成探针更
// 真实，也带着真实的下游 body。网关在每次尝试结束时 UPSERT 一行；调度器在挑候选
// 时用它回答"这条链路刚被真实流量证明过，还需要再花一次探测吗"。
//
// 这张表是 rollup，不是日志：每个三元组只有一行，写入是一条 UPSERT，读取走主键或
// token_id 索引。探针不走 proxy_attempts（它直接调 gateway.Relay），所以这里天然
// 只含业务流量；把探针结果也写进来会让门把自己关掉。
const (
	// DefaultTrafficFreshMinutes 是"最近多少分钟有成功流量就足以跳过探测"的默认值。
	// 十分钟足够覆盖一个正在服务的通道，又短到流量一停就立刻恢复探测。
	DefaultTrafficFreshMinutes = 10
	// MaxTrafficFreshMinutes 是操作员可配置窗口的上限。更长就没有意义了：探针证据
	// 本身的有效期只有 ProbeValidityHours（默认 24h），窗口越接近它，跳过探测的时间
	// 就越接近"通道即将被摘出路由"的时刻。
	MaxTrafficFreshMinutes = 120
)

func (s *Store) migratePoolTraffic() error {
	_, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS model_pool_traffic(
token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
model TEXT NOT NULL,
protocol TEXT NOT NULL,
last_success_at INTEGER NOT NULL DEFAULT 0,
last_success_http INTEGER NOT NULL DEFAULT 0,
last_failure_at INTEGER NOT NULL DEFAULT 0,
last_failure_http INTEGER NOT NULL DEFAULT 0,
last_error_code TEXT NOT NULL DEFAULT '',
updated_at INTEGER NOT NULL DEFAULT 0,
PRIMARY KEY(token_id,model,protocol));
CREATE INDEX IF NOT EXISTS pool_traffic_fresh ON model_pool_traffic(token_id,last_success_at DESC)`)
	return err
}

// PoolTraffic is one finished business attempt reported by the gateway. The
// caller passes only the outcome; the store keeps the latest success and the
// latest failure separately, because "the last request failed" and "a request
// succeeded a minute ago" are different facts and the scheduler needs both.
type PoolTraffic struct {
	TokenID    int64
	Model      string
	Protocol   string
	At         time.Time
	Succeeded  bool
	HTTPStatus int
	ErrorCode  string
}

// RecordPoolTraffic UPSERTs one attempt outcome. Two monotonicity rules keep the
// rollup honest: a later success never erases the timestamp of an earlier one,
// and an out-of-order report (a slow request finishing after a newer one) cannot
// move a timestamp backwards. Writing a zero timestamp for the branch that did
// not happen is what makes the CASE guards correct.
func (s *Store) RecordPoolTraffic(ctx context.Context, v PoolTraffic) error {
	if v.TokenID <= 0 || v.Model == "" || v.Protocol == "" || v.At.IsZero() {
		return nil
	}
	at := v.At.Unix()
	successAt, successHTTP, failureAt, failureHTTP, code := int64(0), 0, int64(0), 0, ""
	if v.Succeeded {
		successAt, successHTTP = at, v.HTTPStatus
	} else {
		failureAt, failureHTTP, code = at, v.HTTPStatus, v.ErrorCode
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_traffic(token_id,model,protocol,last_success_at,last_success_http,last_failure_at,last_failure_http,last_error_code,updated_at) VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(token_id,model,protocol) DO UPDATE SET
  last_success_at=CASE WHEN excluded.last_success_at>model_pool_traffic.last_success_at THEN excluded.last_success_at ELSE model_pool_traffic.last_success_at END,
  last_success_http=CASE WHEN excluded.last_success_at>model_pool_traffic.last_success_at THEN excluded.last_success_http ELSE model_pool_traffic.last_success_http END,
  last_failure_at=CASE WHEN excluded.last_failure_at>model_pool_traffic.last_failure_at THEN excluded.last_failure_at ELSE model_pool_traffic.last_failure_at END,
  last_failure_http=CASE WHEN excluded.last_failure_at>model_pool_traffic.last_failure_at THEN excluded.last_failure_http ELSE model_pool_traffic.last_failure_http END,
  last_error_code=CASE WHEN excluded.last_failure_at>model_pool_traffic.last_failure_at THEN excluded.last_error_code ELSE model_pool_traffic.last_error_code END,
  updated_at=excluded.updated_at`,
		v.TokenID, v.Model, v.Protocol, successAt, successHTTP, failureAt, failureHTTP, code, at)
	return err
}

// PoolTrafficState is the rollup row. A missing row is reported as the zero value
// with no error: "this channel never served business traffic" is a normal state,
// not a failure.
type PoolTrafficState struct {
	LastSuccessAt   int64
	LastSuccessHTTP int
	LastFailureAt   int64
	LastFailureHTTP int
	LastErrorCode   string
}

func (s *Store) PoolTraffic(ctx context.Context, token int64, model, protocol string) (PoolTrafficState, error) {
	var v PoolTrafficState
	err := s.DB.QueryRowContext(ctx, `SELECT last_success_at,last_success_http,last_failure_at,last_failure_http,last_error_code FROM model_pool_traffic WHERE token_id=? AND model=? AND protocol=?`, token, model, protocol).Scan(&v.LastSuccessAt, &v.LastSuccessHTTP, &v.LastFailureAt, &v.LastFailureHTTP, &v.LastErrorCode)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	return v, err
}

// trafficWindow resolves the configured freshness window. 0 means "the caller
// predates this knob" and gets the default; a negative value is the documented way
// to switch the gate off, which is what restores the pre-gate scheduler.
//
// The window is also capped at a third of the probe validity: parking a channel
// longer than that could let its proof expire and retire the routing candidate
// before the deferred probe ever runs, turning a cost saving into an outage.
func trafficWindow(cfg domain.ModelPoolConfig) time.Duration {
	m := cfg.TrafficFreshMinutes
	if m < 0 {
		return 0
	}
	if m == 0 {
		m = DefaultTrafficFreshMinutes
	}
	if limit := cfg.ProbeValidityHours * 60 / 3; limit > 0 && m > limit {
		m = limit
	}
	return time.Duration(m) * time.Minute
}

// trafficFreshCandidateSQL is the "live traffic proves this channel right now"
// predicate. It is TRUE for a candidate the scheduler should NOT probe: a request
// succeeded inside the window and the row's own proof is still valid, so parking
// it cannot retire the channel (valid_until keeps the route alive).
//
// The alias `p` must be the model_pool_probes row of the candidate query.
func trafficFreshCandidateSQL(now time.Time, window time.Duration) (string, []any) {
	return `(p.valid_until>? AND EXISTS(SELECT 1 FROM model_pool_traffic ft WHERE ft.token_id=p.token_id AND ft.model=p.model AND ft.protocol=p.protocol AND ft.last_success_at>?))`, []any{now.Unix(), now.Add(-window).Unix()}
}

// deferTrafficFreshProbes moves the planned re-check of a traffic-proven channel
// out to last_success + window. Deriving the target from the traffic timestamp
// (not from now) is what makes the gate self-clearing: the moment traffic stops,
// the row is due again within one window and the probe runs on the next tick.
//
// Rows already carrying fresh validity are the only ones touched; a failed row
// keeps its own recovery ladder (the recovery band owns it).
func (s *Store) deferTrafficFreshProbes(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time, window time.Duration) error {
	if window <= 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE model_pool_probes SET next_at=MAX(next_at,COALESCE((SELECT ft.last_success_at FROM model_pool_traffic ft WHERE ft.token_id=model_pool_probes.token_id AND ft.model=model_pool_probes.model AND ft.protocol=model_pool_probes.protocol),next_at)+?)
 WHERE token_id=? AND next_at<=? AND status IN ('passed','retry') AND tested_at>0 AND valid_until>?
 AND EXISTS(SELECT 1 FROM model_pool_traffic ft WHERE ft.token_id=model_pool_probes.token_id AND ft.model=model_pool_probes.model AND ft.protocol=model_pool_probes.protocol AND ft.last_success_at>?)`,
		int64(window/time.Second), w.TokenID, now.Unix(), now.Unix(), now.Add(-window).Unix())
	return err
}

// poolTrafficSkipReason answers "did the queue come up empty only because live
// traffic just proved the channels that were due". It is consulted after every
// band returned nothing, so it costs one query on the idle path and none while
// there is real work.
func poolTrafficSkipReason(ctx context.Context, tx *sql.Tx, w *PoolWork, now time.Time, window time.Duration) (string, error) {
	if window <= 0 {
		return "", nil
	}
	var proven int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model
 WHERE p.token_id=? AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND p.tested_at>0 AND p.next_at<=? AND p.valid_until>?
 AND EXISTS(SELECT 1 FROM model_pool_traffic ft WHERE ft.token_id=p.token_id AND ft.model=p.model AND ft.protocol=p.protocol AND ft.last_success_at>?)`,
		w.TokenID, now.Unix(), now.Unix(), now.Add(-window).Unix()).Scan(&proven)
	if err != nil {
		return "", err
	}
	if proven > 0 {
		return "traffic_fresh", nil
	}
	return "", nil
}
