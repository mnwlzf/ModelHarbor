package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// visibilityFixture is a deliberately small catalog that contains every kind of
// static denial exactly once: two routes, three channels, one upstream key that
// carries the model, one whose model the operator switched off (enabled=0), and
// one whose model discovery no longer advertises (available=0). Every assertion
// is run twice — once with no catalog holder (the store fallback) and once with
// the in-memory snapshot — so a change in the listing path cannot pass unnoticed.
type visibilityFixture struct {
	engine *Engine
	store  *persistence.Store
	key    string
	policy domain.KeyPolicy
	tokens []int64
	routes map[string]domain.Route
	holder *catalog.Holder
}

func newVisibilityFixture(tb testing.TB) *visibilityFixture {
	tb.Helper()
	v, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(tb, err)
	store, err := persistence.Open(filepath.Join(tb.TempDir(), "visibility.db"), v)
	require.NoError(tb, err)
	tb.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "visibility", Platform: "sub2api", BaseURL: "http://127.0.0.1:1", Enabled: true})
	require.NoError(tb, err)
	tokens := make([]int64, 0, 3)
	for i, name := range []string{"good", "model-off", "unavailable"} {
		account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account-" + name, Enabled: true}, "")
		require.NoError(tb, err)
		token, err := store.CreateAccountToken(ctx, account, "key-"+name, "upstream-secret-"+name, true)
		require.NoError(tb, err)
		_, err = store.RefreshTokenModels(ctx, token, []string{"actual"}, true)
		require.NoError(tb, err)
		rate := float64(i + 1)
		require.NoError(tb, store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
			BillingMode:   "balance",
			BillingSource: "manual",
			GroupRate:     &rate,
			EffectiveRate: &rate,
			ValidUntil:    time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		}))
		// Both fixture routes expose every dialect natively, so protocol support is
		// never the reason a model is missing unless a test narrows it.
		snapshot, err := store.ProtocolSnapshot(ctx, token)
		require.NoError(tb, err)
		for _, client := range listingClients {
			for _, upstream := range listingClients {
				for _, feature := range []string{"basic", "streaming"} {
					require.NoError(tb, store.SaveProtocolEvidence(ctx, token, "actual", client, upstream, feature, "passed", "", "test", snapshot, time.Now(), time.Hour))
				}
			}
		}
		tokens = append(tokens, token)
	}
	// alpha carries the model through the good key and the switched-off one, so a
	// token list is more than a single entry and a denial still leaves a path.
	alphaID, err := store.CreateRoute(ctx, domain.Route{Name: "alpha", Strategy: "priority", Enabled: true, Channels: []domain.Channel{
		{TokenID: tokens[0], UpstreamModel: "actual", Priority: 0},
		{TokenID: tokens[1], UpstreamModel: "actual", Priority: 1},
	}})
	require.NoError(tb, err)
	// beta has exactly one channel, whose only model is no longer advertised.
	betaID, err := store.CreateRoute(ctx, domain.Route{Name: "beta", Strategy: "priority", Enabled: true, Channels: []domain.Channel{
		{TokenID: tokens[2], UpstreamModel: "actual", Priority: 0},
	}})
	require.NoError(tb, err)
	routes, err := store.Routes(ctx)
	require.NoError(tb, err)
	for _, route := range routes {
		if route.ID != alphaID && route.ID != betaID {
			continue
		}
		cfg, err := store.RouteGatewaySettings(ctx, route)
		require.NoError(tb, err)
		cfg.AllowConversion = false
		cfg.Channels = []domain.ChannelGatewaySettings{}
		for _, c := range route.Channels {
			cfg.Channels = append(cfg.Channels, domain.ChannelGatewaySettings{ChannelID: c.ID, Protocol: "chat", Protocols: append([]string{}, listingClients...), Weight: 1})
		}
		require.NoError(tb, store.SetRouteGatewaySettings(ctx, route.ID, cfg))
	}
	// The denials are applied after the routes exist: a brand-new route refuses a
	// channel whose model is already switched off.
	require.NoError(tb, store.SetTokenModelsEnabled(ctx, tokens[1], []string{"actual"}, false))
	_, err = store.DB.ExecContext(ctx, `UPDATE token_models SET available=0 WHERE token_id=? AND name='actual'`, tokens[2])
	require.NoError(tb, err)

	_, key, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "preview", MaxRpm: 1000, MaxInflight: 10})
	require.NoError(tb, err)
	policy, err := store.AuthenticateDownstream(ctx, key)
	require.NoError(tb, err)
	routes, err = store.Routes(ctx)
	require.NoError(tb, err)
	byName := map[string]domain.Route{}
	for _, route := range routes {
		byName[route.Name] = route
	}
	return &visibilityFixture{engine: New(store), store: store, key: key, policy: policy, tokens: tokens, routes: byName, holder: catalog.NewHolder(store)}
}

