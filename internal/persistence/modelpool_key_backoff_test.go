package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// keyBackoff reads the key-level pause a catalog failure installs.
func keyBackoff(t *testing.T, s *Store, token int64) int64 {
	t.Helper()
	var until int64
	if err := s.DB.QueryRow(`SELECT backoff_until FROM model_pool_config WHERE token_id=?`, token).Scan(&until); err != nil {
		t.Fatal(err)
	}
	return until
}

// poolBillingReady grants the paid-probe opt-in a scheduled probe needs.
func poolBillingReady(t *testing.T, s *Store, token int64, now time.Time) {
	t.Helper()
	rate := 1.0
	settings := domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}
	if err := s.SetTokenGatewaySettings(context.Background(), token, settings); err != nil {
		t.Fatal(err)
	}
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
	if err = s.PoolWorkFailed(ctx, job, "catalog_unavailable", now); err != nil {
		t.Fatal(err)
	}
	if until := keyBackoff(t, s, one); until < now.Add(10*time.Minute).Unix() {
		t.Fatalf("catalog failure did not pause the key: %d", until)
	}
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
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"a", "b"}, now); err != nil {
		t.Fatal(err)
	}
	job := poolJob(t, s, token)
	job.Model, job.Protocol = "a", "chat"
	if err := s.CommitPoolProbe(ctx, job, "failed", "upstream_auth_rejected", domain.Usage{}, now); err != nil {
		t.Fatal(err)
	}
	if until := keyBackoff(t, s, token); until != 0 {
		t.Fatalf("rejected model paused the whole key: %d", until)
	}
	// The unrejected sibling is still planned instead of being parked with it.
	next, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(2*time.Minute))
	if err != nil || !ok {
		t.Fatalf("key paused by one model rejection: ok=%v err=%v", ok, err)
	}
	if next.Model != "b" {
		t.Fatalf("sibling model not planned: %+v", next)
	}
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
	if err = s.PoolWorkFailed(ctx, job, "upstream_auth_rejected", now); err != nil {
		t.Fatal(err)
	}
	if until := keyBackoff(t, s, token); until != 0 {
		t.Fatalf("credential rejection paused the key instead of its refresh: %d", until)
	}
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
	if err = s.PoolWorkFailed(ctx, job, "catalog_invalid", now); err != nil {
		t.Fatal(err)
	}
	if keyBackoff(t, s, token) <= now.Unix() {
		t.Fatal("catalog_invalid did not pause the key")
	}
	if err = s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	if until := keyBackoff(t, s, token); until != 0 {
		t.Fatalf("catalog success kept the pause: %d", until)
	}
	// A pause that is still running when a probe passes must be lifted too: the
	// credential demonstrably serves.
	if _, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET backoff_until=? WHERE token_id=?`, now.Add(time.Hour).Unix(), token); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m", "chat", now)
	if until := keyBackoff(t, s, token); until != 0 {
		t.Fatalf("passing probe kept the pause: %d", until)
	}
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
	if err = s.PoolWorkFailed(ctx, job, "catalog_unavailable", now); err != nil {
		t.Fatal(err)
	}
	if keyBackoff(t, s, token) <= now.Unix() {
		t.Fatal("catalog failure did not pause the key")
	}
	if _, err = s.ResetTokenProbes(ctx, token, now); err != nil {
		t.Fatal(err)
	}
	if until := keyBackoff(t, s, token); until != 0 {
		t.Fatalf("manual reset kept the pause: %d", until)
	}
}

// A verified probe is not "ready" when the upstream status snapshot says the key
// cannot serve: the status view must report the blocking reason instead of
// sending the operator to a key that is known unusable.
func TestPoolStatusReportsExpiredUpstreamStatus(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m", "chat", now)
	poolBillingReady(t, s, token, now)
	state := func() (string, string) {
		t.Helper()
		status, err := s.PoolStatus(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range status.Probes {
			if p.Model == "m" && p.Protocol == "chat" {
				return p.RouteState, p.ErrorCode
			}
		}
		t.Fatalf("probe missing from status: %+v", status.Probes)
		return "", ""
	}
	if got, _ := state(); got != "ready" {
		t.Fatalf("probe without an upstream snapshot shown as %q", got)
	}
	snapshot, err := json.Marshal(domain.ManagementSnapshot{
		Profile:  domain.ManagementProfile{ID: 77, Status: "active"},
		SyncedAt: now.Add(-3 * time.Hour).UTC().Format(time.RFC3339Nano),
		Source:   "sub2api-management",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.ExecContext(ctx, `INSERT INTO account_management(account_id,snapshot,settings) VALUES(?,?,?) ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot,settings=excluded.settings`, account, string(snapshot), `{"autoSync":false,"intervalMinutes":30,"notes":""}`); err != nil {
		t.Fatal(err)
	}
	got, code := state()
	if got == "ready" {
		t.Fatal("stale upstream status shown as ready")
	}
	if code != "upstream_status_expired" {
		t.Fatalf("blocking reason %q, want upstream_status_expired", code)
	}
}
