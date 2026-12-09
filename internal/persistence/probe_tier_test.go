package persistence

import (
	"context"
	"fmt"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

const poolTestOrigin = "http://example.com"

// overdueProbe moves one model/protocol pair into the state the scheduled band
// exists for: a channel that carries no traffic whose evidence is older than the
// cold-warm age and whose planned slot has already passed.
func overdueProbe(t *testing.T, s *Store, token int64, model string, now time.Time) {
	t.Helper()
	_, err := s.DB.Exec(`UPDATE model_pool_probes SET tested_at=?,valid_until=?,next_at=?,due_at=? WHERE token_id=? AND model=? AND protocol='chat'`,
		now.Add(-coldWarmAge-time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(-time.Hour).Unix(), now.Add(-time.Hour).Unix(), token, model)
	require.NoError(t, err)
}

// exhaustDiscoveryQuota records the paid probes the key already spent today.
func exhaustDiscoveryQuota(t *testing.T, s *Store, token int64, used int, now time.Time) {
	t.Helper()
	_, err := s.DB.Exec(`INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,'probe',?)`,
		token, poolTestOrigin, now.Unix(), used)
	require.NoError(t, err)
}

func poolScheduleRow(t *testing.T, s *Store, token int64, model string) (status string, tested, valid, next, due int64) {
	t.Helper()
	err := s.DB.QueryRow(`SELECT status,tested_at,valid_until,next_at,due_at FROM model_pool_probes WHERE token_id=? AND model=? AND protocol='chat'`, token, model).
		Scan(&status, &tested, &valid, &next, &due)
	require.NoError(t, err)
	return status, tested, valid, next, due
}

// A catalog larger than the daily discovery quota must still be verified and
// re-checked. The bug this locks down: the old fixed ProbeDailyLimit of 12 was
// both the discovery budget and the total probe budget, so a 16-model key used
// its whole day on discovery and every proof then expired unrefreshed.
func TestDiscoveryQuotaDoesNotStopRevalidation(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	cfg.DiscoveryDailyLimit, cfg.ProbeDailyLimit, cfg.ProbeValidityHours = 12, 48, 24
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	// The billing confirmation has to outlive the simulated clock: the second
	// round runs a day later, and an expired snapshot blocks every paid probe.
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(72 * time.Hour).Format(time.RFC3339)}))
	names := make([]string, 0, 16)
	for i := 0; i < 16; i++ {
		names = append(names, fmt.Sprintf("model-%02d", i))
	}
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), names, now))

	// Round one: discovery stops at the quota, not at the model count.
	at := now
	discovered := 0
	for i := 0; i < 40; i++ {
		job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, at)
		require.NoError(t, err)
		if !ok {
			break
		}
		require.NotEqualValues(t, "", job.Model, "a catalog read appeared inside one discovery round")
		require.EqualValues(t, TierDiscovery, job.Tier, "discovery tier changed: %+v", job)
		require.NoError(t, s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, at))
		discovered++
		at = at.Add(2 * time.Minute)
	}
	require.EqualValues(t, 12, discovered, "discovery quota not enforced: %d models probed", discovered)
	if job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, at); err != nil || ok {
		t.Fatalf("work reserved while discovery was out of budget: %+v %v", job, err)
	}

	// Round two starts more than a day later: the discovery quota is renewed, and
	// every proof written in round one is older than the cold-warm age. The
	// twelve idle channels must be pre-warmed without waiting for the four
	// remaining discoveries.
	at = now.Add(coldWarmAge + 6*time.Hour)
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=? WHERE token_id=?`, at.Add(48*time.Hour).Unix(), token)
	require.NoError(t, err)
	// A discovered protocol is no longer re-checked periodically, so this test
	// exercises the revalidation band with transient rows: still in service, but
	// their retry slot says "verify again".
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='retry',next_at=?,due_at=? WHERE token_id=? AND status='passed'`, now.Unix()-60, now.Unix()-60, token)
	require.NoError(t, err)
	revalidated, laterDiscoveries := 0, 0
	for i := 0; i < 60; i++ {
		job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, at)
		require.NoError(t, err)
		if !ok {
			break
		}
		switch job.Tier {
		case TierRevalidation:
			revalidated++
		case TierDiscovery:
			laterDiscoveries++
		default:
			t.Fatalf("unexpected tier in the second round: %+v", job)
		}
		require.NoError(t, s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, at))
		at = at.Add(2 * time.Minute)
	}
	require.EqualValues(t, 12, revalidated, "existing proofs were not re-checked without a budget: %d", revalidated)
	require.EqualValues(t, 4, laterDiscoveries, "remaining models were never discovered: %d", laterDiscoveries)
	var passed int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_probes WHERE token_id=? AND status='passed' AND valid_until>?`, token, at.Unix()).Scan(&passed))
	require.EqualValues(t, 16, passed, "not every model ended up verified: %d", passed)
}

// A pending first check used to freeze the whole key: no re-check could run
// until the bootstrap pass drained. Discovery may still wait for it, but the
// evidence that keeps the current traffic alive must not.
func TestPendingFirstCheckKeepsRevalidationRunning(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)
	overdueProbe(t, s, token, "m", now)
	_, err := s.DB.Exec(`INSERT INTO model_pool_first_queue(token_id,credential,status,expires_at) SELECT id,credential,'pending',? FROM account_tokens WHERE id=? ON CONFLICT(token_id) DO UPDATE SET status='pending',expires_at=excluded.expires_at`, now.Add(time.Hour).Unix(), token)
	require.NoError(t, err)

	job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, now.Add(2*time.Minute))
	require.NoError(t, err)
	require.True(t, ok, "a pending first check stopped every reservation")
	require.EqualValues(t, TierRevalidation, job.Tier, "wrong tier while bootstrap was pending: %+v", job)
	require.EqualValues(t, "m", job.Model, "wrong model reserved: %+v", job)
}

// An overdue re-check is the most urgent work on a key: its proof is about to
// lapse, so traffic would fall back to "probe required". Neither the discovery
// quota nor a spent safety valve may hide it behind tomorrow's discovery.
func TestOverdueRevalidationBypassesDiscoveryQuota(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	cfg.DiscoveryDailyLimit = 3
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"overdue", "fresh"}, now))
	poolPass(t, s, token, "overdue", "chat", now)
	overdueProbe(t, s, token, "overdue", now)
	exhaustDiscoveryQuota(t, s, token, 3, now)

	job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, now.Add(2*time.Minute))
	require.NoError(t, err)
	require.True(t, ok, "an exhausted discovery quota hid an overdue re-check")
	require.EqualValues(t, TierRevalidation, job.Tier, "overdue proof not scheduled as a re-check: %+v", job)
	require.EqualValues(t, "overdue", job.Model, "fresh discovery jumped ahead of an expiring proof: %+v", job)
	require.NoError(t, s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now.Add(2*time.Minute)))
	if job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, now.Add(4*time.Minute)); err != nil || ok {
		t.Fatalf("discovery quota was bypassed after the re-check: %+v %v", job, err)
	}
	status, tested, valid, next, due := poolScheduleRow(t, s, token, "overdue")
	require.EqualValues(t, "passed", status)
	require.Greater(t, valid, tested)
	require.Equal(t, next, due, "re-check not planned at due_at: next=%d due=%d", next, due)
}

// An account-level rejection (401/402/403/429) must park only that account. The
// old code wrote the shared model_pool_gates row, which silenced every sibling
// account on the same site even though nothing was wrong with them.
func TestAccountFailureBacksOffOnlyThatAccount(t *testing.T) {
	s, site, account, blockedToken, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	otherAccount, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "healthy", Enabled: true}, "")
	require.NoError(t, err)
	require.NotEqual(t, account, otherAccount)
	healthyToken, err := s.CreateAccountToken(ctx, otherAccount, "healthy-key", "secret-3", false)
	require.NoError(t, err)
	for _, token := range []int64{blockedToken, healthyToken} {
		poolSetup(t, s, token, "chat")
		poolBillingReady(t, s, token, now)
		require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	}
	job, ok, err := s.ReservePoolWork(ctx, blockedToken, poolTestOrigin, now)
	require.NoError(t, err)
	require.True(t, ok)
	require.EqualValues(t, "m", job.Model)

	// A 402 balance rejection: the pair is recorded as failed, then the worker
	// reports the failure itself.
	require.NoError(t, s.CommitPoolProbe(ctx, job, "failed", "billing_required", domain.Usage{}, now))
	require.NoError(t, s.PoolWorkFailed(ctx, job, "billing_required", now))
	require.EqualValues(t, FailureAccount, ClassifyProbeFailure(402, "billing_required"))

	var extended int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_gates WHERE next_at>?`, now.Add(2*time.Minute).Unix()).Scan(&extended))
	require.EqualValues(t, 0, extended, "an account-level failure closed the site gate")
	var until int64
	require.NoError(t, s.DB.QueryRow(`SELECT next_at FROM model_pool_account_backoffs WHERE account_id=?`, account).Scan(&until))
	require.False(t, until < now.Add(10*time.Minute).Unix(), "the rejected account was not backed off: %d", until)
	// The visit was refunded: a rejected credential must not spend the read
	// budget the healthy accounts share.
	var reads int
	require.NoError(t, s.DB.QueryRow(`SELECT COALESCE(SUM(request_count),0) FROM model_pool_origin_reads WHERE origin=?`, poolTestOrigin).Scan(&reads))
	require.EqualValues(t, 0, reads, "account-level failure kept its shared read: %d", reads)

	if job, ok, err := s.ReservePoolWork(ctx, blockedToken, poolTestOrigin, now.Add(3*time.Minute)); err != nil || ok {
		t.Fatalf("backed-off account still scheduled work: %+v %v", job, err)
	}
	healthy, ok, err := s.ReservePoolWork(ctx, healthyToken, poolTestOrigin, now.Add(3*time.Minute))
	require.NoError(t, err)
	require.True(t, ok, "a sibling account was blocked by another account's failure")
	require.EqualValues(t, healthyToken, healthy.TokenID)
	require.EqualValues(t, "m", healthy.Model)
}

