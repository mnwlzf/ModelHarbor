package persistence

import (
	"context"
	"database/sql"
	"time"

	"modelharbor/internal/domain"
)

// PoolState 是 model_pool_config 的读取视图（含租约）。
type PoolState struct {
	TokenID        int64
	Version        int
	Config         domain.ModelPoolConfig
	NextRefresh    *time.Time
	LastRefresh    *time.Time
	LastError      string
	CatalogVersion int64
	LeaseUntil     *time.Time
	LeaseVisit     int64
}

func (s *Store) GetPoolState(ctx context.Context, tokenID int64) (PoolState, error) {
	var (
		st      PoolState
		raw     string
		next    sql.NullString
		last    sql.NullString
		lease   sql.NullString
		lastErr sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT token_id, version, config, next_refresh, last_refresh, last_error, catalog_version, lease_until, lease_visit
		FROM model_pool_config WHERE token_id=?`, tokenID).
		Scan(&st.TokenID, &st.Version, &raw, &next, &last, &lastErr, &st.CatalogVersion, &lease, &st.LeaseVisit)
	if err == sql.ErrNoRows {
		return PoolState{TokenID: tokenID, Config: domain.DefaultModelPoolConfig()}, nil
	}
	if err != nil {
		return st, wrap("get pool state", err)
	}
	if err := decodeJSON(raw, &st.Config); err != nil {
		return st, wrap("decode pool config", err)
	}
	st.Config = st.Config.Normalize()
	st.NextRefresh = parseTimePtr(next)
	st.LastRefresh = parseTimePtr(last)
	st.LeaseUntil = parseTimePtr(lease)
	st.LastError = lastErr.String
	return st, nil
}

// PutPoolState 保存探测配置；version 冲突返回 ErrVersionConflict。
func (s *Store) PutPoolState(ctx context.Context, tokenID int64, cfg domain.ModelPoolConfig, nextRefresh *time.Time, version int) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, wrap("begin pool state", err)
	}
	defer tx.Rollback()
	var current int
	err = tx.QueryRowContext(ctx, `SELECT version FROM model_pool_config WHERE token_id=?`, tokenID).Scan(&current)
	if err != nil && err != sql.ErrNoRows {
		return 0, wrap("load pool version", err)
	}
	if version != 0 && version != current {
		return 0, ErrVersionConflict
	}
	nextVersion := current + 1
	cfg = cfg.Normalize()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO model_pool_config(token_id, version, config, next_refresh) VALUES(?,?,?,?)
		ON CONFLICT(token_id) DO UPDATE SET version=excluded.version, config=excluded.config, next_refresh=excluded.next_refresh`,
		tokenID, nextVersion, jsonString(cfg), nullTime(nextRefresh)); err != nil {
		return 0, wrap("put pool state", err)
	}
	return nextVersion, wrap("commit pool state", tx.Commit())
}

func (s *Store) ListPoolStates(ctx context.Context) ([]PoolState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT token_id FROM model_pool_config ORDER BY token_id`)
	if err != nil {
		return nil, wrap("list pool states", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, wrap("scan pool state", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := make([]PoolState, 0, len(ids))
	for _, id := range ids {
		st, err := s.GetPoolState(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// AcquirePoolLease 保证同一 Key 在任一时刻只有一个 worker 在探测（5 分钟租约）。
func (s *Store) AcquirePoolLease(ctx context.Context, tokenID int64, until time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE model_pool_config SET lease_until=?, lease_visit=lease_visit+1
		WHERE token_id=? AND (lease_until IS NULL OR lease_until < ?)`,
		FormatTime(until), tokenID, nowString())
	if err != nil {
		return false, wrap("acquire pool lease", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("acquire pool lease", err)
}

func (s *Store) ReleasePoolLease(ctx context.Context, tokenID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=NULL WHERE token_id=?`, tokenID)
	return wrap("release pool lease", err)
}

func (s *Store) RecordPoolRefresh(ctx context.Context, tokenID int64, at time.Time, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_config(token_id, version, config, last_refresh, last_error)
		VALUES(?,1,'{}',?,?)
		ON CONFLICT(token_id) DO UPDATE SET last_refresh=excluded.last_refresh, last_error=excluded.last_error`,
		tokenID, FormatTime(at), errMsg)
	return wrap("record pool refresh", err)
}

