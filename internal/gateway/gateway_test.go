package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func ptr(n int64) *int64 { return &n }
func setup(t *testing.T, upstream http.HandlerFunc, count int) (*Engine, string, domain.Route, []int64) {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	v, _ := secure.New(bytes.Repeat([]byte{7}, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "test.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "站点", Platform: "sub2api", BaseURL: server.URL, Enabled: true})
	require.NoError(t, err)
	channels := []domain.Channel{}
	tokens := []int64{}
	for i := 0; i < count; i++ {
		account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: fmt.Sprintf("账号%d", i+1), Enabled: true}, "")
		require.NoError(t, err)
		token, err := store.CreateAccountToken(ctx, account, fmt.Sprintf("Key%d", i+1), fmt.Sprintf("upstream-secret-%d", i+1), true)
		require.NoError(t, err)
		_, err = store.RefreshTokenModels(ctx, token, []string{"actual"}, true)
		require.NoError(t, err)
		// Routing fixtures represent keys whose basic protocol paths were probed.
		snapshot, err := store.ProtocolSnapshot(ctx, token)
		require.NoError(t, err)
		for _, client := range []string{"chat", "messages", "responses", "gemini"} {
			for _, upstream := range []string{"chat", "messages", "responses", "gemini"} {
				// Routing fixtures represent keys whose capabilities were probed:
				// advanced features are gated on evidence for every channel now.
				for _, feature := range []string{"basic", "streaming", "tools", "tool_roundtrip", "streaming_tools", "reasoning", "streaming_reasoning", "reasoning_tools", "continuation"} {
					err = store.SaveProtocolEvidence(ctx, token, "actual", client, upstream, feature, "passed", "", "test", snapshot, time.Now(), time.Hour)
					require.NoError(t, err)
				}
			}
		}
		rate := float64(i + 1)
		err = store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "manual", GroupRate: &rate, EffectiveRate: &rate, ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), MaxAccountInflight: 4, MaxKeyInflight: 4})
		require.NoError(t, err)
		tokens = append(tokens, token)
		channels = append(channels, domain.Channel{TokenID: token, UpstreamModel: "actual", Priority: i})
	}
	id, err := store.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: channels})
	require.NoError(t, err)
	routes, err := store.Routes(ctx)
	require.NoError(t, err)
	route := routes[0]
	require.EqualValues(t, id, route.ID, route)
	cfg := domain.RouteGatewaySettings{Version: route.Version, Strategy: "priority", MaxAttempts: 3, TimeoutSeconds: 10, Channels: []domain.ChannelGatewaySettings{}}
	for _, c := range route.Channels {
		cfg.Channels = append(cfg.Channels, domain.ChannelGatewaySettings{ChannelID: c.ID, Protocol: "chat", Protocols: []string{"chat", "messages", "responses"}, Weight: 1, InputPriceMicro: ptr(1000000), OutputPriceMicro: ptr(2000000), CacheReadPriceMicro: ptr(100000), CacheWritePriceMicro: ptr(1250000), PriceValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), PriceSource: "test"})
	}
	err = store.SetRouteGatewaySettings(ctx, id, cfg)
	require.NoError(t, err)
	_, key, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "测试项目", RouteIDs: []int64{id}, MaxRpm: 1000, MaxInflight: 10})
	require.NoError(t, err)
	return New(store), key, route, tokens
}
func invoke(e *Engine, key, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}
func success(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"ok","model":"actual","choices":[{"message":{"role":"assistant","content":"hello"}}],"usage":{"prompt_tokens":20,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":10}}}`)
}
func lastDetail(t *testing.T, e *Engine) *domain.RequestDetail {
	t.Helper()
	page, err := e.Store.ProxyRequestPage(context.Background(), 1, 20, 0, "")
	require.NoError(t, err, "page %v %v", page, err)
	require.NotEqualValues(t, 0, len(page.Items), "page %v %v", page, err)
	v, err := e.Store.ProxyRequestDetail(context.Background(), page.Items[0].ID)
	require.NoError(t, err)
	return &v
}

func TestFailoverPersistsBothAccountsAndSanitizes(t *testing.T) {
	var called atomic.Int32
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"error":"upstream-secret-1 private error"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer upstream-secret-2" {
			t.Error("wrong upstream key")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "actual" {
			t.Error("model mapping")
		}
		w.Header().Set("x-request-id", "upstream-request-2")
		success(w)
	}, 2)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}],"max_tokens":20}`)
	require.EqualValues(t, 200, w.Code, "%d %d %s", w.Code, called.Load(), w.Body.String())
	require.EqualValues(t, 2, called.Load(), "%d %d %s", w.Code, called.Load(), w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "actual"), "%d %d %s", w.Code, called.Load(), w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, "succeeded", d.Request.Status, "%+v", d)
	require.EqualValues(t, 2, len(d.Attempts), "%+v", d)
	require.NotEqualValues(t, d.Attempts[1].AccountID, d.Attempts[0].AccountID, "%+v", d)
	require.EqualValues(t, "upstream_auth_rejected", d.Attempts[0].Reason, "%+v", d)
	require.EqualValues(t, "upstream-request-2", d.Attempts[1].UpstreamRequestID, "%+v", d)
	require.NotNil(t, d.Request.CostMicro, "%+v", d)
	require.EqualValues(t, 21, *d.Request.CostMicro, "%+v", d)
	raw, _ := json.Marshal(d)
	require.False(t, strings.Contains(string(raw), "upstream-secret"), "secret persisted")
	require.False(t, strings.Contains(string(raw), key), "secret persisted")
	require.False(t, strings.Contains(string(raw), "private error"), "secret persisted")
	require.EqualValues(t, 2, len(d.Attempts[1].Decision.Candidates), "no historical exclusions")
	require.False(t, d.Attempts[1].Decision.Candidates[0].Eligible, "no historical exclusions")
}
func TestRateLimitDoesNotRotateSiblingKeysOfSameAccount(t *testing.T) {
	var calls atomic.Int32
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(429)
			return
		}
		success(w)
	}, 2)
	_, a, _, _, _ := e.Store.TokenCredential(context.Background(), tokens[0])
	sibling, err := e.Store.CreateAccountToken(context.Background(), a.ID, "同账号兄弟", "sibling", false)
	require.NoError(t, err)
	_, _ = e.Store.RefreshTokenModels(context.Background(), sibling, []string{"actual"}, true)
	settings, _ := e.Store.TokenGatewaySettings(context.Background(), tokens[0])
	_ = e.Store.SetTokenGatewaySettings(context.Background(), sibling, settings)
	// A new route includes both sibling Keys before the independent backup account.
	id, err := e.Store.CreateRoute(context.Background(), domain.Route{Name: "siblings", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: tokens[0], UpstreamModel: "actual", Priority: 0}, {TokenID: sibling, UpstreamModel: "actual", Priority: 1}, {TokenID: tokens[1], UpstreamModel: "actual", Priority: 2}}})
	require.NoError(t, err)
	routes, _ := e.Store.Routes(context.Background())
	var target domain.Route
	for _, r := range routes {
		if r.ID == id {
			target = r
		}
	}
	cfg, _ := e.Store.RouteGatewaySettings(context.Background(), route)
	cfg.Channels = nil
	cfg.Version = target.Version
	for _, c := range target.Channels {
		cfg.Channels = append(cfg.Channels, domain.ChannelGatewaySettings{ChannelID: c.ID, Protocol: "chat", Weight: 1})
	}
	_ = e.Store.SetRouteGatewaySettings(context.Background(), id, cfg)
	_, key, err = e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "兄弟测试", RouteIDs: []int64{id}, MaxRpm: 100, MaxInflight: 2})
	require.NoError(t, err)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"siblings","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, 200, w.Code, "%d %d %s", w.Code, calls.Load(), w.Body.String())
	require.EqualValues(t, 2, calls.Load(), "%d %d %s", w.Code, calls.Load(), w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, 2, len(d.Attempts), "%+v", d)
	require.EqualValues(t, tokens[1], d.Attempts[1].TokenID, "%+v", d)
}
func TestAuthorizationSubscriptionAndRateIntersect(t *testing.T) {
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected upstream") }, 2)
	p, _ := e.Store.AuthenticateDownstream(context.Background(), key)
	cfg, _ := e.Store.RouteGatewaySettings(context.Background(), route)
	ts, _ := e.Store.TokenGatewaySettings(context.Background(), tokens[0])
	ts.BillingMode = "subscription"
	_ = e.Store.SetTokenGatewaySettings(context.Background(), tokens[0], ts)
	p.TokenIDs = []int64{tokens[0]}
	d, err := e.Plan(context.Background(), p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	require.EqualValues(t, "subscription_not_supported", d.Candidates[0].Reason, "%+v", d)
	require.EqualValues(t, "source_not_allowed", d.Candidates[1].Reason, "%+v", d)
	require.Nil(t, e.Select(d, false), "%+v", d)
	p.TokenIDs = nil
	max := 1.5
	p.MaxRate = &max
	d, err = e.Plan(context.Background(), p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	require.EqualValues(t, "effective_rate_above_maximum", d.Candidates[1].Reason, d)
	ts.BillingMode = "balance"
	ts.EffectiveRate = nil
	_ = e.Store.SetTokenGatewaySettings(context.Background(), tokens[0], ts)
	d, _ = e.Plan(context.Background(), p, route, cfg, "chat", 10, 10, nil)
	require.EqualValues(t, "effective_rate_unknown", d.Candidates[0].Reason, "group rate incorrectly substitutes effective rate")
}
// 日志按"当时"展示上下限：决策快照必须带上这把 Key 当时的上下限，之后改策略不能改写历史。
func TestPlanSnapshotsKeyRateBounds(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected upstream") }, 2)
	p, _ := e.Store.AuthenticateDownstream(context.Background(), key)
	cfg, _ := e.Store.RouteGatewaySettings(context.Background(), route)
	d, err := e.Plan(context.Background(), p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	require.NotNil(t, d.RateBounds, "the snapshot is always written, even without bounds")
	require.Nil(t, d.RateBounds.Min)
	require.Nil(t, d.RateBounds.Max)
	min, max := 0.5, 1.5
	p.MinRate, p.MaxRate = &min, &max
	d, err = e.Plan(context.Background(), p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	require.Equal(t, &min, d.RateBounds.Min)
	require.Equal(t, &max, d.RateBounds.Max)
	raw, err := json.Marshal(d)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"rateBounds":{"min":0.5,"max":1.5}`)
	// 不设上下限时也要写出来（字段为 null），读取方才能区分"当时没设"和"旧记录没记"。
	p.MinRate, p.MaxRate = nil, nil
	d, err = e.Plan(context.Background(), p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	raw, err = json.Marshal(d)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"rateBounds":{"min":null,"max":null}`)
	// 早于该快照的记录反序列化后没有这个字段，序列化回去也必须仍然没有：列表接口是
	// 解码再编码的，字段一旦被补成 null，前端就再也分不出"当时没设"和"旧记录"。
	var legacy domain.GatewayDecision
	require.NoError(t, json.Unmarshal([]byte(`{"routeId":1,"candidates":[]}`), &legacy))
	raw, err = json.Marshal(legacy)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "rateBounds")
}

func TestNoRetryAfterStreamOutputOrAmbiguousFailure(t *testing.T) {
	for _, mode := range []string{"stream", "server_error", "invalid_json"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch mode {
				case "stream":
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
				case "server_error":
					w.WriteHeader(503)
					_, _ = io.WriteString(w, "private upstream failure")
				default:
					_, _ = io.WriteString(w, "not json")
				}
			}, 2)
			body := `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
			if mode == "stream" {
				body = `{"model":"public","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
			}
			w := invoke(e, key, "/v1/chat/completions", body)
			require.EqualValues(t, 1, calls.Load(), "retried ambiguous request %d", calls.Load())
			d := lastDetail(t, e)
			require.NotEqualValues(t, "succeeded", d.Request.Status, "%+v", d.Request)
			require.Nil(t, d.Request.CostMicro, "%+v", d.Request)
			require.Positive(t, d.Request.ReservedMicro, "%+v", d.Request)
			require.False(t, mode == "stream" && (w.Code != 200 || !strings.Contains(w.Body.String(), "upstream_stream_incomplete")), w.Body.String())
		})
	}
}
func TestProtocolsStreamingUsageAndPublicModel(t *testing.T) {
	cases := []struct {
		protocol, path, wire       string
		input, output, read, write int64
	}{
		{"chat", "/v1/chat/completions", "data: {\"model\":\"actual\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":30,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":10}}}\n\ndata: [DONE]\n\n", 20, 5, 10, 0},
		{"messages", "/v1/messages", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"actual\",\"usage\":{\"input_tokens\":20,\"output_tokens\":0,\"cache_read_input_tokens\":10,\"cache_creation_input_tokens\":4}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":5}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", 20, 5, 10, 4},
		{"responses", "/v1/responses", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"actual\",\"usage\":{\"input_tokens\":30,\"output_tokens\":5,\"input_tokens_details\":{\"cached_tokens\":10}}}}\n\n", 20, 5, 10, 0},
	}
	for _, c := range cases {
		t.Run(c.protocol, func(t *testing.T) {
			e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != c.path {
					t.Error(r.URL.Path)
				}
				if c.protocol == "messages" && r.Header.Get("x-api-key") != "upstream-secret-1" {
					t.Error("missing anthropic authentication")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, c.wire)
			}, 1)
			body := `{"model":"public","max_tokens":30,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
			if c.protocol == "responses" {
				body = `{"model":"public","max_output_tokens":30,"stream":true,"input":"hello"}`
			}
			w := invoke(e, key, c.path, body)
			d := lastDetail(t, e)
			require.EqualValues(t, 200, w.Code, "%d %s %+v", w.Code, w.Body.String(), d.Request)
			require.EqualValues(t, "succeeded", d.Request.Status, "%d %s %+v", w.Code, w.Body.String(), d.Request)
			require.False(t, strings.Contains(w.Body.String(), `"model":"actual"`), "%d %s %+v", w.Code, w.Body.String(), d.Request)
			u := d.Attempts[0].Usage
			require.NotNil(t, u.Input, "%+v", u)
			require.EqualValues(t, c.input, *u.Input, "%+v", u)
			require.NotNil(t, u.Output, "%+v", u)
			require.EqualValues(t, c.output, *u.Output, "%+v", u)
			require.NotNil(t, u.CacheRead, "%+v", u)
			require.EqualValues(t, c.read, *u.CacheRead, "%+v", u)
			require.False(t, c.write > 0 && (u.CacheWrite == nil || *u.CacheWrite != c.write), u)
		})
	}
}
func TestBudgetAtomicReservationAndRestartRecovery(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	var once sync.Once
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		once.Do(func() { close(entered) })
		<-release
		_, _ = io.WriteString(w, `{"model":"actual","choices":[]}`)
	}, 1)
	p, key, err := e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "受限", RouteIDs: []int64{route.ID}, MaxRpm: 100, MaxInflight: 10, BudgetMicro: ptr(7000)})
	require.NoError(t, err)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "did not start")
	}
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.NotEqualValues(t, 200, w.Code, "budget overspent %v %v", w.Code, calls.Load())
	require.EqualValues(t, 1, calls.Load(), "budget overspent %v %v", w.Code, calls.Load())
	close(release)
	<-done
	page, err := e.Store.ProxyRequestPage(context.Background(), 1, 10, p.ID, "")
	require.NoError(t, err)
	var unknown domain.ProxyRequest
	for _, v := range page.Items {
		if v.AttemptCount == 1 {
			unknown = v
		}
	}
	require.Nil(t, unknown.CostMicro, "%+v", unknown)
	require.Positive(t, unknown.ReservedMicro, "%+v", unknown)
	req := domain.ProxyRequest{ID: "restart", KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	err = e.Store.BeginProxyRequest(context.Background(), req)
	require.NoError(t, err)
	err = e.Store.ReserveAttempt(context.Background(), "restart", 10)
	require.NoError(t, err)
	_ = e.Store.SaveAttempt(context.Background(), domain.ProxyAttempt{RequestID: "restart", Sequence: 1, Status: "running"})
	err = e.Store.RecoverProxyRequests(context.Background())
	require.NoError(t, err)
	detail, err := e.Store.ProxyRequestDetail(context.Background(), "restart")
	require.NoError(t, err, "%+v %v", detail, err)
	require.EqualValues(t, 10, detail.Request.ReservedMicro, "%+v %v", detail, err)
	require.EqualValues(t, "interrupted", detail.Request.Status, "%+v %v", detail, err)
	require.EqualValues(t, "interrupted", detail.Attempts[0].Status, "%+v %v", detail, err)
	err = e.Store.FinishProxyRequest(context.Background(), detail.Request, 0, 0)
	require.Error(t, err, "released recovered reservation")
}
func TestKeyConcurrencyRPMRevokeAndStatefulRejection(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		success(w)
	}, 1)
	p, key, err := e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "单并发", RouteIDs: []int64{route.ID}, MaxRpm: 1, MaxInflight: 1})
	require.NoError(t, err)
	if w := invoke(e, key, "/v1/responses", `{"model":"public","previous_response_id":"resp_other_account","max_output_tokens":10,"input":"hello"}`); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, w.Code)
	}
	done := make(chan bool)
	go func() {
		invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
		close(done)
	}()
	<-entered
	if w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`); w.Code != 429 {
		require.EqualValues(t, 429, w.Code, w.Code)
	}
	close(release)
	<-done
	if w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`); w.Code != 429 {
		require.EqualValues(t, 429, w.Code, "rpm %v", w.Code)
	}
	err = e.Store.SetDownstreamState(context.Background(), p.ID, nil, true)
	require.NoError(t, err)
	if w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, "revoke %v", w.Code)
	}
}
func TestFairShareSiteTicketsAreNotMultipliedByKeys(t *testing.T) {
	e := New(nil)
	d := domain.GatewayDecision{RouteID: 1, Strategy: "fair_share"}
	for i := int64(1); i <= 6; i++ {
		site, account := int64(1), int64(1)
		if i == 6 {
			site, account = 2, 2
		}
		d.Candidates = append(d.Candidates, domain.GatewayCandidate{Eligible: true, Channel: domain.Channel{ID: i, SiteID: site, AccountID: account}, Settings: domain.ChannelGatewaySettings{Weight: 1}})
	}
	count := map[int64]int{}
	for i := 0; i < 100; i++ {
		v := e.Select(d, true)
		count[v.Channel.SiteID]++
	}
	require.EqualValues(t, 50, count[1], count)
	require.EqualValues(t, 50, count[2], count)
}
func TestCostRoundingOverflowAndUnknown(t *testing.T) {
	s := domain.ChannelGatewaySettings{InputPriceMicro: ptr(1), OutputPriceMicro: ptr(2), PriceValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	v, err := EstimateCost(s, 1, 1)
	require.NoError(t, err, "%v %v", v, err)
	require.NotNil(t, v, "%v %v", v, err)
	require.EqualValues(t, 1, *v, "%v %v", v, err)
	s.PriceValidUntil = "expired"
	if v, _ := EstimateCost(s, 1, 1); v != nil {
		require.Nil(t, v, "stale price")
	}
	s.PriceValidUntil = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	s.InputPriceMicro = ptr(9223372036854775807)
	_, err = EstimateCost(s, 9223372036854775807, 1)
	require.Error(t, err, "overflow accepted")
}

func TestNonStreamingMessagesResponsesAndCancellation(t *testing.T) {
	for _, c := range []struct{ path, body string }{{"/v1/messages", `{"type":"message","model":"actual","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":2,"output_tokens":3}}`}, {"/v1/responses", `{"object":"response","status":"completed","model":"actual","output":[],"usage":{"input_tokens":2,"output_tokens":3}}`}} {
		t.Run(c.path, func(t *testing.T) {
			e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, c.body) }, 1)
			body := `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`
			if c.path == "/v1/responses" {
				body = `{"model":"public","max_output_tokens":20,"input":"hello"}`
			}
			w := invoke(e, key, c.path, body)
			require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
			require.False(t, strings.Contains(w.Body.String(), `"actual"`), "%v %v", w.Code, w.Body.String())
			d := lastDetail(t, e)
			require.EqualValues(t, "succeeded", d.Request.Status, d)
			require.NotNil(t, d.Request.Usage.Output, d)
			require.EqualValues(t, 3, *d.Request.Usage.Output, d)
		})
	}
	t.Run("cancel stream", func(t *testing.T) {
		entered := make(chan struct{})
		stopped := make(chan struct{})
		e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"started\"}}]}\n\n")
			w.(http.Flusher).Flush()
			close(entered)
			<-r.Context().Done()
			close(stopped)
		}, 1)
		ctx, cancel := context.WithCancel(context.Background())
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+key)
		done := make(chan bool)
		go func() { e.ServeHTTP(httptest.NewRecorder(), req); close(done) }()
		<-entered
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			require.FailNow(t, "downstream did not cancel")
		}
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			require.FailNow(t, "upstream not cancelled")
		}
		d := lastDetail(t, e)
		require.EqualValues(t, "cancelled", d.Request.Status, d)
		require.EqualValues(t, 1, d.Request.AttemptCount, d)
		require.EqualValues(t, 0, e.keyInflight[d.Request.KeyID], d)
	})
}

