package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

func probeSchedule(t *testing.T, s *Store, token int64, model, protocol string) (int, int64, int64, string) {
	t.Helper()
	var failures int
	var next, valid int64
	var status string
	err := s.DB.QueryRow(`SELECT fail_count,next_at,valid_until,status FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`, token, model, protocol).Scan(&failures, &next, &valid, &status)
	require.NoError(t, err)
	return failures, next, valid, status
}

// A channel the upstream rejects repeatedly must stop paying for a probe every
// few minutes: the re-check delay climbs the recovery ladder (10 → 20 → 40 → 60
// minutes) and then stays at the ceiling. It is never parked forever: the ladder
// ceiling plus the daily budget is what bounds the spend, and a channel that is
// probed once an hour still recovers on its own.
func TestModelPoolRejectionClimbsRecoveryLadderAndCaps(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	// The ladder spans several hours, so the paid-probe confirmation has to
	// outlive the simulated clock.
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, id, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(72 * time.Hour).Format(time.RFC3339)}))
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	want := []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour, time.Hour, time.Hour}
	at := now.Truncate(time.Second)
	for i, delay := range want {
		job := poolJob(t, s, id)
		job.Model, job.Protocol = "a", "chat"
		err := s.CommitPoolProbe(ctx, job, "failed", "upstream_request_rejected", domain.Usage{}, at)
		require.NoError(t, err)
		failures, next, valid, status := probeSchedule(t, s, id, "a", "chat")
		require.Equal(t, i+1, failures, "attempt %d recorded %d failures", i+1, failures)
		if status != "failed" || valid != 0 {
			t.Fatalf("rejected probe looked usable: %s valid_until=%d", status, valid)
		}
		got := time.Unix(next, 0).Sub(at)
		require.Equal(t, delay, got, "attempt %d scheduled %s, want %s", i+1, got, delay)
		at = time.Unix(next, 0)
	}
	// The pair is due again an hour later: a broken channel keeps getting one
	// bounded recovery attempt instead of disappearing from the schedule. The
	// evidence is aged as well, because the scheduled band only re-checks a
	// channel that carries no traffic and whose evidence is older than 24h.
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=? WHERE token_id=?`, at.Add(48*time.Hour).Unix(), id)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET tested_at=? WHERE token_id=? AND model='a' AND protocol='chat'`, now.Add(-25*time.Hour).Unix(), id)
	require.NoError(t, err)
	job, ok, err := s.ReservePoolWork(ctx, id, "http://example.com", at.Add(-time.Minute))
	require.NoError(t, err)
	require.False(t, ok, "the pair was re-probed before its ceiling slot: %+v", job)
	job, ok, err = s.ReservePoolWork(ctx, id, "http://example.com", at.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, ok, "the capped pair never became eligible again: %+v", job)
	require.EqualValues(t, "a", job.Model, "the capped pair never became eligible again: %+v", job)
	require.EqualValues(t, TierRecovery, job.Tier, "a rejected pair must return as a recovery probe: %+v", job)
}

// A transient retry (rate limit / 5xx) must keep the base re-check delay and
// never accumulate rejection history, or a busy-but-healthy model would be
// parked alongside permanently broken ones.
func TestModelPoolRetryKeepsBaseDelay(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, id, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	for i := 0; i < 4; i++ {
		job := poolJob(t, s, id)
		job.Model, job.Protocol = "a", "chat"
		err := s.CommitPoolProbe(ctx, job, "retry", "upstream_rate_limited", domain.Usage{}, now)
		require.NoError(t, err)
		failures, next, _, status := probeSchedule(t, s, id, "a", "chat")
		require.EqualValues(t, 0, failures, "transient retry accumulated rejection history: %d", failures)
		require.EqualValues(t, "retry", status, "status %s, want retry", status)
		got := time.Unix(next, 0).Sub(now)
		require.Equal(t, channelRetryBase, got, "retry %d scheduled %s, want %s", i+1, got, channelRetryBase)
	}
}

// A passing probe clears the failure history and makes the protocol permanently
// supported: no scheduled re-check remains, because real traffic is the health
// probe and the only scheduled visits left are first contact and recovery.
func TestModelPoolPassClearsFailureBackoff(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		job := poolJob(t, s, id)
		job.Model, job.Protocol = "a", "chat"
		err := s.CommitPoolProbe(ctx, job, "failed", "upstream_auth_rejected", domain.Usage{}, now)
		require.NoError(t, err)
	}
	job := poolJob(t, s, id)
	job.Model, job.Protocol = "a", "chat"
	err = s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now)
	require.NoError(t, err)
	failures, next, valid, status := probeSchedule(t, s, id, "a", "chat")
	if failures != 0 || status != "passed" {
		t.Fatalf("failure history survived a pass: %d %s", failures, status)
	}
	require.EqualValues(t, domain.SupportPermanentUntil, valid, "a pass must not expire")
	require.EqualValues(t, domain.SupportPermanentUntil, next, "a pass must not schedule a re-check")
	var due int64
	var support string
	require.NoError(t, s.DB.QueryRow(`SELECT due_at,support_status FROM model_pool_probes WHERE token_id=? AND model='a'`, id).Scan(&due, &support))
	require.EqualValues(t, next, due, "planned re-check %d, want next_at %d", due, next)
	require.EqualValues(t, domain.SupportSupported, support, "pass did not record protocol support")
}

