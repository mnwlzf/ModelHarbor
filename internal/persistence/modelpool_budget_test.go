package persistence

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/observability"
)

// budgetSink records the events the scheduler publishes about the probe budget.
type budgetSink struct {
	mu     sync.Mutex
	events []observability.Event
}

func (b *budgetSink) WriteBatch(_ context.Context, events []observability.Event) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, events...)
	return nil
}

func (b *budgetSink) find(kind, reason string) []observability.Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []observability.Event{}
	for _, e := range b.events {
		if e.Kind == kind && (reason == "" || e.Reason == reason) {
			out = append(out, e)
		}
	}
	return out
}

// observeBudget installs a sink for one test and returns it flushed on demand.
// The pause bookkeeping is process-wide and keyed by token id, so every test
// starts from a clean slate (each test database starts token ids at 1).
func observeBudget(t *testing.T) *budgetSink {
	t.Helper()
	probeBudgetPause.Lock()
	probeBudgetPause.marks = map[int64]budgetPauseMark{}
	probeBudgetPause.Unlock()
	sink := &budgetSink{}
	observability.Register(sink)
	t.Cleanup(func() {
		_ = observability.Flush(context.Background())
		observability.Close()
	})
	return sink
}

func (b *budgetSink) flush(t *testing.T) {
	t.Helper()
	require.NoError(t, observability.Flush(context.Background()))
}

// reserveProbeOnce reserves one visit and fails the test on error, reporting the
// reason the scheduler refused it.
func reserveProbeOnce(t *testing.T, s *Store, token int64, origin string, at time.Time) (PoolWork, bool) {
	t.Helper()
	job, ok, err := s.ReservePoolWork(context.Background(), token, origin, at)
	require.NoError(t, err)
	return job, ok
}

