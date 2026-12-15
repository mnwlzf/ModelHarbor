package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// addHistoryAttempt 写一条属于 channelID 的请求 + 尝试（时间可控）。
func addHistoryAttempt(t *testing.T, s *Store, channelID int64, sequence int, startedAt time.Time,
	status string, data domain.AttemptData) int64 {
	t.Helper()
	ctx := context.Background()
	reqID, err := s.CreateRequest(ctx, domain.RequestRecord{
		KeyID: 1, StartedAt: startedAt, Status: status,
		Data: domain.RequestData{Model: data.UpstreamModel, Protocol: data.ClientProtocol},
	})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if err := s.AddAttempt(ctx, domain.Attempt{
		RequestID: reqID, Sequence: sequence, TokenID: 7, ChannelID: channelID,
		Status: status, Data: data,
	}); err != nil {
		t.Fatalf("add attempt: %v", err)
	}
	return reqID
}

func openStatsStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "harbor.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestChannelHistoryStatsOrderAndFilter 覆盖 FR-RT-011：按渠道取最近 N 条，
// started_at DESC、attempt id DESC，并解析 data JSON。
func TestChannelHistoryStatsOrderAndFilter(t *testing.T) {
	store := openStatsStore(t)
	base := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	finished := base.Add(2 * time.Second)

	// 渠道 1：三个请求，时间递增；同一请求两条尝试（id 递增）。
	addHistoryAttempt(t, store, 1, 1, base, "succeeded", domain.AttemptData{
		ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
		UpstreamModel: "gpt-test", HTTPStatus: 200, TTFTMS: 120, FinishedAt: &finished,
	})
	secondReq := addHistoryAttempt(t, store, 1, 1, base.Add(time.Minute), "failed", domain.AttemptData{
		ClientProtocol: domain.ProtocolMessages, UpstreamProtocol: domain.ProtocolChat,
		UpstreamModel: "gpt-test", HTTPStatus: 500, ErrorClass: "upstream_error", Converted: true,
	})
	// 同一请求的第二条尝试：id 更大 → 排在第一条之前。
	addHistoryAttempt(t, store, 1, 2, base.Add(time.Minute), "outcome_unknown", domain.AttemptData{
		ClientProtocol: domain.ProtocolMessages, UpstreamProtocol: domain.ProtocolChat,
		UpstreamModel: "gpt-test", HTTPStatus: 502, ErrorClass: "invalid_response", Converted: true,
	})
	// 渠道 2 的记录不得混入渠道 1。
	addHistoryAttempt(t, store, 2, 1, base.Add(2*time.Minute), "succeeded", domain.AttemptData{
		ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
		UpstreamModel: "gpt-test", TTFTMS: 999,
	})
	_ = secondReq

	stats, err := store.ChannelHistoryStats(context.Background(), 1, 10)
	if err != nil {
		t.Fatalf("history stats: %v", err)
	}
	if len(stats) != 3 {
		t.Fatalf("got %d stats, want 3", len(stats))
	}
	if stats[0].Status != "outcome_unknown" || stats[1].Status != "failed" || stats[2].Status != "succeeded" {
		t.Fatalf("order = %s,%s,%s; want outcome_unknown,failed,succeeded (latest first)",
			stats[0].Status, stats[1].Status, stats[2].Status)
	}
	latest := stats[0]
	if latest.UpstreamProtocol != domain.ProtocolChat || latest.UpstreamModel != "gpt-test" ||
		!latest.Converted || latest.HTTPStatus != 502 || latest.ErrorClass != "invalid_response" {
		t.Fatalf("decoded data wrong: %+v", latest)
	}
	first := stats[2]
	if first.TTFTMS != 120 || first.HTTPStatus != 200 || first.FinishedAt == nil ||
		!first.FinishedAt.Equal(finished) || first.ClientProtocol != domain.ProtocolChat {
		t.Fatalf("decoded succeeded attempt wrong: %+v", first)
	}
	if !first.StartedAt.Equal(base) {
		t.Fatalf("startedAt = %v, want %v", first.StartedAt, base)
	}

	// limit 生效：只取最近 2 条。
	limited, err := store.ChannelHistoryStats(context.Background(), 1, 2)
	if err != nil {
		t.Fatalf("history stats limited: %v", err)
	}
	if len(limited) != 2 || limited[0].Status != "outcome_unknown" || limited[1].Status != "failed" {
		t.Fatalf("limit=2 wrong: %+v", limited)
	}

	// limit<=0 取默认值（不报错、不返回 nil 切片）。
	all, err := store.ChannelHistoryStats(context.Background(), 1, 0)
	if err != nil {
		t.Fatalf("history stats default limit: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("default limit got %d, want 3", len(all))
	}

	// 无记录的渠道返回空切片。
	empty, err := store.ChannelHistoryStats(context.Background(), 99, 10)
	if err != nil {
		t.Fatalf("history stats empty: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty channel got %d stats, want 0", len(empty))
	}
}

// TestChannelHistoryStatsDefaultLimit 验证默认 limit=50（FR-RT-011）。
func TestChannelHistoryStatsDefaultLimit(t *testing.T) {
	store := openStatsStore(t)
	base := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 60; i++ {
		addHistoryAttempt(t, store, 1, 1, base.Add(time.Duration(i)*time.Second), "succeeded",
			domain.AttemptData{UpstreamModel: "gpt-test", UpstreamProtocol: domain.ProtocolChat})
	}
	stats, err := store.ChannelHistoryStats(context.Background(), 1, 0)
	if err != nil {
		t.Fatalf("history stats: %v", err)
	}
	if len(stats) != ChannelHistoryLimitDefault {
		t.Fatalf("default limit got %d, want %d", len(stats), ChannelHistoryLimitDefault)
	}
	// 最近一条排最前（第 60 条，i=59）。
	latest := stats[0]
	if !latest.StartedAt.Equal(base.Add(59 * time.Second)) {
		t.Fatalf("latest startedAt = %v, want %v", latest.StartedAt, base.Add(59*time.Second))
	}
}
