package persistence

import (
	"context"
	"modelharbor/internal/domain"
	"testing"
	"time"
)

func TestModelProtocolAdmissionRequiresIsolatedSuccessfulProbe(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, token := range []int64{one, two} {
		cfg := poolSetup(t, s, token, "chat")
		cfg.EnableNew = false // Stale clients must not restore the old disabled default.
		if err := s.SetPoolConfig(ctx, token, cfg); err != nil {
			t.Fatal(err)
		}
		if err := s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"good", "bad", "unprobed"}, now); err != nil {
			t.Fatal(err)
		}
		m, err := s.ModelSetting(ctx, token, "good")
		if err != nil || !m.Enabled {
			t.Fatalf("catalog did not enable model: %+v %v", m, err)
		}
	}
	ready := func(token int64, model, client, upstream string, want bool) {
		t.Helper()
		got, err := s.ModelProtocolReady(ctx, token, model, client, upstream)
		if err != nil || got != want {
			t.Fatalf("token=%d model=%s %s->%s: ready=%v want=%v err=%v", token, model, client, upstream, got, want, err)
		}
	}
	ready(one, "good", "chat", "chat", false)
	poolPass(t, s, one, "good", "chat", now)
	poolPass(t, s, one, "bad", "chat", now)
	ready(one, "good", "chat", "chat", true)
	ready(two, "good", "chat", "chat", false)
	ready(one, "unprobed", "chat", "chat", false)
	ready(one, "good", "messages", "chat", false)
	job := poolJob(t, s, one)
	job.Model, job.Protocol = "bad", "chat"
	if err := s.CommitPoolProbe(ctx, job, "failed", "upstream_auth_rejected", domain.Usage{}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	ready(one, "bad", "chat", "chat", false)
	ready(one, "good", "chat", "chat", true)
	_, _, token, _, err := s.TokenCredential(ctx, one)
	if err != nil || !token.Enabled {
		t.Fatalf("one failed model disabled key: %+v %v", token, err)
	}
	routes, err := s.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if r.Name == "bad" && len(r.Channels) > 0 {
			t.Fatal("failed model retained in pool", r)
		}
	}
	snapshot, err := s.ProtocolSnapshot(ctx, two)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveProtocolEvidence(ctx, two, "good", "chat", "chat", "basic", "passed", "", "manual_probe", snapshot, now, time.Hour); err != nil {
		t.Fatal(err)
	}
	ready(two, "good", "chat", "chat", true)
	if err = s.SetTokenModelsEnabled(ctx, two, []string{"good"}, false); err != nil {
		t.Fatal(err)
	}
	ready(two, "good", "chat", "chat", false)
}
