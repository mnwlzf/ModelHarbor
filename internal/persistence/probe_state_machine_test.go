package persistence

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

// probeStateStore prepares one key whose basic probe already passed under a
// coding profile, so the only visits left to reserve are capability visits.
func probeStateStore(t *testing.T, endpoints ...string) (*Store, int64, int64, time.Time) {
	t.Helper()
	s, site, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	options := domain.SiteOptions{GlobalWeight: 1}
	for _, endpoint := range endpoints {
		options.APIEndpoints = append(options.APIEndpoints, domain.APIEndpoint{URL: endpoint, Enabled: true})
	}
	err := s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", options)
	require.NoError(t, err)
	rate := 1.0
	err = s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339)})
	require.NoError(t, err)
	cfg := poolSetup(t, s, token, "chat")
	cfg.ProbeProfile, cfg.RefreshMinutes, cfg.ProbeDailyLimit, cfg.ProbeValidityHours = "coding", 1440, 50, 24
	cfg.ProbeReasoning = true
	err = s.SetPoolConfig(ctx, token, cfg)
	require.NoError(t, err)
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	return s, site, token, now
}

// markAllBasicCapabilitiesPassed stores the capabilities that precede the
// two-visit chains, so the reservation selects a chain start instead of one of
// the plainly passed checks.
func markAllBasicCapabilitiesPassed(t *testing.T, s *Store, token int64, snapshot ProtocolSnapshot, now time.Time) {
	t.Helper()
	for _, feature := range []string{"streaming", "tools", "tool_roundtrip", "streaming_tools", "reasoning", "streaming_reasoning"} {
		savePassedCapability(t, s, token, snapshot, feature, now, 2*time.Hour)
	}
}

// A tool chain belongs to the host that produced the upstream tool-call id.
// Endpoint B must not replay endpoint A's turn, and the follow-up must be able
// to return to A explicitly.
func TestProbeToolTurnStaysOnTheEndpointThatProducedIt(t *testing.T) {
	s, _, token, now := probeStateStore(t, "http://a.example.com", "http://b.example.com")
	ctx := context.Background()
	snapA, err := s.ProtocolSnapshotForBase(ctx, token, "http://a.example.com")
	require.NoError(t, err)
	snapB, err := s.ProtocolSnapshotForBase(ctx, token, "http://b.example.com")
	require.NoError(t, err)
	job := poolJob(t, s, token)
	job.Model, job.Protocol, job.ClientProtocol, job.Feature = "m", "chat", "chat", "tools"
	job.ProtocolSnapshot = snapA
	turn := ProbeToolTurn{ID: "call-a", Name: "modelharbor_echo", Arguments: `{"value":"harbor-ok"}`}
	err = s.CommitCodingProbe(ctx, job, "passed", "", &turn, now.Add(time.Minute))
	require.NoError(t, err)
	var endpoint, base string
	err = s.DB.QueryRowContext(ctx, `SELECT endpoint,base_url FROM protocol_probe_turns WHERE token_id=?`, token).Scan(&endpoint, &base)
	require.NoError(t, err)
	if endpoint != snapA.Endpoint || base != "http://a.example.com" {
		t.Fatalf("turn not bound to its host: endpoint=%q base=%q", endpoint, base)
	}
	// A visit that rotated to the sibling endpoint must not reuse A's turn.
	other := job
	other.ProtocolSnapshot = snapB
	_, err = s.ProbeToolTurn(ctx, other, now.Add(2*time.Minute))
	require.True(t, errors.Is(err, sql.ErrNoRows), "sibling endpoint reused the stored turn: %v", err)
	// The visit can be pinned back to the host that owns the chain.
	pinned, err := s.ProbeToolTurnBase(ctx, job, now.Add(2*time.Minute))
	if err != nil || pinned != "http://a.example.com" {
		t.Fatalf("pinned base = %q, err=%v", pinned, err)
	}
	got, err := s.ProbeToolTurn(ctx, job, now.Add(2*time.Minute))
	if err != nil || got.ID != "call-a" || got.BaseURL != "http://a.example.com" {
		t.Fatalf("turn not readable on its own endpoint: %+v %v", got, err)
	}
}

