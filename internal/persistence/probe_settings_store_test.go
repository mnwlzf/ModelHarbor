package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 全局探测策略与调度归属的持久层回归测试（FR-POOL-038/039；DEC-014）。

func openProbeSettingsStore(t *testing.T) (*Store, domain.UpstreamToken) {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "probe-settings.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{
		Name: "site", Platform: domain.PlatformSub2API, BaseURL: "http://127.0.0.1:1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "account", Credential: "x", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	token, err := store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "key", Credential: "x", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	return store, token
}

func TestProbeSettingsDefaultsAndRoundTrip(t *testing.T) {
	store, _ := openProbeSettingsStore(t)
	ctx := context.Background()

	got, err := store.GetProbeSettings(ctx)
	if err != nil {
		t.Fatalf("get probe settings: %v", err)
	}
	if got != domain.DefaultProbeSettings() {
		t.Fatalf("unset settings must return defaults, got %+v", got)
	}

	// 显式 0 与 false 必须原样读回（0 = 关闭延迟 / 不限；false = 关闭首探队列）。
	want := domain.DefaultProbeSettings()
	want.TrafficDelayMinutes = 0
	want.FirstEnabled = false
	want.FirstKeyDailyLimit = 0
	want.FirstSiteRatePerMinute = 7
	if err := store.PutProbeSettings(ctx, want); err != nil {
		t.Fatalf("put probe settings: %v", err)
	}
	got, err = store.GetProbeSettings(ctx)
	if err != nil {
		t.Fatalf("get probe settings: %v", err)
	}
	if got != want {
		t.Fatalf("probe settings round trip mismatch:\n got %+v\nwant %+v", got, want)
	}
}

func TestProbeOwnerColumn(t *testing.T) {
	store, token := openProbeSettingsStore(t)
	ctx := context.Background()

	// 空 owner 视为 active（兼容旧行与旧调用方）。
	if err := store.UpsertProbe(ctx, domain.Probe{
		TokenID: token.ID, Model: "m", Protocol: domain.ProtocolChat, Status: domain.ProbePassed,
	}); err != nil {
		t.Fatalf("upsert probe: %v", err)
	}
	probe, err := store.GetProbe(ctx, token.ID, "m", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("get probe: %v", err)
	}
	if probe.Owner != domain.ProbeOwnerActive {
		t.Fatalf("owner = %q, want active", probe.Owner)
	}

	if err := store.SetProbeOwner(ctx, token.ID, "m", domain.ProtocolChat, domain.ProbeOwnerFirst); err != nil {
		t.Fatalf("set owner: %v", err)
	}
	probe, err = store.GetProbe(ctx, token.ID, "m", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("get probe: %v", err)
	}
	if probe.Owner != domain.ProbeOwnerFirst {
		t.Fatalf("owner = %q, want first", probe.Owner)
	}

	list, err := store.ListProbesByToken(ctx, token.ID)
	if err != nil || len(list) != 1 || list[0].Owner != domain.ProbeOwnerFirst {
		t.Fatalf("list probes = %+v err=%v", list, err)
	}
	all, err := store.ListAllProbes(ctx)
	if err != nil || len(all) != 1 || all[0].Owner != domain.ProbeOwnerFirst {
		t.Fatalf("list all probes = %+v err=%v", all, err)
	}
}

func TestAdoptPendingProbeOnlyTouchesPendingRows(t *testing.T) {
	store, token := openProbeSettingsStore(t)
	ctx := context.Background()

	if err := store.UpsertProbe(ctx, domain.Probe{
		TokenID: token.ID, Model: "pending", Protocol: domain.ProtocolChat, Status: domain.ProbePending,
	}); err != nil {
		t.Fatalf("upsert pending: %v", err)
	}
	if err := store.UpsertProbe(ctx, domain.Probe{
		TokenID: token.ID, Model: "passed", Protocol: domain.ProtocolChat, Status: domain.ProbePassed,
	}); err != nil {
		t.Fatalf("upsert passed: %v", err)
	}
	for _, model := range []string{"pending", "passed"} {
		if err := store.AdoptPendingProbe(ctx, token.ID, model, domain.ProtocolChat); err != nil {
			t.Fatalf("adopt %s: %v", model, err)
		}
	}
	pending, err := store.GetProbe(ctx, token.ID, "pending", domain.ProtocolChat)
	if err != nil || pending.Owner != domain.ProbeOwnerFirst {
		t.Fatalf("pending row owner = %q err=%v, want first", pending.Owner, err)
	}
	passed, err := store.GetProbe(ctx, token.ID, "passed", domain.ProtocolChat)
	if err != nil || passed.Owner != domain.ProbeOwnerActive {
		t.Fatalf("passed row owner = %q err=%v, want active", passed.Owner, err)
	}
}

func TestLastModelSuccessIsPerModel(t *testing.T) {
	store, token := openProbeSettingsStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	if last, err := store.LastModelSuccess(ctx, token.ID, "m"); err != nil || last != nil {
		t.Fatalf("unknown model must be nil, last=%v err=%v", last, err)
	}
	if err := store.TouchTraffic(ctx, token.ID, "m", domain.ProtocolChat, now.Add(-time.Hour)); err != nil {
		t.Fatalf("touch traffic: %v", err)
	}
	if err := store.TouchTraffic(ctx, token.ID, "m", domain.ProtocolMessages, now); err != nil {
		t.Fatalf("touch traffic: %v", err)
	}
	if err := store.TouchTraffic(ctx, token.ID, "other", domain.ProtocolChat, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("touch traffic: %v", err)
	}

	last, err := store.LastModelSuccess(ctx, token.ID, "m")
	if err != nil || last == nil {
		t.Fatalf("last model success: %v %v", last, err)
	}
	if d := now.Sub(*last); d < -time.Second || d > time.Second {
		t.Fatalf("last model success = %s, want ~now", last)
	}
	if other, err := store.LastModelSuccess(ctx, token.ID, "other"); err != nil || other == nil ||
		now.Sub(*other) < 90*time.Minute {
		t.Fatalf("other model success = %v err=%v, want ~2h ago", other, err)
	}
}
