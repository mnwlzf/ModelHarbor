package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func TestProbeGroupExcluded(t *testing.T) {
	blocked := []domain.ManagementGroup{
		{ID: 1, Name: "GPT画图专用", Status: "active", Platform: "openai"},
		{ID: 2, Name: "stable-diffusion", Status: "active"},
		{ID: 3, Name: "语音合成", Status: "active"},
		{ID: 4, Name: "text-embedding", Status: "active"},
		{ID: 5, Name: "normal", Status: "disabled"},
	}
	for _, g := range blocked {
		if ok, reason := ProbeGroupExcluded(g); !ok || reason == "" {
			t.Fatalf("%s not excluded", g.Name)
		}
	}
	allowed := []domain.ManagementGroup{
		{ID: 6, Name: "稳定分组(动态倍率)", Status: "active", Platform: "openai"},
		{ID: 7, Name: "deepseek-学生专享", Status: "active", Platform: "deepseek"},
		{ID: 8, Name: "ClaudeCode MAX20", Status: "active", Platform: "anthropic"},
	}
	for _, g := range allowed {
		if ok, reason := ProbeGroupExcluded(g); ok {
			t.Fatalf("%s wrongly excluded: %s", g.Name, reason)
		}
	}
}

// An imported key in a non-text group stays usable but is never auto-probed and
// never enters the first-discovery queue.
func TestImportSkipsProbingForNonTextGroups(t *testing.T) {
	s, id, management, _ := managementStore(t)
	ctx := context.Background()
	snap := domain.ManagementSnapshot{
		Profile: domain.ManagementProfile{ID: 77, Status: "active"},
		Source:  "sub2api-management",
		Groups: []domain.ManagementGroup{
			{ID: 5, Name: "GPT画图专用", Status: "active", SubscriptionType: "standard", Rate: ptrFloat(1)},
		},
		Keys: []domain.ManagementKey{{ID: 901, Name: "image", Status: "active", GroupID: intPtr(5), Secret: "img-secret"}},
	}
	if err := s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	var tokenID int64
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM account_tokens WHERE account_id=? AND upstream_id=901`, id).Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.PoolConfig(ctx, tokenID)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || cfg.AutoProbe {
		t.Fatalf("excluded group must not auto-probe: %+v", cfg)
	}
	var status string
	if err := s.DB.QueryRowContext(ctx, `SELECT status FROM model_pool_first_queue WHERE token_id=?`, tokenID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "skipped" {
		t.Fatalf("first discovery queued for excluded group: %s", status)
	}
	// A normal text group still auto-probes.
	snap.Groups = []domain.ManagementGroup{{ID: 6, Name: "deepseek", Status: "active", SubscriptionType: "standard", Rate: ptrFloat(0.1)}}
	snap.Keys = []domain.ManagementKey{{ID: 902, Name: "text", Status: "active", GroupID: intPtr(6), Secret: "text-secret"}}
	if err := s.SaveManagementSnapshot(ctx, id, snap, management); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM account_tokens WHERE account_id=? AND upstream_id=902`, id).Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	cfg, err = s.PoolConfig(ctx, tokenID)
	if err != nil || !cfg.AutoProbe {
		t.Fatalf("text group must auto-probe: %+v %v", cfg, err)
	}
	_ = time.Now()
}