// Switching the site to another host must invalidate the stored turn instead of
// leaving a follow-up that can never run; the fresh chain then completes within
// two visits.
func TestStaleProbeTurnIsDiscardedAfterEndpointSwitch(t *testing.T) {
	s, site, token, now := probeStateStore(t, "http://a.example.com", "http://b.example.com")
	ctx := context.Background()
	snapA, err := s.ProtocolSnapshotForBase(ctx, token, "http://a.example.com")
	require.NoError(t, err)
	snapshot := s.mustSnapshot(t, ctx, token)
	markAllBasicCapabilitiesPassed(t, s, token, snapshot, now)
	start := poolJob(t, s, token)
	start.Model, start.Protocol, start.ClientProtocol, start.Feature = "m", "chat", "chat", "reasoning_tools_start"
	start.ProtocolSnapshot = snapA
	turn := ProbeToolTurn{ID: "call-a", Name: "modelharbor_echo", Arguments: `{"value":"harbor-ok"}`, Reasoning: "think"}
	err = s.CommitCodingProbe(ctx, start, "passed", "", &turn, now.Add(time.Minute))
	require.NoError(t, err)
	pending := func(snapshot ProtocolSnapshot) bool {
		t.Helper()
		tx, err := s.DB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		ok, err := pendingReasoningToolsTurn(ctx, tx, token, start.SealedKey, snapshot.Endpoint, "m", "chat", "chat", now.Add(2*time.Minute))
		require.NoError(t, err)
		err = tx.Commit()
		require.NoError(t, err)
		return ok
	}
	require.True(t, pending(snapA), "a live chain was not recognised")
	// Edit the site so only the sibling host remains.
	err = s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{GlobalWeight: 1, APIEndpoints: []domain.APIEndpoint{{URL: "http://b.example.com", Enabled: true}}})
	require.NoError(t, err)
	require.False(t, pending(snapA), "turn of a removed endpoint still resumes")
	var turns int
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM protocol_probe_turns WHERE token_id=?`, token).Scan(&turns); err != nil || turns != 0 {
		t.Fatalf("stale turn not invalidated: %d %v", turns, err)
	}
	// The edited site re-runs its discovery and capability checks from scratch.
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now.Add(3*time.Minute))
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now.Add(3*time.Minute))
	fresh := s.mustSnapshot(t, ctx, token)
	markAllBasicCapabilitiesPassed(t, s, token, fresh, now.Add(3*time.Minute))
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET next_refresh=? WHERE token_id=?`, now.Add(time.Hour).Unix(), token)
	require.NoError(t, err)
	next, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(4*time.Minute))
	if err != nil || !ok || next.Feature != "reasoning_tools_start" {
		t.Fatalf("fresh chain not started: %+v ok=%v err=%v", next, ok, err)
	}
	snapB, err := s.ProtocolSnapshotForBase(ctx, token, "http://b.example.com")
	require.NoError(t, err)
	next.ProtocolSnapshot = snapB
	turnB := ProbeToolTurn{ID: "call-b", Name: "modelharbor_echo", Arguments: `{"value":"harbor-ok"}`, Reasoning: "think"}
	err = s.CommitCodingProbe(ctx, next, "passed", "", &turnB, now.Add(5*time.Minute))
	require.NoError(t, err)
	followUp, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(6*time.Minute))
	if err != nil || !ok || followUp.Feature != "reasoning_tools" {
		t.Fatalf("follow-up not resumed after the switch: %+v ok=%v err=%v", followUp, ok, err)
	}
	followUp.ProtocolSnapshot = snapB
	got, err := s.ProbeToolTurn(ctx, followUp, now.Add(6*time.Minute))
	if err != nil || got.ID != "call-b" {
		t.Fatalf("follow-up turn missing on the new host: %+v %v", got, err)
	}
}

func (s *Store) mustSnapshot(t *testing.T, ctx context.Context, token int64) ProtocolSnapshot {
	t.Helper()
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	return snapshot
}