// ----------------------------- 探测证据 -----------------------------

func (s *Store) UpsertProbe(ctx context.Context, p domain.Probe) error {
	owner := p.Owner
	if owner == "" {
		owner = domain.ProbeOwnerActive
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_probes(token_id, model, protocol, status, tested_at, valid_until, due_at, next_at,
			error_code, failure_class, http_status, fail_count, owner)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(token_id, model, protocol) DO UPDATE SET
			status=excluded.status, tested_at=excluded.tested_at, valid_until=excluded.valid_until,
			due_at=excluded.due_at, next_at=excluded.next_at, error_code=excluded.error_code,
			failure_class=excluded.failure_class, http_status=excluded.http_status, fail_count=excluded.fail_count,
			owner=excluded.owner`,
		p.TokenID, p.Model, p.Protocol, p.Status,
		nullTime(p.TestedAt), nullTime(p.ValidUntil), nullTime(p.DueAt), nullTime(p.NextAt),
		nullString(p.ErrorCode), nullString(p.FailureClass), p.HTTPStatus, p.FailCount, owner)
	return wrap("upsert probe", err)
}

func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func (s *Store) GetProbe(ctx context.Context, tokenID int64, model, protocol string) (domain.Probe, error) {
	var p domain.Probe
	var (
		tested, valid, due, next sql.NullString
		errCode, failClass       sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT token_id, model, protocol, status, tested_at, valid_until, due_at, next_at,
		       error_code, failure_class, http_status, fail_count, owner
		FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`, tokenID, model, protocol).
		Scan(&p.TokenID, &p.Model, &p.Protocol, &p.Status, &tested, &valid, &due, &next,
			&errCode, &failClass, &p.HTTPStatus, &p.FailCount, &p.Owner)
	if err != nil {
		return p, wrap("get probe", err)
	}
	p.TestedAt = parseTimePtr(tested)
	p.ValidUntil = parseTimePtr(valid)
	p.DueAt = parseTimePtr(due)
	p.NextAt = parseTimePtr(next)
	p.ErrorCode = errCode.String
	p.FailureClass = failClass.String
	return p, nil
}

func (s *Store) ListProbesByToken(ctx context.Context, tokenID int64) ([]domain.Probe, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT token_id, model, protocol, status, tested_at, valid_until, due_at, next_at,
		       error_code, failure_class, http_status, fail_count, owner
		FROM model_pool_probes WHERE token_id=? ORDER BY model, protocol`, tokenID)
	if err != nil {
		return nil, wrap("list probes", err)
	}
	defer rows.Close()
	var out []domain.Probe
	for rows.Next() {
		p, err := scanProbe(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, wrap("list probes", rows.Err())
}

// ListAllProbes 带站点/账号/Key 静态事实，供调度器与模型池页面使用。
func (s *Store) ListAllProbes(ctx context.Context) ([]domain.Probe, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.token_id, p.model, p.protocol, p.status, p.tested_at, p.valid_until, p.due_at, p.next_at,
		       p.error_code, p.failure_class, p.http_status, p.fail_count, p.owner,
		       s.id, s.name, a.id, a.name, t.name
		FROM model_pool_probes p
		JOIN account_tokens t ON t.id = p.token_id
		JOIN accounts a ON a.id = t.account_id
		JOIN sites s ON s.id = a.site_id
		ORDER BY p.token_id, p.model, p.protocol`)
	if err != nil {
		return nil, wrap("list all probes", err)
	}
	defer rows.Close()
	var out []domain.Probe
	for rows.Next() {
		var p domain.Probe
		var tested, valid, due, next, errCode, failClass sql.NullString
		if err := rows.Scan(&p.TokenID, &p.Model, &p.Protocol, &p.Status, &tested, &valid, &due, &next,
			&errCode, &failClass, &p.HTTPStatus, &p.FailCount, &p.Owner,
			&p.SiteID, &p.SiteName, &p.AccountID, &p.AccountName, &p.TokenName); err != nil {
			return nil, wrap("scan probe", err)
		}
		p.TestedAt = parseTimePtr(tested)
		p.ValidUntil = parseTimePtr(valid)
		p.DueAt = parseTimePtr(due)
		p.NextAt = parseTimePtr(next)
		p.ErrorCode = errCode.String
		p.FailureClass = failClass.String
		out = append(out, p)
	}
	return out, wrap("list all probes", rows.Err())
}

