package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// reserveProbeIn runs reserveDueProbe inside a read transaction and reports the
// combination it picked (empty when nothing is due). The job is loaded before the
// transaction opens: the store has a single connection, so a query issued while the
// read transaction is open would wait for itself.
func reserveProbeIn(t *testing.T, s *Store, token int64, at time.Time) string {
	t.Helper()
	ctx := context.Background()
	job := poolJob(t, s, token)
	job.Model, job.Protocol = "", ""
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, reserveDueProbe(ctx, tx, &job, at))
	return job.Model
}

// A transient retry on a model that never passed must not be re-probed before its
// own next_at. Preserving the old (empty) credential on the retry row made
// reserveDueProbe's "credential differs" shortcut fire on every tick, which is how
// one 503 turned into a 15-second probe storm.
func TestTransientRetryDoesNotBypassNextAt(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))

	job := poolJob(t, s, token)
	job.Model, job.Protocol = "m", "chat"
	require.NoError(t, s.CommitPoolProbe(ctx, job, "retry", "upstream_http_error", domain.Usage{}, now))

	require.Equal(t, "", reserveProbeIn(t, s, token, now.Add(15*time.Second)), "a transient retry was re-probed 15 seconds later")
	require.Equal(t, "m", reserveProbeIn(t, s, token, now.Add(probeRetryBase+time.Minute)), "the retry never became eligible again")
}

// A transient retry on a sibling endpoint still keeps the pass another endpoint
// earned: the row's credential and validity stay put.
func TestSiblingEndpointRetryKeepsStillValidEvidence(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)

	var validBefore int64
	require.NoError(t, s.DB.QueryRow(`SELECT valid_until FROM model_pool_probes WHERE token_id=? AND model='m' AND protocol='chat'`, token).Scan(&validBefore))

	job := poolJob(t, s, token)
	job.Model, job.Protocol = "m", "chat"
	require.NoError(t, s.CommitPoolProbe(ctx, job, "retry", "upstream_rate_limited", domain.Usage{}, now.Add(time.Minute)))

	var status string
	var validAfter int64
	require.NoError(t, s.DB.QueryRow(`SELECT status,valid_until FROM model_pool_probes WHERE token_id=? AND model='m' AND protocol='chat'`, token).Scan(&status, &validAfter))
	require.Equal(t, "retry", status)
	require.Equal(t, validBefore, validAfter, "a transient retry dropped a still-valid proof")
}

// 401 is the credential, 403 is the model. Classifying both as account-level parked
// every healthy model behind one forbidden one.
func TestProbeFailureStatusSeparatesCredentialFromModel(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))

	job := poolJob(t, s, token)
	job.Model, job.Protocol = "m", "chat"
	require.NoError(t, s.CommitPoolProbe(ctx, job, "failed", "upstream_auth_rejected", domain.Usage{}, now))
	job = poolJob(t, s, token)
	require.NoError(t, s.PoolWorkFailedStatus(ctx, job, "upstream_auth_rejected", 403, now))

	var account int64
	require.NoError(t, s.DB.QueryRow(`SELECT account_id FROM account_tokens WHERE id=?`, token).Scan(&account))
	require.False(t, accountBackedOff(t, s, account, now), "a 403 parked the whole account")

	// A 401 is a dead credential: the account must back off.
	job = poolJob(t, s, token)
	require.NoError(t, s.PoolWorkFailedStatus(ctx, job, "upstream_auth_rejected", 401, now))
	require.True(t, accountBackedOff(t, s, account, now), "a 401 did not park the account")
}

func accountBackedOff(t *testing.T, s *Store, account int64, now time.Time) bool {
	t.Helper()
	var next int64
	err := s.DB.QueryRow(`SELECT next_at FROM model_pool_account_backoffs WHERE account_id=?`, account).Scan(&next)
	if err != nil {
		return false
	}
	return next > now.Unix()
}