// A key that reached its daily cap stops *active* probing: the third probe of a
// two-probe day is refused, the refusal is reported as budget.reject, and the
// pause is reported once.
func TestProbeBudgetStopsActiveProbingAtDailyCap(t *testing.T) {
	sink := observeBudget(t)
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	cfg.ProbeDailyLimit = 2
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"a", "b", "c"}, now))

	origin := poolTestOrigin
	first, ok := reserveProbeOnce(t, s, token, origin, now.Add(time.Minute))
	require.True(t, ok, "the first probe of the day was refused")
	require.Equal(t, "a", first.Model)
	require.NoError(t, s.CommitPoolProbe(ctx, first, "passed", "", domain.Usage{}, now.Add(time.Minute)))

	second, ok := reserveProbeOnce(t, s, token, origin, now.Add(4*time.Minute))
	require.True(t, ok, "the second probe of the day was refused")
	require.Equal(t, "b", second.Model)
	require.NoError(t, s.CommitPoolProbe(ctx, second, "passed", "", domain.Usage{}, now.Add(4*time.Minute)))
	mid, err := s.ProbeBudget(ctx, token, now.Add(5*time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 2, mid.DailyUsed, "the ledger did not record both probes: %+v", mid)

	// The candidate is still selected before the budget decides, so the refused
	// job carries a model; what matters is that it was never reserved.
	third, ok := reserveProbeOnce(t, s, token, origin, now.Add(8*time.Minute))
	require.False(t, ok, "the third probe ran past the daily cap: %+v", third)
	var decision, reason string
	require.NoError(t, s.DB.QueryRow(`SELECT decision,reason FROM model_pool_probe_decisions WHERE token_id=? ORDER BY at DESC,id DESC LIMIT 1`, token).Scan(&decision, &reason))
	require.Equal(t, "skipped", decision)
	require.Equal(t, "budget_rate", reason, "the refusal did not name the daily budget")

	budget, err := s.ProbeBudget(ctx, token, now.Add(8*time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 2, budget.DailyUsed)
	require.EqualValues(t, 2, budget.DailyLimit)
	require.True(t, budget.Paused, "an exhausted budget did not pause probing")

	sink.flush(t)
	rejects := sink.find(observability.KindBudgetReject, "daily")
	require.NotEmpty(t, rejects, "the refused probe was not reported as budget.reject")
	require.Equal(t, "rejected", rejects[0].Outcome)
	require.Equal(t, "discovery", rejects[0].Trigger, "the refused band must report its trigger")
	pauses := sink.find(observability.KindBudgetPause, "daily_exhausted")
	require.EqualValues(t, 1, len(pauses), "the pause was not reported exactly once: %v", pauses)
	require.EqualValues(t, 2, pauses[0].Fields["used"])
	require.EqualValues(t, 2, pauses[0].Fields["limit"])
}

// The day rolls over on its own: the same key schedules again at the next UTC
// midnight without any operator action.
func TestProbeBudgetResumesAtUTCMidnight(t *testing.T) {
	sink := observeBudget(t)
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	cfg.ProbeDailyLimit = 1
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	// The simulated clock crosses a UTC day, so the paid-probe confirmation must
	// outlive it.
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(72 * time.Hour).Format(time.RFC3339)}))
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"a", "b"}, now))

	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now.Add(time.Minute))
	require.True(t, ok)
	require.Equal(t, "a", job.Model)
	require.NoError(t, s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now.Add(time.Minute)))
	// A second model is still waiting, so this refusal is a real budget refusal
	// (and not an empty queue).
	refused, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now.Add(4*time.Minute))
	require.False(t, ok, "probing continued past the daily cap: %+v", refused)
	var decision, reason string
	require.NoError(t, s.DB.QueryRow(`SELECT decision,reason FROM model_pool_probe_decisions WHERE token_id=? ORDER BY at DESC,id DESC LIMIT 1`, token).Scan(&decision, &reason))
	require.Equal(t, "skipped", decision)
	require.Equal(t, "budget_rate", reason, "the refusal did not name the daily budget")
	// The next business day starts a fresh ledger.
	nextDay := bizclock.NextDayStart(now).Add(time.Hour)
	// Make the evidence old enough for the cold-warm band.
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET tested_at=?,valid_until=?,next_at=? WHERE token_id=? AND model='a'`, nextDay.Add(-25*time.Hour).Unix(), nextDay.Add(-time.Hour).Unix(), nextDay.Add(-time.Hour).Unix(), token)
	require.NoError(t, err)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"a", "b"}, nextDay))
	job, ok = reserveProbeOnce(t, s, token, poolTestOrigin, nextDay.Add(time.Minute))
	require.True(t, ok, "the new UTC day did not resume probing: %+v", job)
	sink.flush(t)
	require.NotEmpty(t, sink.find(observability.KindBudgetPause, "daily_exhausted"), "the pause was not reported")
	require.NotEmpty(t, sink.find(observability.KindBudgetResume, "day_rollover"), "the automatic rollover was not reported")
}

// The operator reset resumes probing immediately and reports budget.resume.
func TestProbeBudgetResetResumesImmediately(t *testing.T) {
	sink := observeBudget(t)
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	cfg.ProbeDailyLimit = 1
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"a", "b"}, now))
	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now.Add(time.Minute))
	require.True(t, ok)
	require.NoError(t, s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now.Add(time.Minute)))
	if _, ok = reserveProbeOnce(t, s, token, poolTestOrigin, now.Add(4*time.Minute)); ok {
		t.Fatal("probing continued past the daily cap")
	}
	used, err := s.ResetProbeBudgetAt(ctx, token, now.Add(5*time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 1, used, "the reset did not report what it cleared")
	// The reset only moves the ledger: the visit rows stay for the audit trail.
	budget, err := s.ProbeBudget(ctx, token, now.Add(5*time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 0, budget.DailyUsed, "the reset kept today's usage")
	require.False(t, budget.Paused)
	require.NotEmpty(t, budget.ResetAt)
	job, ok = reserveProbeOnce(t, s, token, poolTestOrigin, now.Add(6*time.Minute))
	require.True(t, ok, "probing did not resume after the reset: %+v", job)
	sink.flush(t)
	resumes := sink.find(observability.KindBudgetResume, "manual_reset")
	require.EqualValues(t, 1, len(resumes), "the reset was not reported: %v", resumes)
}

// The recovery ladder is 10 → 20 → 40 → 60 minutes and stays at the ceiling.
func TestChannelRecoveryLadder(t *testing.T) {
	want := []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 60 * time.Minute, 60 * time.Minute, 60 * time.Minute}
	for i, delay := range want {
		require.Equal(t, delay, channelRetryDelay(i+1), "attempt %d", i+1)
		require.Equal(t, delay, channelRetryDelay(i+1), "the ladder must be deterministic")
	}
	require.Equal(t, 10*time.Minute, channelRetryDelay(0), "the zero value must not be shorter than the first step")
	require.Equal(t, 60*time.Minute, channelRetryDelay(1000), "the ladder must stay capped")
	// Jitter stays inside its bounded band and is stable for a channel.
	for _, attempt := range []int{1, 2, 3, 4} {
		base := channelRetryDelay(attempt)
		a := channelRecoveryDelay(attempt, 12345)
		b := channelRecoveryDelay(attempt, 12345)
		require.Equal(t, a, b, "jitter is not stable for attempt %d", attempt)
		require.GreaterOrEqual(t, a, base, "jitter shortened the step")
		require.Less(t, a, base+base/10+time.Second, "jitter exceeded a tenth of the step")
	}
	require.NotEqual(t, channelRecoveryDelay(1, 1), channelRecoveryDelay(1, 2), "jitter ignores its seed")
}

// The cold-warm band only touches idle channels: a channel that carried
// business traffic within the cold-warm window proves itself and is skipped.
func TestColdWarmSkipsChannelsWithTraffic(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"busy", "idle"}, now))
	poolPass(t, s, token, "busy", "chat", now)
	poolPass(t, s, token, "idle", "chat", now)
	// Both proofs are older than the cold-warm age and their planned slot passed.
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET tested_at=?,valid_until=?,next_at=?,due_at=? WHERE token_id=?`, now.Add(-coldWarmAge-time.Hour).Unix(), now.Add(-time.Hour).Unix(), now.Add(-time.Hour).Unix(), now.Add(-time.Hour).Unix(), token)
	require.NoError(t, err)
	// The busy channel was used by a real request one hour ago.
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "busy", "chat", "chat", "basic", "passed", "", "business_request", snapshot, now.Add(-time.Hour), time.Hour))

	job, ok := reserveProbeOnce(t, s, token, poolTestOrigin, now)
	require.True(t, ok, "the idle channel was not pre-warmed")
	require.Equal(t, "idle", job.Model, "a channel with traffic was re-probed: %+v", job)
	require.Equal(t, TierRevalidation, job.Tier, "the pre-warm must run in the scheduled band")
	require.NoError(t, s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, now))
	if job, ok = reserveProbeOnce(t, s, token, poolTestOrigin, now.Add(3*time.Minute)); ok {
		t.Fatalf("a channel with business traffic was re-probed: %+v", job)
	}
}

