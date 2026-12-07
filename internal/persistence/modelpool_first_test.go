package persistence

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

func firstQueueSetup(t *testing.T, s *Store, token int64, now time.Time) {
	t.Helper()
	_, err := s.DB.Exec(`INSERT INTO model_pool_first_queue(token_id,credential,expires_at) SELECT id,credential,? FROM account_tokens WHERE id=?`, now.Add(24*time.Hour).Unix(), token)
	require.NoError(t, err)
}
func firstBilling(t *testing.T, s *Store, token int64, now time.Time) {
	t.Helper()
	_, err := s.DB.Exec(`INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?) ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`, token, fmt.Sprintf(`{"billingMode":"balance","validUntil":%q}`, now.Add(time.Hour).UTC().Format(time.RFC3339)))
	require.NoError(t, err)
}
func firstReserve(t *testing.T, s *Store, token int64, now time.Time) PoolWork {
	t.Helper()
	w, ok, err := s.ReserveFirstPoolWork(context.Background(), token, "https://first.example", now)
	if err != nil || !ok {
		t.Fatalf("reserve first ok=%v err=%v", ok, err)
	}
	return w
}

// firstLaneSetup raises the per-minute probe rate for tests that need several
// first-lane reservations inside one minute. The lane now honours
// ProbeRatePerMinute (2/min by default), which is far below what a queue test
// needs; the rate limiter itself is covered by its own case.
func firstLaneSetup(t *testing.T, s *Store, token int64, protocols ...string) domain.ModelPoolConfig {
	t.Helper()
	cfg := poolSetup(t, s, token, protocols...)
	cfg.ProbeRatePerMinute = 60
	require.NoError(t, s.SetPoolConfig(context.Background(), token, cfg))
	cfg, err := s.PoolConfig(context.Background(), token)
	require.NoError(t, err)
	return cfg
}