func TestModelsExposeUnboundModelPoolsAndEnforceExpiry(t *testing.T) {
	e, _, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("models accessed generation") }, 1)
	_, key, err := e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "no routes", RouteIDs: []int64{}, MaxRpm: 100, MaxInflight: 1})
	require.NoError(t, err)
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "public"), "%v %v", w.Code, w.Body.String())
	_, expired, err := e.Store.CreateDownstreamKey(context.Background(), domain.KeyPolicy{Name: "expired", RouteIDs: []int64{route.ID}, ExpiresAt: time.Now().Add(-time.Second).UTC().Format(time.RFC3339), MaxRpm: 100, MaxInflight: 1})
	require.NoError(t, err)
	if w := invoke(e, expired, "/v1/chat/completions", `{"model":"public"}`); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, w.Code)
	}
}

func TestAmbiguousFailureCoolsChannelForNextRequestWithoutReplaying(t *testing.T) {
	var first, backup atomic.Int32
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			first.Add(1)
			w.WriteHeader(503)
			return
		}
		backup.Add(1)
		success(w)
	}, 2)
	body := `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != 502 || first.Load() != 1 || backup.Load() != 0 {
		require.EqualValues(t, 502, w.Code, "ambiguous request replayed %v %v %v", w.Code, first.Load(), backup.Load())
		require.EqualValues(t, 1, first.Load(), "ambiguous request replayed %v %v %v", w.Code, first.Load(), backup.Load())
		require.EqualValues(t, 0, backup.Load(), "ambiguous request replayed %v %v %v", w.Code, first.Load(), backup.Load())
	}
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != 200 || first.Load() != 1 || backup.Load() != 1 {
		require.EqualValues(t, 200, w.Code, "next request did not avoid cooled channel %v %v %v", w.Code, first.Load(), backup.Load())
		require.EqualValues(t, 1, first.Load(), "next request did not avoid cooled channel %v %v %v", w.Code, first.Load(), backup.Load())
		require.EqualValues(t, 1, backup.Load(), "next request did not avoid cooled channel %v %v %v", w.Code, first.Load(), backup.Load())
	}
}