// A failed challenge must not extend the business cooldown it is trying to
// disprove: otherwise one 503 keeps the channel dark forever.
func TestChallengeFailureDoesNotExtendBusinessCooldown(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	poolBillingReady(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)
	scope := "token:" + strconv.FormatInt(token, 10)
	require.NoError(t, s.SetCooldown(ctx, scope, "upstream_rate_limited", now.Add(-time.Minute)))
	cooldownBefore := cooldownUntil(t, s, scope)
	require.NotEmpty(t, cooldownBefore)

	job, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, now.Add(time.Minute))
	require.NoError(t, err)
	require.True(t, ok, "the recovery probe was not reserved")
	require.Equal(t, TierRecovery, job.Tier)
	require.NotEmpty(t, job.Recovery, "the recovery visit lost its cooldown scope")
	job.Challenge = true
	require.NoError(t, s.CommitPoolProbe(ctx, job, "retry", "upstream_http_error", domain.Usage{}, now.Add(time.Minute)))

	cooldownAfter := cooldownUntil(t, s, scope)
	require.Equal(t, cooldownBefore, cooldownAfter, "a failed challenge extended the business cooldown (%s -> %s)", cooldownBefore, cooldownAfter)

	// A passing challenge, in contrast, clears the cooldown it proved gone.
	job2, ok, err := s.ReservePoolWork(ctx, token, poolTestOrigin, now.Add(3*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	job2.Challenge = true
	require.NoError(t, s.CommitPoolProbe(ctx, job2, "passed", "", domain.Usage{}, now.Add(3*time.Minute)))
	require.Empty(t, cooldownUntil(t, s, scope), "a passing challenge kept the business cooldown")
}

// cooldownUntil reads one cooldown's expiry.
func cooldownUntil(t *testing.T, s *Store, scope string) string {
	t.Helper()
	var until string
	err := s.DB.QueryRow(`SELECT until_at FROM gateway_cooldowns WHERE scope=?`, scope).Scan(&until)
	if err != nil {
		return ""
	}
	return until
}
