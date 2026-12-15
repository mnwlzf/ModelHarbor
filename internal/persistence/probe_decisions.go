package persistence

import (
	"context"
	"database/sql"
	"time"

	"modelharbor/internal/domain"
)

// ListProbeDecisions 读取本地探测决策只读视图（FR-POOL-022/034），供
// /api/v1/admin/probe-flow/{overview,timeline} 使用；不访问上游、无副作用。
//
// 只返回 at >= since 的决策，按 (at DESC, id DESC) 排序；limit <= 0 时用默认 50，
// 上限 500。空结果返回非 nil 空切片，调用方与 JSON 序列化无需区分 nil。
// reason/tier 在表中可空，读取时统一还原为空字符串。
//
// at 以 UTC RFC3339Nano 文本存储（FormatTime 会裁掉小数尾零，导致同一秒内文本长度
// 不同），因此窗口比较与排序用 julianday() 按时刻而非原始字符串，毫秒以下相同时刻
// 再由 id DESC 稳定决胜；语义仍是 at >= since、按 at 倒序。
func (s *Store) ListProbeDecisions(ctx context.Context, since time.Time, limit int) ([]domain.ProbeDecision, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, token_id, decision, reason, tier, at
		FROM model_pool_probe_decisions
		WHERE julianday(at) >= julianday(?)
		ORDER BY julianday(at) DESC, id DESC
		LIMIT ?`, FormatTime(since), limit)
	if err != nil {
		return nil, wrap("list probe decisions", err)
	}
	defer rows.Close()
	out := make([]domain.ProbeDecision, 0, limit)
	for rows.Next() {
		var (
			id           int64
			d            domain.ProbeDecision
			reason, tier sql.NullString
			at           string
		)
		if err := rows.Scan(&id, &d.TokenID, &d.Decision, &reason, &tier, &at); err != nil {
			return nil, wrap("scan probe decision", err)
		}
		d.Reason = reason.String
		d.Tier = tier.String
		d.At = parseTime(at)
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list probe decisions", err)
	}
	return out, nil
}
