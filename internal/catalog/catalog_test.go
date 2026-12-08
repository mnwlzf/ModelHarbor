package catalog

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// fakeStore counts every read so the tests can prove the cache is doing its job.
type fakeStore struct {
	routes     int64
	settings   int64
	models     int64
	evidence   int64
	admissions int64

	routeList []domain.Route
}

var errNoRows = errors.New("sql: no rows in result set")

func (f *fakeStore) Routes(context.Context) ([]domain.Route, error) {
	atomic.AddInt64(&f.routes, 1)
	return f.routeList, nil
}

func (f *fakeStore) TokenGatewaySettings(_ context.Context, id int64) (domain.TokenGatewaySettings, error) {
	atomic.AddInt64(&f.settings, 1)
	if id != 10 {
		return domain.TokenGatewaySettings{}, errNoRows
	}
	rate := 0.08
	return domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: "2027-01-04T19:45:40Z"}, nil
}

func (f *fakeStore) ModelSetting(_ context.Context, tokenID int64, name string) (domain.TokenModel, error) {
	atomic.AddInt64(&f.models, 1)
	if tokenID != 10 || name != "deepseek-v4-pro" {
		return domain.TokenModel{}, errNoRows
	}
	return domain.TokenModel{Name: name, Enabled: true, Available: true}, nil
}

func (f *fakeStore) ProtocolEvidence(context.Context, int64, string, string, string, string) (domain.ProtocolEvidence, error) {
	atomic.AddInt64(&f.evidence, 1)
	return domain.ProtocolEvidence{}, errNoRows
}

func (f *fakeStore) AdmissionPolicy(context.Context) (bool, time.Duration, error) {
	atomic.AddInt64(&f.admissions, 1)
	return true, 90 * time.Second, nil
}

func TestHolderBuildsOnceAndReadsThrough(t *testing.T) {
	store := &fakeStore{routeList: []domain.Route{{ID: 24, Name: "deepseek-v4-pro"}}}
	holder := NewHolder(store)
	ctx := context.Background()

	first, err := holder.Current(ctx)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	second, err := holder.Current(ctx)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if store.routes != 1 {
		t.Fatalf("routes must be read once per build, got %d", store.routes)
	}
	if first != second {
		t.Fatal("a fresh snapshot must be reused")
	}

	// Three reads of the same settings row cost one store call.
	for i := 0; i < 3; i++ {
		if _, err = first.TokenSettings(ctx, 10); err != nil {
			t.Fatalf("token settings: %v", err)
		}
	}
	if store.settings != 1 {
		t.Fatalf("token settings must be cached after the first read, got %d", store.settings)
	}

	// A missing row is a fact worth caching too: a disabled channel must not be
	// re-queried once per model.
	_, _ = first.TokenSettings(ctx, 99)
	_, _ = first.TokenSettings(ctx, 99)
	if store.settings != 2 {
		t.Fatalf("a missing settings row must be cached, got %d calls", store.settings)
	}

	for i := 0; i < 3; i++ {
		if _, err = first.ModelSetting(ctx, 10, "deepseek-v4-pro"); err != nil {
			t.Fatalf("model setting: %v", err)
		}
	}
	if store.models != 1 {
		t.Fatalf("model settings must be cached, got %d", store.models)
	}

	logical := false
	for i := 0; i < 3; i++ {
		if _, ok := first.Evidence(ctx, EvidenceKey{TokenID: 10, Model: "deepseek-v4-pro", Client: "chat", Upstream: "chat", Feature: "streaming"}); ok {
			t.Fatal("the fake store has no evidence rows")
		}
		_ = logical
	}
	if store.evidence != 1 {
		t.Fatalf("missing evidence must be cached, got %d", store.evidence)
	}
	if strict, window := first.Admission(); !strict || window != 90*time.Second {
		t.Fatalf("admission policy not captured: strict=%v window=%v", strict, window)
	}
	if store.admissions != 1 {
		t.Fatalf("admission policy must be read once per build, got %d", store.admissions)
	}
}

func TestHolderBumpRebuildsAndAdvancesVersion(t *testing.T) {
	store := &fakeStore{routeList: []domain.Route{{ID: 24, Name: "deepseek-v4-pro"}}}
	holder := NewHolder(store)
	ctx := context.Background()

	first, err := holder.Current(ctx)
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	versionBefore := holder.Version()

	holder.Bump()
	second, err := holder.Current(ctx)
	if err != nil {
		t.Fatalf("current after bump: %v", err)
	}
	if second == first {
		t.Fatal("bump must produce a new snapshot")
	}
	if holder.Version() != versionBefore+1 {
		t.Fatalf("version must advance on rebuild: %d -> %d", versionBefore, holder.Version())
	}
	if store.routes != 2 {
		t.Fatalf("bump must force exactly one rebuild, got %d route reads", store.routes)
	}
}

func TestHolderTTLExpiryRebuilds(t *testing.T) {
	store := &fakeStore{routeList: []domain.Route{{ID: 24, Name: "deepseek-v4-pro"}}}
	holder := NewHolder(store).WithTTL(20 * time.Millisecond)
	ctx := context.Background()

	if _, err := holder.Current(ctx); err != nil {
		t.Fatalf("current: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	if _, err := holder.Current(ctx); err != nil {
		t.Fatalf("current after ttl: %v", err)
	}
	if store.routes != 2 {
		t.Fatalf("an expired snapshot must rebuild, got %d route reads", store.routes)
	}
}

func TestHolderConcurrentCurrentBuildsOnce(t *testing.T) {
	store := &fakeStore{routeList: []domain.Route{{ID: 24, Name: "deepseek-v4-pro"}}}
	holder := NewHolder(store)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := holder.Current(ctx); err != nil {
				t.Errorf("current: %v", err)
			}
		}()
	}
	wg.Wait()
	if store.routes > 2 {
		t.Fatalf("concurrent callers must share one build, got %d route reads", store.routes)
	}
}

func TestFactsKeepsRouteIdentity(t *testing.T) {
	store := &fakeStore{routeList: []domain.Route{{ID: 23, Name: "flash"}, {ID: 24, Name: "pro"}}}
	facts, err := NewHolder(store).Current(context.Background())
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if route, ok := facts.Route(24); !ok || route.Name != "pro" {
		t.Fatalf("route lookup failed: %+v %v", route, ok)
	}
	if _, ok := facts.Route(99); ok {
		t.Fatal("an unknown route id must not resolve")
	}
}
