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

// P1-9: an expired cooldown is the scheduling signal for a recovery visit, not a
// bypass of the other admission gates. The durable attempt re-check must still
// reject the same attempt when its key validity has lapsed.
func TestRecoveryAttemptStillRevalidatesOtherGates(t *testing.T) {
	s, _, token, now := probeStateStore(t)
	ctx := context.Background()
	snapshot := s.mustSnapshot(t, ctx, token)
	routes, err := s.Routes(ctx)
	require.NoError(t, err)
	require.Len(t, routes, 1)
	route := routes[0]
	require.Len(t, route.Channels, 1)
	channelID := route.Channels[0].ID
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "recovery-recheck"})
	require.NoError(t, err)
	request := domain.ProxyRequest{ID: "recovery-recheck-request", KeyID: key.ID, KeyName: "recovery-recheck", RouteID: route.ID, Model: "public", Protocol: "chat", Stream: true, Status: "running", StartedAt: now.Format(time.RFC3339Nano)}
	require.NoError(t, s.BeginProxyRequest(ctx, request))
	request.AttemptCount = 1
	attempt := domain.ProxyAttempt{RequestID: request.ID, Sequence: 1, SiteID: route.Channels[0].SiteID, AccountID: route.Channels[0].AccountID, TokenID: token, ChannelID: channelID, UpstreamModel: "m", Protocol: "chat", UpstreamProtocol: "chat", Status: "running", Decision: domain.GatewayDecision{RequiredCapabilities: []string{"basic", "streaming"}}}
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "streaming", "passed", "", "coding_probe", snapshot, now, time.Hour))
	// The planner treats this expired cooldown as a limited recovery visit.
	require.NoError(t, s.SetCooldown(ctx, "channel:"+strconv.FormatInt(channelID, 10), "upstream_temporary_failure", now.Add(-time.Minute)))
	pending, err := s.AutomaticRecovery(ctx, token, "m", "chat")
	require.NoError(t, err)
	require.True(t, pending, "test did not enter the recovery path")
	// Recovery pending must not exempt the attempt from the key validity gate.
	rate := 1.0
	require.NoError(t, s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(-time.Hour).Format(time.RFC3339)}))
	err = s.RecordAttemptStart(ctx, request, attempt, 0)
	require.True(t, errors.Is(err, ErrAttemptStale), "recovery visit bypassed the key validity gate: %v", err)
}