func scanProbe(row rowScanner) (domain.Probe, error) {
	var p domain.Probe
	var tested, valid, due, next, errCode, failClass sql.NullString
	if err := row.Scan(&p.TokenID, &p.Model, &p.Protocol, &p.Status, &tested, &valid, &due, &next,
		&errCode, &failClass, &p.HTTPStatus, &p.FailCount, &p.Owner); err != nil {
		return p, wrap("scan probe", err)
	}
	p.TestedAt = parseTimePtr(tested)
	p.ValidUntil = parseTimePtr(valid)
	p.DueAt = parseTimePtr(due)
	p.NextAt = parseTimePtr(next)
	p.ErrorCode = errCode.String
	p.FailureClass = failClass.String
	return p, nil
}

func (s *Store) DeleteProbe(ctx context.Context, tokenID int64, model, protocol string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`,
		tokenID, model, protocol)
	if err == nil {
		// FR-POOL-038：首探队列行与证据行同生共灭，避免留下指向已删证据的孤儿工作。
		_, err = s.db.ExecContext(ctx,
			`DELETE FROM model_pool_first_queue WHERE token_id=? AND model=? AND protocol=?`,
			tokenID, model, protocol)
	}
	return wrap("delete probe", err)
}

func (s *Store) DeleteProbesByToken(ctx context.Context, tokenID int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM model_pool_probes WHERE token_id=?`, tokenID); err != nil {
		return wrap("delete probes", err)
	}
	// FR-POOL-033：人工"重新探测"清空支持结论；转换探测队列与转换证据必须一并清空，
	// 否则旧的转换行/证据会让 Maintain 误以为该链已处理而不再重新排期（plan-m3 §3.2）。
	if err := s.DeleteConversionProbesByToken(ctx, tokenID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=?`, tokenID)
	if err == nil {
		s.bumpCatalogFromWrite(ctx)
	}
	return wrap("delete evidence", err)
}

func (s *Store) DeleteProbesByModel(ctx context.Context, tokenID int64, model string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM model_pool_probes WHERE token_id=? AND model=?`, tokenID, model); err != nil {
		return wrap("delete model probes", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM model_pool_first_queue WHERE token_id=? AND model=?`, tokenID, model); err != nil {
		return wrap("delete model first queue", err)
	}
	if err := s.DeleteConversionProbesByModel(ctx, tokenID, model); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=? AND model=?`, tokenID, model)
	if err == nil {
		s.bumpCatalogFromWrite(ctx)
	}
	return wrap("delete model evidence", err)
}

// ----------------------------- 协议证据 -----------------------------

func (s *Store) UpsertProtocolEvidence(ctx context.Context, e domain.ProtocolEvidence) error {
	if e.Feature == "" {
		e.Feature = "basic"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO protocol_evidence(token_id, model, client_protocol, upstream_protocol, feature, status,
			tested_at, valid_until, error_code, source, endpoint, version, site_id)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(token_id, model, client_protocol, upstream_protocol, feature) DO UPDATE SET
			status=excluded.status, tested_at=excluded.tested_at, valid_until=excluded.valid_until,
			error_code=excluded.error_code, source=excluded.source, endpoint=excluded.endpoint,
			version=excluded.version, site_id=excluded.site_id`,
		e.TokenID, e.Model, e.ClientProtocol, e.UpstreamProtocol, e.Feature, e.Status,
		FormatTime(e.TestedAt), FormatTime(e.ValidUntil), nullString(e.ErrorCode), nullString(e.Source),
		nullString(e.Endpoint), e.Version, e.SiteID)
	if err == nil {
		s.bumpCatalogFromWrite(ctx)
	}
	return wrap("upsert protocol evidence", err)
}

func (s *Store) ListProtocolEvidence(ctx context.Context, tokenID int64) ([]domain.ProtocolEvidence, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT token_id, model, client_protocol, upstream_protocol, feature, status, tested_at, valid_until,
		       error_code, source, endpoint, version, site_id
		FROM protocol_evidence WHERE token_id=? ORDER BY model, client_protocol, upstream_protocol`, tokenID)
	if err != nil {
		return nil, wrap("list protocol evidence", err)
	}
	defer rows.Close()
	var out []domain.ProtocolEvidence
	for rows.Next() {
		var e domain.ProtocolEvidence
		var tested, valid string
		var errCode, source, endpoint sql.NullString
		if err := rows.Scan(&e.TokenID, &e.Model, &e.ClientProtocol, &e.UpstreamProtocol, &e.Feature, &e.Status,
			&tested, &valid, &errCode, &source, &endpoint, &e.Version, &e.SiteID); err != nil {
			return nil, wrap("scan evidence", err)
		}
		e.TestedAt = parseTime(tested)
		e.ValidUntil = parseTime(valid)
		e.ErrorCode = errCode.String
		e.Source = source.String
		e.Endpoint = endpoint.String
		out = append(out, e)
	}
	return out, wrap("list protocol evidence", rows.Err())
}

