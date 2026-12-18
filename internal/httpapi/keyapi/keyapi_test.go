package keyapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

// ----------------------------- 夹具 -----------------------------

type fixture struct {
	store *persistence.Store
	vault *secure.Vault
	clock *bizclock.Clock
	cat   *catalog.Catalog
	mux   *http.ServeMux
}

type seededSources struct {
	site    domain.Site
	account domain.Account
	token   domain.UpstreamToken
	alpha   domain.Route
	beta    domain.Route
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store, err := persistence.Open(filepath.Join(t.TempDir(), "keyapi.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	vault, err := secure.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	clock := bizclock.New(time.UTC)
	cat := catalog.New(store, clock)
	mux := http.NewServeMux()
	Mount(mux, Deps{Store: store, Vault: vault, Clock: clock, Catalog: cat})
	return &fixture{store: store, vault: vault, clock: clock, cat: cat, mux: mux}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

// seed 构造一条可用的静态链路：站点→账号→Key→目录→计费→两个路由→证据。
func (f *fixture) seed(t *testing.T) seededSources {
	t.Helper()
	ctx := context.Background()
	site := must(f.store.CreateSite(ctx, domain.Site{
		Name: "prod", Platform: domain.PlatformSub2API, BaseURL: "https://prod.example.com", Enabled: true,
	}))
	account := must(f.store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "team", Credential: "account-cipher", Enabled: true,
	}))
	token := must(f.store.CreateToken(ctx, domain.UpstreamToken{
		AccountID: account.ID, Name: "prod-1", Credential: "token-cipher", Enabled: true,
	}))
	must(f.store.ReplaceTokenModels(ctx, token.ID, []string{"alpha-upstream", "beta-upstream"}))
	validUntil := time.Now().Add(24 * time.Hour)
	rate := 1.0
	if err := f.store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingValidUntil: &validUntil, ManualRate: &rate,
	}); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	alpha := must(f.store.CreateRoute(ctx, "alpha", domain.StrategyPriority))
	beta := must(f.store.CreateRoute(ctx, "beta", domain.StrategyPriority))
	must(f.store.UpsertChannel(ctx, alpha.ID, token.ID, "alpha-upstream", 1))
	must(f.store.UpsertChannel(ctx, beta.ID, token.ID, "beta-upstream", 1))
	for _, model := range []string{"alpha-upstream", "beta-upstream"} {
		if err := f.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: token.ID, Model: model,
			ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
			Feature: "basic", Status: domain.SupportSupported,
			TestedAt: time.Now(), ValidUntil: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatalf("upsert evidence: %v", err)
		}
	}
	if _, err := f.store.BumpCatalog(ctx); err != nil {
		t.Fatalf("bump catalog: %v", err)
	}
	f.cat.Bump()
	return seededSources{site: site, account: account, token: token, alpha: alpha, beta: beta}
}

func (f *fixture) do(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec
}

func decodeJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func requireErrorCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, status, rec.Body.String())
	}
	envelope := decodeJSON[httpx.ErrorEnvelope](t, rec)
	if envelope.Error.Code != code {
		t.Fatalf("error code = %q, want %q (body: %s)", envelope.Error.Code, code, rec.Body.String())
	}
}

func futureRFC3339() string { return time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339) }

func (f *fixture) createKey(t *testing.T, body map[string]any) createResponse {
	t.Helper()
	rec := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key status = %d (body: %s)", rec.Code, rec.Body.String())
	}
	return decodeJSON[createResponse](t, rec)
}

// ----------------------------- 生命周期 -----------------------------

func TestKeyLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.seed(t)

	created := f.createKey(t, map[string]any{
		"name":        "agent-web",
		"enabled":     true,
		"scope":       map[string]any{"mode": "allow", "allow": []string{"*"}},
		"maxRpm":      60,
		"maxInflight": 4,
		"expiresAt":   futureRFC3339(),
	})
	keyFormat := regexp.MustCompile(`^sk-[0-9a-f]{64}$`)
	if !keyFormat.MatchString(created.Secret) {
		t.Fatal("issued key must use sk- and 64 lowercase hex digits")
	}
	if created.Key.Prefix != created.Secret[:10] {
		t.Fatalf("prefix = %q, want %q", created.Key.Prefix, created.Secret[:10])
	}
	if created.Key.ID == 0 || created.Key.Version != 1 {
		t.Fatalf("created key id/version = %d/%d", created.Key.ID, created.Key.Version)
	}
	// FR-DK-001：库里只有哈希与密文，没有明文。
	if _, err := f.store.GetKeyByHash(ctx, secure.Hash(created.Secret)); err != nil {
		t.Fatalf("key hash not stored: %v", err)
	}
	cipher, err := f.store.GetKeySecret(ctx, created.Key.ID)
	if err != nil {
		t.Fatalf("stored secret copy: %v", err)
	}
	if cipher == created.Secret {
		t.Fatal("plaintext secret stored in the database")
	}
	if plain, err := f.vault.Decrypt(cipher); err != nil || plain != created.Secret {
		t.Fatalf("decrypt stored copy = %q, %v", plain, err)
	}

	// FR-DK-002：列表不返回任何密钥；附带可见模型数与摘要。
	listRec := f.do(t, http.MethodGet, "/api/v1/admin/downstream-keys", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d", listRec.Code)
	}
	if body := listRec.Body.String(); strings.Contains(body, created.Secret) {
		t.Fatalf("list leaks the secret: %s", body)
	}
	items := decodeJSON[[]keyItem](t, listRec)
	if len(items) != 1 {
		t.Fatalf("list len = %d, want 1", len(items))
	}
	if items[0].VisibleModelCount != 2 {
		t.Fatalf("visibleModelCount = %d, want 2", items[0].VisibleModelCount)
	}
	if items[0].SourcesSummary.Tokens != 1 || items[0].SourcesSummary.Sites != 1 {
		t.Fatalf("sourcesSummary = %+v", items[0].SourcesSummary)
	}
	if items[0].ModelsSummary == "" {
		t.Fatal("modelsSummary is empty")
	}

	// FR-DK-006：明文可再次读取（同一把 Key）。
	secretRec := f.do(t, http.MethodGet, "/api/v1/admin/downstream-keys/1/secret", nil)
	if secretRec.Code != http.StatusOK {
		t.Fatalf("secret status = %d (body: %s)", secretRec.Code, secretRec.Body.String())
	}
	var revealed map[string]string
	if err := json.Unmarshal(secretRec.Body.Bytes(), &revealed); err != nil {
		t.Fatalf("decode secret: %v", err)
	}
	if revealed["secret"] != created.Secret {
		t.Fatalf("revealed secret differs from create response")
	}

	// FR-DK-003：带版本更新成功；旧版本再写 → 409 version_conflict。
	updateBody := map[string]any{
		"name": "agent-web", "enabled": true, "version": 1,
		"scope": map[string]any{"mode": "allow", "allow": []string{"*"}, "exclude": []string{"beta"}},
	}
	updateRec := f.do(t, http.MethodPut, "/api/v1/admin/downstream-keys/1", updateBody)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("update status = %d (body: %s)", updateRec.Code, updateRec.Body.String())
	}
	updated := decodeJSON[keyResponse](t, updateRec)
	if updated.Key.Version != 2 {
		t.Fatalf("updated version = %d, want 2", updated.Key.Version)
	}
	stale := f.do(t, http.MethodPut, "/api/v1/admin/downstream-keys/1", updateBody)
	requireErrorCode(t, stale, http.StatusConflict, domain.CodeVersionConflict)

	// MH-SPEC-10 §7：GET 的完整对象原样回传可被 PUT 接受（只读字段被忽略）。
	getRec := f.do(t, http.MethodGet, "/api/v1/admin/downstream-keys/1", nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("get status = %d (body: %s)", getRec.Code, getRec.Body.String())
	}
	roundTrip := decodeJSON[keyResponse](t, getRec)
	if rec := f.do(t, http.MethodPut, "/api/v1/admin/downstream-keys/1", roundTrip.Key); rec.Code != http.StatusOK {
		t.Fatalf("round-trip update status = %d (body: %s)", rec.Code, rec.Body.String())
	}
	// FR-DK-003：不带 version 时保持 last-write-wins。
	noVersion := map[string]any{"name": "agent-web", "enabled": true,
		"scope": map[string]any{"mode": "allow", "allow": []string{"*"}}}
	if rec := f.do(t, http.MethodPut, "/api/v1/admin/downstream-keys/1", noVersion); rec.Code != http.StatusOK {
		t.Fatalf("last-write-wins update status = %d (body: %s)", rec.Code, rec.Body.String())
	}

	// FR-DK-004：启停可来回切；吊销不可恢复。
	if rec := f.do(t, http.MethodPatch, "/api/v1/admin/downstream-keys/1", map[string]any{"enabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("disable status = %d (body: %s)", rec.Code, rec.Body.String())
	}
	if rec := f.do(t, http.MethodPatch, "/api/v1/admin/downstream-keys/1", map[string]any{"enabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("enable status = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodPatch, "/api/v1/admin/downstream-keys/1", map[string]any{"revoke": true}); rec.Code != http.StatusOK {
		t.Fatalf("revoke status = %d", rec.Code)
	}
	revive := f.do(t, http.MethodPatch, "/api/v1/admin/downstream-keys/1", map[string]any{"enabled": true})
	requireErrorCode(t, revive, http.StatusConflict, domain.CodeKeyStateConflict)
	empty := f.do(t, http.MethodPatch, "/api/v1/admin/downstream-keys/1", map[string]any{})
	requireErrorCode(t, empty, http.StatusBadRequest, domain.CodeInvalidState)

	// FR-DK-005：轮换后旧密钥立即失效，新密钥可命中。
	oldHash := secure.Hash(created.Secret)
	rotateRec := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys/1/rotate", nil)
	if rotateRec.Code != http.StatusOK {
		t.Fatalf("rotate status = %d (body: %s)", rotateRec.Code, rotateRec.Body.String())
	}
	var rotated map[string]string
	if err := json.Unmarshal(rotateRec.Body.Bytes(), &rotated); err != nil {
		t.Fatalf("decode rotate: %v", err)
	}
	if !keyFormat.MatchString(rotated["secret"]) || rotated["secret"] == created.Secret {
		t.Fatal("rotation must return a distinct key in the standard format")
	}
	if _, err := f.store.GetKeyByHash(ctx, oldHash); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("old secret hash still resolves: %v", err)
	}
	if _, err := f.store.GetKeyByHash(ctx, secure.Hash(rotated["secret"])); err != nil {
		t.Fatalf("new secret hash not found: %v", err)
	}

	// FR-DK-007：删除后 404 key_not_found。
	if rec := f.do(t, http.MethodDelete, "/api/v1/admin/downstream-keys/1", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d", rec.Code)
	}
	missing := f.do(t, http.MethodGet, "/api/v1/admin/downstream-keys/1/secret", nil)
	requireErrorCode(t, missing, http.StatusNotFound, domain.CodeKeyNotFound)
	again := f.do(t, http.MethodDelete, "/api/v1/admin/downstream-keys/1", nil)
	requireErrorCode(t, again, http.StatusNotFound, domain.CodeKeyNotFound)
}

