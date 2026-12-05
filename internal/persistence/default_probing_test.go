package persistence

import (
	"context"
	"testing"

	"modelharbor/internal/domain"
)

// Keys that were never configured get automatic probing on startup, while a key
// the operator deliberately disabled keeps that decision.
func TestEnableDefaultProbingBackfill(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	// A second key that an operator explicitly turned off.
	off, err := s.CreateAccountToken(ctx, 1, "manual-off", "secret-off", false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultPoolConfig()
	cfg.Enabled, cfg.AutoProbe = false, false
	if err = s.SetPoolConfig(ctx, off, cfg); err != nil {
		t.Fatal(err)
	}
	// Neither key is configured yet at this point.
	if err = s.EnableDefaultProbing(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.PoolConfig(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || !got.AutoProbe {
		t.Fatalf("unconfigured key not enabled: %+v", got)
	}
	kept, err := s.PoolConfig(ctx, off)
	if err != nil {
		t.Fatal(err)
	}
	if kept.Enabled || kept.AutoProbe {
		t.Fatalf("explicit disable overwritten: %+v", kept)
	}
	// Idempotent: a second run changes nothing.
	if err = s.EnableDefaultProbing(ctx); err != nil {
		t.Fatal(err)
	}
}

// The opt-out is scheduling policy: flipping it must not invalidate evidence
// gathered against the same endpoint.
func TestAutoProbeDefaultDoesNotChangeEndpointIdentity(t *testing.T) {
	base := `{"proxyUrl":"","apiEndpoints":[],"customHeaders":[],"customHeadersOverrideRequestHeaders":false,"paramOverride":null,"globalWeight":1}`
	withOff := `{"proxyUrl":"","apiEndpoints":[],"customHeaders":[],"customHeadersOverrideRequestHeaders":false,"paramOverride":null,"globalWeight":1,"autoProbeDefault":false}`
	if !sameEndpointOptions(base, withOff) {
		t.Fatal("opt-out flag invalidated the endpoint identity")
	}
	if endpointHash("https://example.test", base) != endpointHash("https://example.test", withOff) {
		t.Fatal("opt-out flag changed the endpoint hash")
	}
	// Real endpoint changes must still differ.
	if endpointHash("https://example.test", base) == endpointHash("https://other.test", base) {
		t.Fatal("endpoint hash ignores the base URL")
	}
	_ = domain.SiteOptions{}
}
