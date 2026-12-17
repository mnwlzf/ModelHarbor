package routeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/modelpool"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/routing"
	"modelharbor/internal/secure"
)

type noopAdapter struct{}

func (noopAdapter) ListModels(context.Context, domain.Site, string) ([]string, error) {
	return nil, errors.New("not used")
}

func (noopAdapter) Forward(context.Context, domain.Site, string, platform.Request) (*http.Response, error) {
	return nil, errors.New("not used")
}

type apiFixture struct {
	store   *persistence.Store
	clock   *bizclock.Clock
	planner *routing.Planner
	worker  *modelpool.Worker
	mux     *http.ServeMux
	now     time.Time
	model   string
	site    domain.Site
	token   domain.UpstreamToken
	route   domain.Route
	key     domain.KeyPolicy
}

func newAPIFixture(t *testing.T, channels int) *apiFixture {
	t.Helper()
	dir := t.TempDir()
	store, err := persistence.Open(filepath.Join(dir, "harbor.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	vault, err := secure.Open(filepath.Join(dir, "vault"))
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}

	ctx := context.Background()
	clock := bizclock.New(time.UTC)
	now := time.Now().UTC().Truncate(time.Second)
	model := "gpt-test"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	site, err := store.CreateSite(ctx, domain.Site{
		Name: "site", Platform: domain.PlatformSub2API, BaseURL: "http://127.0.0.1:1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{
		SiteID: site.ID, Name: "account", Credential: "cipher", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create account: %v", err)
	}

	f := &apiFixture{store: store, clock: clock, now: now, model: model, site: site}
	f.planner = routing.New(store, clock, logger, routing.NewRoundRobin())
	f.worker = modelpool.New(store, vault, clock, noopAdapter{}, logger, modelpool.Options{})

	route, err := store.CreateRoute(ctx, model, domain.StrategyPriority)
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	validUntil := now.Add(24 * time.Hour)
	dueAt := now.Add(16 * time.Hour)
	for i := 0; i < channels; i++ {
		token, err := store.CreateToken(ctx, domain.UpstreamToken{
			AccountID: account.ID, Name: "key-" + strconvI(i), Credential: "cipher", Enabled: true,
		})
		if err != nil {
			t.Fatalf("create token: %v", err)
		}
		if i == 0 {
			f.token = token
		}
		if err := store.PutTokenSettings(ctx, token.ID, domain.TokenGatewaySettings{BillingMode: domain.BillingBalance}); err != nil {
			t.Fatalf("put token settings: %v", err)
		}
		if _, err := store.ReplaceTokenModels(ctx, token.ID, []string{model}); err != nil {
			t.Fatalf("replace models: %v", err)
		}
		if err := store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
			TokenID: token.ID, Model: model,
			ClientProtocol: domain.ProtocolChat, UpstreamProtocol: domain.ProtocolChat,
			Feature: "basic", Status: domain.SupportSupported, TestedAt: now,
			ValidUntil: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), Source: "probe", SiteID: site.ID,
		}); err != nil {
			t.Fatalf("upsert evidence: %v", err)
		}
		if err := store.UpsertProbe(ctx, domain.Probe{
			TokenID: token.ID, Model: model, Protocol: domain.ProtocolChat,
			Status: domain.ProbePassed, TestedAt: &now, ValidUntil: &validUntil, DueAt: &dueAt, NextAt: &dueAt,
		}); err != nil {
			t.Fatalf("upsert probe: %v", err)
		}
		channelID, err := store.UpsertChannel(ctx, route.ID, token.ID, model, 0)
		if err != nil {
			t.Fatalf("upsert channel: %v", err)
		}
		if err := store.UpdateChannelSettings(ctx, channelID, domain.ChannelGatewaySettings{
			Protocol:         domain.ProtocolChat,
			Protocols:        []string{domain.ProtocolChat},
			InputPriceMicro:  ptrInt64(1_000_000),
			OutputPriceMicro: ptrInt64(2_000_000),
		}); err != nil {
			t.Fatalf("update channel settings: %v", err)
		}
	}

	cfg := domain.DefaultModelPoolConfig()
	cfg.Protocols = []string{domain.ProtocolChat}
	if _, err := store.PutPoolState(ctx, f.token.ID, cfg, nil, 0); err != nil {
		t.Fatalf("put pool state: %v", err)
	}

	key, err := store.CreateKey(ctx, domain.KeyPolicy{Name: "downstream", Enabled: true}, "hash-1", "cipher")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	f.key = key

	route, err = store.GetRoute(ctx, route.ID)
	if err != nil {
		t.Fatalf("reload route: %v", err)
	}
	f.route = route

	mux := http.NewServeMux()
	// 与 app.Build 的装配一致：*persistence.Store 满足 DecisionReader（GAP-26）。
	Mount(mux, Deps{Store: store, Clock: clock, Planner: f.planner, Worker: f.worker, Logger: logger, Decisions: store})
	f.mux = mux
	return f
}