func (s *Store) ListAllProtocolEvidence(ctx context.Context) ([]domain.ProtocolEvidence, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT token_id FROM protocol_evidence GROUP BY token_id ORDER BY token_id`)
	if err != nil {
		return nil, wrap("list evidence tokens", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, wrap("scan evidence token", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	var out []domain.ProtocolEvidence
	for _, id := range ids {
		list, err := s.ListProtocolEvidence(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	return out, nil
}

// HasProtocolSupport 判定"这条链路会不会说这个协议"（FR-POOL-030）。
func (s *Store) HasProtocolSupport(ctx context.Context, tokenID int64, model, protocol string, now time.Time) (bool, error) {
	var status string
	var valid string
	err := s.db.QueryRowContext(ctx, `
		SELECT status, valid_until FROM protocol_evidence
		WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=? AND feature='basic'`,
		tokenID, model, protocol, protocol).Scan(&status, &valid)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, wrap("protocol support", err)
	}
	return status == domain.SupportSupported && parseTime(valid).After(now), nil
}

// ----------------------------- 流量与预算 -----------------------------

func (s *Store) TouchTraffic(ctx context.Context, tokenID int64, model, protocol string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_traffic(token_id, model, protocol, last_success_at) VALUES(?,?,?,?)
		ON CONFLICT(token_id, model, protocol) DO UPDATE SET last_success_at=excluded.last_success_at`,
		tokenID, model, protocol, FormatTime(at))
	return wrap("touch traffic", err)
}

func (s *Store) LastTokenSuccess(ctx context.Context, tokenID int64) (*time.Time, error) {
	var last sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT MAX(last_success_at) FROM model_pool_traffic WHERE token_id=?`, tokenID).Scan(&last)
	if err != nil {
		return nil, wrap("last token success", err)
	}
	return parseTimePtr(last), nil
}

// LastModelSuccess 返回该 (Key, 模型) 最近一次成功真实流量的时间（任一协议）；
// 没有记录时返回 nil。主动探测按模型粒度做流量延迟（FR-POOL-039）。
func (s *Store) LastModelSuccess(ctx context.Context, tokenID int64, model string) (*time.Time, error) {
	var last sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT MAX(last_success_at) FROM model_pool_traffic WHERE token_id=? AND model=?`, tokenID, model).Scan(&last)
	if err != nil {
		return nil, wrap("last model success", err)
	}
	return parseTimePtr(last), nil
}

func (s *Store) AddOriginRead(ctx context.Context, origin, kind string, at time.Time, count int) error {
	if count <= 0 {
		count = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO model_pool_origin_reads(origin, at, kind, request_count) VALUES(?,?,?,?)`,
		origin, FormatTime(at), kind, count)
	return wrap("add origin read", err)
}

func (s *Store) CountOriginReads(ctx context.Context, origin, kind string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(request_count),0) FROM model_pool_origin_reads
		WHERE origin=? AND kind=? AND at >= ?`, origin, kind, FormatTime(since)).Scan(&n)
	return n, wrap("count origin reads", err)
}

func (s *Store) GetGate(ctx context.Context, origin string) (*time.Time, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT next_at FROM model_pool_gates WHERE origin=?`, origin).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, wrap("get gate", err)
	}
	t := parseTime(raw)
	return &t, nil
}

func (s *Store) SetGate(ctx context.Context, origin string, next time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_gates(origin, next_at) VALUES(?,?)
		ON CONFLICT(origin) DO UPDATE SET next_at=excluded.next_at`, origin, FormatTime(next))
	return wrap("set gate", err)
}