func TestFirstPoolIndependentBudgetOnceAndRegularCollision(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	firstLaneSetup(t, s, id, "chat", "messages")
	firstBilling(t, s, id, now)
	firstQueueSetup(t, s, id, now)
	_, err := s.DB.Exec(`INSERT INTO model_pool_gates(origin,next_at) VALUES('https://first.example',?)`, now.Add(time.Hour).Unix())
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,'https://first.example',?,'probe',5)`, id, now.Unix())
	require.NoError(t, err)
	if _, ok, err := s.ReservePoolWork(ctx, id, "https://first.example", now); err != nil || ok {
		t.Fatal("normal stole pending queue", ok, err)
	}
	catalog := firstReserve(t, s, id, now)
	if !catalog.First || catalog.Model != "" {
		t.Fatal(catalog)
	}
	err = s.CommitPoolCatalog(ctx, catalog, []string{"a", "b"}, now)
	require.NoError(t, err)
	// The first lane ignores regular next_at/retry slots but shares the hourly
	// visit and daily probe budgets with normal maintenance.
	_, err = s.DB.Exec(`UPDATE model_pool_probes SET next_at=? WHERE token_id=?`, now.Add(24*time.Hour).Unix(), id)
	require.NoError(t, err)
	visited := map[string]bool{}
	for i := 1; i <= 4; i++ {
		at := now.Add(time.Duration(i) * 10 * time.Second)
		job := firstReserve(t, s, id, at)
		pair := job.Model + "/" + job.Protocol
		if visited[pair] || job.Feature != "" {
			t.Fatal("repeated or advanced", job)
		}
		visited[pair] = true
		if _, ok, err := s.ReservePoolWork(ctx, id, "other-origin", at); err != nil || ok {
			t.Fatal("normal collided", ok, err)
		}
		status := "passed"
		if i == 1 {
			status = "retry"
		}
		err := s.CommitPoolProbe(ctx, job, status, "", domain.Usage{}, at)
		require.NoError(t, err)
		if status != "passed" {
			err := s.PoolWorkFailed(ctx, job, "timeout", at)
			require.NoError(t, err)
		}
	}
	if _, ok, err := s.ReserveFirstPoolWork(ctx, id, "https://first.example", now.Add(50*time.Second)); err != nil || ok {
		t.Fatal("first repeated retry", ok, err)
	}
	var normal, first int
	if err := s.DB.QueryRow(`SELECT SUM(CASE WHEN kind IN ('catalog','probe') THEN request_count ELSE 0 END),SUM(CASE WHEN kind IN ('first_catalog','first_probe') THEN request_count ELSE 0 END) FROM model_pool_visits WHERE token_id=?`, id).Scan(&normal, &first); err != nil || normal != 5 || first != 5 {
		t.Fatal(normal, first, err)
	}
	var queue string
	if err := s.DB.QueryRow(`SELECT status FROM model_pool_first_queue WHERE token_id=?`, id).Scan(&queue); err != nil || queue != "done" {
		t.Fatal(queue, err)
	}
}

func TestFirstPoolSharedLeaseCrashAndOriginConcurrency(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	for _, id := range []int64{one, two} {
		firstLaneSetup(t, s, id, "chat")
		firstBilling(t, s, id, now)
	}
	// A regular reservation that wins before enqueue blocks first work.
	regular, ok, err := s.ReservePoolWork(ctx, one, "https://first.example", now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	firstQueueSetup(t, s, one, now)
	if _, ok, err = s.ReserveFirstPoolWork(ctx, one, "https://first.example", now); err != nil || ok {
		t.Fatal("first ignored existing normal lease", ok, err)
	}
	err = s.CommitPoolCatalog(ctx, regular, []string{"a", "b"}, now)
	require.NoError(t, err)
	// The normal catalog satisfies initial discovery; tested pairs are skipped.
	poolPass(t, s, one, "a", "chat", now)
	firstQueueSetup(t, s, two, now)
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := []PoolWork{}
	for _, id := range []int64{one, two} {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			w, ok, e := s.ReserveFirstPoolWork(ctx, id, "https://first.example", now.Add(2*time.Second))
			mu.Lock()
			defer mu.Unlock()
			if e != nil {
				t.Error(e)
			}
			if ok {
				wins = append(wins, w)
			}
		}(id)
	}
	wg.Wait()
	require.EqualValues(t, 1, len(wins), "origin concurrency exceeded: %d", len(wins))
	job := wins[0]
	if job.TokenID != one {
		err = s.SkipFirstPoolWork(ctx, job, now)
		require.NoError(t, err)
		job = firstReserve(t, s, one, now.Add(3*time.Second))
	}
	require.EqualValues(t, "b", job.Model, "repeated normal tested model", job)
	// Simulate crash: lease expires, but durable per-pair claim forbids retry.
	if _, ok, err = s.ReserveFirstPoolWork(ctx, one, "https://first.example", now.Add(6*time.Minute)); err != nil || ok {
		t.Fatal("crash repeated pair", ok, err)
	}
	// The crash reservation postpones normal retry, rather than handing its
	// uncommitted pair directly to the regular worker after lease expiry.
	_, err = s.DB.Exec(`UPDATE model_pool_probes SET next_at=? WHERE token_id=? AND model='a'`, now.Add(time.Hour).Unix(), one)
	require.NoError(t, err)
	if _, ok, e := s.ReservePoolWork(ctx, one, "https://new-origin", now.Add(6*time.Minute)); e != nil || ok {
		t.Fatal("crashed first pair immediately retried by normal", ok, e)
	}
	// The pair becomes schedulable again as a fresh discovery: the scheduled band
	// only re-checks a channel whose evidence is older than 24h, so an untested
	// row is what the normal lane picks up here.
	_, err = s.DB.Exec(`UPDATE model_pool_probes SET next_at=0,status='pending',tested_at=0,valid_until=0 WHERE token_id=? AND model='a'`, one)
	require.NoError(t, err)
	// A newer regular reservation fences late first commits and late skip calls.
	newer, ok, err := s.ReservePoolWork(ctx, one, "https://new-origin", now.Add(6*time.Minute))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	err = s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now.Add(6*time.Minute))
	require.True(t, errors.Is(err, ErrRouteConflict), "late first result accepted", err)
	err = s.SkipFirstPoolWork(ctx, job, now)
	require.NoError(t, err)
	var visit int64
	var lease int64
	if err = s.DB.QueryRow(`SELECT lease_visit,lease_until FROM model_pool_config WHERE token_id=?`, one).Scan(&visit, &lease); err != nil || visit != newer.VisitID || lease == 0 {
		t.Fatal("stale skip released newer lease", visit, lease, err)
	}
}

func TestFirstPoolFailureBoundsBillingAndNoHistoricalActivation(t *testing.T) {
	s, _, _, id, old := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	firstLaneSetup(t, s, id, "chat")
	poolSetup(t, s, old, "chat")
	ids, err := s.FirstPoolTokens(ctx, now)
	if err != nil || len(ids) != 0 {
		t.Fatal("historical key queued", ids, err)
	}
	firstQueueSetup(t, s, id, now)
	for i := 0; i < 3; i++ {
		at := now.Add(time.Duration(i) * 10 * time.Second)
		job := firstReserve(t, s, id, at)
		err = s.PoolWorkFailed(ctx, job, "catalog_unavailable", at)
		require.NoError(t, err)
		if _, ok, e := s.ReserveFirstPoolWork(ctx, id, "https://first.example", at.Add(time.Second)); e != nil || ok {
			t.Fatal("failure backoff missing", ok, e)
		}
	}
	if _, ok, e := s.ReserveFirstPoolWork(ctx, id, "https://first.example", now.Add(time.Minute)); e != nil || ok {
		t.Fatal("catalog failure unlimited", ok, e)
	}
	_, err = s.DB.Exec(`UPDATE model_pool_first_queue SET status='pending',catalog_attempts=0 WHERE token_id=?`, id)
	require.NoError(t, err)
	job := firstReserve(t, s, id, now.Add(time.Minute))
	err = s.CommitPoolCatalog(ctx, job, []string{"a"}, now.Add(time.Minute))
	require.NoError(t, err)
	// No billing evidence: first catalog may run but no paid inference.
	if _, ok, e := s.ReserveFirstPoolWork(ctx, id, "https://first.example", now.Add(61*time.Second)); e != nil || ok {
		t.Fatal("bypassed billing", ok, e)
	}
	// Pending queues expire and cannot starve normal maintenance forever.
	_, err = s.DB.Exec(`UPDATE model_pool_first_queue SET status='pending',expires_at=? WHERE token_id=?`, now.Add(-time.Second).Unix(), id)
	require.NoError(t, err)
	if _, ok, e := s.ReservePoolWork(ctx, id, "https://normal.example", now.Add(time.Hour)); e != nil || !ok {
		t.Fatal("expired first starved normal", ok, e)
	}
}

func TestFirstPoolRetryAfterOriginAndFairness(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	for _, id := range []int64{one, two} {
		firstLaneSetup(t, s, id, "chat")
		firstBilling(t, s, id, now)
		firstQueueSetup(t, s, id, now)
	}
	catalog := firstReserve(t, s, one, now)
	err := s.CommitPoolCatalog(ctx, catalog, []string{"a"}, now)
	require.NoError(t, err)
	ids, err := s.FirstPoolTokens(ctx, now)
	if err != nil || len(ids) != 2 || ids[0] != two {
		t.Fatal("new imports starved behind active catalog", ids, err)
	}
	probe := firstReserve(t, s, one, now.Add(time.Second))
	err = s.CommitPoolProbe(ctx, probe, "retry", "upstream_429", domain.Usage{}, now.Add(time.Second))
	require.NoError(t, err)
	err = s.PoolWorkFailed(ctx, probe, "upstream_429", now.Add(time.Second), 40*time.Second)
	require.NoError(t, err)
	if _, ok, e := s.ReserveFirstPoolWork(ctx, two, "https://first.example", now.Add(20*time.Second)); e != nil || ok {
		t.Fatal("Retry-After not shared across first keys", ok, e)
	}
	var normalGates int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_gates`).Scan(&normalGates); err != nil || normalGates != 0 {
		t.Fatal("first cooldown affected normal gate", normalGates, err)
	}
	if _, ok, e := s.ReserveFirstPoolWork(ctx, two, "https://first.example", now.Add(42*time.Second)); e != nil || !ok {
		t.Fatal("first gate did not expire", ok, e)
	}
}

