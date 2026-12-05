package persistence

import (
	"context"
	"testing"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// Keys that were never configured get automatic probing on startup, while a key
// the operator deliberately disabled keeps that decision.
func TestEnableDefaultProbingBackfill(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	// A second key that an operator explicitly turned off.
	off, err := s.CreateAccountToken(ctx, 1, "manual-off", "secret-off", false)
	require.NoError(t, err)
	cfg := defaultPoolConfig()
	cfg.Enabled, cfg.AutoProbe = false, false
	err = s.SetPoolConfig(ctx, off, cfg)
	require.NoError(t, err)
	// Neither key is configured yet at this point.
	err = s.EnableDefaultProbing(ctx)
	require.NoError(t, err)
	got, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	if !got.Enabled || !got.AutoProbe {
		t.Fatalf("unconfigured key not enabled: %+v", got)
	}
	kept, err := s.PoolConfig(ctx, off)
	require.NoError(t, err)
	if kept.Enabled || kept.AutoProbe {
		t.Fatalf("explicit disable overwritten: %+v", kept)
	}
	// Idempotent: a second run changes nothing.
	err = s.EnableDefaultProbing(ctx)
	require.NoError(t, err)
}

// The opt-out is scheduling policy: flipping it must not invalidate evidence
// gathered against the same endpoint.
func TestAutoProbeDefaultDoesNotChangeEndpointIdentity(t *testing.T) {
	base := `{"proxyUrl":"","apiEndpoints":[],"customHeaders":[],"customHeadersOverrideRequestHeaders":false,"paramOverride":null,"globalWeight":1}`
	withOff := `{"proxyUrl":"","apiEndpoints":[],"customHeaders":[],"customHeadersOverrideRequestHeaders":false,"paramOverride":null,"globalWeight":1,"autoProbeDefault":false}`
	require.True(t, sameEndpointOptions(base, withOff), "opt-out flag invalidated the endpoint identity")
	require.Equal(t, endpointHash("https://example.test", withOff), endpointHash("https://example.test", base), "opt-out flag changed the endpoint hash")
	// Real endpoint changes must still differ.
	require.NotEqual(t, endpointHash("https://other.test", base), endpointHash("https://example.test", base), "endpoint hash ignores the base URL")
	_ = domain.SiteOptions{}
}