// Evidence recorded against one site configuration must not be inherited by a new
// one: after an endpoint change, a transient failure on the new target used to be
// promoted to "passed" on the strength of the old endpoint's proof.
func TestEvidenceDoesNotCrossConfiguration(t *testing.T) {
	s, site, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	snapA, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "passed", "", "probe", snapA, now, time.Hour))

	// Changing the site options changes the configuration fingerprint. Probe
	// evidence survives that edit on purpose; it must simply stop applying.
	require.NoError(t, s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{GlobalWeight: 1, ProxyURL: "http://proxy.test:8080"}))
	// The site edit marks the old catalog unavailable; a real key would re-read it.
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now.Add(time.Second)))
	snapB, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	require.NotEqual(t, snapA.Config, snapB.Config, "fixture produced one configuration")

	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "retry", "upstream_rate_limited", "probe", snapB, now.Add(time.Minute), time.Hour))

	var status string
	var valid int64
	require.NoError(t, s.DB.QueryRow(`SELECT status,valid_until FROM protocol_evidence WHERE token_id=? AND model='m' AND feature='tools'`, token).Scan(&status, &valid))
	require.Equal(t, "retry", status)
	require.EqualValues(t, 0, valid, "a transient failure inherited the previous configuration's validity")
}

// A manual reset must clear the capability state as well: the coding cooldown, the
// failure counter and the stored probe turn all describe the pre-reset target.
func TestResetTokenProbesClearsCapabilityState(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)

	snap := mustSnapshot(t, s, token)
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "failed", "upstream_request_rejected", "probe", snap, now, time.Hour))
	_, err := s.DB.ExecContext(ctx, `INSERT INTO protocol_probe_turns(token_id,model,protocol,client_protocol,call_id,name,arguments,credential,endpoint,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		token, "m", "chat", "chat", "call-1", "f", "{}", snap.Credential, snap.Endpoint, now.Add(time.Hour).Unix())
	require.NoError(t, err)
	// A site-wide gate belongs to the origin, not to this key.
	_, err = s.DB.ExecContext(ctx, `INSERT INTO model_pool_gates(origin,next_at) VALUES(?,?) ON CONFLICT(origin) DO UPDATE SET next_at=excluded.next_at`, PoolOrigin("http://example.com"), now.Add(time.Hour).Unix())
	require.NoError(t, err)

	_, err = s.ResetTokenProbes(ctx, token, now)
	require.NoError(t, err)

	var status string
	var failCount int
	var tested int64
	require.NoError(t, s.DB.QueryRow(`SELECT status,fail_count,tested_at FROM protocol_evidence WHERE token_id=? AND model='m' AND feature='tools'`, token).Scan(&status, &failCount, &tested))
	require.Equal(t, "unverified", status)
	require.EqualValues(t, 0, failCount)
	require.EqualValues(t, 0, tested)

	var turns int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM protocol_probe_turns WHERE token_id=?`, token).Scan(&turns))
	require.EqualValues(t, 0, turns, "the pre-reset probe turn survived")

	var gate int64
	require.NoError(t, s.DB.QueryRow(`SELECT next_at FROM model_pool_gates WHERE origin=?`, PoolOrigin("http://example.com")).Scan(&gate))
	require.Greater(t, gate, now.Unix(), "a manual reset deleted the shared site gate")
}

