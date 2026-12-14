package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestCoreLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	site, err := s.CreateSite(ctx, domain.Site{Name: "prod", Platform: domain.PlatformSub2API, BaseURL: "http://127.0.0.1:9999", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "main", Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateToken(ctx, domain.UpstreamToken{AccountID: account.ID, Name: "key-1", Credential: "enc", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceTokenModels(ctx, token.ID, []string{"deepseek-v4-pro", "qwen-max"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTokenModelsEnabled(ctx, token.ID, []string{"qwen-max"}, false); err != nil {
		t.Fatal(err)
	}
	// 再次刷新不得覆盖人工禁用（FR-UP-029）。
	if _, err := s.ReplaceTokenModels(ctx, token.ID, []string{"deepseek-v4-pro", "qwen-max"}); err != nil {
		t.Fatal(err)
	}
	enabled, available, err := s.IsTokenModelEnabled(ctx, token.ID, "qwen-max")
	if err != nil || !available || enabled {
		t.Fatalf("manual disable must survive refresh: enabled=%v available=%v err=%v", enabled, available, err)
	}

	policy := domain.KeyPolicy{Name: "agent", Enabled: true, Scope: &domain.ModelScope{Mode: "all"}}
	key, err := s.CreateKey(ctx, policy, "hash-1", "secret-enc")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetKeyByHash(ctx, "hash-1")
	if err != nil || got.ID != key.ID {
		t.Fatalf("get key by hash: %v %v", got.ID, err)
	}

	// 版本冲突（FR-DK-003）。
	update := got
	update.Name = "agent-2"
	update.Version = 999
	if _, err := s.UpdateKeyPolicy(ctx, key.ID, update); err != ErrVersionConflict {
		t.Fatalf("want version conflict, got %v", err)
	}
	update.Version = got.Version
	if _, err := s.UpdateKeyPolicy(ctx, key.ID, update); err != nil {
		t.Fatal(err)
	}

	// 路由自动维护 + 渠道唯一。
	route, err := s.CreateRoute(ctx, "deepseek-v4-pro", domain.StrategyPriority)
	if err != nil {
		t.Fatal(err)
	}
	id1, err := s.UpsertChannel(ctx, route.ID, token.ID, "deepseek-v4-pro", 0)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s.UpsertChannel(ctx, route.ID, token.ID, "deepseek-v4-pro", 0)
	if err != nil || id1 != id2 {
		t.Fatalf("upsert channel must be idempotent: %v %v", id1, err)
	}

	// 预算口径：已结算 + 未结算预留（FR-RT-034）。
	settled := int64(100)
	reserved := int64(50)
	rid, err := s.CreateRequest(ctx, domain.RequestRecord{KeyID: key.ID, RouteID: route.ID, Status: domain.RequestRunning, ReservedMicro: &reserved})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRequest(ctx, rid, domain.RequestSucceeded, &settled, domain.RequestData{Model: "deepseek-v4-pro"}); err != nil {
		t.Fatal(err)
	}
	rid2, err := s.CreateRequest(ctx, domain.RequestRecord{KeyID: key.ID, RouteID: route.ID, Status: domain.RequestRunning, ReservedMicro: &reserved})
	if err != nil {
		t.Fatal(err)
	}
	_ = rid2
	sum, err := s.SumKeyCommittedMicro(ctx, key.ID)
	if err != nil || sum != 150 {
		t.Fatalf("committed micro = %d want 150 (settled + open reservation), err=%v", sum, err)
	}

	// 删除路由写墓碑（FR-POOL-004）。
	if err := s.DeleteRoute(ctx, route.ID); err != nil {
		t.Fatal(err)
	}
	tomb, err := s.IsRouteTombstoned(ctx, "deepseek-v4-pro")
	if err != nil || !tomb {
		t.Fatalf("tombstone missing: %v %v", tomb, err)
	}
}

func TestCooldownAndSettings(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Now()
	if err := s.SetCooldown(ctx, "account:1", now.Add(time.Minute), "rate_limited"); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListActiveCooldowns(ctx, now)
	if err != nil || len(list) != 1 {
		t.Fatalf("cooldowns: %v %v", len(list), err)
	}
	if err := s.ResetCooldown(ctx, "account:1"); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListActiveCooldowns(ctx, now)
	if len(list) != 0 {
		t.Fatal("cooldown reset must clear")
	}
	settings := domain.DefaultGatewaySettings()
	settings.GatePolicy = "strict"
	if err := s.PutGatewaySettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetGatewaySettings(ctx)
	if err != nil || got.GatePolicy != "strict" || got.CapabilitySoftTTL != 3600 {
		t.Fatalf("gateway settings: %+v %v", got, err)
	}
}
