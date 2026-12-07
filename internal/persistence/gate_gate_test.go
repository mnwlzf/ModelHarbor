package persistence

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// unprovenAttempt builds one admitted request plus the attempt the planner would
// produce for a key whose candidate has never been probed.
func unprovenAttempt(t *testing.T, s *Store, token int64, now time.Time, name string) (domain.ProxyRequest, domain.ProxyAttempt) {
	t.Helper()
	ctx := context.Background()
	_, err := s.RefreshTokenModels(ctx, token, []string{"m"}, true)
	require.NoError(t, err)
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}))
	_, err = s.CreateRoute(ctx, domain.Route{Name: "gate-" + name, Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m"}}})
	require.NoError(t, err)
	routes, err := s.Routes(ctx)
	require.NoError(t, err)
	require.Len(t, routes, 1)
	route := routes[0]
	require.Len(t, route.Channels, 1)
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: name})
	require.NoError(t, err)
	request := domain.ProxyRequest{ID: name + "-request", KeyID: key.ID, KeyName: name, RouteID: route.ID, Model: "public", Protocol: "chat", Status: "running", StartedAt: now.Format(time.RFC3339Nano)}
	require.NoError(t, s.BeginProxyRequest(ctx, request))
	request.AttemptCount = 1
	attempt := domain.ProxyAttempt{RequestID: request.ID, Sequence: 1, SiteID: route.Channels[0].SiteID, AccountID: route.Channels[0].AccountID, TokenID: token, ChannelID: route.Channels[0].ID, UpstreamModel: "m", Protocol: "chat", UpstreamProtocol: "chat", Status: "running", Decision: domain.GatewayDecision{RequiredCapabilities: []string{"basic", "streaming", "tools"}}}
	return request, attempt
}

// A key that was never probed is not a key that cannot be used: the balanced
// policy admits the attempt, including capabilities whose evidence is missing.
func TestBalancedAdmissionRecordsUnprovenAttempt(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	policy, err := s.GatePolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, GatePolicyBalanced, policy, "default policy changed")
	request, attempt := unprovenAttempt(t, s, token, now, "unproven")
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "unproven candidate refused under the balanced policy")
	detail, err := s.ProxyRequestDetail(ctx, request.ID)
	require.NoError(t, err)
	require.Len(t, detail.Attempts, 1, "admitted attempt was not recorded: %+v", detail.Attempts)

	// A live account-scope cooldown is the one remaining refusal.
	require.NoError(t, s.SetCooldown(ctx, "account:"+strconv.FormatInt(account, 10), "upstream_rate_limited", now.Add(time.Minute)))
	request.AttemptCount = 2
	attempt.Sequence = 2
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "live account cooldown admitted: %v", err)
	// The all-cooling fallback carries the planner's own verdict, so the same
	// attempt is recorded instead of being refused a second time.
	attempt.Decision.Degraded = true
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "degraded fallback was refused by its own cooldown")
}

// gate.policy=strict restores the pre-redesign question: no evidence, no traffic.
func TestStrictPolicyKeepsEvidenceGate(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	request, attempt := unprovenAttempt(t, s, token, now, "strict")
	require.NoError(t, s.SetGatePolicy(ctx, GatePolicyStrict))
	strict, _, err := s.AdmissionPolicy(ctx)
	require.NoError(t, err)
	require.True(t, strict)
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "strict admitted an unproven candidate: %v", err)
	detail, err := s.ProxyRequestDetail(ctx, request.ID)
	require.NoError(t, err)
	require.Empty(t, detail.Attempts, "refused attempt was recorded anyway: %+v", detail.Attempts)
	// Back to the default and the same attempt is admitted.
	require.NoError(t, s.SetGatePolicy(ctx, ""))
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "default policy still required evidence")
}

// EvidenceFailureFresh is the whole capability veto: only a current failure.
func TestEvidenceFailureFresh(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		row    domain.ProtocolEvidence
		window time.Duration
		fresh  bool
	}{
		{"passed", domain.ProtocolEvidence{Status: "passed", ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}, time.Hour, false},
		{"unverified", domain.ProtocolEvidence{Status: "unverified"}, time.Hour, false},
		{"expired", domain.ProtocolEvidence{Status: "expired", ValidUntil: now.Add(-time.Hour).Format(time.RFC3339)}, time.Hour, false},
		{"failed-current", domain.ProtocolEvidence{Status: "failed", ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339), TestedAt: now.Add(-time.Minute).Format(time.RFC3339)}, time.Hour, true},
		{"failed-past-validity", domain.ProtocolEvidence{Status: "failed", ValidUntil: now.Add(-time.Hour).Format(time.RFC3339)}, time.Hour, false},
		// A business verdict carries the probe validity (a day), so the fuse window
		// is what makes it expire after an hour.
		{"failed-one-hour-old", domain.ProtocolEvidence{Status: "failed", ValidUntil: now.Add(23 * time.Hour).Format(time.RFC3339), TestedAt: now.Add(-61 * time.Minute).Format(time.RFC3339)}, time.Hour, false},
		{"failed-inside-a-short-window", domain.ProtocolEvidence{Status: "failed", ValidUntil: now.Add(23 * time.Hour).Format(time.RFC3339), TestedAt: now.Add(-5 * time.Minute).Format(time.RFC3339)}, 10 * time.Minute, true},
		{"failed-outside-a-short-window", domain.ProtocolEvidence{Status: "failed", ValidUntil: now.Add(23 * time.Hour).Format(time.RFC3339), TestedAt: now.Add(-15 * time.Minute).Format(time.RFC3339)}, 10 * time.Minute, false},
		{"failed-corrupt-window", domain.ProtocolEvidence{Status: "failed", ValidUntil: "not-a-time", TestedAt: now.Add(-time.Minute).Format(time.RFC3339)}, time.Hour, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.fresh, EvidenceFailureFresh(c.row, now, c.window))
		})
	}
}