// An unchanged decision must not write a row on every 15-second tick.
func TestUnchangedDecisionIsThrottled(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")

	job := poolJob(t, s, token)
	s.recordPoolDecision(ctx, job, "stopped", "queue_empty", now)
	var rows int
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_probe_decisions WHERE token_id=?`, token).Scan(&rows))
	require.EqualValues(t, 1, rows)

	s.recordPoolDecision(ctx, job, "stopped", "queue_empty", now.Add(15*time.Second))
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_probe_decisions WHERE token_id=?`, token).Scan(&rows))
	require.EqualValues(t, 1, rows, "an unchanged decision was written again 15 seconds later")

	// The heartbeat refreshes the timestamp, and a new reason is recorded at once.
	s.recordPoolDecision(ctx, job, "stopped", "queue_empty", now.Add(probeDecisionHeartbeat+time.Second))
	s.recordPoolDecision(ctx, job, "stopped", "billing", now.Add(probeDecisionHeartbeat+2*time.Second))
	require.NoError(t, s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_probe_decisions WHERE token_id=?`, token).Scan(&rows))
	require.EqualValues(t, 2, rows, "decision rows=%d", rows)
}

// A key whose automatic pool is switched off is blocked, not unverified: the card
// and the detail modal must tell the same story.
func TestOverviewReportsPoolDisabledAsBlocked(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)

	cfg.Enabled = false
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))

	overview, err := s.ModelPoolOverview(ctx, 1, 20, "m")
	require.NoError(t, err)
	require.Len(t, overview.Models, 1)
	require.Equal(t, "blocked", overview.Models[0].State, "pool_disabled still read as pending")
}

// A hard probe failure is a red state on the key page, not "needs a probe".
func TestPoolStatusReportsFailedProbe(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	job := poolJob(t, s, token)
	job.Model, job.Protocol = "m", "chat"
	require.NoError(t, s.CommitPoolProbe(ctx, job, "failed", "upstream_request_rejected", domain.Usage{}, now))

	status, err := s.PoolStatus(ctx, token)
	require.NoError(t, err)
	require.NotEmpty(t, status.Probes)
	require.Equal(t, "probe_failed", status.Probes[0].RouteState)
	require.True(t, status.Active, "a live key reported itself inactive")
}

// The first lane may burst, but not past the configured probes-per-minute. It used
// to fire the whole first-check queue one per second regardless of the rate.
func TestFirstLaneHonoursPerMinuteRate(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	// 默认配置已经「不设上限」（rate 0），这个用例要测的是显式写了 2 之后的行为。
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.ProbeRatePerMinute = 2
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, catalog, []string{"a", "b", "c"}, now))
	// Finish the second visit so its lease is released; the rate window, not the
	// lease, is what must stop the third one.
	second := firstReserve(t, s, token, now.Add(time.Second))
	require.NoError(t, s.CommitPoolProbe(ctx, second, "passed", "", domain.Usage{}, now.Add(2*time.Second)))
	_, ok, err := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now.Add(3*time.Second))
	require.NoError(t, err)
	require.False(t, ok, "the first lane exceeded ProbeRatePerMinute")
	// Once the minute rolls over the lane continues.
	_, ok, err = s.ReserveFirstPoolWork(ctx, token, "https://first.example", now.Add(2*time.Minute))
	require.NoError(t, err)
	require.True(t, ok, "the first lane never resumed after the rate window")
}

// A reservation must never shorten the shared origin gate: writing its own ~30
// second pacing slot over a 15-60 minute backoff reopened the site for every
// account on it, including the ones the backoff was protecting.
func TestReservePoolWorkNeverShortensSiteGate(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	origin := PoolOrigin("http://example.com")
	require.NotEmpty(t, origin)
	gateUntil := now.Add(time.Hour).Unix()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_gates(origin,next_at) VALUES(?,?) ON CONFLICT(origin) DO UPDATE SET next_at=excluded.next_at`, origin, gateUntil)
	require.NoError(t, err)
	// A manual window is the one band allowed to run while the gate is closed, so
	// the reservation really does reach the gate upsert.
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET manual_until=? WHERE token_id=?`, now.Add(30*time.Minute).Unix(), token)
	require.NoError(t, err)
	firstBilling(t, s, token, now)

	_, ok, err := s.ReservePoolWork(ctx, token, origin, now)
	require.NoError(t, err)
	require.True(t, ok, "fixture granted no reservation, so the gate was never written")

	var gate int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT next_at FROM model_pool_gates WHERE origin=?`, origin).Scan(&gate))
	require.EqualValues(t, gateUntil, gate, "a reservation shortened the site gate back to the probe cadence")
}

