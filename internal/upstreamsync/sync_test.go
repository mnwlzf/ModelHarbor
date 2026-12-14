package upstreamsync

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

type testEnv struct {
	store *persistence.Store
	vault *secure.Vault
	svc   *Service
	mock  *mockupstream.Server
}

func newTestEnv(t *testing.T, opts mockupstream.Options) *testEnv {
	t.Helper()
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	vault, err := secure.Open(dir)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	mock := mockupstream.New(opts)
	t.Cleanup(func() {
		mock.Close()
		_ = store.Close()
	})
	svc := &Service{
		Store:   store,
		Vault:   vault,
		Clock:   bizclock.New(time.UTC),
		Adapter: platform.New(),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return &testEnv{store: store, vault: vault, svc: svc, mock: mock}
}

func (e *testEnv) createSite(t *testing.T, name, baseURL string) domain.Site {
	t.Helper()
	site, err := e.store.CreateSite(context.Background(), domain.Site{
		Name: name, Platform: domain.PlatformSub2API, BaseURL: baseURL, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	return site
}

func (e *testEnv) createAccount(t *testing.T, siteID int64, name, managementCredential string) domain.Account {
	t.Helper()
	cipher := ""
	if managementCredential != "" {
		var err error
		cipher, err = e.vault.Encrypt(managementCredential)
		if err != nil {
			t.Fatalf("encrypt: %v", err)
		}
	}
	account, err := e.store.CreateAccount(context.Background(), domain.Account{
		SiteID: siteID, Name: name, Credential: cipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	return account
}

func (e *testEnv) createToken(t *testing.T, accountID int64, name, plainKey string) domain.UpstreamToken {
	t.Helper()
	cipher := ""
	if plainKey != "" {
		var err error
		cipher, err = e.vault.Encrypt(plainKey)
		if err != nil {
			t.Fatalf("encrypt: %v", err)
		}
	}
	token, err := e.store.CreateToken(context.Background(), domain.UpstreamToken{
		AccountID: accountID, Name: name, Credential: cipher, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	return token
}

// FR-UP-028/029/030：目录入库、默认启用、pending 探测按模型×协议生成、刷新游标更新。
func TestDiscoverTokenCatalogAndProbes(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, mockupstream.Options{Models: []string{"m1", "m2", "m3"}})
	site := env.createSite(t, "site-a", env.mock.URL())
	account := env.createAccount(t, site.ID, "account-a", "mgmt-secret")
	token := env.createToken(t, account.ID, "key-a", "sk-up")

	var notified int64
	env.svc.OnDiscovered = func(tokenID int64) { notified = tokenID }

	models, err := env.svc.DiscoverToken(context.Background(), token.ID)
	if err != nil {
		t.Fatalf("DiscoverToken: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("models = %d", len(models))
	}
	for _, model := range models {
		if !model.Enabled || !model.Available {
			t.Fatalf("new model should default enabled+available: %#v", model)
		}
	}

	probes, err := env.store.ListProbesByToken(context.Background(), token.ID)
	if err != nil {
		t.Fatalf("list probes: %v", err)
	}
	if len(probes) != 3*len(domain.DefaultModelPoolConfig().Protocols) {
		t.Fatalf("probes = %d, want 3 models x default protocols", len(probes))
	}
	for _, probe := range probes {
		if probe.Status != domain.ProbePending {
			t.Fatalf("probe %s/%s status = %q", probe.Model, probe.Protocol, probe.Status)
		}
	}

	pool, err := env.store.GetPoolState(context.Background(), token.ID)
	if err != nil {
		t.Fatalf("get pool state: %v", err)
	}
	if pool.NextRefresh == nil || pool.LastRefresh == nil {
		t.Fatalf("refresh cursors not updated: %#v", pool)
	}
	expected := pool.LastRefresh.Add(30 * time.Minute)
	if diff := pool.NextRefresh.Sub(expected); diff > time.Minute || diff < -time.Minute {
		t.Fatalf("next_refresh = %v, want about %v", pool.NextRefresh, expected)
	}
	version, err := env.store.CatalogVersion(context.Background())
	if err != nil {
		t.Fatalf("catalog version: %v", err)
	}
	if version == 0 {
		t.Fatal("catalog version not bumped")
	}
	if notified != token.ID {
		t.Fatalf("OnDiscovered = %d, want %d", notified, token.ID)
	}
}

// FR-UP-029：手动禁用不被刷新覆盖；已有 probe 证据不被重置。
func TestDiscoverPreservesManualDisableAndEvidence(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, mockupstream.Options{Models: []string{"m1", "m2"}})
	site := env.createSite(t, "site-b", env.mock.URL())
	account := env.createAccount(t, site.ID, "account-b", "")
	token := env.createToken(t, account.ID, "key-b", "sk-up")
	ctx := context.Background()

	if _, err := env.svc.DiscoverToken(ctx, token.ID); err != nil {
		t.Fatalf("first discover: %v", err)
	}
	if err := env.store.SetTokenModelsEnabled(ctx, token.ID, []string{"m2"}, false); err != nil {
		t.Fatalf("disable m2: %v", err)
	}
	testedAt := time.Now().UTC()
	validUntil := testedAt.Add(24 * time.Hour)
	if err := env.store.UpsertProbe(ctx, domain.Probe{
		TokenID: token.ID, Model: "m1", Protocol: domain.ProtocolChat,
		Status: domain.ProbePassed, TestedAt: &testedAt, ValidUntil: &validUntil,
	}); err != nil {
		t.Fatalf("seed passed probe: %v", err)
	}

	if _, err := env.svc.DiscoverToken(ctx, token.ID); err != nil {
		t.Fatalf("second discover: %v", err)
	}

	models, err := env.store.ListTokenModels(ctx, token.ID)
	if err != nil {
		t.Fatalf("list token models: %v", err)
	}
	for _, model := range models {
		if model.Name == "m2" && model.Enabled {
			t.Fatal("manual disable was overwritten by refresh")
		}
	}
	probe, err := env.store.GetProbe(ctx, token.ID, "m1", domain.ProtocolChat)
	if err != nil {
		t.Fatalf("get probe: %v", err)
	}
	if probe.Status != domain.ProbePassed {
		t.Fatalf("existing probe reset to %q", probe.Status)
	}
	probes, err := env.store.ListProbesByToken(ctx, token.ID)
	if err != nil {
		t.Fatalf("list probes: %v", err)
	}
	if len(probes) != 2*len(domain.DefaultModelPoolConfig().Protocols) {
		t.Fatalf("probes duplicated: %d", len(probes))
	}
}

// FR-UP-015/FR-UP-020：目录读取失败保留旧目录并返回分类错误。
func TestDiscoverFailureKeepsCatalog(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, mockupstream.Options{Models: []string{"m1", "m2"}})
	site := env.createSite(t, "site-c", env.mock.URL())
	account := env.createAccount(t, site.ID, "account-c", "")
	token := env.createToken(t, account.ID, "key-c", "sk-up")
	ctx := context.Background()

	if _, err := env.svc.DiscoverToken(ctx, token.ID); err != nil {
		t.Fatalf("first discover: %v", err)
	}
	env.mock.Close()

	_, err := env.svc.DiscoverToken(ctx, token.ID)
	if !errors.Is(err, ErrModelsUnavailable) {
		t.Fatalf("want ErrModelsUnavailable, got %v", err)
	}
	models, listErr := env.store.ListTokenModels(ctx, token.ID)
	if listErr != nil {
		t.Fatalf("list models: %v", listErr)
	}
	if len(models) != 2 {
		t.Fatalf("old catalog not preserved: %d models", len(models))
	}
	pool, getErr := env.store.GetPoolState(ctx, token.ID)
	if getErr != nil {
		t.Fatalf("pool state: %v", getErr)
	}
	if pool.LastError != "upstream_models_failed" {
		t.Fatalf("last_error = %q", pool.LastError)
	}
}

// FR-UP-020：批量刷新逐 Key 串行，单个失败不中断。
func TestDiscoverAccountContinuesOnFailure(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, mockupstream.Options{Models: []string{"m1"}, RequireKey: "sk-good"})
	site := env.createSite(t, "site-d", env.mock.URL())
	account := env.createAccount(t, site.ID, "account-d", "")
	good := env.createToken(t, account.ID, "good", "sk-good")
	bad := env.createToken(t, account.ID, "bad", "sk-bad")

	results, err := env.svc.DiscoverAccount(context.Background(), account.ID)
	if err != nil {
		t.Fatalf("DiscoverAccount: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d", len(results))
	}
	byID := map[int64]Result{results[0].TokenID: results[0], results[1].TokenID: results[1]}
	if byID[good.ID].Error != "" || byID[good.ID].Models != 1 {
		t.Fatalf("good token result = %#v", byID[good.ID])
	}
	if byID[bad.ID].Error == "" {
		t.Fatalf("bad token should fail: %#v", byID[bad.ID])
	}
	if byID[bad.ID].AccountName != "account-d" || byID[bad.ID].SiteName != "site-d" {
		t.Fatalf("result lacks source names: %#v", byID[bad.ID])
	}
}

// FR-UP-028/030：探测协议来自 poolConfig.Protocols。
func TestDiscoverUsesConfiguredProtocols(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, mockupstream.Options{Models: []string{"m1", "m2"}})
	site := env.createSite(t, "site-e", env.mock.URL())
	account := env.createAccount(t, site.ID, "account-e", "")
	token := env.createToken(t, account.ID, "key-e", "sk-up")
	ctx := context.Background()

	if _, err := env.store.PutPoolState(ctx, token.ID,
		domain.ModelPoolConfig{Protocols: []string{domain.ProtocolChat}}, nil, 0); err != nil {
		t.Fatalf("put pool state: %v", err)
	}
	if _, err := env.svc.DiscoverToken(ctx, token.ID); err != nil {
		t.Fatalf("discover: %v", err)
	}
	probes, err := env.store.ListProbesByToken(ctx, token.ID)
	if err != nil {
		t.Fatalf("list probes: %v", err)
	}
	if len(probes) != 2 {
		t.Fatalf("probes = %d, want 2 models x 1 protocol", len(probes))
	}
	for _, probe := range probes {
		if probe.Protocol != domain.ProtocolChat {
			t.Fatalf("unexpected protocol %q", probe.Protocol)
		}
	}
}

func TestDiscoverTokenErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, mockupstream.Options{Models: []string{"m1"}})
	site := env.createSite(t, "site-f", env.mock.URL())
	account := env.createAccount(t, site.ID, "account-f", "")
	empty := env.createToken(t, account.ID, "empty", "")
	ctx := context.Background()

	if _, err := env.svc.DiscoverToken(ctx, empty.ID); !errors.Is(err, ErrNoCredential) {
		t.Fatalf("want ErrNoCredential, got %v", err)
	}
	if _, err := env.svc.DiscoverToken(ctx, 9999); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}
