package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// codingRefreshStore prepares one model whose basic probe already passed under a
// coding profile, so the only visit left to reserve is a capability visit.
func codingRefreshStore(t *testing.T) (*Store, int64, ProtocolSnapshot, time.Time) {
	t.Helper()
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	// Capability visits are paid probes: the reservation gate requires a valid
	// balance-mode key, exactly like production.
	rate := 1.0
	err := s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339)})
	require.NoError(t, err)
	cfg := poolSetup(t, s, token, "chat")
	cfg.ProbeProfile, cfg.RefreshMinutes, cfg.ProbeDailyLimit, cfg.ProbeValidityHours = "coding", 1440, 50, 24
	err = s.SetPoolConfig(ctx, token, cfg)
	require.NoError(t, err)
	err = s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now)
	require.NoError(t, err)
	poolPass(t, s, token, "m", "chat", now)
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	return s, token, snapshot, now
}

func savePassedCapability(t *testing.T, s *Store, token int64, snapshot ProtocolSnapshot, feature string, testedAt time.Time, validity time.Duration) {
	t.Helper()
	err := s.SaveProtocolEvidence(context.Background(), token, "m", "chat", "chat", feature, "passed", "", "coding_probe", snapshot, testedAt, validity)
	require.NoError(t, err)
}

func evidenceRow(t *testing.T, s *Store, token int64, feature string) (string, int64) {
	t.Helper()
	var status string
	var valid int64
	err := s.DB.QueryRow(`SELECT status,valid_until FROM protocol_evidence WHERE token_id=? AND model='m' AND client_protocol='chat' AND upstream_protocol='chat' AND feature=?`, token, feature).Scan(&status, &valid)
	require.NoError(t, err)
	return status, valid
}

// Passed evidence is re-checked before it expires, but only after half of its
// lifetime has been spent: the previous pass stays authoritative until then.
func TestPassedCapabilityIsReprobedOnlyAfterHalfLife(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	for _, feature := range []string{"streaming", "tools", "tool_roundtrip", "streaming_tools"} {
		savePassedCapability(t, s, token, snapshot, feature, now, 2*time.Hour)
	}
	if job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(30*time.Minute)); err != nil || ok {
		t.Fatalf("half-life not reached yet a visit was reserved: %+v %v %v", job, ok, err)
	}
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(61*time.Minute))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if job.Model != "m" || job.Feature != "streaming" {
		t.Fatalf("half-life refresh reserved the wrong visit: %+v", job)
	}
}

// A due (never tested, failed or expired) capability always wins over a
// re-check of already passing evidence, so refreshes cannot starve real work.
func TestCapabilityRefreshNeverStarvesDueProbes(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	// Old enough to be re-checked: tested 100 minutes ago with three hours of
	// validity, i.e. past the 90 minute half-life.
	savePassedCapability(t, s, token, snapshot, "streaming", now.Add(-100*time.Minute), 3*time.Hour)
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	require.EqualValues(t, "tools", job.Feature, "refresh starved the untested capability: %+v", job)
}

// Among eligible re-checks the longest-untested capability goes first.
func TestCapabilityRefreshPrefersLongestUntested(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	for feature, tested := range map[string]time.Time{
		"streaming":       now.Add(-95 * time.Minute),
		"tools":           now.Add(-130 * time.Minute),
		"tool_roundtrip":  now.Add(-10 * time.Minute),
		"streaming_tools": now.Add(-10 * time.Minute),
	} {
		savePassedCapability(t, s, token, snapshot, feature, tested, 3*time.Hour)
	}
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	require.EqualValues(t, "tools", job.Feature, "longest-untested evidence not refreshed first: %+v", job)
}

// A re-check that returns 200 but never shows the feature is evidence against the
// capability, not a retryable accident: it must clear the older pass. Treating it
// as transient kept a silently degraded capability marked "passed" until its old
// validity expired, so routing kept choosing a path that no longer served it.
func TestFeatureNotObservedRevokesStillValidEvidence(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	for _, feature := range []string{"streaming", "tools", "tool_roundtrip", "streaming_tools"} {
		savePassedCapability(t, s, token, snapshot, feature, now, 2*time.Hour)
	}
	at := now.Add(61 * time.Minute)
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", at)
	if err != nil || !ok || job.Feature != "streaming" {
		t.Fatal(job, ok, err)
	}
	err = s.CommitCodingProbe(ctx, job, "failed", "probe_feature_not_observed", nil, at)
	require.NoError(t, err)
	e, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "streaming")
	if err != nil || e.Status != "failed" {
		t.Fatalf("silent capability degradation kept a passed verdict: %+v %v", e, err)
	}
	status, validAfter := evidenceRow(t, s, token, "streaming")
	if status != "failed" || validAfter != 0 {
		t.Fatalf("hard verdict must clear the older pass: %q %d", status, validAfter)
	}
}

// A transient re-check (rate limit / transport) must not revoke evidence that is
// still valid: it is stored as `retry` with the original expiry so the capability
// stays usable, and the feature is put back in its retry cooldown instead of being
// re-probed at once.
func TestFailedRefreshKeepsStillValidPassedEvidence(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	for _, feature := range []string{"streaming", "tools", "tool_roundtrip", "streaming_tools"} {
		savePassedCapability(t, s, token, snapshot, feature, now, 2*time.Hour)
	}
	_, validBefore := evidenceRow(t, s, token, "streaming")
	at := now.Add(61 * time.Minute)
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", at)
	if err != nil || !ok || job.Feature != "streaming" {
		t.Fatal(job, ok, err)
	}
	err = s.CommitCodingProbe(ctx, job, "failed", "upstream_rate_limited", nil, at)
	require.NoError(t, err)
	e, err := s.ProtocolEvidence(ctx, token, "m", "chat", "chat", "streaming")
	if err != nil || e.Status != "passed" {
		t.Fatalf("transient re-check revoked a still-valid capability: %+v %v", e, err)
	}
	status, validAfter := evidenceRow(t, s, token, "streaming")
	if status != "retry" || validAfter != validBefore {
		t.Fatalf("downgrade should be retained as retry with the original expiry: %q %d %d", status, validAfter, validBefore)
	}
	// The failed attempt still cools the feature down; the next visit re-checks
	// another capability rather than repeating the same failure immediately.
	next, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now.Add(70*time.Minute))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	require.EqualValues(t, "tools", next.Feature, "retried a cooling-down feature instead of refreshing the next one: %+v", next)
}

// The retention rule protects only evidence that is still valid; a capability
// with expired or missing proof must still fail hard.
func TestFailedProbeStillDowngradesExpiredEvidence(t *testing.T) {
	s, token, snapshot, now := codingRefreshStore(t)
	ctx := context.Background()
	savePassedCapability(t, s, token, snapshot, "streaming", now.Add(-3*time.Hour), 2*time.Hour)
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now)
	if err != nil || !ok || job.Feature != "streaming" {
		t.Fatal(job, ok, err)
	}
	err = s.CommitCodingProbe(ctx, job, "failed", "probe_feature_not_observed", nil, now)
	require.NoError(t, err)
	status, _ := evidenceRow(t, s, token, "streaming")
	require.EqualValues(t, "failed", status, "expired evidence must be downgraded: %q", status)
}
