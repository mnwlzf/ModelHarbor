package persistence

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

// openProbeEventStore opens a database at a fixed path so a test can prove that
// a second Open() over the same file is harmless.
func openProbeEventStore(t *testing.T, path string) *Store {
	t.Helper()
	v, _ := secure.New(make([]byte, 32))
	s, err := Open(path, v)
	require.NoError(t, err)
	return s
}

func countProbeRows(t *testing.T, s *Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, s.DB.QueryRow(query, args...).Scan(&n))
	return n
}

// The migration list runs on every start, so creating the history tables twice
// must be a no-op and must keep the rows written by the first run.
func TestProbeHistoryMigrationsAreRepeatable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe-history.db")
	first := openProbeEventStore(t, path)
	ctx := context.Background()
	_, err := first.RecordProbeEvent(ctx, ProbeEvent{TokenID: 1, Model: "m", Tier: "bootstrap", Status: "passed", StartedAt: 1})
	require.NoError(t, err)
	var events, decisions, indexes int
	require.NoError(t, first.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='model_pool_probe_events'`).Scan(&events))
	require.NoError(t, first.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='model_pool_probe_decisions'`).Scan(&decisions))
	require.NoError(t, first.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name LIKE 'idx_mpp%'`).Scan(&indexes))
	require.Equal(t, 1, events)
	require.Equal(t, 1, decisions)
	require.Equal(t, 6, indexes, "four event indexes and two decision indexes")
	require.NoError(t, first.DB.Close())

	second := openProbeEventStore(t, path)
	defer second.DB.Close()
	require.Equal(t, int64(1), countProbeRows(t, second, `SELECT COUNT(*) FROM model_pool_probe_events`), "reopening must not drop history")
	require.NoError(t, second.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name LIKE 'idx_mpp%'`).Scan(&indexes))
	require.Equal(t, 6, indexes, "indexes must not be created twice")
	// Contract §3.3: the probe rows carry the scheduler's plan and last event.
	for _, column := range []string{"due_at", "last_event_id"} {
		var n int
		require.NoError(t, second.DB.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('model_pool_probes') WHERE name=?`, column).Scan(&n))
		require.Equal(t, 1, n, column)
	}
}

func TestProbeEventPersistsEveryContractField(t *testing.T) {
	s, site, account, token, _ := modelStore(t)
	ctx := context.Background()
	started := time.Now().Unix()
	ev := ProbeEvent{
		SiteID: site, AccountID: account, TokenID: token,
		Model: "gpt-5.6", UpstreamProtocol: "chat", ClientProtocol: "messages", Feature: "tools",
		Tier: "revalidation", Status: "failed",
		StartedAt: started, FinishedAt: started + 2,
		HTTPStatus: 402, ErrorCode: "billing_required", FailureClass: "account",
		DurationMS: 820, RequestBytes: 120, ResponseBytes: 300,
		StateBefore: "probe_required", StateAfter: "blocked",
		Detail: `{"request":{"stream":false}}`, VisitID: 9,
	}
	id, err := s.RecordProbeEvent(ctx, ev)
	require.NoError(t, err)
	require.Positive(t, id)
	var got ProbeEvent
	require.NoError(t, s.DB.QueryRow(`SELECT site_id,account_id,token_id,model,upstream_protocol,client_protocol,feature,tier,started_at,finished_at,status,http_status,error_code,failure_class,duration_ms,request_bytes,response_bytes,state_before,state_after,detail,visit_id FROM model_pool_probe_events WHERE id=?`, id).
		Scan(&got.SiteID, &got.AccountID, &got.TokenID, &got.Model, &got.UpstreamProtocol, &got.ClientProtocol, &got.Feature, &got.Tier, &got.StartedAt, &got.FinishedAt, &got.Status, &got.HTTPStatus, &got.ErrorCode, &got.FailureClass, &got.DurationMS, &got.RequestBytes, &got.ResponseBytes, &got.StateBefore, &got.StateAfter, &got.Detail, &got.VisitID))
	require.Equal(t, ev, got)
}

// The detail summary is diagnostic metadata: an oversized payload is clamped so
// the event itself (which carries the verdict) is never lost.
func TestProbeEventDetailIsClamped(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	id, err := s.RecordProbeEvent(ctx, ProbeEvent{TokenID: token, Detail: strings.Repeat("a", MaxProbeEventDetailBytes*2)})
	require.NoError(t, err)
	var detail string
	require.NoError(t, s.DB.QueryRow(`SELECT detail FROM model_pool_probe_events WHERE id=?`, id).Scan(&detail))
	require.Len(t, detail, MaxProbeEventDetailBytes)

	// A multi-byte payload must be cut on a character boundary, not mid rune.
	_, err = s.RecordProbeEvent(ctx, ProbeEvent{TokenID: token, Detail: strings.Repeat("探", MaxProbeEventDetailBytes)})
	require.NoError(t, err)
	require.NoError(t, s.DB.QueryRow(`SELECT detail FROM model_pool_probe_events WHERE token_id=? ORDER BY id DESC LIMIT 1`, token).Scan(&detail))
	require.LessOrEqual(t, len(detail), MaxProbeEventDetailBytes)
	require.True(t, utf8.ValidString(detail))
}

// A key that keeps reporting the same blocked reason must not grow the timeline:
// one row whose timestamp and queue length follow the latest observation.
func TestProbeDecisionDeduplicatesSteadyState(t *testing.T) {
	s, site, account, token, _ := modelStore(t)
	ctx := context.Background()
	base := time.Now().Unix()
	for i := int64(0); i < 3; i++ {
		require.NoError(t, s.RecordProbeDecision(ctx, ProbeDecision{
			SiteID: site, AccountID: account, TokenID: token,
			At: base + i*60, Decision: "skipped", Reason: "not_due", Tier: "revalidation",
			QueueLen: 3 + i, DiscoveryUsed: 4, RevalidationUsed: 1, NextActionAt: base + 600,
		}))
	}
	require.Equal(t, int64(1), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_decisions WHERE token_id=?`, token))
	var at, queueLen, nextActionAt, discoveryUsed int64
	require.NoError(t, s.DB.QueryRow(`SELECT at,queue_len,next_action_at,discovery_used FROM model_pool_probe_decisions WHERE token_id=?`, token).Scan(&at, &queueLen, &nextActionAt, &discoveryUsed))
	require.Equal(t, base+120, at, "the row must carry the newest timestamp")
	require.Equal(t, int64(5), queueLen)
	require.Equal(t, base+600, nextActionAt)
	// Contract §3.2 moves only at/queue_len/next_action_at; the counters stay
	// with the observation that created the row.
	require.Equal(t, int64(4), discoveryUsed)

	// A stale report from the other maintenance lane keeps the row and its
	// timestamp, so the timeline never moves backwards.
	require.NoError(t, s.RecordProbeDecision(ctx, ProbeDecision{TokenID: token, At: base - 600, Decision: "skipped", Reason: "not_due", Tier: "revalidation", QueueLen: 9}))
	require.Equal(t, int64(1), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_decisions WHERE token_id=?`, token))
	require.NoError(t, s.DB.QueryRow(`SELECT at,queue_len FROM model_pool_probe_decisions WHERE token_id=?`, token).Scan(&at, &queueLen))
	require.Equal(t, base+120, at)
	require.Equal(t, int64(9), queueLen, "the newest queue length still refreshes")
}

func TestProbeDecisionNewReasonAppendsRow(t *testing.T) {
	s, _, _, token, other := modelStore(t)
	ctx := context.Background()
	base := time.Now().Unix()
	require.NoError(t, s.RecordProbeDecision(ctx, ProbeDecision{TokenID: token, At: base, Decision: "skipped", Reason: "not_due", Tier: "revalidation"}))
	require.NoError(t, s.RecordProbeDecision(ctx, ProbeDecision{TokenID: token, At: base + 60, Decision: "skipped", Reason: "backoff", Tier: "revalidation"}))
	require.Equal(t, int64(2), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_decisions WHERE token_id=?`, token))

	var latest, reason string
	require.NoError(t, s.DB.QueryRow(`SELECT decision,reason FROM model_pool_probe_decisions WHERE token_id=? ORDER BY at DESC,id DESC LIMIT 1`, token).Scan(&latest, &reason))
	require.Equal(t, "skipped", latest)
	require.Equal(t, "backoff", reason, "the newest decision must stay readable")

	// Deduplication is per key: the same reason on another key is its own row.
	require.NoError(t, s.RecordProbeDecision(ctx, ProbeDecision{TokenID: other, At: base + 60, Decision: "skipped", Reason: "backoff", Tier: "revalidation"}))
	require.Equal(t, int64(1), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_decisions WHERE token_id=?`, other))
}

// Retention is a policy, not a constant: the same history must survive a long
// window and disappear under a short one.
func TestPruneProbeHistoryFollowsRetention(t *testing.T) {
	s, site, account, token, other := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	day := 24 * time.Hour
	for _, item := range []struct {
		token int64
		ago   time.Duration
	}{{token, 8 * day}, {token, 30 * time.Hour}, {other, 10 * time.Hour}} {
		_, err := s.RecordProbeEvent(ctx, ProbeEvent{SiteID: site, AccountID: account, TokenID: item.token, Model: "m", StartedAt: now.Add(-item.ago).Unix()})
		require.NoError(t, err)
	}
	require.NoError(t, s.RecordProbeDecision(ctx, ProbeDecision{TokenID: token, At: now.Add(-8 * day).Unix(), Decision: "skipped", Reason: "not_due", Tier: "revalidation"}))
	require.NoError(t, s.RecordProbeDecision(ctx, ProbeDecision{TokenID: other, At: now.Add(-30 * time.Hour).Unix(), Decision: "skipped", Reason: "not_due", Tier: "revalidation"}))
	require.NoError(t, s.RecordProbeDecision(ctx, ProbeDecision{TokenID: token, At: now.Add(-10 * time.Hour).Unix(), Decision: "skipped", Reason: "backoff", Tier: "revalidation"}))

	events, decisions, err := s.PruneProbeHistory(ctx, now, 168, 168)
	require.NoError(t, err)
	require.Equal(t, int64(1), events, "only the eight-day-old event is outside a seven-day window")
	require.Equal(t, int64(1), decisions)
	require.Equal(t, int64(2), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_events`))
	require.Equal(t, int64(2), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_decisions`))

	events, decisions, err = s.PruneProbeHistory(ctx, now, 24, 24)
	require.NoError(t, err)
	require.Equal(t, int64(1), events, "a one-day window also removes the thirty-hour-old event")
	require.Equal(t, int64(1), decisions)
	require.Equal(t, int64(1), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_events`), "the ten-hour-old event stays")
	require.Equal(t, int64(1), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_decisions`))
}

// The maintenance tick runs every 15 seconds; cleanup must honour its own
// interval instead of deleting on every pass.
func TestMaybePruneProbeHistoryIsThrottled(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	s.SetProbeRetention(ProbeRetention{EventHours: 168, DecisionHours: 168, PruneInterval: time.Hour})
	now := time.Now()
	_, _, pruned, err := s.MaybePruneProbeHistory(ctx, now)
	require.NoError(t, err)
	require.True(t, pruned, "the first pass always runs")

	_, err = s.RecordProbeEvent(ctx, ProbeEvent{TokenID: token, StartedAt: now.Add(-8 * 24 * time.Hour).Unix()})
	require.NoError(t, err)
	_, _, pruned, err = s.MaybePruneProbeHistory(ctx, now.Add(2*time.Minute))
	require.NoError(t, err)
	require.False(t, pruned, "a pass inside the interval must be skipped")
	require.Equal(t, int64(1), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_events`))

	events, _, pruned, err := s.MaybePruneProbeHistory(ctx, now.Add(time.Hour+time.Second))
	require.NoError(t, err)
	require.True(t, pruned)
	require.Equal(t, int64(1), events)
	require.Equal(t, int64(0), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_events`))
}

// A non-positive retention disables pruning for that table instead of erasing
// the trace on a mistyped configuration.
func TestPruneProbeHistoryKeepsHistoryWhenRetentionIsUnset(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	_, err := s.RecordProbeEvent(ctx, ProbeEvent{TokenID: token, StartedAt: now.Add(-90 * 24 * time.Hour).Unix()})
	require.NoError(t, err)
	events, decisions, err := s.PruneProbeHistory(ctx, now, 0, -1)
	require.NoError(t, err)
	require.Equal(t, int64(0), events)
	require.Equal(t, int64(0), decisions)
	require.Equal(t, int64(1), countProbeRows(t, s, `SELECT COUNT(*) FROM model_pool_probe_events`))
}

// Store-level defaults must match the documented policy even when the operator
// configures nothing.
func TestProbeRetentionDefaults(t *testing.T) {
	s := &Store{}
	r := s.probeRetention()
	require.Equal(t, defaultProbeEventRetentionHours, r.EventHours)
	require.Equal(t, defaultProbeDecisionRetentionHours, r.DecisionHours)
	require.Equal(t, defaultProbePruneInterval, r.PruneInterval)
	require.Equal(t, int64(168), r.EventHours)
	require.Equal(t, 60*time.Minute, r.PruneInterval)
}