func strconvI(v int) string { return string(rune('0' + v)) }

func ptrInt64(v int64) *int64 { return &v }

func (f *apiFixture) do(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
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

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func expectError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d (body %s)", rec.Code, status, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	errObj, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error envelope: %s", rec.Body.String())
	}
	if got := errObj["code"]; got != code {
		t.Fatalf("error code = %v, want %q", got, code)
	}
}

func TestCreateRouteIsRejected(t *testing.T) {
	f := newAPIFixture(t, 1)
	rec := f.do(t, http.MethodPost, "/api/v1/admin/routes", map[string]any{"name": "manual-model"})
	expectError(t, rec, http.StatusMethodNotAllowed, "automatic_routes_only")
}

func TestPutRouteRequiresVersion(t *testing.T) {
	f := newAPIFixture(t, 1)
	rec := f.do(t, http.MethodPut, "/api/v1/admin/routes/"+strconvI64(f.route.ID), map[string]any{
		"strategy": "priority", "maxAttempts": 3, "timeoutSeconds": 300,
	})
	expectError(t, rec, http.StatusBadRequest, domain.CodeRouteVersionRequired)
}

func TestPutRouteVersionConflict(t *testing.T) {
	f := newAPIFixture(t, 1)
	rec := f.do(t, http.MethodPut, "/api/v1/admin/routes/"+strconvI64(f.route.ID), map[string]any{
		"version": 99, "strategy": "priority", "maxAttempts": 3, "timeoutSeconds": 300,
	})
	expectError(t, rec, http.StatusConflict, domain.CodeRouteVersionConflict)
}

func TestPutRouteRejectsInvalidSettings(t *testing.T) {
	f := newAPIFixture(t, 1)
	rec := f.do(t, http.MethodPut, "/api/v1/admin/routes/"+strconvI64(f.route.ID), map[string]any{
		"version": 1, "strategy": "bogus", "maxAttempts": 3, "timeoutSeconds": 300,
	})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidGatewaySettings)

	rec = f.do(t, http.MethodPut, "/api/v1/admin/routes/"+strconvI64(f.route.ID), map[string]any{
		"version": 1, "strategy": "priority", "maxAttempts": 11, "timeoutSeconds": 300,
	})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidGatewaySettings)

	rec = f.do(t, http.MethodPut, "/api/v1/admin/routes/"+strconvI64(f.route.ID), map[string]any{
		"version": 1, "strategy": "priority", "maxAttempts": 3, "timeoutSeconds": 5,
	})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidGatewaySettings)
}

