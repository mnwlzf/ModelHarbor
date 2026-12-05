package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

// continuationStore builds the least state that can store a response binding:
// one enabled key/model behind a route that allows continuation, plus a
// downstream key. The route is marked managed so a later reopen keeps it enabled.
func continuationStore(t *testing.T, s *Store) (token, routeID, channelID, keyID int64, snapshot ProtocolSnapshot) {
	t.Helper()
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "http://panel.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err = s.CreateAccountToken(ctx, account, "one", "secret", false)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, token, []string{"actual"})
	require.NoError(t, err)
	routeID, err = s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "actual"}}})
	require.NoError(t, err)
	route := currentRoute(t, s, routeID)
	cfg := *route.Gateway
	cfg.AllowContinuation = true
	err = s.SetRouteGatewaySettings(ctx, routeID, cfg)
	require.NoError(t, err)
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "client", MaxRpm: 10, MaxInflight: 2})
	require.NoError(t, err)
	_, err = s.DB.Exec(`UPDATE routes SET managed=1 WHERE id=?`, routeID)
	require.NoError(t, err)
	snapshot, err = s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	return token, routeID, route.Channels[0].ID, key.ID, snapshot
}

// A follow-up turn must reach the host that created the upstream response, so
// the binding has to persist the base URL it was created on.
func TestResponseBindingPinsBaseURL(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "binding.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx, now := context.Background(), time.Now()
	token, routeID, channelID, keyID, snapshot := continuationStore(t, s)
	v := ResponseBinding{KeyID: keyID, RouteID: routeID, ChannelID: channelID, TokenID: token, Model: "actual", UpstreamID: "up-1", InputBound: 100, Snapshot: snapshot, BaseURL: "http://a.test"}
	id, err := s.SaveResponseBinding(ctx, v, now)
	require.NoError(t, err)
	got, err := s.ResponseBinding(ctx, id, keyID, now)
	if err != nil || got.BaseURL != "http://a.test" {
		t.Fatalf("binding lost its pinned endpoint: %+v %v", got, err)
	}
	// Rows written before pinning existed stay usable; they are simply unpinned.
	legacy := v
	legacy.UpstreamID, legacy.BaseURL = "up-2", ""
	legacyID, err := s.SaveResponseBinding(ctx, legacy, now)
	require.NoError(t, err)
	if got, err = s.ResponseBinding(ctx, legacyID, keyID, now); err != nil || got.BaseURL != "" {
		t.Fatalf("unpinned binding rejected: %+v %v", got, err)
	}
	// Completing a pending turn keeps a pin it was not told about again.
	pending := v
	pending.UpstreamID, pending.Pending = "up-3", true
	pendingID, err := s.SaveResponseBinding(ctx, pending, now)
	require.NoError(t, err)
	complete := pending
	complete.BaseURL = ""
	err = s.CompleteResponseBinding(ctx, pendingID, complete, now)
	require.NoError(t, err)
	if got, err = s.ResponseBinding(ctx, pendingID, keyID, now); err != nil || got.BaseURL != "http://a.test" {
		t.Fatalf("completion dropped the pinned endpoint: %+v %v", got, err)
	}
}

// The probe's first turn records the endpoint that will hold the upstream
// response id, so the follow-up visit can be pinned to it.
func TestResponseProbeStatePinsBaseURL(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx, now := context.Background(), time.Now()
	poolSetup(t, s, token, "responses")
	w := poolJob(t, s, token)
	w.Model, w.Protocol, w.Feature = "m", "responses", "continuation_start"
	err := s.CommitPoolCatalog(ctx, w, []string{"m"}, now.Add(-time.Minute))
	require.NoError(t, err)
	w = poolJob(t, s, token)
	w.Model, w.Protocol, w.Feature = "m", "responses", "continuation_start"
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	w.ProtocolSnapshot = snapshot
	err = s.CommitResponseProbeStart(ctx, w, ProbeResponseState{ID: "resp-up", Marker: "probe_marker_1", BaseURL: "http://a.test"}, now)
	require.NoError(t, err)
	state, err := s.ProbeResponseState(ctx, w, now)
	if err != nil || state.ID != "resp-up" || state.BaseURL != "http://a.test" {
		t.Fatalf("probe state lost its pinned endpoint: %+v %v", state, err)
	}
	// A state row without a pin (upgrade or an older writer) is still readable.
	_, err = s.DB.Exec(`UPDATE protocol_probe_states SET base_url='' WHERE token_id=?`, token)
	require.NoError(t, err)
	if state, err = s.ProbeResponseState(ctx, w, now); err != nil || state.BaseURL != "" || state.ID != "resp-up" {
		t.Fatalf("unpinned probe state rejected: %+v %v", state, err)
	}
}

// Upgrades add the pin columns in place: live conversations and probe states keep
// working, they are just treated as unpinned.
func TestContinuationPinColumnsUpgradeInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pin.db")
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(path, vault)
	require.NoError(t, err)
	t.Cleanup(func() { s.DB.Close() })
	ctx, now := context.Background(), time.Now()
	token, routeID, channelID, keyID, snapshot := continuationStore(t, s)
	id, err := s.SaveResponseBinding(ctx, ResponseBinding{KeyID: keyID, RouteID: routeID, ChannelID: channelID, TokenID: token, Model: "actual", UpstreamID: "up-1", InputBound: 100, Snapshot: snapshot, BaseURL: "http://a.test"}, now)
	require.NoError(t, err)
	// A first-turn probe state as the pre-pinning writer left it: one row bound
	// to this credential/endpoint, with a base URL column that is about to
	// disappear from the schema.
	_, err = s.DB.Exec(`INSERT INTO protocol_probe_states(token_id,model,upstream_id,marker,credential,endpoint,base_url,expires_at) VALUES(?,?,?,?,?,?,?,?)`, token, "m", "resp-up", "probe_marker_1", snapshot.Credential, snapshot.Endpoint, "http://a.test", now.Add(30*time.Minute).Unix())
	require.NoError(t, err)
	// Drop the pin columns to recreate the pre-pinning shape, then reopen twice:
	// the migration must be repeatable and must not invalidate the stored rows.
	for _, q := range []string{`ALTER TABLE response_bindings DROP COLUMN base_url`, `ALTER TABLE protocol_probe_states DROP COLUMN base_url`} {
		_, err = s.DB.Exec(q)
		require.NoError(t, err)
	}
	s.DB.Close()
	for i := 0; i < 2; i++ {
		s, err = Open(path, vault)
		require.NoError(t, err)
		for _, table := range []string{"response_bindings", "protocol_probe_states"} {
			ok, e := s.columnExists(table, "base_url")
			if e != nil || !ok {
				t.Fatalf("%s.base_url not added: %v %v", table, ok, e)
			}
		}
		binding, e := s.ResponseBinding(ctx, id, keyID, now)
		if e != nil || binding.BaseURL != "" || binding.UpstreamID != "up-1" {
			t.Fatalf("pre-pin binding unusable after upgrade: %+v %v", binding, e)
		}
		w := PoolWork{TokenID: token, Model: "m", SealedKey: snapshot.Credential, ProtocolSnapshot: snapshot}
		state, e := s.ProbeResponseState(ctx, w, now)
		if e != nil || state.BaseURL != "" || state.ID != "resp-up" {
			t.Fatalf("pre-pin probe state unusable after upgrade: %+v %v", state, e)
		}
		s.DB.Close()
	}
}
