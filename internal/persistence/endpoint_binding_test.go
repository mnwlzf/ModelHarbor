package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// Probe evidence is bound to the endpoint it was verified against, so a site with
// several apiEndpoints cannot admit a model on an endpoint that was never probed.
func TestPoolProbeIsBoundToEndpoint(t *testing.T) {
	s, site, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	w := poolJob(t, s, token)
	if err := s.CommitPoolCatalog(ctx, w, []string{"m1"}, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m1", "chat", time.Now())

	before, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if ready, err := s.PoolProtocolReady(ctx, token, "m1", "chat", before.Endpoint); err != nil || !ready {
		t.Fatalf("probe not ready on its own endpoint: %v %v", ready, err)
	}
	// Move the site to a different inference endpoint.
	if err := s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{
		GlobalWeight: 1, APIEndpoints: []domain.APIEndpoint{{URL: "http://other.example.com"}},
	}); err != nil {
		t.Fatal(err)
	}
	after, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if after.Endpoint == before.Endpoint {
		t.Fatal("endpoint hash did not change")
	}
	if ready, err := s.PoolProtocolReady(ctx, token, "m1", "chat", after.Endpoint); err != nil || ready {
		t.Fatalf("probe admitted a different endpoint: %v %v", ready, err)
	}
}

// Changing only the local scheduling weight must not throw away probe evidence.
func TestGlobalWeightChangeKeepsProbeEvidence(t *testing.T) {
	s, site, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	w := poolJob(t, s, token)
	if err := s.CommitPoolCatalog(ctx, w, []string{"m1"}, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m1", "chat", time.Now())
	var validBefore int64
	if err := s.DB.QueryRowContext(ctx, `SELECT valid_until FROM model_pool_probes WHERE token_id=? AND model='m1'`, token).Scan(&validBefore); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{GlobalWeight: 7}); err != nil {
		t.Fatal(err)
	}
	var validAfter int64
	if err := s.DB.QueryRowContext(ctx, `SELECT valid_until FROM model_pool_probes WHERE token_id=? AND model='m1'`, token).Scan(&validAfter); err != nil {
		t.Fatal(err)
	}
	if validAfter != validBefore {
		t.Fatalf("weight change invalidated probes: %d -> %d", validBefore, validAfter)
	}
	snap, err := s.ProtocolSnapshot(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if ready, err := s.PoolProtocolReady(ctx, token, "m1", "chat", snap.Endpoint); err != nil || !ready {
		t.Fatalf("probe lost after weight change: %v %v", ready, err)
	}
}

// A manually refreshed catalog must create the per-model probe rows, otherwise a
// newly discovered model is never probed.
func TestRefreshTokenModelsCreatesProbeRows(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	if _, err := s.RefreshTokenModels(ctx, token, []string{"fresh-a", "fresh-b"}, true); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_probes WHERE token_id=? AND model IN ('fresh-a','fresh-b') AND protocol='chat' AND status='pending'`, token).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("probe rows for refreshed models: %d", rows)
	}
}