// A worker whose lease was taken over may not rewrite the key's config: that is
// the live visit's state, and the old visit's delay would pause a key that has
// already moved on. The account backoff is fenced the same way: the lease only
// moves on when the key was reset or the site repaired, and both paths clear that
// table on purpose, so a late 401 must not re-park the fresh credential.
func TestStaleWorkerDoesNotRewritePoolConfig(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	w := poolJob(t, s, token)
	w.Origin = PoolOrigin("http://example.com")
	manual := now.Add(30 * time.Minute).Unix()
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_config SET manual_until=?,last_error='live',backoff_until=? WHERE token_id=?`, manual, now.Add(20*time.Minute).Unix(), token)
	require.NoError(t, err)
	var refreshBefore int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT next_refresh FROM model_pool_config WHERE token_id=?`, token).Scan(&refreshBefore))
	// A newer visit took the lease: poolCurrent now reports a conflict.
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET lease_visit=lease_visit+1 WHERE token_id=?`, token)
	require.NoError(t, err)

	require.NoError(t, s.PoolWorkFailedStatus(ctx, w, "upstream_timeout", 504, now))

	var lastError string
	var backoff, manualAfter, nextRefresh int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT last_error,backoff_until,manual_until,next_refresh FROM model_pool_config WHERE token_id=?`, token).Scan(&lastError, &backoff, &manualAfter, &nextRefresh))
	require.Equal(t, "live", lastError, "a stale worker rewrote the live visit's last_error")
	require.EqualValues(t, now.Add(20*time.Minute).Unix(), backoff, "a stale worker pushed the key's pause")
	require.EqualValues(t, manual, manualAfter, "a stale worker cleared the manual window")
	require.EqualValues(t, refreshBefore, nextRefresh, "a stale worker pushed the catalog refresh")

	// The account-scoped response is fenced by the same lease: a late 401 belongs
	// to a credential the reset already replaced.
	var account int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT account_id FROM account_tokens WHERE id=?`, token).Scan(&account))
	require.NoError(t, s.PoolWorkFailedStatus(ctx, w, "upstream_auth_rejected", 401, now))
	require.False(t, accountBackedOff(t, s, account, now), "a stale 401 re-parked the account the reset had just cleared")
	// The shared origin gate is fenced too: UpdateSiteConfiguration cleared it when
	// it repaired the address, and a late worker must not close it again.
	var gates int
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_gates WHERE next_at>?`, now.Add(time.Minute).Unix()).Scan(&gates))
	require.EqualValues(t, 0, gates, "a stale worker re-closed the shared origin gate")
}

// A 403 is "this key may not use this model", not a site outage: it must not close
// the shared origin gate and must not clear the operator's manual window.
func TestForbiddenModelDoesNotCloseSiteGateOrManualWindow(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	origin := PoolOrigin("http://example.com")
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_gates(origin,next_at) VALUES(?,0) ON CONFLICT(origin) DO UPDATE SET next_at=0`, origin)
	require.NoError(t, err)
	manual := now.Add(30 * time.Minute).Unix()
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET manual_until=? WHERE token_id=?`, manual, token)
	require.NoError(t, err)

	w := poolJob(t, s, token)
	w.Origin, w.Model, w.Protocol = origin, "m", "chat"
	require.NoError(t, s.PoolWorkFailedStatus(ctx, w, "upstream_auth_rejected", 403, now))

	var gate, manualAfter int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT next_at FROM model_pool_gates WHERE origin=?`, origin).Scan(&gate))
	require.EqualValues(t, 0, gate, "a 403 closed the site gate for every sibling account")
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT manual_until FROM model_pool_config WHERE token_id=?`, token).Scan(&manualAfter))
	require.EqualValues(t, manual, manualAfter, "a 403 cleared the manual priority window")
	var account int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT account_id FROM account_tokens WHERE id=?`, token).Scan(&account))
	require.False(t, accountBackedOff(t, s, account, now), "a 403 parked the whole account")
}

// The same model-level verdict on the first-check lane must not close the shared
// first gate: one unusable model queued every other key's first check behind it.
func TestFirstLaneModelRejectionDoesNotCloseFirstGate(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, catalog, []string{"m"}, now))
	probe := firstReserve(t, s, token, now.Add(time.Second))
	require.Equal(t, "m", probe.Model)
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_first_gates SET next_at=0 WHERE origin=?`, probe.Origin)
	require.NoError(t, err)

	for _, status := range []int{400, 404, 422} {
		require.NoError(t, s.PoolWorkFailedStatus(ctx, probe, "upstream_request_rejected", status, now.Add(2*time.Second)))
		var gate int64
		require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT next_at FROM model_pool_first_gates WHERE origin=?`, probe.Origin).Scan(&gate))
		require.EqualValues(t, 0, gate, "a %d first-check rejection closed the shared first gate", status)
	}
}

// The first lane must honour the key's own catalog-failure pause; ignoring it
// re-read a catalog the site had just refused.
func TestFirstLaneHonoursKeyBackoff(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_config SET backoff_until=? WHERE token_id=?`, now.Add(30*time.Minute).Unix(), token)
	require.NoError(t, err)

	_, ok, err := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now)
	require.NoError(t, err)
	require.False(t, ok, "the first lane ignored the key's catalog-failure pause")
}