func TestFirstPoolRequestCap(t *testing.T) {
	s, _, _, id, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, id, "chat")
	firstBilling(t, s, id, now)
	firstQueueSetup(t, s, id, now)
	job := firstReserve(t, s, id, now)
	err := s.CommitPoolCatalog(ctx, job, []string{"a"}, now)
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE model_pool_first_queue SET probe_requests=? WHERE token_id=?`, domain.MaxTokenModels*4, id)
	require.NoError(t, err)
	if _, ok, err := s.ReserveFirstPoolWork(ctx, id, "https://first.example", now.Add(time.Second)); err != nil || ok {
		t.Fatal("first budget cap bypassed", ok, err)
	}
}

// A 401/402/429 without Retry-After used to pause the first-check lane for five
// seconds while the maintenance lane parks the account for fifteen minutes. The
// first lane could then hit the same rejected credential every few seconds and
// burn the site's minute, 30/hour and daily quotas the origin gate protects.
func TestFirstLaneAccountFailureUsesMainLaneBackoff(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	firstLaneSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, catalog, []string{"a", "b"}, now))
	job := firstReserve(t, s, token, now.Add(time.Second))

	require.NoError(t, s.PoolWorkFailedStatus(ctx, job, "upstream_auth_rejected", 401, now.Add(time.Second)))

	var until int64
	require.NoError(t, s.DB.QueryRow(`SELECT next_at FROM model_pool_account_backoffs WHERE account_id=?`, account).Scan(&until))
	require.GreaterOrEqual(t, until, now.Add(minAccountBackoff).Unix(), "the first lane parked the account for less than the maintenance lane's minimum: %d", until)
	// Five seconds later the same account must not be attempted again.
	if _, ok, err := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now.Add(6*time.Second)); err != nil || ok {
		t.Fatal("a five-second pause let the first lane retry a rejected credential", ok, err)
	}

	// A Retry-After hint larger than the floor still wins.
	require.NoError(t, s.PoolWorkFailedStatus(ctx, job, "upstream_rate_limited", 429, now.Add(time.Second), 40*time.Minute))
	require.NoError(t, s.DB.QueryRow(`SELECT next_at FROM model_pool_account_backoffs WHERE account_id=?`, account).Scan(&until))
	require.GreaterOrEqual(t, until, now.Add(time.Second).Add(40*time.Minute).Unix(), "a long Retry-After was capped by the account floor: %d", until)
}

// The catalog attempt ladder must survive the account floor: a plain catalog read
// failure is not an account rejection, so its 5/10/20 second steps stay in force
// (and the third attempt closes the one-time queue).
func TestFirstLaneCatalogLadderStillSteps(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	firstLaneSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)

	at := now
	for i, want := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second} {
		job := firstReserve(t, s, token, at)
		require.NoError(t, s.PoolWorkFailed(ctx, job, "catalog_unavailable", at))
		var next int64
		require.NoError(t, s.DB.QueryRow(`SELECT next_at FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&next))
		require.EqualValues(t, at.Add(want).Unix(), next, "attempt %d waited %s, want %s", i+1, time.Unix(next, 0).Sub(at), want)
		_, err := s.DB.Exec(`UPDATE model_pool_first_queue SET next_at=0 WHERE token_id=?`, token)
		require.NoError(t, err)
		at = time.Unix(next, 0)
	}
	var status string
	require.NoError(t, s.DB.QueryRow(`SELECT status FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&status))
	require.Equal(t, "done", status, "the third failed catalog attempt did not close the queue")
}

// A queue row that ResetTokenProbes (or a deleted token) removed must not abort the
// failure transaction: the rollback left the five-minute lease on
// model_pool_first_gates in place and blocked every other new key on the origin.
func TestFirstLaneMissingQueueRowStillReleasesOriginLease(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	firstLaneSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	job := firstReserve(t, s, token, now)
	var leased int64
	require.NoError(t, s.DB.QueryRow(`SELECT lease_until FROM model_pool_first_gates WHERE origin='https://first.example'`).Scan(&leased))
	require.Greater(t, leased, now.Unix(), "fixture did not take the origin lease")

	_, err := s.DB.ExecContext(ctx, `DELETE FROM model_pool_first_queue WHERE token_id=?`, token)
	require.NoError(t, err)

	require.NoError(t, s.PoolWorkFailed(ctx, job, "catalog_unavailable", now.Add(time.Second)), "a missing queue row aborted the failure transaction")
	var lease int64
	require.NoError(t, s.DB.QueryRow(`SELECT lease_until FROM model_pool_first_gates WHERE origin='https://first.example'`).Scan(&lease))
	require.EqualValues(t, 0, lease, "the origin lease stayed in place after the queue row vanished")
}

// A late first-check worker must not re-freeze a key an operator just repaired:
// ResetTokenProbes deletes the queue row and clears the account backoff, so the
// old 401 may neither park the account nor keep the origin lease.
func TestLateFirstWorkerDoesNotRepolluteResetKey(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	firstLaneSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	job := firstReserve(t, s, token, now)

	_, err := s.ResetTokenProbes(ctx, token, now.Add(time.Second))
	require.NoError(t, err)

	require.NoError(t, s.PoolWorkFailedStatus(ctx, job, "upstream_auth_rejected", 401, now.Add(2*time.Second)))
	require.False(t, accountBackedOff(t, s, account, now.Add(2*time.Second)), "a late 401 re-parked the account the reset had just cleared")
	var lease int64
	require.NoError(t, s.DB.QueryRow(`SELECT lease_until FROM model_pool_first_gates WHERE origin='https://first.example'`).Scan(&lease))
	require.EqualValues(t, 0, lease, "a late first check left the origin lease in place")
}