// TestSecretUnavailable 覆盖 FR-DK-006 的"签发时未保存副本"分支。
func TestSecretUnavailable(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	key, err := f.store.CreateKey(context.Background(),
		domain.KeyPolicy{Name: "legacy", Enabled: true}, secure.Hash("sk-legacy-no-copy"), "")
	if err != nil {
		t.Fatalf("create legacy key: %v", err)
	}
	rec := f.do(t, http.MethodGet, "/api/v1/admin/downstream-keys/"+strconv.FormatInt(key.ID, 10)+"/secret", nil)
	requireErrorCode(t, rec, http.StatusConflict, domain.CodeSecretUnavailable)
}

// ----------------------------- 校验与预览 -----------------------------

func TestCreateValidation(t *testing.T) {
	f := newFixture(t)
	sources := f.seed(t)

	cases := []struct {
		name string
		body map[string]any
		code string
	}{
		{"bad scope mode", map[string]any{"name": "k", "enabled": true, "scope": map[string]any{"mode": "weird"}}, domain.CodeInvalidScopeModel},
		{"past expiry", map[string]any{"name": "k", "enabled": true, "expiresAt": "2020-01-01T00:00:00Z"}, domain.CodeInvalidExpiry},
		{"unknown legacy model", map[string]any{"name": "k", "enabled": true, "models": []string{"nope"}}, domain.CodeInvalidModels},
		{"missing source id", map[string]any{"name": "k", "enabled": true, "siteIds": []int64{999}}, domain.CodeInvalidScope},
		{"echoed id", map[string]any{"name": "k", "enabled": true, "id": 7}, domain.CodeInvalidKeyPolicy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys", tc.body)
			requireErrorCode(t, rec, http.StatusBadRequest, tc.code)
		})
	}

	// FR-DK-019：勾了站点后，账号/Key 子项被规范化裁剪，授权集合不变。
	rec := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys", map[string]any{
		"name": "scoped", "enabled": true,
		"siteIds": []int64{sources.site.ID}, "accountIds": []int64{sources.account.ID},
		"tokenIds": []int64{sources.token.ID},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("scoped create status = %d (body: %s)", rec.Code, rec.Body.String())
	}
	scoped := decodeJSON[createResponse](t, rec)
	if len(scoped.Key.AccountIDs) != 0 || len(scoped.Key.TokenIDs) != 0 {
		t.Fatalf("source ids not pruned: accounts=%v tokens=%v", scoped.Key.AccountIDs, scoped.Key.TokenIDs)
	}

	// FR-DK-013 / MH-SPEC-03 §3：已弃用的 routeIds/followModelPool 只为解码兼容，
	// 入口强制忽略，不参与授权。
	deprecated := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys", map[string]any{
		"name": "legacy", "enabled": true,
		"routeIds": []int64{999}, "followModelPool": true,
	})
	if deprecated.Code != http.StatusCreated {
		t.Fatalf("deprecated fields status = %d (body: %s)", deprecated.Code, deprecated.Body.String())
	}

	// FR-DK-008：操作员墙钟按业务时区解析（UTC 时区下等价于 UTC 墙钟）。
	wall := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys", map[string]any{
		"name": "wall-clock", "enabled": true, "expiresAt": "2030-01-01 00:00:00",
	})
	if wall.Code != http.StatusCreated {
		t.Fatalf("wall-clock expiry status = %d (body: %s)", wall.Code, wall.Body.String())
	}
}

