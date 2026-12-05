package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// keyBackoff reads the key-level pause a catalog failure installs.
func keyBackoff(t *testing.T, s *Store, token int64) int64 {
	t.Helper()
	var until int64
	err := s.DB.QueryRow(`SELECT backoff_until FROM model_pool_config WHERE token_id=?`, token).Scan(&until)
	require.NoError(t, err)
	return until
}

// poolBillingReady grants the paid-probe opt-in a scheduled probe needs.
func poolBillingReady(t *testing.T, s *Store, token int64, now time.Time) {
	t.Helper()
	rate := 1.0
	settings := domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}
	err := s.SetTokenGatewaySettings(context.Background(), token, settings)
	require.NoError(t, err)
}

// An unreadable catalog is the only failure that pauses a whole key: none of its
// models can be scheduled while the listing is unreadable, and re-reading it
// immediately only repeats the failing call. The pause stays on this key, so a
// sibling key on the same site keeps its schedule.
func TestCatalogFailureBacksOffKeyOnly(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, one, "chat")
	poolSetup(t, s, two, "chat")
	poolBillingReady(t, s, one, now)
	job, ok, err := s.ReservePoolWork(ctx, one, "http://example.com", now)
	if err != nil || !ok || job.Model != "" {
		t.Fatalf("catalog visit not reserved: %+v ok=%v err=%v", job, ok, err)
	}
	err = s.PoolWorkFailed(ctx, job, "catalog_unavailable", now)
	require.NoError(t, err)
	until := keyBackoff(t, s, one)
	require.False(t, until < now.Add(10*time.Minute).Unix(), "catalog failure did not pause the key: %d", until)
	// The paused key hands out nothing, not even another catalog read, while the
	// pause lasts.
	if _, ok, err := s.ReservePoolWork(ctx, one, "http://example.com", now.Add(3*time.Minute)); err != nil || ok {
		t.Fatalf("paused key scheduled work: ok=%v err=%v", ok, err)
	}
	// The shared origin gate stays free, or every other account/key on the site
	// would wait behind a failure it did not cause.
	var extended int
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_gates WHERE next_at > ?`, now.Add(2*time.Minute).Unix()).Scan(&extended); err != nil || extended != 0 {
		t.Fatalf("origin gate extended for a catalog failure: %d %v", extended, err)
	}
	if _, ok, err := s.ReservePoolWork(ctx, two, "http://example.com", now.Add(3*time.Minute)); err != nil || !ok {
		t.Fatalf("sibling key blocked by another key's pause: ok=%v err=%v", ok, err)
	}
}

// A single rejected model is a per-model problem. Treating it as a key-level
// fault parked the whole credential for the full pause, so the key must stay
// schedulable and only the rejected combination backs off.
func TestModelRejectionDoesNotBackOffKey(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"a", "b"}, now)
	require.NoError(t, err)
	job := poolJob(t, s, token)
	job.Model, job.Protocol = "a", "chat"
	err = s.CommitPoolProbe(ctx, job, "failed", "upstream_auth_rejected", domain.Usage{}, now)
	require.NoError(t, err)
	until := keyBackoff(t, s, token)
	require.EqualValues(t, 0, until, "rejected model paused the whole key: %d", until)
	// The unrejected sibling is still planned instead of being parked with it.
	next, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(2*time.Minute))
	if err != nil || !ok {
		t.Fatalf("key paused by one model rejection: ok=%v err=%v", ok, err)
	}
	require.EqualValues(t, "b", next.Model, "sibling model not planned: %+v", next)
}

// The transport-level variant of the same rejection must also stay off the key.
func TestKeyFailureWithoutCatalogKeepsHeadSchedule(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	err = s.PoolWorkFailed(ctx, job, "upstream_auth_rejected", now)
	require.NoError(t, err)
	until := keyBackoff(t, s, token)
	require.EqualValues(t, 0, until, "credential rejection paused the key instead of its refresh: %d", until)
	var next int64
	if err = s.DB.QueryRowContext(ctx, `SELECT next_refresh FROM model_pool_config WHERE token_id=?`, token).Scan(&next); err != nil || next <= now.Unix() {
		t.Fatalf("key refresh not pushed: %d %v", next, err)
	}
}

// A readable catalog or a passing probe proves the key works again, so the
// pause must not outlive that evidence.
func TestKeyBackoffIsClearedBySuccess(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	err = s.PoolWorkFailed(ctx, job, "catalog_invalid", now)
	require.NoError(t, err)
	require.False(t, keyBackoff(t, s, token) <= now.Unix(), "catalog_invalid did not pause the key")
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	until := keyBackoff(t, s, token)
	require.EqualValues(t, 0, until, "catalog success kept the pause: %d", until)
	// A pause that is still running when a probe passes must be lifted too: the
	// credential demonstrably serves.
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET backoff_until=? WHERE token_id=?`, now.Add(time.Hour).Unix(), token)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	until = keyBackoff(t, s, token)
	require.EqualValues(t, 0, until, "passing probe kept the pause: %d", until)
}

// An operator who asks for a fresh probe must not wait out the pause.
func TestManualResetClearsKeyBackoff(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	err = s.PoolWorkFailed(ctx, job, "catalog_unavailable", now)
	require.NoError(t, err)
	require.False(t, keyBackoff(t, s, token) <= now.Unix(), "catalog failure did not pause the key")
	_, err = s.ResetTokenProbes(ctx, token, now)
	require.NoError(t, err)
	until := keyBackoff(t, s, token)
	require.EqualValues(t, 0, until, "manual reset kept the pause: %d", until)
}

// A verified probe is not "ready" when the upstream status snapshot says the key
// cannot serve: the status view must report the blocking reason instead of
// sending the operator to a key that is known unusable.
func TestPoolStatusReportsExpiredUpstreamStatus(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	poolBillingReady(t, s, token, now)
	state := func() (string, string) {
		t.Helper()
		status, err := s.PoolStatus(ctx, token)
		require.NoError(t, err)
		for _, p := range status.Probes {
			if p.Model == "m" && p.Protocol == "chat" {
				return p.RouteState, p.ErrorCode
			}
		}
		t.Fatalf("probe missing from status: %+v", status.Probes)
		return "", ""
	}
	got, _ := state()
	require.EqualValues(t, "ready", got, "probe without an upstream snapshot shown as %q", got)
	snapshot, err := json.Marshal(domain.ManagementSnapshot{
		Profile:  domain.ManagementProfile{ID: 77, Status: "active"},
		SyncedAt: now.Add(-3 * time.Hour).UTC().Format(time.RFC3339Nano),
		Source:   "sub2api-management",
	})
	require.NoError(t, err)
	// Background sync is what bounds the snapshot's age; without it the snapshot
	// stays authoritative until the operator syncs again. The case under test is
	// a background-synced account whose sync stalled.
	_, err = s.DB.ExecContext(ctx, `INSERT INTO account_management(account_id,snapshot,settings) VALUES(?,?,?) ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot,settings=excluded.settings`, account, string(snapshot), `{"autoSync":true,"intervalMinutes":30,"notes":""}`)
	require.NoError(t, err)
	got, code := state()
	require.NotEqualValues(t, "ready", got, "stale upstream status shown as ready")
	require.EqualValues(t, "upstream_status_expired", code, "blocking reason %q, want upstream_status_expired", code)
}
