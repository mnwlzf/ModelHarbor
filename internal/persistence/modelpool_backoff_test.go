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