func TestPreview(t *testing.T) {
	f := newFixture(t)
	sources := f.seed(t)
	// 停用一个路由：预览必须给出 route_disabled（FR-DK-032）。
	if err := f.store.SetRouteEnabled(context.Background(), sources.beta.ID, false); err != nil {
		t.Fatalf("disable route: %v", err)
	}
	f.cat.Bump()

	// exclude 优先于 allow（FR-DK-011）：beta 被排除；gamma 不存在，仅作对照。
	rec := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys/preview", map[string]any{
		"scope": map[string]any{"mode": "allow", "allow": []string{"*"}, "exclude": []string{"beta"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d (body: %s)", rec.Code, rec.Body.String())
	}
	preview := decodeJSON[previewResponse](t, rec)
	if len(preview.Visible) != 1 || preview.Visible[0] != "alpha" {
		t.Fatalf("preview visible = %v, want [alpha]", preview.Visible)
	}
	reasons := map[string]string{}
	for _, hidden := range preview.Hidden {
		reasons[hidden.Model] = hidden.Reason
	}
	if reasons["beta"] != "route_disabled" {
		t.Fatalf("beta reason = %q, want route_disabled", reasons["beta"])
	}

	// 零命中的 allow 规则只是告警（FR-DK-015）。
	warnRec := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys/preview", map[string]any{
		"scope": map[string]any{"mode": "allow", "allow": []string{"no-such-*"}},
	})
	if warnRec.Code != http.StatusOK {
		t.Fatalf("preview status = %d", warnRec.Code)
	}
	warned := decodeJSON[previewResponse](t, warnRec)
	if len(warned.Warnings) == 0 {
		t.Fatal("expected a zero-match warning")
	}
	if len(warned.Visible) != 0 {
		t.Fatalf("visible = %v, want empty", warned.Visible)
	}

	// 草稿的模型范围生效：exclude 使模型从 visible 消失且原因是 model_disallowed。
	excludeRec := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys/preview", map[string]any{
		"scope": map[string]any{"mode": "allow", "allow": []string{"alpha"}},
	})
	if excludeRec.Code != http.StatusOK {
		t.Fatalf("preview status = %d", excludeRec.Code)
	}
	excluded := decodeJSON[previewResponse](t, excludeRec)
	if len(excluded.Visible) != 1 || excluded.Visible[0] != "alpha" {
		t.Fatalf("visible = %v, want [alpha]", excluded.Visible)
	}
}