// The backfill is a startup migration: a database written before evidence carried
// a fingerprint must be repaired when the store is opened, not only when the
// helper is called directly.
func TestEvidenceConfigBackfillRunsOnOpen(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	path := filepath.Join(t.TempDir(), "legacy-evidence.db")
	s, err := Open(path, vault)
	require.NoError(t, err)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "legacy", Platform: "sub2api", BaseURL: "http://legacy.example.com", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "key", "secret", true)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, token, []string{"m"}, true)
	require.NoError(t, err)
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	now := time.Now().Truncate(time.Second)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO protocol_evidence(token_id,model,client_protocol,upstream_protocol,feature,status,tested_at,valid_until,error_code,source,credential,endpoint,config,version) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'',?)`, token, "m", "chat", "chat", "streaming", "passed", now.Unix(), now.Add(time.Hour).Unix(), "", "coding_probe", snapshot.Credential, snapshot.Endpoint, ProtocolEvidenceVersion)
	require.NoError(t, err)
	// A store opened before this row existed already recorded the marker; drop it
	// so the next Open performs the migration like an upgrade would.
	_, err = s.DB.ExecContext(ctx, `DELETE FROM schema_migrations WHERE name='protocol_evidence_config_v1'`)
	require.NoError(t, err)
	err = s.DB.Close()
	require.NoError(t, err)
	s, err = Open(path, vault)
	require.NoError(t, err)
	defer s.DB.Close()
	var config string
	err = s.DB.QueryRowContext(ctx, `SELECT config FROM protocol_evidence WHERE token_id=? AND feature='streaming'`, token).Scan(&config)
	require.NoError(t, err)
	require.Equal(t, snapshot.Config, config, "startup migration did not backfill: %q", config)
}

// Evidence written before config existed must be backfilled once. A row whose
// credential or host no longer matches cannot be backfilled and must lose its
// pass without deleting the row.
func TestProtocolEvidenceConfigIsBackfilledOnce(t *testing.T) {
	s, _, token, now := probeStateStore(t)
	ctx := context.Background()
	snapshot := s.mustSnapshot(t, ctx, token)
	// One legacy row bound to the current host and one from a removed host.
	_, err := s.DB.ExecContext(ctx, `INSERT INTO protocol_evidence(token_id,model,client_protocol,upstream_protocol,feature,status,tested_at,valid_until,error_code,source,credential,endpoint,config,version) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'',?)`, token, "m", "chat", "chat", "streaming", "passed", now.Unix(), now.Add(time.Hour).Unix(), "", "coding_probe", snapshot.Credential, snapshot.Endpoint, ProtocolEvidenceVersion)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO protocol_evidence(token_id,model,client_protocol,upstream_protocol,feature,status,tested_at,valid_until,error_code,source,credential,endpoint,config,version) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'',?)`, token, "m", "chat", "chat", "tools", "passed", now.Unix(), now.Add(time.Hour).Unix(), "", "coding_probe", snapshot.Credential, "removed-endpoint", ProtocolEvidenceVersion)
	require.NoError(t, err)
	// Simulate the upgrade: the one-time marker is not there yet.
	_, err = s.DB.ExecContext(ctx, `DELETE FROM schema_migrations WHERE name='protocol_evidence_config_v1'`)
	require.NoError(t, err)
	err = s.migrateProtocolEvidenceConfig()
	require.NoError(t, err)
	var config, status string
	var valid int64
	err = s.DB.QueryRowContext(ctx, `SELECT config,status,valid_until FROM protocol_evidence WHERE token_id=? AND feature='streaming'`, token).Scan(&config, &status, &valid)
	require.NoError(t, err)
	if config != snapshot.Config || status != "passed" || valid == 0 {
		t.Fatalf("backfillable row not repaired: config=%q status=%q valid=%d", config, status, valid)
	}
	err = s.DB.QueryRowContext(ctx, `SELECT config,status,valid_until FROM protocol_evidence WHERE token_id=? AND feature='tools'`, token).Scan(&config, &status, &valid)
	require.NoError(t, err)
	if status != "unverified" || valid != 0 {
		t.Fatalf("unresolvable row kept its pass: config=%q status=%q valid=%d", config, status, valid)
	}
	// A second run must be a no-op: the migration is recorded once.
	err = s.migrateProtocolEvidenceConfig()
	require.NoError(t, err)
	if err := s.DB.QueryRowContext(ctx, `SELECT config FROM protocol_evidence WHERE token_id=? AND feature='streaming'`, token).Scan(&config); err != nil || config != snapshot.Config {
		t.Fatalf("second run changed the repaired row: %q %v", config, err)
	}
}