func TestPutRouteSuccessBumpsVersion(t *testing.T) {
	f := newAPIFixture(t, 1)
	version := f.route.Settings.Version
	rec := f.do(t, http.MethodPut, "/api/v1/admin/routes/"+strconvI64(f.route.ID), map[string]any{
		"version": version, "strategy": "round_robin", "maxAttempts": 5, "timeoutSeconds": 120,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	settings, _ := body["settings"].(map[string]any)
	if got := settings["strategy"]; got != domain.StrategyRoundRobin {
		t.Fatalf("strategy = %v, want round_robin", got)
	}
	if got := settings["maxAttempts"]; got != float64(5) {
		t.Fatalf("maxAttempts = %v, want 5", got)
	}
	if got := settings["version"]; got != float64(version+1) {
		t.Fatalf("version = %v, want %d", got, version+1)
	}

	// GET /routes/{id}/gateway 读回同一份设置。
	rec = f.do(t, http.MethodGet, "/api/v1/admin/routes/"+strconvI64(f.route.ID)+"/gateway", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("gateway status = %d", rec.Code)
	}
	gateway := decodeEnvelope(t, rec)
	if got := gateway["version"]; got != float64(version+1) {
		t.Fatalf("gateway version = %v, want %d", got, version+1)
	}
}

func TestGatewayPreviewMatchesPlanner(t *testing.T) {
	f := newAPIFixture(t, 2)
	req := map[string]any{"keyId": f.key.ID, "protocol": domain.ProtocolChat, "input": 1000, "output": 500}
	rec := f.do(t, http.MethodPost, "/api/v1/admin/routes/"+strconvI64(f.route.ID)+"/gateway-preview", req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	if got := body["noEligibleUpstream"]; got != false {
		t.Fatalf("noEligibleUpstream = %v, want false", got)
	}
	candidates, _ := body["candidates"].([]any)
	if len(candidates) != 2 {
		t.Fatalf("candidates = %d, want 2", len(candidates))
	}

	// 与真实规划器结果逐条一致（FR-RT-020：不允许第二套近似算法）。
	key, err := f.store.GetKey(context.Background(), f.key.ID)
	if err != nil {
		t.Fatalf("get key: %v", err)
	}
	plan, err := f.planner.Plan(context.Background(), routing.Input{
		Key: key, KeyID: key.ID, Model: f.model, ClientProtocol: domain.ProtocolChat,
		InputTokens: 1000, OutputTokens: 500, Now: f.now,
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Candidates) != len(candidates) {
		t.Fatalf("candidate count mismatch: api %d planner %d", len(candidates), len(plan.Candidates))
	}
	for i := range plan.Candidates {
		item, _ := candidates[i].(map[string]any)
		if got := item["reason"]; got != plan.Candidates[i].Reason {
			t.Fatalf("candidate %d reason = %v, want %q", i, got, plan.Candidates[i].Reason)
		}
		if got := item["channelId"]; got != float64(plan.Candidates[i].ChannelID) {
			t.Fatalf("candidate %d channelId = %v, want %d", i, got, plan.Candidates[i].ChannelID)
		}
	}
}

func TestGatewayPreviewRejectsBadInput(t *testing.T) {
	f := newAPIFixture(t, 1)
	path := "/api/v1/admin/routes/" + strconvI64(f.route.ID) + "/gateway-preview"
	rec := f.do(t, http.MethodPost, path, map[string]any{"keyId": f.key.ID, "protocol": "bogus", "input": 1, "output": 1})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidJSON)

	rec = f.do(t, http.MethodPost, path, map[string]any{"keyId": 0, "protocol": domain.ProtocolChat, "input": 1, "output": 1})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidID)

	// 可选 body 必须是 JSON 对象（plan-m3 §4.4）。
	for _, bad := range []any{[]any{1, 2}, "text", 42, true} {
		rec = f.do(t, http.MethodPost, path, map[string]any{
			"keyId": f.key.ID, "protocol": domain.ProtocolChat, "input": 1, "output": 1, "body": bad,
		})
		expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidJSON)
	}
}

// TestGatewayPreviewWithBody 覆盖 plan-m3 §4.4 / FR-RT-020：
// 可选 body 提供时按真实请求同一套算法做转换可行性判定；缺省时只按协议对/证据判定。
func TestGatewayPreviewWithBody(t *testing.T) {
	f := newAPIFixture(t, 1)
	ctx := context.Background()
	// 开启转换并写转换链证据 (messages → chat supported)；渠道仍只声明 chat 原生。
	if _, err := f.store.UpdateRouteSettings(ctx, f.route.ID, domain.RouteGatewaySettings{
		Strategy: domain.StrategyPriority, AllowConversion: true,
	}, 0); err != nil {
		t.Fatalf("update route settings: %v", err)
	}
	if err := f.store.UpsertProtocolEvidence(ctx, domain.ProtocolEvidence{
		TokenID: f.token.ID, Model: f.model,
		ClientProtocol: domain.ProtocolMessages, UpstreamProtocol: domain.ProtocolChat,
		Feature: "basic", Status: domain.SupportSupported, TestedAt: f.now,
		ValidUntil: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), Source: domain.EvidenceSourceConversionProbe,
	}); err != nil {
		t.Fatalf("upsert conversion evidence: %v", err)
	}

	path := "/api/v1/admin/routes/" + strconvI64(f.route.ID) + "/gateway-preview"
	base := func(extra map[string]any) map[string]any {
		req := map[string]any{
			"keyId": f.key.ID, "protocol": domain.ProtocolMessages, "input": 1000, "output": 500,
		}
		for k, v := range extra {
			req[k] = v
		}
		return req
	}

	// 1) 不带 body：只按协议对/证据判定 → 转换候选 eligible。
	rec := f.do(t, http.MethodPost, path, base(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview without body status = %d (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	if got := body["noEligibleUpstream"]; got != false {
		t.Fatalf("noEligibleUpstream = %v, want false", got)
	}
	candidates, _ := body["candidates"].([]any)
	if len(candidates) != 1 {
		t.Fatalf("candidates = %d, want 1", len(candidates))
	}
	candidate, _ := candidates[0].(map[string]any)
	if candidate["reason"] != domain.ReasonEligible {
		t.Fatalf("reason = %v, want eligible", candidate["reason"])
	}
	if candidate["converted"] != true || candidate["upstreamProtocol"] != domain.ProtocolChat {
		t.Fatalf("conversion candidate fields wrong: %v", candidate)
	}

	// 2) 带可转换请求体：仍 eligible。
	rec = f.do(t, http.MethodPost, path, base(map[string]any{
		"body": map[string]any{
			"model": f.model, "max_tokens": 16,
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview with convertible body status = %d (body %s)", rec.Code, rec.Body.String())
	}
	body = decodeEnvelope(t, rec)
	candidates, _ = body["candidates"].([]any)
	candidate, _ = candidates[0].(map[string]any)
	if candidate["reason"] != domain.ReasonEligible {
		t.Fatalf("convertible body reason = %v, want eligible", candidate["reason"])
	}

	// 3) 带外链图片（media_unsupported）：预演按真实算法给出 media_conversion_unsupported。
	rec = f.do(t, http.MethodPost, path, base(map[string]any{
		"body": map[string]any{
			"model": f.model, "max_tokens": 16,
			"messages": []any{map[string]any{
				"role": "user",
				"content": []any{map[string]any{
					"type": "image",
					"source": map[string]any{
						"type": "url", "url": "https://example.com/a.png",
					},
				}},
			}},
		},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview with media body status = %d (body %s)", rec.Code, rec.Body.String())
	}
	body = decodeEnvelope(t, rec)
	if got := body["noEligibleUpstream"]; got != true {
		t.Fatalf("noEligibleUpstream = %v, want true for media body", got)
	}
	candidates, _ = body["candidates"].([]any)
	candidate, _ = candidates[0].(map[string]any)
	if candidate["reason"] != domain.ReasonMediaConversionUnsupported {
		t.Fatalf("media body reason = %v, want %q", candidate["reason"], domain.ReasonMediaConversionUnsupported)
	}
}

// TestGatewayPreviewExposesCandidateStats 覆盖 plan-m3 §4.4：预演候选带出
// successRate / samples / score 等新字段（与规划器同一份 JSON 序列化）。
func TestGatewayPreviewExposesCandidateStats(t *testing.T) {
	f := newAPIFixture(t, 1)
	ctx := context.Background()
	if _, err := f.store.UpdateRouteSettings(ctx, f.route.ID, domain.RouteGatewaySettings{
		Strategy: domain.StrategyBalanced,
	}, 0); err != nil {
		t.Fatalf("update route settings: %v", err)
	}
	rec := f.do(t, http.MethodPost, "/api/v1/admin/routes/"+strconvI64(f.route.ID)+"/gateway-preview",
		map[string]any{"keyId": f.key.ID, "protocol": domain.ProtocolChat, "input": 1000, "output": 500})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	candidates, _ := body["candidates"].([]any)
	if len(candidates) != 1 {
		t.Fatalf("candidates = %d, want 1", len(candidates))
	}
	candidate, _ := candidates[0].(map[string]any)
	// 冷启动先验 19/20 = 0.95；samples=0 因 omitempty 缺省。
	if got := candidate["successRate"]; got != 0.95 {
		t.Fatalf("successRate = %v, want 0.95", got)
	}
	if _, present := candidate["samples"]; present {
		t.Fatalf("samples should be omitted when zero: %v", candidate["samples"])
	}
	if score, ok := candidate["score"].(float64); !ok || score <= 0 {
		t.Fatalf("score = %v, want positive balanced score", candidate["score"])
	}
	// 响应仍保持既有兼容字段。
	if got := body["noEligibleUpstream"]; got != false {
		t.Fatalf("noEligibleUpstream = %v, want false", got)
	}
	if got := body["protocol"]; got != domain.ProtocolChat {
		t.Fatalf("protocol = %v, want chat", got)
	}
}

// TestGatewayPreviewDoesNotAdvanceRotation 覆盖 FR-RT-010：预演不占轮询位置。
// 连续预演返回当前游标下的同一顺序，后续真实请求的轮转结果不受预演影响。
func TestGatewayPreviewDoesNotAdvanceRotation(t *testing.T) {
	f := newAPIFixture(t, 2)
	ctx := context.Background()
	if _, err := f.store.UpdateRouteSettings(ctx, f.route.ID, domain.RouteGatewaySettings{
		Strategy: domain.StrategyRoundRobin,
	}, 0); err != nil {
		t.Fatalf("update route settings: %v", err)
	}
	channels := f.route.Channels
	if len(channels) != 2 {
		t.Fatalf("want 2 channels, got %d", len(channels))
	}

	path := "/api/v1/admin/routes/" + strconvI64(f.route.ID) + "/gateway-preview"
	req := map[string]any{"keyId": f.key.ID, "protocol": domain.ProtocolChat, "input": 1000, "output": 500}
	for i := 0; i < 3; i++ {
		rec := f.do(t, http.MethodPost, path, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("preview %d status = %d (body %s)", i, rec.Code, rec.Body.String())
		}
		body := decodeEnvelope(t, rec)
		candidates, _ := body["candidates"].([]any)
		if len(candidates) == 0 {
			t.Fatalf("preview %d returned no candidates", i)
		}
		first, _ := candidates[0].(map[string]any)
		if got := first["channelId"]; got != float64(channels[0].ID) {
			t.Fatalf("preview %d picked channel %v, want %d (preview must not advance rotation)",
				i, got, channels[0].ID)
		}
	}

	// 后续真实请求从原游标开始：先 channels[0]，再 channels[1]。
	key, err := f.store.GetKey(ctx, f.key.ID)
	if err != nil {
		t.Fatalf("get key: %v", err)
	}
	realInput := routing.Input{
		Key: key, KeyID: key.ID, Model: f.model, ClientProtocol: domain.ProtocolChat,
		InputTokens: 1000, OutputTokens: 500, Now: f.now,
	}
	firstPlan, err := f.planner.Plan(ctx, realInput)
	if err != nil {
		t.Fatalf("plan 1: %v", err)
	}
	first, ok := firstPlan.First()
	if !ok || first.ChannelID != channels[0].ID {
		t.Fatalf("real plan 1 picked %+v, want channel %d", first, channels[0].ID)
	}
	secondPlan, err := f.planner.Plan(ctx, realInput)
	if err != nil {
		t.Fatalf("plan 2: %v", err)
	}
	second, ok := secondPlan.First()
	if !ok || second.ChannelID != channels[1].ID {
		t.Fatalf("real plan 2 picked %+v, want channel %d (previews must not consume rotation)",
			second, channels[1].ID)
	}
}

func TestRoutePreviewAndHealth(t *testing.T) {
	f := newAPIFixture(t, 1)
	ctx := context.Background()
	if err := f.store.SetCooldown(ctx, "token:"+strconvI64(f.token.ID), f.now.Add(10*time.Minute), "upstream_unauthorized"); err != nil {
		t.Fatalf("set cooldown: %v", err)
	}

	rec := f.do(t, http.MethodPost, "/api/v1/admin/routes/"+strconvI64(f.route.ID)+"/preview", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d (body %s)", rec.Code, rec.Body.String())
	}
	preview := decodeEnvelope(t, rec)
	channels, _ := preview["channels"].([]any)
	if len(channels) != 1 {
		t.Fatalf("preview channels = %d, want 1", len(channels))
	}
	channel, _ := channels[0].(map[string]any)
	if got := channel["modelAvailable"]; got != true {
		t.Fatalf("modelAvailable = %v, want true", got)
	}
	if got := channel["cooldown"]; got == nil {
		t.Fatal("preview must surface active cooldown")
	}

	rec = f.do(t, http.MethodGet, "/api/v1/admin/routes/"+strconvI64(f.route.ID)+"/health", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}
	health := decodeEnvelope(t, rec)
	summary, _ := health["health"].(map[string]any)
	if got := summary["coolingChannels"]; got != float64(1) {
		t.Fatalf("coolingChannels = %v, want 1", got)
	}

	// 解除冷却（FR-RT-023）。
	rec = f.do(t, http.MethodPost, "/api/v1/admin/routes/"+strconvI64(f.route.ID)+"/cooldown-reset",
		map[string]any{"scope": "token:" + strconvI64(f.token.ID)})
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status = %d (body %s)", rec.Code, rec.Body.String())
	}
	rec = f.do(t, http.MethodGet, "/api/v1/admin/routes/"+strconvI64(f.route.ID)+"/health", nil)
	health = decodeEnvelope(t, rec)
	summary, _ = health["health"].(map[string]any)
	if got := summary["coolingChannels"]; got != float64(0) {
		t.Fatalf("coolingChannels after reset = %v, want 0", got)
	}
}

func TestCooldownResetValidation(t *testing.T) {
	f := newAPIFixture(t, 1)
	path := "/api/v1/admin/routes/" + strconvI64(f.route.ID) + "/cooldown-reset"
	rec := f.do(t, http.MethodPost, path, map[string]any{})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidCooldownReset)

	rec = f.do(t, http.MethodPost, path, map[string]any{"scope": "vendor:1"})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidCooldownReset)

	rec = f.do(t, http.MethodPost, path, map[string]any{"channelId": 9999})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidCooldownReset)
}

func TestProbeResetRebuildsPendingProbes(t *testing.T) {
	f := newAPIFixture(t, 1)
	ctx := context.Background()
	rec := f.do(t, http.MethodPost, "/api/v1/admin/tokens/"+strconvI64(f.token.ID)+"/probe-reset", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	if got := body["reset"]; got != true {
		t.Fatalf("reset = %v, want true", got)
	}
	// 1 个模型 × 1 个配置协议 → 1 条 pending。
	if got := body["targets"]; got != float64(1) {
		t.Fatalf("targets = %v, want 1", got)
	}
	probe, err := f.store.GetProbe(ctx, f.token.ID, f.model, domain.ProtocolChat)
	if err != nil {
		t.Fatalf("probe missing: %v", err)
	}
	if probe.Status != domain.ProbePending {
		t.Fatalf("probe status = %q, want pending", probe.Status)
	}
	// FR-POOL-038：重建的 pending 归首探队列（owner=first）并已入队。
	if probe.Owner != domain.ProbeOwnerFirst {
		t.Fatalf("probe owner = %q, want %q", probe.Owner, domain.ProbeOwnerFirst)
	}
	items, err := f.store.ListFirstQueueByToken(ctx, f.token.ID)
	if err != nil {
		t.Fatalf("list first queue: %v", err)
	}
	if len(items) != 1 || items[0].Model != f.model || items[0].Protocol != domain.ProtocolChat ||
		items[0].Status != domain.FirstQueuePending || items[0].Attempts != 0 {
		t.Fatalf("first queue = %+v, want one pending row for %s/%s", items, f.model, domain.ProtocolChat)
	}
	// 协议证据同时清空（FR-POOL-033），不保留旧的"支持"结论。
	evidence, err := f.store.ListProtocolEvidence(ctx, f.token.ID)
	if err != nil {
		t.Fatalf("list evidence: %v", err)
	}
	if len(evidence) != 0 {
		t.Fatalf("evidence should be cleared, got %d rows", len(evidence))
	}
}

func TestTokenModelPoolGetPut(t *testing.T) {
	f := newAPIFixture(t, 1)
	path := "/api/v1/admin/tokens/" + strconvI64(f.token.ID) + "/model-pool"

	rec := f.do(t, http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status = %d (body %s)", rec.Code, rec.Body.String())
	}
	state := decodeEnvelope(t, rec)
	version, ok := state["version"].(float64)
	if !ok {
		t.Fatalf("missing version: %s", rec.Body.String())
	}

	// 非法区间 → invalid_pool_config。
	rec = f.do(t, http.MethodPut, path, map[string]any{"version": int(version), "refreshMinutes": 1})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidPoolConfig)

	rec = f.do(t, http.MethodPut, path, map[string]any{"version": int(version), "refreshMinutes": 60, "probeRatePerMinute": 5})
	if rec.Code != http.StatusOK {
		t.Fatalf("put status = %d (body %s)", rec.Code, rec.Body.String())
	}
	updated := decodeEnvelope(t, rec)
	if got := updated["version"]; got != version+1 {
		t.Fatalf("version = %v, want %v", got, version+1)
	}

	// 旧版本 → pool_version_conflict。
	rec = f.do(t, http.MethodPut, path, map[string]any{"version": int(version), "refreshMinutes": 60})
	expectError(t, rec, http.StatusConflict, domain.CodePoolVersionConflict)
}

func TestModelPoolsAggregation(t *testing.T) {
	f := newAPIFixture(t, 1)
	rec := f.do(t, http.MethodGet, "/api/v1/admin/model-pools", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %s)", rec.Code, rec.Body.String())
	}
	body := decodeEnvelope(t, rec)
	if got := body["total"]; got != float64(1) {
		t.Fatalf("total = %v, want 1", got)
	}
	if got := body["reachable"]; got != float64(1) {
		t.Fatalf("reachable = %v, want 1", got)
	}
	models, _ := body["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models = %d, want 1", len(models))
	}
	model, _ := models[0].(map[string]any)
	if got := model["model"]; got != f.model {
		t.Fatalf("model = %v", got)
	}
	if got := model["state"]; got != "available" {
		t.Fatalf("state = %v, want available", got)
	}
	if got := model["reachable"]; got != true {
		t.Fatalf("reachable = %v, want true", got)
	}

	rec = f.do(t, http.MethodGet, "/api/v1/admin/model-pools?pageSize=51", nil)
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidPagination)
}

func TestProbeFlowEndpoints(t *testing.T) {
	f := newAPIFixture(t, 1)
	ctx := context.Background()
	now := f.now
	if _, err := f.store.AddProbeEvent(ctx, f.token.ID, f.model, domain.ProtocolChat, "discovery",
		domain.ProbePassed, 200, "", "none", 12, now); err != nil {
		t.Fatalf("add event: %v", err)
	}

	rec := f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/overview", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("overview status = %d", rec.Code)
	}
	overview := decodeEnvelope(t, rec)
	probes, _ := overview["probes"].(map[string]any)
	if got := probes["passed"]; got != float64(1) {
		t.Fatalf("overview passed = %v, want 1", got)
	}

	rec = f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/matrix", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("matrix status = %d", rec.Code)
	}
	if rows, _ := decodeEnvelope(t, rec)["rows"].([]any); len(rows) != 1 {
		t.Fatalf("matrix rows = %d, want 1", len(rows))
	}

	rec = f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=10", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("timeline status = %d", rec.Code)
	}
	items, _ := decodeEnvelope(t, rec)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("timeline items = %d, want 1", len(items))
	}

	rec = f.do(t, http.MethodGet, "/api/v1/admin/probe-flow/timeline?limit=0", nil)
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidPagination)
}

func TestPatchAndDeleteRoute(t *testing.T) {
	f := newAPIFixture(t, 1)
	path := "/api/v1/admin/routes/" + strconvI64(f.route.ID)
	rec := f.do(t, http.MethodPatch, path, map[string]any{"enabled": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch status = %d (body %s)", rec.Code, rec.Body.String())
	}
	route, err := f.store.GetRoute(context.Background(), f.route.ID)
	if err != nil {
		t.Fatalf("get route: %v", err)
	}
	if route.Enabled {
		t.Fatal("route should be disabled after PATCH")
	}
	rec = f.do(t, http.MethodPatch, path, map[string]any{})
	expectError(t, rec, http.StatusBadRequest, domain.CodeInvalidState)

	rec = f.do(t, http.MethodDelete, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d (body %s)", rec.Code, rec.Body.String())
	}
	if _, err := f.store.GetRoute(context.Background(), f.route.ID); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("route should be deleted, err=%v", err)
	}
	tombstoned, err := f.store.IsRouteTombstoned(context.Background(), f.model)
	if err != nil || !tombstoned {
		t.Fatalf("tombstone missing: %v", err)
	}
}

func strconvI64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
