package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// A site with custom apiEndpoints probes those URLs. The attempt-time readiness
// check must accept every endpoint hash the site exposes, otherwise every request
// looked stale and returned 503.
func TestPoolProtocolReadyTxAcceptsCustomEndpoints(t *testing.T) {
	s, site, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	if err := s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{
		GlobalWeight: 1, APIEndpoints: []domain.APIEndpoint{{URL: "http://mirror.example.com", Enabled: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshTokenModels(ctx, token, []string{"m1"}, true); err != nil {
		t.Fatal(err)
	}
	var sealed, options string
	if err := s.DB.QueryRowContext(ctx, `SELECT t.credential, s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, token).Scan(&sealed, &options); err != nil {
		t.Fatal(err)
	}
	mirrorHash := endpointHash("http://mirror.example.com", options)
	now := time.Now()
	if _, err := s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='passed',tested_at=?,valid_until=?,next_at=0,credential=?,endpoint=? WHERE token_id=? AND model='m1' AND protocol='chat'`,
		now.Unix(), now.Add(time.Hour).Unix(), sealed, mirrorHash, token); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	hashes, err := protocolEndpointHashes(ctx, tx, token)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := poolProtocolReadyTx(ctx, tx, token, "m1", "chat", hashes, now)
	if err != nil {
		t.Fatal(err)
	}
	if !ready {
		t.Fatalf("probe on the custom endpoint not recognised, hashes=%v", hashes)
	}
}

// Editing a site must clear the recorded endpoint so stale rows get re-probed
// instead of being excluded from scheduling forever.
func TestSiteEditClearsProbeEndpoint(t *testing.T) {
	s, site, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	if _, err := s.RefreshTokenModels(ctx, token, []string{"m1"}, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='passed',tested_at=?,valid_until=?,endpoint='old-hash' WHERE token_id=? AND model='m1'`, now.Unix(), now.Add(time.Hour).Unix(), token); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{GlobalWeight: 1, CustomHeaders: []domain.CustomHeader{{Key: "X-Trace", Value: "1"}}}); err != nil {
		t.Fatal(err)
	}
	var endpoint, status string
	var tested int64
	if err := s.DB.QueryRowContext(ctx, `SELECT endpoint,status,tested_at FROM model_pool_probes WHERE token_id=? AND model='m1'`, token).Scan(&endpoint, &status, &tested); err != nil {
		t.Fatal(err)
	}
	if endpoint != "" || status != "pending" || tested != 0 {
		t.Fatalf("probe not reset for re-check: endpoint=%q status=%q tested=%d", endpoint, status, tested)
	}
}

// Reconcile must only bump the route version when a channel really changes state;
// otherwise every tick rewrote the settings and operator edits collided with 409.
func TestReconcileKeepsRouteVersionStable(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	w := poolJob(t, s, token)
	if err := s.CommitPoolCatalog(ctx, w, []string{"m1"}, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m1", "chat", time.Now())
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 {
		t.Fatalf("routes=%d err=%v", len(routes), err)
	}
	version := routes[0].Version
	for i := 0; i < 3; i++ {
		if err = s.ReconcileModelPools(ctx, time.Now().Add(time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	routes, err = s.Routes(ctx)
	if err != nil || len(routes) != 1 {
		t.Fatalf("routes=%d err=%v", len(routes), err)
	}
	if routes[0].Version != version {
		t.Fatalf("idle reconcile bumped version: %d -> %d", version, routes[0].Version)
	}
	// A real retirement must still bump it exactly once.
	if _, err = s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='pending',valid_until=0,next_at=0 WHERE token_id=?`, token); err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileModelPools(ctx, time.Now().Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	retired, err := s.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The route may already be archived once every candidate leaves; both outcomes
	// are fine as long as the version moved exactly once and stayed afterwards.
	if len(retired) == 1 {
		if retired[0].Version != version+1 {
			t.Fatalf("retirement bump: %d -> %d", version, retired[0].Version)
		}
		if err = s.ReconcileModelPools(ctx, time.Now().Add(6*time.Minute)); err != nil {
			t.Fatal(err)
		}
		again, _ := s.Routes(ctx)
		if len(again) == 1 && again[0].Version != retired[0].Version {
			t.Fatalf("second reconcile bumped again: %d -> %d", retired[0].Version, again[0].Version)
		}
	}
}

// Auto-managed channels are system-owned: they must not block deleting a key.
func TestTokenRoutedIgnoresAutoChannels(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoute(ctx, domain.Route{Name: "auto", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "auto"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE route_channels SET auto_managed=1 WHERE token_id=?`, token); err != nil {
		t.Fatal(err)
	}
	routed, err := s.TokenRouted(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if routed {
		t.Fatal("auto-managed channel blocked deletion")
	}
	if err = s.DeleteAccountToken(ctx, token); err != nil {
		t.Fatalf("delete refused: %v", err)
	}
}
