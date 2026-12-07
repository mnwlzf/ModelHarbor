package modelpool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func TestAutomaticModelPoolDiscoveryProbeAuthorizationAndForward(t *testing.T) {
	var catalogFail atomic.Bool
	var requests atomic.Int64
	var models atomic.Value
	models.Store([]string{"model-a"})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer fake-upstream" && r.Header.Get("x-api-key") != "fake-upstream" && r.Header.Get("x-goog-api-key") != "fake-upstream" {
			t.Error("wrong per-key auth")
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("x-request-id", "probe-link")
		if r.URL.Path == "/v1/models" {
			if catalogFail.Load() {
				w.WriteHeader(503)
				return
			}
			data := []map[string]string{}
			for _, n := range models.Load().([]string) {
				data = append(data, map[string]string{"id": n})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": data})
			return
		}
		var body map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("bad JSON")
		}
		if _, ok := body["tools"]; ok {
			t.Error("unexpected tools")
		}
		raw := requestBytes(body)
		answer, challenge := challengeExpectedAnswer(raw)
		switch r.URL.Path {
		case "/v1/chat/completions":
			if challenge {
				writeChallengeStream(w, "chat", answer)
				return
			}
			io.WriteString(w, `{"id":"c","choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":4,"completion_tokens":1}}`)
		case "/v1/messages":
			if challenge {
				writeChallengeStream(w, "messages", answer)
				return
			}
			io.WriteString(w, `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"OK"}],"usage":{"input_tokens":4,"output_tokens":1}}`)
		case "/v1/responses":
			if challenge {
				writeChallengeStream(w, "responses", answer)
				return
			}
			io.WriteString(w, `{"id":"r","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":4,"output_tokens":1}}`)
		case "/v1beta/models/model-a:generateContent", "/v1beta/models/model-a:streamGenerateContent":
			if challenge {
				writeChallengeStream(w, "gemini", answer)
				return
			}
			io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":1}}`)
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	vault, _ := secure.New(make([]byte, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "pool.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()
	ctx := context.Background()
	now := time.Now()
	must := func(err error) {
		t.Helper()
		require.NoError(t, err)
	}
	site, err := s.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: upstream.URL, Enabled: true})
	must(err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	must(err)
	token, err := s.CreateAccountToken(ctx, account, "fake", "fake-upstream", true)
	must(err)
	rate := 1.0
	must(s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(7 * 24 * time.Hour).Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2}))
	// Issue clients before the models exist. An empty route allowlist follows
	// all available routes, regardless of the legacy followModelPool flag.
	_, dynamic, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "dynamic", FollowModelPool: true, MaxRpm: 100, MaxInflight: 2})
	must(err)
	_, fixed, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "fixed", MaxRpm: 100, MaxInflight: 2})
	must(err)
	worker := New(s)
	must(worker.Tick(ctx, now))
	require.EqualValues(t, 0, requests.Load(), "default worker generated network requests")
	cfg, err := s.PoolConfig(ctx, token)
	must(err)
	cfg.Enabled = true
	cfg.Protocols = []string{"chat", "messages", "responses", "gemini"}
	must(s.SetPoolConfig(ctx, token, cfg))
	must(worker.Tick(ctx, now))
	require.EqualValues(t, 1, requests.Load(), "catalog refresh failed")
	must(worker.Tick(ctx, now.Add(2*time.Minute)))
	require.EqualValues(t, 1, requests.Load(), "probe ran without opt-in")
	cfg, err = s.PoolConfig(ctx, token)
	must(err)
	cfg.AutoProbe = true
	must(s.SetPoolConfig(ctx, token, cfg))
	must(worker.Tick(ctx, now.Add(3*time.Minute))) // configuration change schedules catalog first
	for i := 0; i < 4; i++ {
		must(worker.Tick(ctx, now.Add(time.Duration(5+i*2)*time.Minute)))
	}
	status, err := s.PoolStatus(ctx, token)
	must(err)
	require.EqualValues(t, 4, len(status.Probes), status)
	for _, p := range status.Probes {
		require.EqualValues(t, "passed", p.Status, "probe missing evidence %v", p)
		require.EqualValues(t, 200, p.HTTPStatus, "probe missing evidence %v", p)
		require.EqualValues(t, "probe-link", p.UpstreamRequestID, "probe missing evidence %v", p)
		require.NotNil(t, p.Input, "probe missing evidence %v", p)
	}
	routes, err := s.Routes(ctx)
	must(err)
	require.EqualValues(t, 1, len(routes), routes)
	require.EqualValues(t, 1, len(routes[0].Channels), routes)
	require.EqualValues(t, 4, len(routes[0].Gateway.Channels[0].Protocols), routes)
	engine := gateway.New(s)
	call := func(method, path, key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		return w
	}
	for _, key := range []string{dynamic, fixed} {
		w := call("GET", "/v1/models", key, "")
		require.EqualValues(t, 200, w.Code, "empty route grant should list available routes for all keys %v %v", w.Code, w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), "model-a"), "empty route grant should list available routes for all keys %v %v", w.Code, w.Body.String())
	}
	w := call("POST", "/v1/chat/completions", dynamic, `{"model":"model-a","messages":[{"role":"user","content":"hello"}],"max_tokens":8}`)
	require.EqualValues(t, 200, w.Code, "pool forwarding %v %v", w.Code, w.Body.String())
	w = call("POST", "/v1/chat/completions", fixed, `{"model":"model-a","messages":[{"role":"user","content":"hello"}],"max_tokens":8}`)
	require.EqualValues(t, 200, w.Code, "empty route grant should follow available route %v %v", w.Code, w.Body.String())
	// New discovery publishes no route until its own probe succeeds.
	models.Store([]string{"model-a", "model-b"})
	must(worker.Tick(ctx, now.Add(40*time.Minute)))
	routes, err = s.Routes(ctx)
	must(err)
	require.EqualValues(t, 1, len(routes), "new catalog bypassed probe %v", routes)
	must(worker.Tick(ctx, now.Add(42*time.Minute)))
	w = call("GET", "/v1/models", dynamic, "")
	require.True(t, strings.Contains(w.Body.String(), "model-b"), "future model absent %v", w.Body.String())
	// Failed catalogs preserve the previously available sources.
	catalogFail.Store(true)
	before := requests.Load()
	must(worker.Tick(ctx, now.Add(80*time.Minute)))
	must(worker.Tick(ctx, now.Add(81*time.Minute)))
	require.EqualValues(t, before+1, requests.Load(), "failure did not back off")
	model, err := s.ModelSetting(ctx, token, "model-a")
	must(err)
	require.True(t, model.Available, "failed refresh removed source")
	// Operator deny is applied without another upstream request.
	before = requests.Load()
	must(s.SetTokenModelsEnabled(ctx, token, []string{"model-a"}, false))
	w = call("GET", "/v1/models", dynamic, "")
	require.False(t, strings.Contains(w.Body.String(), "model-a"), "manual exclusion ineffective")
	require.EqualValues(t, before, requests.Load(), "manual exclusion ineffective")
	t.Log(fmt.Sprintf("verified %d local mock calls; no real upstream used", requests.Load()))
}
