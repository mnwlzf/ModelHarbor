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

// A model the upstream rejects permanently must stop paying for a probe every
// half hour: the re-check delay grows with each consecutive failure and settles
// on a parked cadence instead of consuming the daily probe budget forever.
func TestModelPoolPermanentFailureBacksOffAndParks(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	poolSetup(t, s, id, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"a"}, now)
	require.NoError(t, err)
	want := []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, probeParkDelay, probeParkDelay}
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
	// The parked pair is not due for a week, so a visit one hour later must read
	// the catalog instead of spending a paid probe on it.
	_, err = s.DB.Exec(`UPDATE model_pool_config SET next_refresh=0,lease_until=0 WHERE token_id=?`, id)
	require.NoError(t, err)
	job, ok, err := s.ReservePoolWork(ctx, id, "http://example.com", at.Add(time.Hour))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	require.EqualValues(t, "", job.Model, "parked combination was probed again: %+v", job)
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
		require.Equal(t, probeRetryBase, got, "retry %d scheduled %s, want %s", i+1, got, probeRetryBase)
	}
}

// A passing probe clears the failure history and returns to the validity-based
// cadence, so one transient outage cannot park a healthy model.
func TestModelPoolPassClearsFailureBackoff(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	cfg := poolSetup(t, s, id, "chat")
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
	validity := time.Duration(cfg.ProbeValidityHours) * time.Hour
	base := now.Truncate(time.Second)
	if failures != 0 || status != "passed" {
		t.Fatalf("failure history survived a pass: %d %s", failures, status)
	}
	got := time.Unix(valid, 0).Sub(base)
	require.Equal(t, validity, got, "valid_until %s, want %s", got, validity)
	got = time.Unix(next, 0).Sub(base)
	require.Equal(t, validity*2/3, got, "next probe %s, want %s", got, validity*2/3)
	var due int64
	require.NoError(t, s.DB.QueryRow(`SELECT due_at FROM model_pool_probes WHERE token_id=? AND model='a'`, id).Scan(&due))
	require.EqualValues(t, next, due, "planned re-check %d, want next_at %d", due, next)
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
	require.EqualValues(t, now.Add(probeRetryBase).Unix(), next)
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