// useCatalog switches the engine between the store fallback and the in-memory
// snapshot. The holder is created once and only ever bumped, so a version is
// never reused and a memo entry can never be resurrected under a later state.
func (f *visibilityFixture) useCatalog(on bool) {
	if on {
		f.engine.Catalog = f.holder
		return
	}
	f.engine.Catalog = nil
}

// reload is the writer's contract: every mutation must invalidate the snapshot,
// otherwise the next listing legitimately serves the previous generation.
func (f *visibilityFixture) reload() { f.holder.Bump() }

// listing drives the real HTTP entry point instead of the internal helper, so the
// guardrail covers the wire contract as well as the decision.
func (f *visibilityFixture) listing(t *testing.T, path string) []string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+f.key)
	w := httptest.NewRecorder()
	f.engine.ServeHTTP(w, req)
	require.EqualValues(t, http.StatusOK, w.Code, "%s=%d %s", path, w.Code, w.Body.String())
	if path == "/v1beta/models" {
		var body struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
		names := make([]string, 0, len(body.Models))
		for _, m := range body.Models {
			names = append(names, strings.TrimPrefix(m.Name, "models/"))
		}
		return names
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	names := make([]string, 0, len(body.Data))
	for _, m := range body.Data {
		names = append(names, m.ID)
	}
	return names
}

// agree runs one policy through both paths and requires them to agree on the
// model set, on the order and on the per-model detail; it returns the preview.
func (f *visibilityFixture) agree(t *testing.T, p domain.KeyPolicy, clients []string, path string) []VisibleModel {
	t.Helper()
	ctx := context.Background()
	f.useCatalog(false)
	fallbackList := f.listing(t, path)
	fallbackPreview, err := f.engine.VisibleModels(ctx, p, clients)
	require.NoError(t, err)
	f.useCatalog(true)
	snapshotList := f.listing(t, path)
	snapshotPreview, err := f.engine.VisibleModels(ctx, p, clients)
	require.NoError(t, err)
	require.Equal(t, fallbackList, snapshotList, "%s changed after switching to the catalog snapshot", path)
	require.Equal(t, previewNames(fallbackPreview), fallbackList, "VisibleModels disagrees with %s without a catalog", path)
	require.Equal(t, previewNames(snapshotPreview), snapshotList, "VisibleModels disagrees with %s with the catalog", path)
	require.Equal(t, fallbackPreview, snapshotPreview, "the preview differs between the store and the snapshot")
	requireTokensConsistent(t, snapshotPreview)
	return snapshotPreview
}

// previewBoth compares the two paths for a policy that is not stored, which is
// what the admin preview does before the operator saves it.
func (f *visibilityFixture) previewBoth(t *testing.T, p domain.KeyPolicy, clients []string) []VisibleModel {
	t.Helper()
	ctx := context.Background()
	f.useCatalog(false)
	fallback, err := f.engine.VisibleModels(ctx, p, clients)
	require.NoError(t, err)
	f.useCatalog(true)
	snapshot, err := f.engine.VisibleModels(ctx, p, clients)
	require.NoError(t, err)
	require.Equal(t, fallback, snapshot, "the preview differs between the store and the snapshot")
	requireTokensConsistent(t, snapshot)
	return snapshot
}

func previewNames(models []VisibleModel) []string {
	names := make([]string, 0, len(models))
	for _, m := range models {
		names = append(names, m.Name)
	}
	return names
}

// requireTokensConsistent states the contract of VisibleModel.Tokens: a visible
// model always names at least one upstream key, and the list is sorted and free of
// duplicates, so a preview can render it directly.
func requireTokensConsistent(t *testing.T, models []VisibleModel) {
	t.Helper()
	for _, m := range models {
		require.NotEmpty(t, m.Tokens, "model %s is visible through no upstream key", m.Name)
		for i, token := range m.Tokens {
			if i > 0 {
				require.Less(t, m.Tokens[i-1], token, "model %s tokens are not strictly ascending: %v", m.Name, m.Tokens)
			}
		}
	}
}