// The first lane shares the key's daily probe budget with the maintenance lane: it
// must count every paid visit kind, not only its own.
func TestFirstLaneCountsEveryPaidVisitKind(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat")
	cfg.ProbeDailyLimit = domain.MinProbeDailySafetyLimit // one model: valve == cap
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, catalog, []string{"m"}, now))
	// A day's worth of paid probes the maintenance lane already spent, all in kinds
	// the first lane used to ignore. Another origin keeps the hourly cap out of it.
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,'https://elsewhere.example',?,'manual',?)`, token, now.Unix(), cfg.ProbeDailyLimit)
	require.NoError(t, err)

	_, ok, err := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now.Add(time.Second))
	require.NoError(t, err)
	require.False(t, ok, "the first lane spent a daily budget the maintenance lane already used")
}

// The daily cap is one hard ceiling shared by both lanes: a key that already
// spent its day in the maintenance lane must not get a second budget from the
// one-time check. The cap is deliberately not lifted by the catalog size — that
// growth is what let a large catalog spend three times the configured budget.
func TestFirstLaneSharesHardDailyCap(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	names := make([]string, 17)
	for i := range names {
		names[i] = fmt.Sprintf("m%d", i)
	}
	cfg := poolSetup(t, s, token, "chat")
	cfg.ProbeDailyLimit = domain.MinProbeDailySafetyLimit
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, catalog, names, now))
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,'https://elsewhere.example',?,'probe',49)`, token, now.Unix())
	require.NoError(t, err)

	_, ok, err := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now.Add(time.Second))
	require.NoError(t, err)
	require.False(t, ok, "the first lane overspent the key's hard daily cap")
}

// The origin's hourly budget counts the retained read table too; a lane that only
// reads its own visit rows can spend an hour the site already used.
func TestFirstLaneCountsRetainedOriginReads(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_origin_reads(origin,at,request_count) VALUES('https://first.example',?,30)`, now.Unix())
	require.NoError(t, err)

	_, ok, err := s.ReserveFirstPoolWork(ctx, token, "https://first.example", now)
	require.NoError(t, err)
	require.False(t, ok, "the first lane ignored the origin's retained read count")
}

// A rejected credential never read a model, so the first lane must give the site's
// hourly read back exactly as the maintenance lane does.
func TestFirstLaneRefundsOriginReadOnAccountFailure(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	var reads int
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_origin_reads WHERE origin='https://first.example'`).Scan(&reads))
	require.EqualValues(t, 1, reads)

	require.NoError(t, s.PoolWorkFailedStatus(ctx, catalog, "upstream_auth_rejected", 401, now))
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_origin_reads WHERE origin='https://first.example'`).Scan(&reads))
	require.EqualValues(t, 0, reads, "the rejected first check kept spending the site's hourly read budget")
}

// A stale first-check worker must not rewrite the shared queue row: its next_at and
// attempt count belong to the worker that took the lease over. The account-scoped
// response is fenced the same way: the lease only moves on when the key was reset or
// rotated, and re-parking the account would freeze the fresh credential on the old
// one's rejection.
func TestStaleFirstWorkerDoesNotRewriteQueue(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_config SET lease_visit=lease_visit+1 WHERE token_id=?`, token)
	require.NoError(t, err)
	var nextBefore int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT next_at FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&nextBefore))

	require.NoError(t, s.PoolWorkFailedStatus(ctx, catalog, "catalog_unavailable", 503, now))

	var next int64
	var status string
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT next_at,status FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&next, &status))
	require.EqualValues(t, nextBefore, next, "a stale first check pushed the queue's next attempt")
	require.Equal(t, "pending", status)

	var account int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT account_id FROM account_tokens WHERE id=?`, token).Scan(&account))
	require.NoError(t, s.PoolWorkFailedStatus(ctx, catalog, "upstream_auth_rejected", 401, now))
	require.False(t, accountBackedOff(t, s, account, now), "a stale 401 re-parked an account that had already been reset")
	// The lease must be released even though the visit is stale, otherwise every
	// other new key on the same origin waits out the five-minute lease.
	var lease int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT lease_until FROM model_pool_first_gates WHERE origin='https://first.example'`).Scan(&lease))
	require.EqualValues(t, 0, lease, "a stale first check left the origin lease in place")
}

