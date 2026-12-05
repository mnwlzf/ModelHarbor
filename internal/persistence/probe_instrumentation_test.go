package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// The timeline has to answer "why did this key do nothing?". A refused
// reservation must leave exactly that answer, deduplicated per key.
func TestReservePoolWorkRecordsSkippedDecision(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx, now := context.Background(), time.Now()
	cfg := poolSetup(t, s, token, "chat")
	cfg.Enabled = false
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))

	for i := 0; i < 3; i++ {
		_, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(time.Duration(i)*time.Second))
		require.NoError(t, err)
		require.False(t, ok, "disabled pool reserved work")
	}
	var decision, reason string
	var at int64
	require.NoError(t, s.DB.QueryRow(`SELECT decision,reason,at FROM model_pool_probe_decisions WHERE token_id=? ORDER BY id DESC LIMIT 1`, token).Scan(&decision, &reason, &at))
	require.Equal(t, "skipped", decision)
	require.Equal(t, "disabled", reason)
	var rows int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_probe_decisions WHERE token_id=?`, token).Scan(&rows))
	require.EqualValues(t, 1, rows, "steady state must keep one row per key, got %d", rows)
}

// A granted visit is a decision too, and the probe it runs must leave an event
// that points back at the probe row.
func TestReservePoolWorkRecordsReservationAndProbeEvent(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx, now := context.Background(), time.Now()
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m1"}, now))

	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, TierDiscovery, job.Tier)

	var decision, tier string
	require.NoError(t, s.DB.QueryRow(`SELECT decision,tier FROM model_pool_probe_decisions WHERE token_id=? ORDER BY id DESC LIMIT 1`, token).Scan(&decision, &tier))
	require.Equal(t, "reserved_probe", decision)
	require.Equal(t, TierDiscovery, tier)

	in, out := int64(3), int64(2)
	require.NoError(t, s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{Input: &in, Output: &out}, now, domain.PoolObservation{HTTPStatus: 200, DurationMs: 42}))
	var status, failure, before, after string
	var httpStatus, duration, lastEvent int64
	require.NoError(t, s.DB.QueryRow(`SELECT status,http_status,failure_class,state_before,state_after,duration_ms FROM model_pool_probe_events WHERE token_id=? ORDER BY id DESC LIMIT 1`, token).Scan(&status, &httpStatus, &failure, &before, &after, &duration))
	require.Equal(t, "passed", status)
	require.EqualValues(t, 200, httpStatus)
	require.Equal(t, FailureNone, failure)
	require.Equal(t, "pending", before)
	require.Equal(t, "passed", after)
	require.EqualValues(t, 42, duration)
	require.NoError(t, s.DB.QueryRow(`SELECT last_event_id FROM model_pool_probes WHERE token_id=? AND model='m1' AND protocol='chat'`, token).Scan(&lastEvent))
	require.NotZero(t, lastEvent, "probe row not linked to its event")
}
