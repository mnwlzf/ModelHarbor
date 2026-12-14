package requestauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// ----------------------------- 夹具 -----------------------------

func newStore(t *testing.T) *persistence.Store {
	t.Helper()
	store, err := persistence.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

// seedSources 构造站点/账号/Key 三层，供来源与目录判定使用。
func seedSources(t *testing.T, store *persistence.Store) (domain.Site, domain.UpstreamToken) {
	t.Helper()
	ctx := context.Background()
	site := must(store.CreateSite(ctx, domain.Site{
		Name: "prod", Platform: domain.PlatformSub2API, BaseURL: "https://prod.example.com", Enabled: true,
	}))
	account := must(store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "team", Credential: "account-cipher", Enabled: true,
	}))
	token := must(store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "prod-1", Credential: "token-cipher", Enabled: true,
	}))
	return site, token
}

func createKey(t *testing.T, store *persistence.Store, policy domain.KeyPolicy, secret string) domain.KeyPolicy {
	t.Helper()
	created, err := store.CreateKey(context.Background(), policy, secure.Hash(secret), "")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	return created
}

func request(t *testing.T, headers map[string]string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	return r
}

// ----------------------------- 鉴权 -----------------------------

func TestAuthenticateCredentialSources(t *testing.T) {
	store := newStore(t)
	const secret = "sk-credential-source-test"
	created := createKey(t, store, domain.KeyPolicy{Name: "agent", Enabled: true}, secret)

	ok := []map[string]string{
		{"Authorization": "Bearer " + secret},
		{"Authorization": "bearer " + secret}, // 大小写不敏感
		{"x-api-key": secret},
		{"X-Api-Key": secret},
		{"x-goog-api-key": secret},
		{"Authorization": "Bearer " + secret, "x-api-key": secret}, // 多处一致允许
	}
	for _, headers := range ok {
		policy, err := Authenticate(store, request(t, headers))
		if err != nil {
			t.Fatalf("headers %v: unexpected error: %v", headers, err)
		}
		if policy.ID != created.ID {
			t.Fatalf("headers %v: key id = %d, want %d", headers, policy.ID, created.ID)
		}
	}

	bad := []map[string]string{
		{}, // 无凭证
		{"Authorization": "Basic " + secret},
		{"Authorization": "Bearer "},
		{"Authorization": "Bearer sk-unknown"},
		{"x-api-key": "sk-unknown"},
		{"Authorization": "Bearer " + secret, "x-api-key": "sk-other"}, // 冲突
	}
	for _, headers := range bad {
		_, err := Authenticate(store, request(t, headers))
		assertValidationCode(t, err, domain.CodeUnauthorized)
	}
}

func TestAuthenticateKeyState(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	secret := "sk-state-test-secret"
	created := createKey(t, store, domain.KeyPolicy{Name: "agent", Enabled: true}, secret)

	// 停用 → key_disabled（FR-DK-004）。
	disabled := false
	if _, err := store.SetKeyState(ctx, created.ID, &disabled, nil); err != nil {
		t.Fatalf("disable key: %v", err)
	}
	_, err := Authenticate(store, request(t, map[string]string{"Authorization": "Bearer " + secret}))
	assertValidationCode(t, err, CodeKeyDisabled)

	// 重新启用 → 恢复。
	enabled := true
	if _, err := store.SetKeyState(ctx, created.ID, &enabled, nil); err != nil {
		t.Fatalf("enable key: %v", err)
	}
	if _, err := Authenticate(store, request(t, map[string]string{"Authorization": "Bearer " + secret})); err != nil {
		t.Fatalf("re-enabled key rejected: %v", err)
	}

	// 吊销 → key_disabled 且不可恢复（FR-DK-004）。
	revoke := true
	if _, err := store.SetKeyState(ctx, created.ID, nil, &revoke); err != nil {
		t.Fatalf("revoke key: %v", err)
	}
	_, err = Authenticate(store, request(t, map[string]string{"Authorization": "Bearer " + secret}))
	assertValidationCode(t, err, CodeKeyDisabled)

	// 到期 → key_expired（FR-DK-008）。
	expiredAt := time.Now().Add(-time.Hour)
	expiredSecret := "sk-expired-secret"
	createKey(t, store, domain.KeyPolicy{Name: "expired", Enabled: true, ExpiresAt: &expiredAt}, expiredSecret)
	_, err = Authenticate(store, request(t, map[string]string{"Authorization": "Bearer " + expiredSecret}))
	assertValidationCode(t, err, CodeKeyExpired)
}

func TestVisibleModelsStableOrder(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	_, token := seedSources(t, store)
	must(store.ReplaceTokenModels(ctx, token.ID, []string{"alpha-upstream", "zeta-upstream"}))
	validUntil := time.Now().Add(24 * time.Hour)
	rate := 1.0
	if err := store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingValidUntil: &validUntil, ManualRate: &rate,
	}); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	// 故意先建 zeta 再建 alpha，验证输出按字典序而不是插入顺序。
	for _, model := range []string{"zeta", "alpha"} {
		route := must(store.CreateRoute(ctx, model, domain.StrategyPriority))
		must(store.UpsertChannel(ctx, route.ID, token.ID, model+"-upstream", 1))
		if err := store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: token.ID, Model: model + "-upstream",
			ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
			Feature: "basic", Status: domain.SupportSupported,
			TestedAt: time.Now(), ValidUntil: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatalf("upsert evidence: %v", err)
		}
	}
	must(store.BumpCatalog(ctx))
	cat := catalog.New(store, nil)
	key := createKey(t, store, domain.KeyPolicy{Name: "agent", Enabled: true}, "sk-visible-secret")
	names, err := VisibleModels(cat, key, time.Now())
	if err != nil {
		t.Fatalf("visible models: %v", err)
	}
	if len(names) != 2 || names[0] != "alpha" || names[1] != "zeta" {
		t.Fatalf("visible models = %v, want [alpha zeta]", names)
	}

	// Key 停用后列表为空（可见性含 Key 状态，FR-DK-031）。
	disabled := false
	if _, err := store.SetKeyState(ctx, key.ID, &disabled, nil); err != nil {
		t.Fatalf("disable key: %v", err)
	}
	names, err = VisibleModels(cat, must(store.GetKey(ctx, key.ID)), time.Now())
	if err != nil {
		t.Fatalf("visible disabled: %v", err)
	}
	if len(names) != 0 {
		t.Fatalf("disabled key sees %v", names)
	}
}

func assertValidationCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %q, got nil", code)
	}
	var invalid *domain.ValidationError
	if !errors.As(err, &invalid) {
		t.Fatalf("expected *domain.ValidationError, got %T: %v", err, err)
	}
	if invalid.Code != code {
		t.Fatalf("code = %q, want %q (message: %s)", invalid.Code, code, invalid.Message)
	}
}