// An operator trigger must still lift this account's own backoff: the manual
// action is exactly the "try again now" signal that a backoff exists to defer.
func TestManualResetLiftsAccountBackoff(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, now)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, s.PoolWorkFailed(ctx, job, "upstream_rate_limited", now))
	var until int64
	require.NoError(t, s.DB.QueryRow(`SELECT next_at FROM model_pool_account_backoffs WHERE account_id=?`, account).Scan(&until))
	require.False(t, until == 0, "429 did not back the account off")
	_, err = s.ResetTokenProbes(ctx, token, now)
	require.NoError(t, err)
	var rows int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_account_backoffs WHERE account_id=?`, account).Scan(&rows))
	require.EqualValues(t, 0, rows, "manual reset kept the account backoff")
}

// ClassifyProbeFailure is the shared vocabulary of the write and read paths, so
// its mapping is pinned down explicitly.
func TestClassifyProbeFailureMapping(t *testing.T) {
	cases := []struct {
		status int
		code   string
		want   string
	}{
		{401, "upstream_auth_rejected", FailureAccount},
		{402, "billing_required", FailureAccount},
		// A 403 is "this key may not use this model/route", not "the credential is
		// dead": parking the whole account for it hid every healthy model.
		{403, "", FailureModel},
		{429, "upstream_rate_limited", FailureAccount},
		{404, "", FailureModel},
		{400, "upstream_request_rejected", FailureModel},
		{422, "model_disabled", FailureModel},
		{200, "", FailureNone},
		{0, "model_missing", FailureModel},
		{0, "upstream_transport_unknown", FailureTransport},
		{500, "upstream_http_error", FailureTransport},
		{0, "network_error", FailureTransport},
	}
	for _, c := range cases {
		require.Equal(t, c.want, ClassifyProbeFailure(c.status, c.code), "status=%d code=%q", c.status, c.code)
	}
}
