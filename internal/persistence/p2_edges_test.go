package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// A capability the upstream keeps rejecting must stop consuming the paid probe
// budget at the base cadence: the cooldown grows with consecutive failures.
func TestProbeCooldownGrowsWithFailures(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }

	first := domain.ProtocolEvidence{Status: "failed", TestedAt: at(31 * time.Minute), FailCount: 1}
	require.False(t, probeCooldown("tools", first, now), "a single failure should cool down for the base window only")

	second := domain.ProtocolEvidence{Status: "failed", TestedAt: at(31 * time.Minute), FailCount: 2}
	require.True(t, probeCooldown("tools", second, now), "the second consecutive failure must double the cooldown")

	third := domain.ProtocolEvidence{Status: "failed", TestedAt: at(119 * time.Minute), FailCount: 3}
	require.True(t, probeCooldown("tools", third, now), "the third failure must wait longer than two hours")

	parked := domain.ProtocolEvidence{Status: "failed", TestedAt: at(probeParkDelay), FailCount: probeFailureLimit}
	require.False(t, probeCooldown("tools", parked, now), "a parked capability must be retried once its window passes")
}

// The half of a two-visit reasoning_tools chain that carries no error code must
// still run immediately, whatever the failure count is.
func TestProbeCooldownAllowsReasoningToolsSecondVisit(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	e := domain.ProtocolEvidence{Status: "retry", ErrorCode: "", TestedAt: now.Add(-time.Minute).Format(time.RFC3339), FailCount: 4}
	require.False(t, probeCooldown("reasoning_tools", e, now))
}

// "N / M Key 可用" counts the keys that can actually serve the model. A disabled
// key used to inflate the denominator with a model nobody could call.
func TestModelPoolOverviewHolderSourcesExcludeDisabledKeys(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, id := range []int64{one, two} {
		poolSetup(t, s, id, "chat")
		require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, id), []string{"shared"}, now))
		poolPass(t, s, id, "shared", "chat", now)
	}
	overview, err := s.ModelPoolOverview(ctx, 1, 20, "shared")
	require.NoError(t, err)
	require.Len(t, overview.Models, 1)
	require.EqualValues(t, 2, overview.Models[0].HolderSources)

	// A locally disabled key must drop out of the denominator, not just out of the
	// numerator.
	require.NoError(t, s.ToggleAccountToken(ctx, two, false))
	overview, err = s.ModelPoolOverview(ctx, 1, 20, "shared")
	require.NoError(t, err)
	require.Len(t, overview.Models, 1)
	require.EqualValues(t, 1, overview.Models[0].HolderSources, "a disabled key stayed in the denominator")
}

// One settings entry per live channel, and a retired channel is restored from
// storage instead of being taken from the payload.
func TestSetRouteGatewaySettingsRejectsDuplicatesAndRetiredPayloads(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "edges", Strategy: "priority", Enabled: true, Channels: []domain.Channel{
		{TokenID: one, UpstreamModel: "m", Priority: 0},
		{TokenID: two, UpstreamModel: "m", Priority: 1},
	}})
	require.NoError(t, err)
	route := routeByID(t, s, id)
	settings := domain.RouteGatewaySettings{Version: route.Version, Strategy: "priority", MaxAttempts: 3, TimeoutSeconds: 10}
	for _, c := range route.Channels {
		settings.Channels = append(settings.Channels, domain.ChannelGatewaySettings{ChannelID: c.ID, Protocol: "chat", Protocols: []string{"chat"}, Weight: 1})
	}
	require.NoError(t, s.SetRouteGatewaySettings(ctx, id, settings))

	route = routeByID(t, s, id)
	chA, chB := route.Channels[0].ID, route.Channels[1].ID
	duplicate := domain.RouteGatewaySettings{Version: route.Version, Strategy: "priority", MaxAttempts: 3, TimeoutSeconds: 10,
		Channels: []domain.ChannelGatewaySettings{
			{ChannelID: chA, Protocol: "chat", Protocols: []string{"chat"}, Weight: 1},
			{ChannelID: chA, Protocol: "chat", Protocols: []string{"chat"}, Weight: 2},
		}}
	require.ErrorIs(t, s.SetRouteGatewaySettings(ctx, id, duplicate), ErrRouteConflict, "duplicate channel entry accepted")

	// Retire the second channel, then try to rewrite its settings through the API
	// payload. The stored copy must survive untouched. Routes() hides retired
	// channels, so their ids are captured before the update.
	_, err = s.DB.ExecContext(ctx, `UPDATE route_channels SET retired=1 WHERE id=?`, chB)
	require.NoError(t, err)
	route = routeByID(t, s, id)
	tampered := domain.RouteGatewaySettings{Version: route.Version, Strategy: "priority", MaxAttempts: 3, TimeoutSeconds: 10,
		Channels: []domain.ChannelGatewaySettings{
			{ChannelID: chA, Protocol: "chat", Protocols: []string{"chat"}, Weight: 1},
			{ChannelID: chB, Protocol: "chat", Protocols: []string{"chat"}, Weight: 99},
		}}
	require.NoError(t, s.SetRouteGatewaySettings(ctx, id, tampered))
	stored, err := s.RouteGatewaySettings(ctx, routeByID(t, s, id))
	require.NoError(t, err)
	for _, c := range stored.Channels {
		if c.ChannelID == chB {
			require.EqualValues(t, 1, c.Weight, "a retired channel was rewritten from the payload")
		}
	}
}

func routeByID(t *testing.T, s *Store, id int64) domain.Route {
	t.Helper()
	routes, err := s.Routes(context.Background())
	require.NoError(t, err)
	for _, r := range routes {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("route %d missing", id)
	return domain.Route{}
}

// The per-key pool page must keep the specific upstream cause. Collapsing every
// upstream reason into "source_disabled" told the operator the key was switched
// off even when the real answer was "disabled upstream key" or "quota exhausted".
func TestPoolStatusKeepsSpecificUpstreamReason(t *testing.T) {
	s, account, access, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	_, err := s.DB.ExecContext(ctx, `UPDATE account_tokens SET upstream_id=77 WHERE id=?`, token)
	require.NoError(t, err)
	snap := domain.ManagementSnapshot{
		Source:  "sub2api-management",
		Profile: domain.ManagementProfile{ID: 9, Status: "active"},
		Groups:  []domain.ManagementGroup{{ID: 3, Name: "standard", Platform: "openai", Status: "active", SubscriptionType: "standard"}},
		Keys:    []domain.ManagementKey{{ID: 77, Name: "disabled-key", Status: "disabled", GroupID: ptrInt64(3)}},
	}
	require.NoError(t, s.SaveManagementSnapshot(ctx, account, snap, access))
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)

	status, err := s.PoolStatus(ctx, token)
	require.NoError(t, err)
	require.NotEmpty(t, status.Probes)
	// Any specific upstream cause is acceptable; the generic collapse is not.
	require.NotEqual(t, "source_disabled", status.Probes[0].RouteState, "upstream cause was flattened")
	require.Contains(t, status.Probes[0].RouteState, "upstream_", "unexpected state %q", status.Probes[0].RouteState)
}

func ptrInt64(v int64) *int64 { return &v }
