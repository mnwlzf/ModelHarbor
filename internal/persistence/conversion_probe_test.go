package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// seedToken 建 site/account/token 三件套（model_pool_conversion_probes 对 token 有外键）。
func seedToken(t *testing.T, s *Store, name string) domain.UpstreamToken {
	t.Helper()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{
		Name: "site-" + name, Platform: domain.PlatformSub2API, BaseURL: "http://127.0.0.1:1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "acct-" + name, Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	token, err := s.CreateToken(ctx, domain.UpstreamToken{AccountID: account.ID, Name: "key-" + name, Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	return token
}

// TestConversionProbeEnsureDoesNotOverwrite 覆盖 plan-m3 §3.2 / FR-POOL-024：
// 排期只补缺（Ensure 存在则不覆盖），已有探测状态、退避时间与失败计数不能被排期抹平。
func TestConversionProbeEnsureDoesNotOverwrite(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	token := seedToken(t, s, "a")
	now := time.Date(2026, 12, 15, 10, 0, 0, 123456789, time.UTC)
	next := now.Add(24 * time.Hour)

	// 第一次排期：新增 pending。
	inserted, err := s.EnsureConversionProbe(ctx, domain.ConversionProbe{
		TokenID: token.ID, Model: "gpt-x", ClientProtocol: domain.ProtocolMessages,
		UpstreamProtocol: domain.ProtocolChat,
	})
	if err != nil || !inserted {
		t.Fatalf("first ensure inserted=%v err=%v, want inserted", inserted, err)
	}
	rows, err := s.ListConversionProbesByToken(ctx, token.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %v err=%v", rows, err)
	}
	if rows[0].Status != domain.ConversionProbePending || rows[0].TestedAt != nil || rows[0].NextAt != nil || rows[0].FailCount != 0 {
		t.Fatalf("new row = %+v, want empty pending", rows[0])
	}

	// 写入一次失败结果后再次排期：不得覆盖状态/时间/失败计数。
	if err := s.UpsertConversionProbe(ctx, domain.ConversionProbe{
		TokenID: token.ID, Model: "gpt-x", ClientProtocol: domain.ProtocolMessages,
		UpstreamProtocol: domain.ProtocolChat, Status: domain.ConversionProbeFailed,
		TestedAt: &now, NextAt: &next, FailCount: 3, ErrorCode: "upstream_bad_request",
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	inserted, err = s.EnsureConversionProbe(ctx, domain.ConversionProbe{
		TokenID: token.ID, Model: "gpt-x", ClientProtocol: domain.ProtocolMessages,
		UpstreamProtocol: domain.ProtocolChat, Status: domain.ConversionProbePending,
	})
	if err != nil || inserted {
		t.Fatalf("second ensure inserted=%v err=%v, want no-op", inserted, err)
	}
	rows, err = s.ListConversionProbesByToken(ctx, token.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows after ensure = %v err=%v", rows, err)
	}
	got := rows[0]
	if got.Status != domain.ConversionProbeFailed || got.FailCount != 3 || got.ErrorCode != "upstream_bad_request" {
		t.Fatalf("ensure overwrote existing row: %+v", got)
	}
	if got.TestedAt == nil || !got.TestedAt.Equal(now) {
		t.Fatalf("tested_at = %v, want %v (UTC RFC3339Nano round-trip)", got.TestedAt, now)
	}
	if got.NextAt == nil || !got.NextAt.Equal(next) {
		t.Fatalf("next_at = %v, want %v", got.NextAt, next)
	}
}

// TestConversionProbeUpsertAndList 覆盖转换探测行的写入、按 Key 读取、全量读取与删除。
func TestConversionProbeUpsertAndList(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	tokenA := seedToken(t, s, "a")
	tokenB := seedToken(t, s, "b")
	now := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	next := now.Add(24 * time.Hour)

	// 两条链：messages→chat（通过）与 gemini→chat（失败）。
	if err := s.UpsertConversionProbe(ctx, domain.ConversionProbe{
		TokenID: tokenA.ID, Model: "m1", ClientProtocol: domain.ProtocolMessages, UpstreamProtocol: domain.ProtocolChat,
		Status: domain.ConversionProbePassed, TestedAt: &now,
	}); err != nil {
		t.Fatalf("upsert passed: %v", err)
	}
	if err := s.UpsertConversionProbe(ctx, domain.ConversionProbe{
		TokenID: tokenA.ID, Model: "m1", ClientProtocol: domain.ProtocolGemini, UpstreamProtocol: domain.ProtocolChat,
		Status: domain.ConversionProbeFailed, TestedAt: &now, NextAt: &next, FailCount: 1, ErrorCode: "upstream_model_not_found",
	}); err != nil {
		t.Fatalf("upsert failed: %v", err)
	}
	if err := s.UpsertConversionProbe(ctx, domain.ConversionProbe{
		TokenID: tokenB.ID, Model: "m2", ClientProtocol: domain.ProtocolResponses, UpstreamProtocol: domain.ProtocolMessages,
		Status: domain.ConversionProbePending,
	}); err != nil {
		t.Fatalf("upsert pending: %v", err)
	}

	aRows, err := s.ListConversionProbesByToken(ctx, tokenA.ID)
	if err != nil || len(aRows) != 2 {
		t.Fatalf("token A rows = %v err=%v, want 2", aRows, err)
	}
	// 排序：model, client_protocol, upstream_protocol。
	if aRows[0].ClientProtocol != domain.ProtocolGemini || aRows[1].ClientProtocol != domain.ProtocolMessages {
		t.Fatalf("rows not sorted by client protocol: %+v", aRows)
	}
	if aRows[0].Status != domain.ConversionProbeFailed || aRows[0].ErrorCode != "upstream_model_not_found" ||
		aRows[0].FailCount != 1 || aRows[0].NextAt == nil || !aRows[0].NextAt.Equal(next) {
		t.Fatalf("failed row = %+v", aRows[0])
	}
	if aRows[1].Status != domain.ConversionProbePassed || aRows[1].TestedAt == nil || !aRows[1].TestedAt.Equal(now) {
		t.Fatalf("passed row = %+v", aRows[1])
	}

	all, err := s.ListAllConversionProbes(ctx)
	if err != nil || len(all) != 3 {
		t.Fatalf("all conversion probes = %v err=%v, want 3", all, err)
	}
	if all[0].TokenID != tokenA.ID || all[2].TokenID != tokenB.ID {
		t.Fatalf("list all not ordered by token: %+v", all)
	}

	// Upsert 同主键覆盖结果（失败 → 通过清空 error/next）。
	if err := s.UpsertConversionProbe(ctx, domain.ConversionProbe{
		TokenID: tokenA.ID, Model: "m1", ClientProtocol: domain.ProtocolGemini, UpstreamProtocol: domain.ProtocolChat,
		Status: domain.ConversionProbePassed, TestedAt: &now,
	}); err != nil {
		t.Fatalf("upsert overwrite: %v", err)
	}
	got, err := s.ListConversionProbesByToken(ctx, tokenA.ID)
	if err != nil {
		t.Fatalf("list after overwrite: %v", err)
	}
	for _, row := range got {
		if row.ClientProtocol == domain.ProtocolGemini {
			if row.Status != domain.ConversionProbePassed || row.ErrorCode != "" || row.NextAt != nil || row.FailCount != 0 {
				t.Fatalf("overwritten row = %+v, want clean passed", row)
			}
		}
	}

	// 删除单条与按 Key/模型清空。
	if err := s.DeleteConversionProbe(ctx, tokenA.ID, "m1", domain.ProtocolGemini, domain.ProtocolChat); err != nil {
		t.Fatalf("delete one: %v", err)
	}
	aRows, _ = s.ListConversionProbesByToken(ctx, tokenA.ID)
	if len(aRows) != 1 {
		t.Fatalf("after delete one: %d rows", len(aRows))
	}
	if err := s.DeleteConversionProbesByModel(ctx, tokenA.ID, "m1"); err != nil {
		t.Fatalf("delete by model: %v", err)
	}
	aRows, _ = s.ListConversionProbesByToken(ctx, tokenA.ID)
	if len(aRows) != 0 {
		t.Fatalf("after delete by model: %d rows", len(aRows))
	}
	if err := s.DeleteConversionProbesByToken(ctx, tokenB.ID); err != nil {
		t.Fatalf("delete by token: %v", err)
	}
	if all, _ := s.ListAllConversionProbes(ctx); len(all) != 0 {
		t.Fatalf("all rows should be gone: %+v", all)
	}
}

// TestProbeEventsClientProtocol 覆盖 plan-m3 §3.3 / §6.1：model_pool_probe_events.client_protocol
// 的读写——原生事件为空串，转换探测事件 protocol 记上游协议 P、client_protocol 记客户端协议 C。
func TestProbeEventsClientProtocol(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	token := seedToken(t, s, "a")
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	// 1) 旧入口（AddProbeEvent）：原生事件不传 clientProtocol → 空串。
	if _, err := s.AddProbeEvent(ctx, token.ID, "m1", domain.ProtocolChat, "discovery",
		domain.ProbePassed, 200, "", "none", 10, now); err != nil {
		t.Fatalf("add native event: %v", err)
	}
	// 2) 旧入口带客户端协议：转换探测事件。
	if _, err := s.AddProbeEvent(ctx, token.ID, "m1", domain.ProtocolChat, "discovery",
		domain.ProbePassed, 200, "", "none", 11, now.Add(time.Second), domain.ProtocolMessages); err != nil {
		t.Fatalf("add conversion event: %v", err)
	}
	// 3) 计费事件入口（新记录路径）。
	if _, err := s.AddProbeBillingEvent(ctx, ProbeBillingEvent{
		TokenID: token.ID, AccountID: token.AccountID, Model: "m1",
		Protocol: domain.ProtocolChat, ClientProtocol: domain.ProtocolMessages,
		Tier: "discovery", Status: domain.ProbePassed, HTTPStatus: 200,
		DurationMS: 12, At: now.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("add billing event: %v", err)
	}

	events, err := s.ListProbeEvents(ctx, token.ID, 10)
	if err != nil {
		t.Fatalf("list probe events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	// ListProbeEvents 按 id 倒序：计费事件（最新）→ 转换事件 → 原生事件。
	if events[0].ClientProtocol != domain.ProtocolMessages || events[0].Protocol != domain.ProtocolChat {
		t.Fatalf("billing event client_protocol = %q/%q, want messages/chat", events[0].ClientProtocol, events[0].Protocol)
	}
	if events[1].ClientProtocol != domain.ProtocolMessages || events[1].Protocol != domain.ProtocolChat {
		t.Fatalf("conversion event client_protocol = %q/%q, want messages/chat", events[1].ClientProtocol, events[1].Protocol)
	}
	if events[2].ClientProtocol != "" {
		t.Fatalf("native event client_protocol = %q, want empty", events[2].ClientProtocol)
	}

	rows, err := s.ListProbeBillingEvents(ctx, token.ID, 10)
	if err != nil {
		t.Fatalf("list billing events: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("billing rows = %d, want 3", len(rows))
	}
	if rows[0].ClientProtocol != domain.ProtocolMessages || rows[1].ClientProtocol != domain.ProtocolMessages {
		t.Fatalf("billing rows client_protocol = %q/%q, want messages/messages", rows[0].ClientProtocol, rows[1].ClientProtocol)
	}
	if rows[2].ClientProtocol != "" {
		t.Fatalf("native billing row client_protocol = %q, want empty", rows[2].ClientProtocol)
	}
}

// TestProbeResetClearsConversionQueue 覆盖 FR-POOL-033：人工重新探测清空支持结论时，
// 转换探测队列也必须清空，否则旧的 passed/failed 行会让 Maintain 不再重新排期。
func TestProbeResetClearsConversionQueue(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	token := seedToken(t, s, "a")
	now := time.Now().UTC()

	if err := s.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
		TokenID: token.ID, Model: "m1", ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
		Feature: "basic", Status: domain.SupportSupported, TestedAt: now,
		ValidUntil: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), Source: "probe", SiteID: 1,
	}); err != nil {
		t.Fatalf("upsert evidence: %v", err)
	}
	if err := s.UpsertConversionProbe(ctx, domain.ConversionProbe{
		TokenID: token.ID, Model: "m1", ClientProtocol: domain.ProtocolMessages, UpstreamProtocol: domain.ProtocolChat,
		Status: domain.ConversionProbePassed, TestedAt: &now,
	}); err != nil {
		t.Fatalf("upsert conversion probe: %v", err)
	}
	if err := s.DeleteProbesByToken(ctx, token.ID); err != nil {
		t.Fatalf("delete probes by token: %v", err)
	}
	if rows, _ := s.ListConversionProbesByToken(ctx, token.ID); len(rows) != 0 {
		t.Fatalf("probe reset must clear conversion probes: %+v", rows)
	}
	if evidence, _ := s.ListProtocolEvidence(ctx, token.ID); len(evidence) != 0 {
		t.Fatalf("probe reset must clear protocol evidence: %+v", evidence)
	}

	// 按模型删除同理。
	if err := s.UpsertConversionProbe(ctx, domain.ConversionProbe{
		TokenID: token.ID, Model: "m2", ClientProtocol: domain.ProtocolMessages, UpstreamProtocol: domain.ProtocolChat,
		Status: domain.ConversionProbePending,
	}); err != nil {
		t.Fatalf("upsert conversion probe 2: %v", err)
	}
	if err := s.DeleteProbesByModel(ctx, token.ID, "m2"); err != nil {
		t.Fatalf("delete probes by model: %v", err)
	}
	if rows, _ := s.ListConversionProbesByToken(ctx, token.ID); len(rows) != 0 {
		t.Fatalf("delete by model must clear conversion probes: %+v", rows)
	}
}