// Capability evidence is a veto, not a gate (§3.8): an attempt whose capability
// was never proven is recorded, a *current* failure still refuses it, and an
// expired failure no longer does.
func TestAttemptEligibilityRechecksCapabilityEvidence(t *testing.T) {
	s, site, token, now := probeStateStore(t)
	ctx := context.Background()
	snapshot := s.mustSnapshot(t, ctx, token)
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 || len(routes[0].Channels) != 1 {
		t.Fatalf("route missing: %+v %v", routes, err)
	}
	route := routes[0]
	channelID := route.Channels[0].ID
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "probe-state"})
	require.NoError(t, err)
	request := domain.ProxyRequest{ID: "probe-state-request", KeyID: key.ID, KeyName: "probe-state", RouteID: route.ID, Model: "public", Protocol: "chat", Stream: true, Status: "running", StartedAt: now.Format(time.RFC3339Nano)}
	err = s.BeginProxyRequest(ctx, request)
	require.NoError(t, err)
	request.AttemptCount = 1
	attempt := domain.ProxyAttempt{RequestID: request.ID, Sequence: 1, SiteID: site, AccountID: route.Channels[0].AccountID, TokenID: token, ChannelID: channelID, UpstreamModel: "m", Protocol: "chat", UpstreamProtocol: "chat", Status: "running", Decision: domain.GatewayDecision{RequiredCapabilities: []string{"basic", "streaming"}}}
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "missing capability evidence refused the attempt")
	// A failure that is still current vetoes the attempt.
	err = s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "streaming", "failed", "upstream_request_rejected", "coding_probe", snapshot, now, time.Hour)
	require.NoError(t, err)
	request.AttemptCount = 2
	attempt.Sequence = 2
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "current capability failure admitted: %v", err)
	// An expired failure is history, not a veto.
	err = s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "reasoning", "failed", "upstream_request_rejected", "coding_probe", snapshot, now.Add(-48*time.Hour), time.Hour)
	require.NoError(t, err)
	request.AttemptCount = 3
	attempt.Sequence = 3
	attempt.Decision.RequiredCapabilities = []string{"reasoning"}
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "expired capability failure refused the attempt")
	err = s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "streaming", "passed", "", "coding_probe", snapshot, now, time.Hour)
	require.NoError(t, err)
	// An expired cooldown is a "recovery pending" scheduling reason, not a bypass:
	// this key has the paid probe enabled, so ordinary business traffic must stay
	// out until a probe proves the cooldown cleared.
	err = s.SetCooldown(ctx, "channel:"+strconv.FormatInt(channelID, 10), "upstream_temporary_failure", now.Add(-time.Minute))
	require.NoError(t, err)
	request.AttemptCount = 4
	attempt.Sequence = 4
	attempt.Decision.RequiredCapabilities = []string{"basic", "streaming"}
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "pending recovery admitted business traffic: %v", err)
	// A still-running cooldown must reject it.
	request.AttemptCount = 5
	attempt.Sequence = 5
	err = s.SetCooldown(ctx, "channel:"+strconv.FormatInt(channelID, 10), "upstream_temporary_failure", now.Add(time.Minute))
	require.NoError(t, err)
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "live cooldown admitted: %v", err)
	// The all-cooling fallback is the one decision allowed to ignore a cooling
	// candidate: the planner already recorded why it did.
	request.AttemptCount = 6
	attempt.Sequence = 6
	attempt.Decision.Degraded = true
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "degraded fallback was refused by its own cooldown")
}