// TestVisibleModelsMatchesModelListingOnBothPaths is the behaviour guardrail: the
// model set, its order and the streaming verdict must be identical whether the
// answer comes from the store or from the catalog snapshot.
func TestVisibleModelsMatchesModelListingOnBothPaths(t *testing.T) {
	f := newVisibilityFixture(t)
	ctx := context.Background()
	p := f.policy
	good, off, stale := f.tokens[0], f.tokens[1], f.tokens[2]

	// Baseline: alpha is reachable through the good key, beta is hidden because its
	// only key no longer advertises the model (available=0).
	preview := f.agree(t, p, listingClients, "/v1/models")
	require.Equal(t, []string{"alpha"}, previewNames(preview))
	require.Equal(t, f.routes["alpha"].ID, preview[0].RouteID)
	require.True(t, preview[0].Streaming, "streaming evidence passed for the good key")
	require.Equal(t, []int64{good}, preview[0].Tokens, "a switched-off model must not contribute an upstream key")
	require.Equal(t, []string{"alpha"}, f.listing(t, "/v1beta/models"))

	// A model switched off per token (enabled=0) cannot carry the route alone.
	require.NoError(t, f.store.SetTokenModelsEnabled(ctx, good, []string{"actual"}, false))
	f.reload()
	require.Empty(t, f.agree(t, p, listingClients, "/v1/models"), "alpha has no eligible key left")
	require.NoError(t, f.store.SetTokenModelsEnabled(ctx, good, []string{"actual"}, true))
	f.reload()

	// A disabled upstream key removes that channel just as decisively.
	_, err := f.store.DB.ExecContext(ctx, `UPDATE account_tokens SET enabled=0 WHERE id=?`, good)
	require.NoError(t, err)
	f.reload()
	require.Empty(t, f.agree(t, p, listingClients, "/v1/models"))
	_, err = f.store.DB.ExecContext(ctx, `UPDATE account_tokens SET enabled=1 WHERE id=?`, good)
	require.NoError(t, err)
	f.reload()

	// Lifting both resting denials brings every route back, in Store.Routes order,
	// with every eligible upstream key of the model.
	_, err = f.store.DB.ExecContext(ctx, `UPDATE token_models SET enabled=1,manual_disabled=0,available=1 WHERE name='actual'`)
	require.NoError(t, err)
	f.reload()
	preview = f.agree(t, p, listingClients, "/v1/models")
	require.Equal(t, []string{"alpha", "beta"}, previewNames(preview), "the listing must keep the store's route order")
	require.Equal(t, []int64{good, off}, preview[0].Tokens)
	require.Equal(t, []int64{stale}, preview[1].Tokens)
	require.True(t, preview[0].Streaming)
	require.True(t, preview[1].Streaming)

	// A model the Gemini dialect cannot reach stays out of the Gemini catalog while
	// the OpenAI catalog keeps listing it.
	cfg, err := f.store.RouteGatewaySettings(ctx, f.routes["alpha"])
	require.NoError(t, err)
	for i := range cfg.Channels {
		cfg.Channels[i].Protocol = "chat"
		cfg.Channels[i].Protocols = []string{"chat"}
	}
	require.NoError(t, f.store.SetRouteGatewaySettings(ctx, f.routes["alpha"].ID, cfg))
	f.reload()
	geminiAfter := f.agree(t, p, []string{"gemini"}, "/v1beta/models")
	require.Equal(t, []string{"beta"}, previewNames(geminiAfter), "alpha is chat-only after narrowing its dialects")
	require.Equal(t, []string{"alpha", "beta"}, previewNames(f.agree(t, p, listingClients, "/v1/models")))

	// A stored policy that allows one model keeps only that model, and the dialect
	// set of the preview stays part of the memo key.
	_, scopedKey, err := f.store.CreateDownstreamKey(ctx, domain.KeyPolicy{
		Name:  "beta-only",
		Scope: &domain.ModelScope{Mode: domain.ModelScopeAllow, Allow: []string{"beta"}},
	})
	require.NoError(t, err)
	scoped, err := f.store.AuthenticateDownstream(ctx, scopedKey)
	require.NoError(t, err)
	require.Equal(t, []string{"beta"}, previewNames(f.previewBoth(t, scoped, listingClients)))
	require.Equal(t, []string{"beta"}, previewNames(f.previewBoth(t, scoped, []string{"gemini"})), "beta speaks gemini natively")

	// A key that is disabled or revoked sees nothing at all, on either path.
	disabled := p
	disabled.Enabled = false
	require.Empty(t, f.previewBoth(t, disabled, listingClients))
	revoked := p
	revoked.Revoked = true
	require.Empty(t, f.previewBoth(t, revoked, listingClients))

	// The clients argument is optional: an empty list means every dialect.
	require.Equal(t, previewNames(f.previewBoth(t, p, nil)), previewNames(f.previewBoth(t, p, listingClients)))
}

