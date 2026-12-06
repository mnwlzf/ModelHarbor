package persistence

import (
	"context"
	"database/sql"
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
	poolSetup(t, s, token, "chat") // ProbeRatePerMinute defaults to 2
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

