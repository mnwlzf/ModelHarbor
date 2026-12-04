package persistence

import (
	"context"
	"fmt"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func TestHalfOpenRecoveryRespectsBudgetLeaseAndConcurrentFailure(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx, now := context.Background(), time.Now()
	cfg := poolSetup(t, s, token, "chat")
	cfg.RefreshMinutes = 1440
	if err := s.SetPoolConfig(ctx, token, cfg); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	poolPass(t, s, token, "m", "chat", now)
	if err := s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", ValidUntil: now.Add(time.Hour).Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	scope := fmt.Sprintf("account:%d", account)
	if err := s.SetCooldown(ctx, scope, "upstream_rate_limited", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", now); err != nil || ok {
		t.Fatal("Retry-After bypassed", ok, err)
	}
	later := now.Add(2 * time.Minute)
	job, ok, err := s.ReservePoolWork(ctx, token, "http://example.com", later)
	if err != nil || !ok || len(job.Recovery) != 1 || job.Feature != "" {
		t.Fatal("missing gated half-open visit", job, ok, err)
	}
	if _, ok, err = s.ReservePoolWork(ctx, token, "http://example.com", later); err != nil || ok {
		t.Fatal("parallel recovery bypassed lease", ok, err)
	}
	// A real failure arriving after reservation must not be cleared by the probe.
	if err = s.SetCooldown(ctx, scope, "upstream_rate_limited", later.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err = s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, later); err != nil {
		t.Fatal(err)
	}
	until, _, err := s.Cooldown(ctx, scope)
	if err != nil || until != later.Add(10*time.Minute).UTC().Format(time.RFC3339Nano) {
		t.Fatal("recovery erased concurrent failure", until, err)
	}
	final := later.Add(11 * time.Minute)
	job, ok, err = s.ReservePoolWork(ctx, token, "http://example.com", final)
	if err != nil || !ok || len(job.Recovery) != 1 {
		t.Fatal(job, ok, err)
	}
	if err = s.CommitPoolProbe(ctx, job, "passed", "", domain.Usage{}, final); err != nil {
		t.Fatal(err)
	}
	if until, _, err = s.Cooldown(ctx, scope); err != nil || until != "" {
		t.Fatal("successful recovery retained cooldown", until, err)
	}
	config, err := s.PoolConfig(ctx, token)
	if err != nil || config.TodayProbeRequests != 2 {
		t.Fatal("recovery escaped paid request accounting", config, err)
	}
}