// An operator who re-enables a model must not wait out the parked cadence.
func TestModelPoolReenableRearmsParkedProbe(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	for i := 0; i < probeFailureLimit; i++ {
		job := poolJob(t, s, id)
		job.Model, job.Protocol = "a", "chat"
		err := s.CommitPoolProbe(ctx, job, "failed", "upstream_request_rejected", domain.Usage{}, now)
		require.NoError(t, err)
	}
	failures, _, _, _ := probeSchedule(t, s, id, "a", "chat")
	require.Equal(t, probeFailureLimit, failures, "failures %d, want %d", failures, probeFailureLimit)
	err = s.SetTokenModelsEnabled(ctx, id, []string{"a"}, true)
	require.NoError(t, err)
	failures, next, _, status := probeSchedule(t, s, id, "a", "chat")
	if failures != 0 || next != 0 || status != "pending" {
		t.Fatalf("re-enable kept the parked backoff: %d %d %s", failures, next, status)
	}
}

// A model that disappears from the catalog and comes back starts unproven
// instead of inheriting the failures of its previous listing.
func TestModelPoolCatalogReappearanceResetsFailures(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	job := poolJob(t, s, id)
	job.Model, job.Protocol = "a", "chat"
	err = s.CommitPoolProbe(ctx, job, "failed", "upstream_request_rejected", domain.Usage{}, now)
	require.NoError(t, err)
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, id), nil, now)
	require.NoError(t, err)
	if failures, next, _, status := probeSchedule(t, s, id, "a", "chat"); failures != 0 || next != 0 || status != "pending" {
		t.Fatalf("removed model kept its failure history: %d %d %s", failures, next, status)
	}
}

// due_at is the row's "next review" moment for the pool overview and the
// probe-flow page, while the scheduler itself only reads next_at. A retry that
// kept a passed row's old due_at left a past review time next to a future retry
// slot, and the page reported "0 待办 · 1 逾期".
func TestRetryMovesDueAtWithNextAt(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, id, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now))
	poolPass(t, s, id, "a", "chat", now)
	// The evidence lapsed, so the retry has no valid window left to keep and the
	// previous due_at (now in the past) is exactly the stale value under test.
	_, err := s.DB.Exec(`UPDATE model_pool_probes SET valid_until=?,due_at=? WHERE token_id=? AND model='a' AND protocol='chat'`, now.Add(-time.Hour).Unix(), now.Add(-time.Hour).Unix(), id)
	require.NoError(t, err)

	job := poolJob(t, s, id)
	job.Model, job.Protocol = "a", "chat"
	require.NoError(t, s.CommitPoolProbe(ctx, job, "retry", "upstream_http_error", domain.Usage{}, now))

	var next, due int64
	require.NoError(t, s.DB.QueryRow(`SELECT next_at,due_at FROM model_pool_probes WHERE token_id=? AND model='a' AND protocol='chat'`, id).Scan(&next, &due))
	require.EqualValues(t, now.Add(channelRetryBase).Unix(), next)
	require.EqualValues(t, next, due, "a retry kept the previous due_at (%d) while next_at moved to %d", due, next)
}

// A retry reported against an endpoint the key no longer configures must drop the
// old window with the endpoint. reserveDueProbe treats such a row as "probe now",
// so keeping valid_until re-probed the pair on every tick (the 15-second storm)
// instead of waiting for its retry slot.
func TestRetryDropsValidityOfRetiredEndpoint(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, id, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now))
	poolPass(t, s, id, "a", "chat", now)
	// The endpoint that earned the proof was dropped from the site configuration.
	_, err := s.DB.Exec(`UPDATE model_pool_probes SET endpoint='retired-endpoint' WHERE token_id=? AND model='a' AND protocol='chat'`, id)
	require.NoError(t, err)
	var validBefore int64
	require.NoError(t, s.DB.QueryRow(`SELECT valid_until FROM model_pool_probes WHERE token_id=? AND model='a' AND protocol='chat'`, id).Scan(&validBefore))
	require.Greater(t, validBefore, now.Unix(), "fixture lost the still-valid proof")

	job := poolJob(t, s, id)
	job.Model, job.Protocol = "a", "chat"
	require.NoError(t, s.CommitPoolProbe(ctx, job, "retry", "upstream_http_error", domain.Usage{}, now))

	var endpoint string
	var valid int64
	require.NoError(t, s.DB.QueryRow(`SELECT endpoint,valid_until FROM model_pool_probes WHERE token_id=? AND model='a' AND protocol='chat'`, id).Scan(&endpoint, &valid))
	require.EqualValues(t, 0, valid, "a retry kept the validity of an endpoint the key no longer configures")
	require.NotEqual(t, "retired-endpoint", endpoint, "the retired endpoint was kept on the row")
	// The pair must not be due again before its own retry slot.
	require.Equal(t, "", reserveProbeIn(t, s, id, now.Add(15*time.Second)), "a retired endpoint re-probed the pair 15 seconds later")
	require.Equal(t, "a", reserveProbeIn(t, s, id, now.Add(probeRetryBase+time.Minute)), "the retry never became eligible again")
}
