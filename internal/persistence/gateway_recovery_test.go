package persistence

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// recoveryAttempt builds one admitted request plus the attempt the planner would
// have produced for the single channel of the fixture route.
func recoveryAttempt(t *testing.T, s *Store, token int64, now time.Time, name string) (domain.ProxyRequest, domain.ProxyAttempt) {
	t.Helper()
	ctx := context.Background()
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
	attempt := domain.ProxyAttempt{RequestID: request.ID, Sequence: 1, SiteID: route.Channels[0].SiteID, AccountID: route.Channels[0].AccountID, TokenID: token, ChannelID: route.Channels[0].ID, UpstreamModel: "m", Protocol: "chat", UpstreamProtocol: "chat", Status: "running", Decision: domain.GatewayDecision{RequiredCapabilities: []string{"basic"}}}
	return request, attempt
}

// P1-9: an expired cooldown is the scheduling signal for a recovery visit, not a
// bypass of the other admission gates. The durable attempt re-check must still
// reject the same attempt when its key validity has lapsed.
func TestRecoveryAttemptStillRevalidatesOtherGates(t *testing.T) {
	s, _, token, now := probeStateStore(t)
	ctx := context.Background()
	snapshot := s.mustSnapshot(t, ctx, token)
	request, attempt := recoveryAttempt(t, s, token, now, "recovery-recheck")
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "streaming", "passed", "", "coding_probe", snapshot, now, time.Hour))
	// The planner treats this expired cooldown as a limited recovery visit.
	require.NoError(t, s.SetCooldown(ctx, "channel:"+strconv.FormatInt(attempt.ChannelID, 10), "upstream_temporary_failure", now.Add(-time.Minute)))
	pending, err := s.AutomaticRecovery(ctx, token, "m", "chat")
	require.NoError(t, err)
	require.True(t, pending, "test did not enter the recovery path")
	// The pending recovery itself rejects the attempt (see the two tests below),
	// so switch the paid probe off to isolate the gate this test is about: the
	// recovery visit must not exempt the attempt from the key validity gate.
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.AutoProbe = false
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(-time.Hour).Format(time.RFC3339)}))
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "recovery visit bypassed the key validity gate: %v", err)
}

// C2: Plan keeps a candidate with an expired cooldown out of rotation as
// upstream_recovery_pending while the paid recovery probe is enabled. That
// verdict is taken outside the attempt transaction, so the durable record has to
// re-ask it: a cooldown that expired - or an autoProbe that was switched on -
// between planning and the record used to admit business traffic the probe was
// supposed to gate.
func TestExpiredCooldownWithAutoProbeRejectsBusinessAttempt(t *testing.T) {
	s, _, token, now := probeStateStore(t)
	ctx := context.Background()
	request, attempt := recoveryAttempt(t, s, token, now, "recovery-pending")
	require.NoError(t, s.SetCooldown(ctx, "account:"+strconv.FormatInt(attempt.AccountID, 10), "upstream_rate_limited", now.Add(-time.Minute)))
	pending, err := s.AutomaticRecovery(ctx, token, "m", "chat")
	require.NoError(t, err)
	require.True(t, pending, "test did not enter the recovery path")
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "pending recovery admitted business traffic: %v", err)
	detail, err := s.ProxyRequestDetail(ctx, request.ID)
	require.NoError(t, err)
	require.Empty(t, detail.Attempts, "rejected attempt was recorded anyway: %+v", detail.Attempts)
}

// The same expired cooldown keeps its old meaning when the paid probe is off:
// it is ordinary scheduling, so the attempt must be recorded rather than refused.
func TestExpiredCooldownWithoutAutoProbeAdmitsAttempt(t *testing.T) {
	s, _, token, now := probeStateStore(t)
	ctx := context.Background()
	request, attempt := recoveryAttempt(t, s, token, now, "recovery-disabled")
	cfg, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.AutoProbe = false
	require.NoError(t, s.SetPoolConfig(ctx, token, cfg))
	require.NoError(t, s.SetCooldown(ctx, "token:"+strconv.FormatInt(token, 10), "upstream_rate_limited", now.Add(-time.Minute)))
	pending, err := s.AutomaticRecovery(ctx, token, "m", "chat")
	require.NoError(t, err)
	require.False(t, pending, "paid probe was still enabled")
	require.NoError(t, s.RecordAttemptStart(ctx, request, attempt, 0), "expired cooldown blocked ordinary scheduling")
	detail, err := s.ProxyRequestDetail(ctx, request.ID)
	require.NoError(t, err)
	require.Len(t, detail.Attempts, 1, "admitted attempt was not recorded: %+v", detail.Attempts)
}

// The guard must only fire for a cooldown that has actually expired: a live one
// is still refused (same as before), and the automatic-recovery question is only
// asked for an expired row.
func TestLiveCooldownRejectsBeforeAskingForRecovery(t *testing.T) {
	s, _, token, now := probeStateStore(t)
	ctx := context.Background()
	request, attempt := recoveryAttempt(t, s, token, now, "recovery-live")
	require.NoError(t, s.SetCooldown(ctx, fmt.Sprintf("channel:%d", attempt.ChannelID), "upstream_temporary_failure", now.Add(time.Minute)))
	err := s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "live cooldown admitted: %v", err)
}
