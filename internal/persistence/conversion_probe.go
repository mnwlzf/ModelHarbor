package persistence

import (
	"context"
	"database/sql"

	"modelharbor/internal/domain"
)

// 本文件是 model_pool_conversion_probes 的持久层读写（docs/plan-m3.md §3.2/§6.1；
// MH-SPEC-04 FR-POOL-024/025、MH-SPEC-06 FR-PROTO-013）：
//
//   - 一行 = 一条待验证的转换链 (token, model, client_protocol, upstream_protocol)；
//   - 排期只在路由 allowConversion=true 且上游协议原生已证、客户端协议无原生支持时发生（maintain.go）；
//   - 时间统一 UTC RFC3339Nano（与 model_pool_probes / protocol_evidence 同一口径）。

const conversionProbeColumns = `token_id, model, client_protocol, upstream_protocol, status,
	tested_at, next_at, fail_count, error_code`

func scanConversionProbe(row rowScanner) (domain.ConversionProbe, error) {
	var (
		p            domain.ConversionProbe
		tested, next sql.NullString
		errorCode    sql.NullString
	)
	if err := row.Scan(&p.TokenID, &p.Model, &p.ClientProtocol, &p.UpstreamProtocol, &p.Status,
		&tested, &next, &p.FailCount, &errorCode); err != nil {
		return p, wrap("scan conversion probe", err)
	}
	p.TestedAt = parseTimePtr(tested)
	p.NextAt = parseTimePtr(next)
	p.ErrorCode = errorCode.String
	return p, nil
}

// EnsureConversionProbe 在 (token, model, client_protocol, upstream_protocol) 不存在时插入一行
// pending；已存在则**不覆盖**（探测结果、退避时间与 fail_count 都是既有状态，见 plan-m3 §3.2）。
// 返回是否新插入了一行。
func (s *Store) EnsureConversionProbe(ctx context.Context, p domain.ConversionProbe) (bool, error) {
	if p.Status == "" {
		p.Status = domain.ConversionProbePending
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_conversion_probes(token_id, model, client_protocol, upstream_protocol, status,
			tested_at, next_at, fail_count, error_code)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(token_id, model, client_protocol, upstream_protocol) DO NOTHING`,
		p.TokenID, p.Model, p.ClientProtocol, p.UpstreamProtocol, p.Status,
		nullTime(p.TestedAt), nullTime(p.NextAt), p.FailCount, nullString(p.ErrorCode))
	if err != nil {
		return false, wrap("ensure conversion probe", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrap("ensure conversion probe rows", err)
	}
	return n > 0, nil
}

// UpsertConversionProbe 写入一次转换探测的结果（状态、时间、失败计数与错误码）。
func (s *Store) UpsertConversionProbe(ctx context.Context, p domain.ConversionProbe) error {
	if p.Status == "" {
		p.Status = domain.ConversionProbePending
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_conversion_probes(token_id, model, client_protocol, upstream_protocol, status,
			tested_at, next_at, fail_count, error_code)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(token_id, model, client_protocol, upstream_protocol) DO UPDATE SET
			status=excluded.status, tested_at=excluded.tested_at, next_at=excluded.next_at,
			fail_count=excluded.fail_count, error_code=excluded.error_code`,
		p.TokenID, p.Model, p.ClientProtocol, p.UpstreamProtocol, p.Status,
		nullTime(p.TestedAt), nullTime(p.NextAt), p.FailCount, nullString(p.ErrorCode))
	return wrap("upsert conversion probe", err)
}

// ListConversionProbesByToken 读取某 Key 的全部转换探测行（按模型、客户端协议、上游协议排序）。
func (s *Store) ListConversionProbesByToken(ctx context.Context, tokenID int64) ([]domain.ConversionProbe, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+conversionProbeColumns+`
		FROM model_pool_conversion_probes WHERE token_id=?
		ORDER BY model, client_protocol, upstream_protocol`, tokenID)
	if err != nil {
		return nil, wrap("list conversion probes", err)
	}
	defer rows.Close()
	var out []domain.ConversionProbe
	for rows.Next() {
		p, err := scanConversionProbe(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, wrap("list conversion probes", rows.Err())
}

// ListAllConversionProbes 读取全部转换探测行，供 /probe-flow/overview 统计（FR-POOL-035 只读本地记录）。
func (s *Store) ListAllConversionProbes(ctx context.Context) ([]domain.ConversionProbe, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+conversionProbeColumns+`
		FROM model_pool_conversion_probes
		ORDER BY token_id, model, client_protocol, upstream_protocol`)
	if err != nil {
		return nil, wrap("list all conversion probes", err)
	}
	defer rows.Close()
	var out []domain.ConversionProbe
	for rows.Next() {
		p, err := scanConversionProbe(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, wrap("list all conversion probes", rows.Err())
}

// DeleteConversionProbe 删除一条转换探测行（人工重置/测试用；不删转换证据）。
func (s *Store) DeleteConversionProbe(ctx context.Context, tokenID int64, model, clientProtocol, upstreamProtocol string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM model_pool_conversion_probes
		WHERE token_id=? AND model=? AND client_protocol=? AND upstream_protocol=?`,
		tokenID, model, clientProtocol, upstreamProtocol)
	return wrap("delete conversion probe", err)
}

// DeleteConversionProbesByToken 清空某 Key 的转换探测队列（probe-reset 与模型删除时调用）。
// 证据行由调用方一并清理（见 probe.go 的 DeleteProbesByToken/DeleteProbesByModel）。
func (s *Store) DeleteConversionProbesByToken(ctx context.Context, tokenID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM model_pool_conversion_probes WHERE token_id=?`, tokenID)
	return wrap("delete conversion probes", err)
}

// DeleteConversionProbesByModel 清空某 Key 某模型的转换探测队列。
func (s *Store) DeleteConversionProbesByModel(ctx context.Context, tokenID int64, model string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM model_pool_conversion_probes WHERE token_id=? AND model=?`, tokenID, model)
	return wrap("delete model conversion probes", err)
}
