package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/catalog"
	"modelharbor/internal/config"
	"modelharbor/internal/domain"
	"modelharbor/internal/mockupstream"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/routing"
	"modelharbor/internal/secure"
)

const (
	testPublicModel      = "public-model"
	testUpstreamModel    = "upstream-model"
	testGoodUpstreamKey  = "good-upstream-key"
	testBadUpstreamKey   = "bad-upstream-key"
	testDownstreamSecret = "sk-test-downstream-secret-0001"

	testInputPriceMicro  = int64(1_000_000)
	testOutputPriceMicro = int64(2_000_000)
)

type tokenFixture struct {
	ID        int64
	ChannelID int64
}

type testEnv struct {
	t   *testing.T
	ctx context.Context

	store *persistence.Store
	vault *secure.Vault
	clock *bizclock.Clock
	dir   string

	gw  *Gateway
	mux *http.ServeMux

	siteID    int64
	accountID int64
	routeID   int64
	keyID     int64
	tokens    []tokenFixture
}

// newEnv 建一套完整的最小链路：站点 → 账号 → 上游 Key → 探测/证据 → 路由/渠道 → 分发 Key。
// 第一个上游 Key 的凭证由 firstUpstreamKey 指定（故障转移测试用它制造 401）。
func newEnv(t *testing.T, baseURL, firstUpstreamKey string) *testEnv {
	t.Helper()
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	vault, err := secure.Open(dir)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	ctx := context.Background()
	clock := bizclock.New(time.UTC)

	site, err := store.CreateSite(ctx, domain.Site{
		Name: "site-1", Platform: domain.PlatformSub2API, BaseURL: baseURL, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site.ID, Name: "account-1", Enabled: true})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	route, err := store.CreateRoute(ctx, testPublicModel, domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	settings := domain.DefaultRouteSettings()
	settings.MaxAttempts = 3
	settings.TimeoutSeconds = 30
	if _, err := store.UpdateRouteSettings(ctx, route.ID, settings, 0); err != nil {
		t.Fatalf("update route settings: %v", err)
	}

	secretCipher, err := vault.Encrypt(testDownstreamSecret)
	if err != nil {
		t.Fatalf("encrypt downstream secret: %v", err)
	}
	key, err := store.CreateKey(ctx, domain.KeyPolicy{Name: "downstream-key", Enabled: true},
		secure.Hash(testDownstreamSecret), secretCipher)
	if err != nil {
		t.Fatalf("create downstream key: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{BusinessZone: "UTC", Location: time.UTC, SSEMaxLineBytes: 256 << 20}
	gw := New(Deps{
		Store:   store,
		Vault:   vault,
		Clock:   clock,
		Config:  cfg,
		Logger:  logger,
		Adapter: platform.New(),
		Planner: routing.New(store, clock, logger, nil),
		Catalog: catalog.New(store, clock),
	})
	mux := http.NewServeMux()
	gw.Mount(mux)

	env := &testEnv{
		t: t, ctx: ctx, store: store, vault: vault, clock: clock, dir: dir,
		gw: gw, mux: mux, siteID: site.ID, accountID: account.ID, routeID: route.ID, keyID: key.ID,
	}
	env.addToken(t, firstUpstreamKey, 0)
	return env
}

// newMockEnv 用 internal/mockupstream 作为上游。
func newMockEnv(t *testing.T, opts mockupstream.Options) (*testEnv, *mockupstream.Server) {
	t.Helper()
	if opts.RequireKey == "" {
		opts.RequireKey = testGoodUpstreamKey
	}
	upstream := mockupstream.New(opts)
	t.Cleanup(upstream.Close)
	return newEnv(t, upstream.URL(), testGoodUpstreamKey), upstream
}

// addToken 增加一把上游 Key、它的探测/协议证据与一条渠道（含价格）。
func (e *testEnv) addToken(t *testing.T, upstreamKey string, priority int) tokenFixture {
	t.Helper()
	ctx := e.ctx
	credential, err := e.vault.Encrypt(upstreamKey)
	if err != nil {
		t.Fatalf("encrypt upstream credential: %v", err)
	}
	token, err := e.store.CreateToken(ctx, domain.UpstreamToken{
		AccountID:  e.accountID,
		Name:       fmt.Sprintf("token-%d", len(e.tokens)+1),
		Credential: credential,
		Enabled:    true,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if _, err := e.store.ReplaceTokenModels(ctx, token.ID, []string{testUpstreamModel}); err != nil {
		t.Fatalf("replace token models: %v", err)
	}
	now := e.clock.Now()
	validUntil := now.Add(24 * time.Hour)
	if err := e.store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{
		BillingMode:       domain.BillingBalance,
		BillingValidUntil: &validUntil,
	}); err != nil {
		t.Fatalf("put token settings: %v", err)
	}
	// 四种协议的探测与协议证据：M0 只做同协议原生，测试要覆盖四个入口。
	for _, kind := range []string{
		domain.ProtocolChat, domain.ProtocolMessages, domain.ProtocolResponses, domain.ProtocolGemini,
	} {
		if err := e.store.UpsertProbe(ctx, domain.Probe{
			TokenID: token.ID, Model: testUpstreamModel, Protocol: kind,
			Status: domain.ProbePassed, TestedAt: &now, ValidUntil: &validUntil,
		}); err != nil {
			t.Fatalf("upsert probe %s: %v", kind, err)
		}
		if err := e.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: token.ID, Model: testUpstreamModel,
			ClientProtocol: kind, UpstreamProtocol: kind,
			Feature: "basic", Status: domain.SupportSupported,
			TestedAt: now, ValidUntil: validUntil, Source: "probe", SiteID: e.siteID,
		}); err != nil {
			t.Fatalf("upsert protocol evidence %s: %v", kind, err)
		}
	}
	channelID, err := e.store.UpsertChannel(ctx, e.routeID, token.ID, testUpstreamModel, priority)
	if err != nil {
		t.Fatalf("upsert channel: %v", err)
	}
	if err := e.store.UpdateChannelSettings(ctx, channelID, domain.ChannelGatewaySettings{
		ChannelID:        channelID,
		InputPriceMicro:  microPtr(testInputPriceMicro),
		OutputPriceMicro: microPtr(testOutputPriceMicro),
		PriceSource:      "manual",
	}); err != nil {
		t.Fatalf("update channel settings: %v", err)
	}
	fixture := tokenFixture{ID: token.ID, ChannelID: channelID}
	e.tokens = append(e.tokens, fixture)
	return fixture
}

func (e *testEnv) post(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return e.postWithHeaders(t, path, body, nil)
}

func (e *testEnv) postWithHeaders(t *testing.T, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testDownstreamSecret)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+testDownstreamSecret)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) requests(t *testing.T) []domain.RequestRecord {
	t.Helper()
	list, err := e.store.ListRequests(e.ctx, domain.RequestFilter{Page: 1, PageSize: 50})
	if err != nil {
		t.Fatalf("list requests: %v", err)
	}
	return list
}

