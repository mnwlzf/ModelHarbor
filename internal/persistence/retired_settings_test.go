package persistence

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// Automatic retirement (a channel temporarily stops qualifying while the route
// stays alive) must not erase the operator's weight and prices; only an explicit
// candidate removal may do that.
func TestReconcileKeepsSettingsOfRetiredChannel(t *testing.T) {
	s, _, account, tokenA, _ := modelStore(t)
	ctx := context.Background()
	tokenB, err := s.CreateAccountToken(ctx, account, "second", "secret-b", false)
	require.NoError(t, err)
	poolSetup(t, s, tokenA, "chat")
	poolSetup(t, s, tokenB, "chat")
	for _, token := range []int64{tokenA, tokenB} {
		w := poolJob(t, s, token)
		err = s.CommitPoolCatalog(ctx, w, []string{"m1"}, time.Now().Add(-time.Minute))
		require.NoError(t, err)
		poolPass(t, s, token, "m1", "chat", time.Now())
	}

	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 {
		t.Fatalf("routes=%d err=%v", len(routes), err)
	}
	route := routes[0]
	if route.Gateway == nil || len(route.Gateway.Channels) != 2 {
		t.Fatalf("auto channels missing: %+v", route.Gateway)
	}
	var retiredChannel int64
	for _, c := range route.Gateway.Channels {
		var owner int64
		err = s.DB.QueryRowContext(ctx, `SELECT token_id FROM route_channels WHERE id=?`, c.ChannelID).Scan(&owner)
		require.NoError(t, err)
		if owner == tokenB {
			retiredChannel = c.ChannelID
		}
	}
	require.NotEqualValues(t, 0, retiredChannel, "second key channel not found")
	weight, price := 5.0, int64(1234)
	cfg := *route.Gateway
	for i := range cfg.Channels {
		if cfg.Channels[i].ChannelID == retiredChannel {
			cfg.Channels[i].Weight = weight
			cfg.Channels[i].InputPriceMicro = &price
		}
	}
	err = s.SetRouteGatewaySettings(ctx, route.ID, cfg)
	require.NoError(t, err)
	written, err := s.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	assertChannelSettings(t, written.Channels, retiredChannel, weight, price, "written")

	// Only the second key's probe expires, so its channel is retired while the
	// route itself stays alive on the first key.
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='pending',valid_until=0,next_at=0 WHERE token_id=?`, tokenB)
	require.NoError(t, err)
	err = s.ReconcileModelPools(ctx, time.Now().Add(time.Minute))
	require.NoError(t, err)
	var retired int
	if err = s.DB.QueryRowContext(ctx, `SELECT retired FROM route_channels WHERE id=?`, retiredChannel).Scan(&retired); err != nil || retired != 1 {
		t.Fatalf("channel not retired: %d %v", retired, err)
	}
	// Runtime reads only expose live channels, but the stored configuration must
	// still carry the retired one so a revival restores the operator's intent.
	var rawSettings string
	err = s.DB.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, route.ID).Scan(&rawSettings)
	require.NoError(t, err)
	var stored domain.RouteGatewaySettings
	err = json.Unmarshal([]byte(rawSettings), &stored)
	require.NoError(t, err)
	assertChannelSettings(t, stored.Channels, retiredChannel, weight, price, "stored")
	live, err := s.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	for _, c := range live.Channels {
		require.NotEqual(t, retiredChannel, c.ChannelID, "retired channel still served at runtime: %+v", c)
	}

	// When it qualifies again it must come back with the same settings.
	poolPass(t, s, tokenB, "m1", "chat", time.Now())
	err = s.ReconcileModelPools(ctx, time.Now().Add(2*time.Minute))
	require.NoError(t, err)
	if err = s.DB.QueryRowContext(ctx, `SELECT retired FROM route_channels WHERE id=?`, retiredChannel).Scan(&retired); err != nil || retired != 0 {
		t.Fatalf("channel not revived: %d %v", retired, err)
	}
	revived, err := s.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	assertChannelSettings(t, revived.Channels, retiredChannel, weight, price, "revived")
}

func assertChannelSettings(t *testing.T, channels []domain.ChannelGatewaySettings, channelID int64, weight float64, price int64, state string) {
	t.Helper()
	for _, c := range channels {
		if c.ChannelID == channelID {
			if c.Weight != weight || c.InputPriceMicro == nil || *c.InputPriceMicro != price {
				t.Fatalf("%s channel lost its settings: %+v", state, c)
			}
			return
		}
	}
	t.Fatalf("%s channel settings dropped: channel=%d kept=%+v", state, channelID, channels)
}
