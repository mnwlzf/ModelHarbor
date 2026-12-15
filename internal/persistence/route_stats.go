package persistence

import (
	"context"
	"time"

	"modelharbor/internal/domain"
)

// ChannelHistoryLimitDefault 是策略统计读取的最近尝试条数（FR-RT-011）。
const ChannelHistoryLimitDefault = 50

// channelHistoryLimitMax 防止调用方传入过大 limit 拖慢规划；规划器只用默认值。
const channelHistoryLimitMax = 500

// ChannelHistoryStat 是某渠道一条历史尝试的统计事实（FR-RT-011 / FR-RT-032）。
//
// 字段来自 proxy_attempts 行（status/channel/token）与 proxy_attempts.data 的
// AttemptData JSON（协议、上游模型、HTTP 状态、错误分类、首响应时间、结束时间）；
// data 在 Go 侧解析，SQL 不解析 JSON（与 request.go 的既有做法一致，见 DEC-006）。
type ChannelHistoryStat struct {
	AttemptID        int64
	RequestID        int64
	ChannelID        int64
	TokenID          int64
	Status           string
	ClientProtocol   string
	UpstreamProtocol string
	UpstreamModel    string
	Converted        bool
	HTTPStatus       int
	ErrorClass       string
	TTFTMS           int64
	// StartedAt 是所属请求的开始时间（proxy_requests.started_at）；排序也按它。
	StartedAt time.Time
	// FinishedAt 来自尝试数据；未发往上游的本地失败没有结束时间（nil，不补零）。
	FinishedAt *time.Time
}

// ChannelHistoryStats 返回该渠道最近 limit 条尝试（FR-RT-011）：
// proxy_attempts 联合 proxy_requests，按 started_at DESC、attempt id DESC 取数并解析 data。
// limit <= 0 取默认 50。
func (s *Store) ChannelHistoryStats(ctx context.Context, channelID int64, limit int) ([]ChannelHistoryStat, error) {
	if limit <= 0 {
		limit = ChannelHistoryLimitDefault
	}
	if limit > channelHistoryLimitMax {
		limit = channelHistoryLimitMax
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.request_id, a.channel_id, COALESCE(a.token_id, 0), a.status, r.started_at, a.data
		FROM proxy_attempts a
		JOIN proxy_requests r ON r.id = a.request_id
		WHERE a.channel_id = ?
		ORDER BY r.started_at DESC, a.id DESC
		LIMIT ?`, channelID, limit)
	if err != nil {
		return nil, wrap("history stats", err)
	}
	defer rows.Close()
	out := make([]ChannelHistoryStat, 0, limit)
	for rows.Next() {
		var stat ChannelHistoryStat
		var started, raw string
		if err := rows.Scan(&stat.AttemptID, &stat.RequestID, &stat.ChannelID, &stat.TokenID,
			&stat.Status, &started, &raw); err != nil {
			return nil, wrap("scan history stats", err)
		}
		stat.StartedAt = parseTime(started)
		var data domain.AttemptData
		if err := decodeJSON(raw, &data); err != nil {
			return nil, wrap("decode history stats", err)
		}
		stat.ClientProtocol = data.ClientProtocol
		stat.UpstreamProtocol = data.UpstreamProtocol
		stat.UpstreamModel = data.UpstreamModel
		stat.Converted = data.Converted
		stat.HTTPStatus = data.HTTPStatus
		stat.ErrorClass = data.ErrorClass
		stat.TTFTMS = data.TTFTMS
		stat.FinishedAt = data.FinishedAt
		out = append(out, stat)
	}
	return out, wrap("history stats", rows.Err())
}