// TestModelsMemoKeysAndInvalidation pins the memo contract the listing relies on:
// the key covers the catalog generation, the dialect set and the policy, a nil
// holder never writes the memo, and a stale entry is never served.
func TestModelsMemoKeysAndInvalidation(t *testing.T) {
	p := domain.KeyPolicy{Name: "preview", Enabled: true}
	key, ok := visibleModelsMemoKey(7, listingClients, p)
	require.True(t, ok)
	require.Equal(t, "7|chat,messages,responses,gemini|"+keyFingerprint(t, p), key)

	other, _ := visibleModelsMemoKey(8, listingClients, p)
	require.NotEqual(t, key, other, "a new catalog generation must not reuse a key")
	other, _ = visibleModelsMemoKey(7, []string{"gemini"}, p)
	require.NotEqual(t, key, other, "the dialect set must be part of the key")
	scoped := p
	scoped.Scope = &domain.ModelScope{Mode: domain.ModelScopeAllow, Allow: []string{"alpha"}}
	other, _ = visibleModelsMemoKey(7, listingClients, scoped)
	require.NotEqual(t, key, other, "the policy must be part of the key")

	// A listing computed without a catalog snapshot is never memoised: the store is
	// the source of truth and the next write must be visible immediately.
	f := newVisibilityFixture(t)
	f.useCatalog(false)
	_, err := f.engine.visibleModels(context.Background(), f.policy, listingClients)
	require.NoError(t, err)
	require.Equal(t, 0, f.engine.modelsMemo.len(), "the store fallback must not populate the memo")

	f.useCatalog(true)
	_, err = f.engine.visibleModels(context.Background(), f.policy, listingClients)
	require.NoError(t, err)
	require.Equal(t, 1, f.engine.modelsMemo.len(), "the snapshot path memoises one listing per policy")
	_, err = f.engine.visibleModels(context.Background(), f.policy, listingClients)
	require.NoError(t, err)
	require.Equal(t, 1, f.engine.modelsMemo.len(), "a repeated listing must reuse its entry")

	// The writer's bump makes the next listing observe the mutation.
	_, err = f.store.DB.ExecContext(context.Background(), `UPDATE token_models SET available=0 WHERE token_id=? AND name='actual'`, f.tokens[0])
	require.NoError(t, err)
	f.reload()
	listed, err := f.engine.visibleModels(context.Background(), f.policy, listingClients)
	require.NoError(t, err)
	require.Empty(t, listed, "a bumped catalog must not serve the previous generation")
}

// keyFingerprint restates the fingerprint definition independently of the
// implementation, so the key format is checked rather than assumed.
func keyFingerprint(t *testing.T, p domain.KeyPolicy) string {
	t.Helper()
	raw, err := json.Marshal(p)
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// TestModelsMemoExpiresAndEvicts exercises the cache itself: the TTL is bounded,
// the capacity is enforced and the least recently used entry is the one evicted.
func TestModelsMemoExpiresAndEvicts(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	memo := modelsMemo{now: func() time.Time { return now }}
	memo.put("alpha", []listedModel{{Name: "alpha"}}, modelsMemoTTL)
	listed, hit := memo.get("alpha")
	require.True(t, hit)
	require.Equal(t, []listedModel{{Name: "alpha"}}, listed)

	now = now.Add(modelsMemoTTL - time.Second)
	_, hit = memo.get("alpha")
	require.True(t, hit, "an entry is served until its TTL runs out")
	now = now.Add(2 * time.Second)
	_, hit = memo.get("alpha")
	require.False(t, hit, "an expired entry must not be served")
	require.Equal(t, 0, memo.len(), "an expired entry is dropped, not merely skipped")

	for i := 0; i < modelsMemoCapacity; i++ {
		memo.put(strconv.Itoa(i), []listedModel{{Name: strconv.Itoa(i)}}, modelsMemoTTL)
	}
	require.Equal(t, modelsMemoCapacity, memo.len())
	_, hit = memo.get("0")
	require.True(t, hit)
	memo.put("overflow", []listedModel{{Name: "overflow"}}, modelsMemoTTL)
	require.Equal(t, modelsMemoCapacity, memo.len(), "the capacity must be enforced")
	_, hit = memo.get("0")
	require.True(t, hit, "a recently used entry survives eviction")
	_, hit = memo.get("1")
	require.False(t, hit, "the least recently used entry is the one evicted")
}

// BenchmarkVisibleModels compares the three shapes of the listing path: the store
// fallback, a warm snapshot served from the memo, and a cold snapshot that rebuilds
// after every bump.
func BenchmarkVisibleModels(b *testing.B) {
	f := newVisibilityFixture(b)
	ctx := context.Background()
	p := f.policy
	b.Run("store", func(b *testing.B) {
		f.useCatalog(false)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := f.engine.visibleModels(ctx, p, listingClients); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("catalog_memo_hit", func(b *testing.B) {
		f.useCatalog(true)
		if _, err := f.engine.visibleModels(ctx, p, listingClients); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := f.engine.visibleModels(ctx, p, listingClients); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("catalog_cold_snapshot", func(b *testing.B) {
		f.useCatalog(true)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			f.reload()
			if _, err := f.engine.visibleModels(ctx, p, listingClients); err != nil {
				b.Fatal(err)
			}
		}
	})
}