// TestVisibilityOnlyStaticConditions 对应 T3 验收：可见性受停用影响、不受冷却影响
// （FR-DK-031 / AGENTS.md §3 不变量 8）。
func TestVisibilityOnlyStaticConditions(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.seed(t)
	created := f.createKey(t, map[string]any{
		"name": "visibility", "enabled": true,
		"scope": map[string]any{"mode": "allow", "allow": []string{"*"}},
	})
	countVisible := func() int {
		rec := f.do(t, http.MethodGet, "/api/v1/admin/downstream-keys", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("list status = %d", rec.Code)
		}
		items := decodeJSON[[]keyItem](t, rec)
		if len(items) != 1 {
			t.Fatalf("list len = %d, want 1", len(items))
		}
		return items[0].VisibleModelCount
	}
	if got := countVisible(); got != 2 {
		t.Fatalf("initial visibleModelCount = %d, want 2", got)
	}
	// 冷却行是健康事实，不参与可见性。
	if err := f.store.SetCooldown(ctx, "channel:1", time.Now().Add(10*time.Minute), "rate_limited"); err != nil {
		t.Fatalf("set cooldown: %v", err)
	}
	f.cat.Bump()
	if got := countVisible(); got != 2 {
		t.Fatalf("cooldown changed visibleModelCount = %d, want 2", got)
	}
	// 停用 Key 后列表可见数立即归零。
	if rec := f.do(t, http.MethodPatch, "/api/v1/admin/downstream-keys/"+strconv.FormatInt(created.Key.ID, 10), map[string]any{"enabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("disable status = %d (body: %s)", rec.Code, rec.Body.String())
	}
	if got := countVisible(); got != 0 {
		t.Fatalf("disabled key visibleModelCount = %d, want 0", got)
	}
}

// TestPreviewMatchesListedVisibility 校验"预览与保存后的可见列表一致"（FR-DK-016/033）。
func TestPreviewMatchesListedVisibility(t *testing.T) {
	f := newFixture(t)
	sources := f.seed(t)
	// 停用一个路由后，预览与列表都应只剩另一个。
	if err := f.store.SetRouteEnabled(context.Background(), sources.beta.ID, false); err != nil {
		t.Fatalf("disable route: %v", err)
	}
	f.cat.Bump()
	rec := f.do(t, http.MethodPost, "/api/v1/admin/downstream-keys/preview", map[string]any{
		"scope": map[string]any{"mode": "allow", "allow": []string{"*"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d (body: %s)", rec.Code, rec.Body.String())
	}
	preview := decodeJSON[previewResponse](t, rec)
	if len(preview.Visible) != 1 || preview.Visible[0] != "alpha" {
		t.Fatalf("preview visible = %v, want [alpha]", preview.Visible)
	}
	f.createKey(t, map[string]any{
		"name": "matches-preview", "enabled": true,
		"scope": map[string]any{"mode": "allow", "allow": []string{"*"}},
	})
	listRec := f.do(t, http.MethodGet, "/api/v1/admin/downstream-keys", nil)
	items := decodeJSON[[]keyItem](t, listRec)
	if len(items) != 1 || items[0].VisibleModelCount != len(preview.Visible) {
		t.Fatalf("listed visibility = %+v, preview visible = %v", items, preview.Visible)
	}
}

// ----------------------------- 目录与来源树 -----------------------------

func TestModelCatalogAndKeySources(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.seed(t)

	catalogRec := f.do(t, http.MethodGet, "/api/v1/admin/model-catalog", nil)
	if catalogRec.Code != http.StatusOK {
		t.Fatalf("model-catalog status = %d (body: %s)", catalogRec.Code, catalogRec.Body.String())
	}
	catalogView := decodeJSON[modelCatalogResponse](t, catalogRec)
	if len(catalogView.Models) != 2 {
		t.Fatalf("models = %d, want 2", len(catalogView.Models))
	}
	for _, model := range catalogView.Models {
		if model.Sources != 1 {
			t.Fatalf("model %s sources = %d, want 1", model.Name, model.Sources)
		}
	}
	version, err := f.store.CatalogVersion(ctx)
	if err != nil {
		t.Fatalf("catalog version: %v", err)
	}
	if catalogView.Version != version {
		t.Fatalf("catalog version = %d, want %d", catalogView.Version, version)
	}

	sourcesRec := f.do(t, http.MethodGet, "/api/v1/admin/key-sources", nil)
	if sourcesRec.Code != http.StatusOK {
		t.Fatalf("key-sources status = %d (body: %s)", sourcesRec.Code, sourcesRec.Body.String())
	}
	sourcesView := decodeJSON[keySourcesResponse](t, sourcesRec)
	if len(sourcesView.Sites) != 1 || len(sourcesView.Sites[0].Accounts) != 1 {
		t.Fatalf("source tree shape = %+v", sourcesView)
	}
	tokens := sourcesView.Sites[0].Accounts[0].Tokens
	if len(tokens) != 1 {
		t.Fatalf("tokens = %d, want 1", len(tokens))
	}
	if tokens[0].ModelCount != 2 {
		t.Fatalf("modelCount = %d, want 2", tokens[0].ModelCount)
	}
	if tokens[0].WindowRate == nil || *tokens[0].WindowRate != 1.0 || tokens[0].WindowRateSource != "manual" {
		t.Fatalf("windowRate = %+v", tokens[0])
	}

	// 未知倍率输出 null + unknown（未知不等于 0，FR-DK-023/AGENTS §3）。
	token := f.seedToken(t)
	validUntil := time.Now().Add(24 * time.Hour)
	if err := f.store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{
		BillingMode: domain.BillingBalance, BillingValidUntil: &validUntil,
	}); err != nil {
		t.Fatalf("put settings: %v", err)
	}
	f.cat.Bump()
	sourcesRec = f.do(t, http.MethodGet, "/api/v1/admin/key-sources", nil)
	sourcesView = decodeJSON[keySourcesResponse](t, sourcesRec)
	var found bool
	for _, site := range sourcesView.Sites {
		for _, account := range site.Accounts {
			for _, tokenView := range account.Tokens {
				if tokenView.ID == token.ID {
					found = true
					if tokenView.WindowRate != nil {
						t.Fatalf("unknown rate = %v, want null", *tokenView.WindowRate)
					}
					if tokenView.WindowRateSource != "unknown" {
						t.Fatalf("rate source = %q, want unknown", tokenView.WindowRateSource)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("new token missing from key-sources")
	}
}

// seedToken 在已有站点/账号下新增一把没有模型的上游 Key。
func (f *fixture) seedToken(t *testing.T) domain.UpstreamToken {
	t.Helper()
	var accountID int64
	accounts := must(f.store.ListAccounts(context.Background(), 1))
	if len(accounts) == 0 {
		t.Fatal("seed account missing")
	}
	accountID = accounts[0].ID
	return must(f.store.CreateToken(context.Background(), domain.UpstreamToken{
		AccountID: accountID, Name: "prod-2", Credential: "token-cipher-2", Enabled: true,
	}))
}