// The capability fuse window defaults to one hour and is configurable as
// capability.softTtl; an unusable value keeps the default instead of extending the
// fuse to forever.
func TestCapabilityFuseWindowDefaultsToOneHour(t *testing.T) {
	s, _, _, _, _ := modelStore(t)
	ctx := context.Background()
	window, err := s.SoftCapabilityTTL(ctx)
	require.NoError(t, err)
	require.Equal(t, time.Hour, window, "default capability fuse window changed")
	_, plannerWindow, err := s.AdmissionPolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, time.Hour, plannerWindow, "planner and attempt windows disagree")
	require.NoError(t, s.SetSoftCapabilityTTL(ctx, 10*time.Minute))
	window, err = s.SoftCapabilityTTL(ctx)
	require.NoError(t, err)
	require.Equal(t, 10*time.Minute, window)
	_, plannerWindow, err = s.AdmissionPolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, 10*time.Minute, plannerWindow)
	// A malformed or out-of-range row must not disable the fuse.
	for _, raw := range []string{"", "not-a-duration", "-5m", "1000h"} {
		_, err = s.DB.ExecContext(ctx, `INSERT INTO gateway_settings(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, softCapabilityTTLSetting, raw)
		require.NoError(t, err)
		window, err = s.SoftCapabilityTTL(ctx)
		require.NoError(t, err)
		require.Equal(t, time.Hour, window, "unusable capability.softTtl %q did not fall back", raw)
	}
	// A zero window removes the setting, restoring the default.
	require.NoError(t, s.SetSoftCapabilityTTL(ctx, 0))
	window, err = s.SoftCapabilityTTL(ctx)
	require.NoError(t, err)
	require.Equal(t, time.Hour, window)
}

// A failure inside the fuse window refuses the attempt; the same row, once the
// window has run out, no longer does. `unverified` never refuses at all.
func TestAttemptRefusesFailedCapabilityOnlyInsideTheFuseWindow(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	request, attempt := unprovenAttempt(t, s, token, now, "fuse")
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "tools", "failed", "upstream_request_rejected", "business_request", snapshot, now, 24*time.Hour))
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "a fresh capability failure was admitted: %v", err)
	// The row keeps a day of validity, but the capability fuse is one hour.
	_, err = s.DB.ExecContext(ctx, `UPDATE protocol_evidence SET tested_at=? WHERE token_id=? AND feature='tools'`, now.Add(-61*time.Minute).Unix(), token)
	require.NoError(t, err)
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "an expired capability failure still refused the attempt")
	// The same row, freshly failed again, is refused again — and then by a
	// deliberately shorter window it stops earlier.
	request.AttemptCount = 2
	attempt.Sequence = 2
	_, err = s.DB.ExecContext(ctx, `UPDATE protocol_evidence SET tested_at=? WHERE token_id=? AND feature='tools'`, now.Add(-15*time.Minute).Unix(), token)
	require.NoError(t, err)
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "a 15 minute old failure was admitted under the one hour fuse: %v", err)
	require.NoError(t, s.SetSoftCapabilityTTL(ctx, 10*time.Minute))
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "capability.softTtl was ignored by the attempt re-check")
}

// Pool readiness is "not cooling" under the balanced policy and "proven" under
// strict, for exactly the same rows.
func TestPoolProtocolReadyByPolicy(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	_, err := s.RefreshTokenModels(ctx, token, []string{"m"}, true)
	require.NoError(t, err)
	now := time.Now()
	balanced := admissionPolicy{}
	strict := admissionPolicy{Strict: true}
	ready, err := poolProtocolReady(ctx, s.DB, token, "m", "chat", nil, now, balanced)
	require.NoError(t, err)
	require.True(t, ready, "unproven pool path refused under the balanced policy")
	ready, err = poolProtocolReady(ctx, s.DB, token, "m", "chat", nil, now, strict)
	require.NoError(t, err)
	require.False(t, ready, "strict admitted an unproven pool path")
	// A live cooldown keeps the path out under either policy; the all-cooling
	// fallback is the only exemption.
	require.NoError(t, s.SetCooldown(ctx, "account:"+strconv.FormatInt(account, 10), "upstream_rate_limited", now.Add(time.Minute)))
	ready, err = poolProtocolReady(ctx, s.DB, token, "m", "chat", nil, now, balanced)
	require.NoError(t, err)
	require.False(t, ready, "live account cooldown ignored")
	ready, err = poolProtocolReady(ctx, s.DB, token, "m", "chat", nil, now, admissionPolicy{AllowCooling: true})
	require.NoError(t, err)
	require.True(t, ready, "degraded fallback exemption ignored")
	// An expired cooldown is not cooling. SetCooldown never shortens a running
	// window, so the row is moved into the past directly.
	_, err = s.DB.ExecContext(ctx, `UPDATE gateway_cooldowns SET until_at=? WHERE scope=?`, now.Add(-time.Minute).UTC().Format(time.RFC3339Nano), "account:"+strconv.FormatInt(account, 10))
	require.NoError(t, err)
	ready, err = poolProtocolReady(ctx, s.DB, token, "m", "chat", nil, now, balanced)
	require.NoError(t, err)
	require.True(t, ready, "expired cooldown still blocked the path")
}