// A key that selects one protocol must not make its models "blocked": the leftover
// probe row of an unchecked protocol used to outrank "pending" for every key.
func TestOverviewUncheckedProtocolDoesNotBlockModel(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cfg := poolSetup(t, s, token, "chat", "messages")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	cfg.Protocols = []string{"chat"}
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))

	overview, err := s.ModelPoolOverview(ctx, 1, 20, "m")
	require.NoError(t, err)
	require.Len(t, overview.Models, 1)
	require.Equal(t, "pending", overview.Models[0].State, "an unchecked protocol marked the model blocked")
	states := map[string]string{}
	for _, src := range overview.Models[0].Sources {
		for _, p := range src.Protocols {
			states[p.Protocol] = p.RouteState
		}
	}
	require.Equal(t, "protocol_disabled", states["messages"], "the unchecked protocol vanished from the detail")
	require.Equal(t, "probe_required", states["chat"])
}

// A probe that failed against an endpoint the site no longer exposes describes a
// target that no longer exists: the key page must say "needs a probe", not "failed".
func TestPoolStatusReportsRemovedEndpointAsProbeRequired(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	var sealed string
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT credential FROM account_tokens WHERE id=?`, token).Scan(&sealed))
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='failed',tested_at=?,error_code='upstream_request_rejected',credential=?,endpoint='stale-endpoint-hash' WHERE token_id=? AND model='m' AND protocol='chat'`, now.Unix(), sealed, token)
	require.NoError(t, err)

	status, err := s.PoolStatus(ctx, token)
	require.NoError(t, err)
	require.NotEmpty(t, status.Probes)
	require.Equal(t, "probe_required", status.Probes[0].RouteState, "a failed probe on a removed endpoint still read as probe_failed")
}

// A rotated credential must start its own capability cooldown: inheriting the
// replaced key's fail_count parked a brand-new key at the multi-day cadence.
func TestRotatedCredentialStartsNewEvidenceCooldown(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	snap := mustSnapshot(t, s, token)
	for i := 0; i < 3; i++ {
		require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "failed", "upstream_request_rejected", "probe", snap, now.Add(time.Duration(i)*time.Second), time.Hour))
	}
	var fails int
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT fail_count FROM protocol_evidence WHERE token_id=? AND model='m' AND feature='tools'`, token).Scan(&fails))
	require.EqualValues(t, 3, fails, "consecutive failures were not counted")

	// The credential rotates, the configuration does not.
	_, err := s.DB.ExecContext(ctx, `UPDATE account_tokens SET credential='rotated-sealed' WHERE id=?`, token)
	require.NoError(t, err)
	rotated := mustSnapshot(t, s, token)
	require.NotEqual(t, snap.Credential, rotated.Credential)
	require.Equal(t, snap.Config, rotated.Config)

	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "failed", "upstream_request_rejected", "probe", rotated, now.Add(10*time.Second), time.Hour))
	var credential string
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT credential,fail_count FROM protocol_evidence WHERE token_id=? AND model='m' AND feature='tools'`, token).Scan(&credential, &fails))
	require.Equal(t, rotated.Credential, credential, "the new credential's failure stayed attributed to the old one")
	require.EqualValues(t, 1, fails, "the new credential inherited the old key's failure count")
}

// The probe row's own failure counter is per credential too: a rotated key must not
// inherit the parked retry cadence of the key it replaced.
func TestRotatedCredentialStartsNewProbeCooldown(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	var sealed string
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT credential FROM account_tokens WHERE id=?`, token).Scan(&sealed))
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET credential=?,fail_count=?,tested_at=?,next_at=0 WHERE token_id=? AND model='m' AND protocol='chat'`, sealed, probeFailureLimit, now.Unix(), token)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE account_tokens SET credential='rotated-sealed' WHERE id=?`, token)
	require.NoError(t, err)

	w := poolJob(t, s, token)
	w.Model, w.Protocol = "m", "chat"
	require.NoError(t, s.CommitPoolProbe(ctx, w, "failed", "upstream_request_rejected", domain.Usage{}, now))

	var fails int
	var next int64
	require.NoError(t, s.DB.QueryRowContext(ctx, `SELECT fail_count,next_at FROM model_pool_probes WHERE token_id=? AND model='m' AND protocol='chat'`, token).Scan(&fails, &next))
	require.EqualValues(t, 1, fails, "the new credential inherited the old key's failure count")
	require.EqualValues(t, now.Add(channelRetryBase).Unix(), next, "the new credential inherited the parked retry cadence")
}
