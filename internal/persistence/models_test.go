package persistence

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

func modelStore(t *testing.T) (*Store, int64, int64, int64, int64) {
	t.Helper()
	v, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "models.db"), v)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Close() })
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "http://example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := s.CreateAccountToken(ctx, account, "one", "secret", false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateAccountToken(ctx, account, "two", "secret2", false)
	if err != nil {
		t.Fatal(err)
	}
	return s, site, account, key, other
}

func TestModelRefreshPreservesIntentAndKeyIsolation(t *testing.T) {
	s, _, _, key, other := modelStore(t)
	ctx := context.Background()
	entries, err := s.RefreshTokenModels(ctx, key, []string{"a", "b"})
	if err != nil || len(entries) != 2 || !entries[0].Enabled || !entries[0].Available {
		t.Fatalf("new models should default enabled: %+v %v", entries, err)
	}
	if err = s.SetTokenModelsEnabled(ctx, key, []string{"a"}, true); err != nil {
		t.Fatal(err)
	}
	if err = s.SetTokenModelsEnabled(ctx, key, []string{"b", "future"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RefreshTokenModels(ctx, other, []string{"a"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RefreshTokenModels(ctx, key, []string{"b", "future", "new"}, true); err != nil {
		t.Fatal(err)
	}
	entries, err = s.RefreshTokenModels(ctx, key, []string{"a", "b", "future", "new"}, true)
	want := []domain.TokenModel{{Name: "a", Enabled: true, Available: true}, {Name: "b", Enabled: false, Available: true}, {Name: "future", Enabled: false, Available: true}, {Name: "new", Enabled: true, Available: true}}
	if err != nil || !reflect.DeepEqual(entries, want) {
		t.Fatalf("intent changed: %+v %v", entries, err)
	}
	before, _ := s.TokenModels(ctx, key)
	if err = s.SetTokenModelsEnabled(ctx, key, []string{"b", "unknown"}, true); !errors.Is(err, ErrInvalidModels) {
		t.Fatalf("unknown enabled: %v", err)
	}
	after, _ := s.TokenModels(ctx, key)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("partial batch update")
	}
	if _, err = s.RefreshTokenModels(ctx, key, []string{"bad name"}); err == nil {
		t.Fatal("invalid refresh accepted")
	}
	after, _ = s.TokenModels(ctx, key)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("invalid refresh mutated catalog")
	}
	if _, err = s.RefreshTokenModels(ctx, key, []string{}); err != nil {
		t.Fatal(err)
	}
	entries, _ = s.TokenModels(ctx, key)
	for _, e := range entries {
		if e.Available {
			t.Fatal("removed model available")
		}
	}
	targets, err := s.ProbeTargetModels(ctx, key)
	if err != nil || targets == nil || len(targets) != 0 {
		t.Fatalf("empty targets: %v %v", targets, err)
	}
	targets, err = s.ProbeTargetModels(ctx, other)
	if err != nil || !reflect.DeepEqual(targets, []string{"a"}) {
		t.Fatalf("key isolation: %v %v", targets, err)
	}
	if _, err = s.TokenModels(ctx, 999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestProbeTargetsRequireEveryEnabledLevel(t *testing.T) {
	s, site, account, key, _ := modelStore(t)
	ctx := context.Background()
	s.RefreshTokenModels(ctx, key, []string{"yes", "no"}, true)
	s.SetTokenModelsEnabled(ctx, key, []string{"no"}, false)
	for _, sample := range []struct {
		id     int64
		toggle func(context.Context, int64, bool) error
	}{{site, s.ToggleSite}, {account, s.ToggleAccount}, {key, s.ToggleAccountToken}} {
		if err := sample.toggle(ctx, sample.id, false); err != nil {
			t.Fatal(err)
		}
		targets, err := s.ProbeTargetModels(ctx, key)
		if err != nil || len(targets) != 0 {
			t.Fatalf("disabled parent targets %v %v", targets, err)
		}
		if err = sample.toggle(ctx, sample.id, true); err != nil {
			t.Fatal(err)
		}
	}
	targets, err := s.ProbeTargetModels(ctx, key)
	if err != nil || !reflect.DeepEqual(targets, []string{"yes"}) {
		t.Fatalf("filter: %v %v", targets, err)
	}
}

func TestEmptyCredentialHasNoProbeTargets(t *testing.T) {
	s, _, _, key, _ := modelStore(t)
	ctx := context.Background()
	if _, err := s.RefreshTokenModels(ctx, key, []string{"a"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE account_tokens SET credential='' WHERE id=?`, key); err != nil {
		t.Fatal(err)
	}
	targets, err := s.ProbeTargetModels(ctx, key)
	if err != nil || len(targets) != 0 {
		t.Fatalf("empty credential targets: %v %v", targets, err)
	}
}

func TestV2MigrationPreservesExistingData(t *testing.T) {
	s, _, _, key, _ := modelStore(t)
	ctx := context.Background()
	_, err := s.CreateRoute(ctx, domain.Route{Name: "legacy", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "unknown"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`DROP TABLE token_models; PRAGMA user_version=2`); err != nil {
		t.Fatal(err)
	}
	if err = s.migrate(); err != nil {
		t.Fatal(err)
	}
	if err = s.migrate(); err != nil {
		t.Fatal("not idempotent", err)
	}
	var version int
	if err = s.DB.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("version %d %v", version, err)
	}
	entries, err := s.TokenModels(ctx, key)
	if err != nil || entries == nil || len(entries) != 0 {
		t.Fatalf("unexpected migrated models: %v %v", entries, err)
	}
	routes, err := s.Routes(ctx)
	if err != nil || len(routes) != 1 || routes[0].Channels[0].ModelDisabled {
		t.Fatalf("legacy route lost compatibility: %v %v", routes, err)
	}
}
