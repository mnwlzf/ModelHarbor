package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// Probe evidence is bound to the endpoint it was verified against, so a site with
// several apiEndpoints cannot admit a model on an endpoint that was never probed.
func TestPoolProbeIsBoundToEndpoint(t *testing.T) {
	s, site, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	w := poolJob(t, s, token)
	err := s.CommitPoolCatalog(ctx, w, []string{"m1"}, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	poolPass(t, s, token, "m1", "chat", time.Now())

	before, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	if ready, err := s.PoolProtocolReady(ctx, token, "m1", "chat", before.Endpoint); err != nil || !ready {
		t.Fatalf("probe not ready on its own endpoint: %v %v", ready, err)
	}
	// Move the site to a different inference endpoint.
	err = s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{
		GlobalWeight: 1, APIEndpoints: []domain.APIEndpoint{{URL: "http://other.example.com"}},
	})
	require.NoError(t, err)
	after, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
	require.NotEqual(t, before.Endpoint, after.Endpoint, "endpoint hash did not change")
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
	err := s.CommitPoolCatalog(ctx, w, []string{"m1"}, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	poolPass(t, s, token, "m1", "chat", time.Now())
	var validBefore int64
	err = s.DB.QueryRowContext(ctx, `SELECT valid_until FROM model_pool_probes WHERE token_id=? AND model='m1'`, token).Scan(&validBefore)
	require.NoError(t, err)
	err = s.UpdateSiteConfiguration(ctx, site, "site", "http://example.com", domain.SiteOptions{GlobalWeight: 7})
	require.NoError(t, err)
	var validAfter int64
	err = s.DB.QueryRowContext(ctx, `SELECT valid_until FROM model_pool_probes WHERE token_id=? AND model='m1'`, token).Scan(&validAfter)
	require.NoError(t, err)
	require.Equal(t, validBefore, validAfter, "weight change invalidated probes: %d -> %d", validBefore, validAfter)
	snap, err := s.ProtocolSnapshot(ctx, token)
	require.NoError(t, err)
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
	_, err := s.RefreshTokenModels(ctx, token, []string{"fresh-a", "fresh-b"}, true)
	require.NoError(t, err)
	var rows int
	err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_probes WHERE token_id=? AND model IN ('fresh-a','fresh-b') AND protocol='chat' AND status='pending'`, token).Scan(&rows)
	require.NoError(t, err)
	require.EqualValues(t, 2, rows, "probe rows for refreshed models: %d", rows)
}