func (s *Store) SetAccountBackoff(ctx context.Context, accountID int64, next time.Time, reason string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_account_backoffs(account_id, next_at, reason) VALUES(?,?,?)
		ON CONFLICT(account_id) DO UPDATE SET next_at=excluded.next_at, reason=excluded.reason`,
		accountID, FormatTime(next), reason)
	return wrap("set account backoff", err)
}

func (s *Store) GetAccountBackoff(ctx context.Context, accountID int64) (*time.Time, string, error) {
	var next string
	var reason sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT next_at, reason FROM model_pool_account_backoffs WHERE account_id=?`, accountID).
		Scan(&next, &reason)
	if err == sql.ErrNoRows {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", wrap("get account backoff", err)
	}
	t := parseTime(next)
	return &t, reason.String, nil
}

// ----------------------------- 事件与决策 -----------------------------

// AddProbeEvent 记录一条探测事件（旧记录路径，供 timeline 与兼容调用使用）。
//
// clientProtocol 是可选尾参：普通原生探测为空（历史调用不传），转换链探测传客户端协议 C，
// protocol 列记上游协议 P（plan-m3 §3.3 / §6.1）。
func (s *Store) AddProbeEvent(ctx context.Context, tokenID int64, model, protocol, tier, status string,
	httpStatus int, errorCode, failureClass string, durationMS int64, at time.Time, clientProtocol ...string) (int64, error) {
	client := ""
	if len(clientProtocol) > 0 {
		client = clientProtocol[0]
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_probe_events(token_id, model, protocol, tier, status, http_status, error_code,
			failure_class, duration_ms, at, client_protocol) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		tokenID, model, protocol, tier, status, httpStatus, nullString(errorCode), nullString(failureClass),
		durationMS, FormatTime(at), client)
	if err != nil {
		return 0, wrap("add probe event", err)
	}
	return res.LastInsertId()
}

func (s *Store) AddProbeDecision(ctx context.Context, tokenID int64, decision, reason, tier string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_probe_decisions(token_id, decision, reason, tier, at) VALUES(?,?,?,?,?)`,
		tokenID, decision, nullString(reason), nullString(tier), FormatTime(at))
	return wrap("add probe decision", err)
}

type ProbeEvent struct {
	ID       int64  `json:"id"`
	TokenID  int64  `json:"tokenId"`
	Model    string `json:"model"`
	Protocol string `json:"protocol"`
	// ClientProtocol 仅转换链探测事件有值：protocol 是上游协议 P，ClientProtocol 是客户端协议 C
	// （原生事件为空串，JSON 缺省）。见 plan-m3 §3.3 / §6.2。
	ClientProtocol string    `json:"clientProtocol,omitempty"`
	Tier           string    `json:"tier"`
	Status         string    `json:"status"`
	HTTPStatus     int       `json:"httpStatus"`
	ErrorCode      string    `json:"errorCode,omitempty"`
	FailureClass   string    `json:"failureClass,omitempty"`
	DurationMS     int64     `json:"durationMs"`
	At             time.Time `json:"at"`
}

func (s *Store) ListProbeEvents(ctx context.Context, tokenID int64, limit int) ([]ProbeEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, token_id, model, protocol, tier, status, http_status, error_code, failure_class, duration_ms, at, client_protocol
		FROM model_pool_probe_events WHERE token_id=? ORDER BY id DESC LIMIT ?`, tokenID, limit)
	if err != nil {
		return nil, wrap("list probe events", err)
	}
	defer rows.Close()
	var out []ProbeEvent
	for rows.Next() {
		var e ProbeEvent
		var errCode, failClass sql.NullString
		var at string
		if err := rows.Scan(&e.ID, &e.TokenID, &e.Model, &e.Protocol, &e.Tier, &e.Status, &e.HTTPStatus,
			&errCode, &failClass, &e.DurationMS, &at, &e.ClientProtocol); err != nil {
			return nil, wrap("scan probe event", err)
		}
		e.ErrorCode = errCode.String
		e.FailureClass = failClass.String
		e.At = parseTime(at)
		out = append(out, e)
	}
	return out, wrap("list probe events", rows.Err())
}