func (e *testEnv) onlyRequest(t *testing.T) domain.RequestRecord {
	t.Helper()
	list := e.requests(t)
	if len(list) != 1 {
		t.Fatalf("want exactly 1 request record, got %d", len(list))
	}
	return list[0]
}

func (e *testEnv) attempts(t *testing.T, requestID int64) []domain.Attempt {
	t.Helper()
	list, err := e.store.ListAttempts(e.ctx, requestID)
	if err != nil {
		t.Fatalf("list attempts: %v", err)
	}
	return list
}

func (e *testEnv) cooldowns(t *testing.T) map[string]domain.Cooldown {
	t.Helper()
	list, err := e.store.ListActiveCooldowns(e.ctx, e.clock.Now())
	if err != nil {
		t.Fatalf("list cooldowns: %v", err)
	}
	out := make(map[string]domain.Cooldown, len(list))
	for _, item := range list {
		out[item.Scope] = item
	}
	return out
}

type chatErrorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
}

func decodeChatError(t *testing.T, rec *httptest.ResponseRecorder) chatErrorEnvelope {
	t.Helper()
	var envelope chatErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode chat error envelope: %v (body=%s)", err, rec.Body.String())
	}
	return envelope
}

func decodeChatSuccess(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode chat success: %v (body=%s)", err, rec.Body.String())
	}
	return payload
}

const validChatBody = `{"model":"` + testPublicModel + `","messages":[{"role":"user","content":"hi"}]}`
const validChatStreamBody = `{"model":"` + testPublicModel + `","stream":true,"messages":[{"role":"user","content":"hi"}]}`
const validMessagesBody = `{"model":"` + testPublicModel + `","messages":[{"role":"user","content":"hi"}]}`
const validMessagesStreamBody = `{"model":"` + testPublicModel + `","stream":true,"messages":[{"role":"user","content":"hi"}]}`

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
