package modelpool

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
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
	protocolpkg "modelharbor/internal/protocol"
	"modelharbor/internal/secure"
)

func TestCodingProbesAreGatedAndVerifyConvertedToolRoundtrip(t *testing.T) {
	var requests atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"m"}]}`)
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Error("probe escaped target endpoint", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var body protocolpkg.Obj
		json.NewDecoder(r.Body).Decode(&body)
		req, err := protocolpkg.DecodeRequest("chat", body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if raw, e := json.Marshal(body); e == nil {
			if answer, challenge := challengeExpectedAnswer(raw); challenge {
				writeChallengeStream(w, "chat", answer)
				return
			}
		}
		toolResult := false
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolResult = true
			}
		}
		reply := protocolpkg.Response{ID: "test", Model: "m", Text: probeMarker, Finish: "stop"}
		if len(req.Tools) > 0 && !toolResult {
			reply.Text = ""
			reply.Finish = "tool_calls"
			reply.Calls = []protocolpkg.ToolCall{{ID: "call-probe", Name: "modelharbor_echo", Arguments: `{"value":"harbor-ok"}`}}
		}
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			delta := protocolpkg.Obj{"content": reply.Text}
			if len(reply.Calls) > 0 {
				delta = protocolpkg.Obj{"tool_calls": []any{protocolpkg.Obj{"index": 0, "id": "call-probe", "type": "function", "function": protocolpkg.Obj{"name": "modelharbor_echo", "arguments": `{"value":"harbor-ok"}`}}}}
			}
			chunk := protocolpkg.Obj{"id": "test", "choices": []any{protocolpkg.Obj{"index": 0, "delta": delta, "finish_reason": reply.Finish}}}
			raw, _ := json.Marshal(chunk)
			io.WriteString(w, "data: "+string(raw)+"\n\ndata: [DONE]\n\n")
			return
		}
		out, _ := protocolpkg.EncodeResponse("chat", reply)
		json.NewEncoder(w).Encode(out)
	}))
	defer up.Close()
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "coding.db"), vault)
	require.NoError(t, err)
	defer store.DB.Close()
	ctx := context.Background()
	now := time.Now()
	must := func(err error) {
		t.Helper()
		require.NoError(t, err)
	}
	site, err := store.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: up.URL, Enabled: true})
	must(err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	must(err)
	token, err := store.CreateAccountToken(ctx, account, "key", "test-only", true)
	must(err)
	rate := 1.0
	must(store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(7 * 24 * time.Hour).Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2}))
	cfg, err := store.PoolConfig(ctx, token)
	must(err)
	cfg.Enabled = true
	cfg.AutoProbe = true
	cfg.ProbeProfile = "coding"
	// The fixture upstream serves Chat only; protocol discovery would spend two
	// extra probes on endpoints it does not offer.
	cfg.Protocols = []string{"chat"}
	cfg.ProbeClientProtocols = []string{"messages", "responses"}
	cfg.ProbeDailyLimit = 30
	cfg.RefreshMinutes = 1440
	// 默认配置不设任何上限（0 = 不限），同一时刻的第二次 tick 会接着做下一项探测；
	// 这个用例要测的是显式写了频率之后，站点闸门把同一时刻的重复 tick 挡住。
	cfg.ProbeRatePerMinute = 2
	must(store.SetPoolConfig(ctx, token, cfg))
	worker := New(store)
	var diagnosticLogs bytes.Buffer
	worker.Logger = slog.New(slog.NewJSONHandler(&diagnosticLogs, nil))
	// Catalog + basic native + four native features + five for each conversion.
	for i := 0; i < 16; i++ {
		stamp := now.Add(time.Duration(i) * 2 * time.Minute)
		must(worker.Tick(ctx, stamp))
		before := requests.Load()
		must(worker.Tick(ctx, stamp))
		require.EqualValues(t, before, requests.Load(), "origin gate bypass")
	}
	require.EqualValues(t, 16, requests.Load(), "missing or excess requests %v", requests.Load())
	for _, event := range []string{"model_pool.work_started", "model_pool.catalog_completed", "model_pool.capability_probe_completed", "gateway.upstream_headers"} {
		require.True(t, strings.Contains(diagnosticLogs.String(), event), "missing probe diagnostics %v", event)
	}
	for _, secret := range []string{"test-only", up.URL, "Call modelharbor_echo", "harbor-ok"} {
		require.False(t, strings.Contains(diagnosticLogs.String(), secret), "probe body or credential logged %v", secret)
	}
	status, err := store.PoolStatus(ctx, token)
	must(err)
	require.EqualValues(t, 1, len(status.Probes), status)
	c := status.Probes[0].Capabilities
	require.EqualValues(t, "passed", c.Basic, "capability scope incorrect: %+v", c)
	require.EqualValues(t, "passed", c.Streaming, "capability scope incorrect: %+v", c)
	require.EqualValues(t, "passed", c.Tools, "capability scope incorrect: %+v", c)
	require.EqualValues(t, "passed", c.ToolRoundtrip, "capability scope incorrect: %+v", c)
	require.EqualValues(t, "passed", c.StreamingTools, "capability scope incorrect: %+v", c)
	require.EqualValues(t, "unverified", c.Reasoning, "capability scope incorrect: %+v", c)
	require.EqualValues(t, 10, len(status.Probes[0].Compatibility), "missing conversion evidence %v", status.Probes[0].Compatibility)
	for _, e := range status.Probes[0].Compatibility {
		require.EqualValues(t, "passed", e.Status, e)
	}
	var turns int
	must(store.DB.QueryRow(`SELECT COUNT(*) FROM protocol_probe_turns`).Scan(&turns))
	require.EqualValues(t, 0, turns, "matched probe context retained %v", turns)
	_, secret, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "client", FollowModelPool: true, MaxRpm: 30, MaxInflight: 2})
	must(err)
	engine := gateway.New(store)
	// Scheduler fixtures above advance a synthetic clock. Make this one prior
	// proof older than the real request; newer evidence must never be overwritten.
	_, err = store.DB.Exec(`UPDATE protocol_evidence SET tested_at=? WHERE token_id=? AND model='m' AND client_protocol='messages' AND upstream_protocol='chat' AND feature='streaming_tools'`, time.Now().Add(-time.Second).Unix(), token)
	require.NoError(t, err)
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"m","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"test"}],"tools":[{"name":"modelharbor_echo","input_schema":{"type":"object","properties":{"value":{"type":"string"}}}}]}`))
	r.Header.Set("Authorization", "Bearer "+secret)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	require.EqualValues(t, 200, w.Code, "verified conversion did not route %v %v", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "tool_use"), "verified conversion did not route %v %v", w.Code, w.Body.String())
	observed, err := store.ProtocolEvidence(ctx, token, "m", "messages", "chat", "streaming_tools")
	require.NoError(t, err, "real gateway request did not contribute observed capability %v %v", observed, err)
	require.EqualValues(t, "business_request", observed.Source, "real gateway request did not contribute observed capability %v %v", observed, err)
	require.EqualValues(t, "passed", observed.Status, "real gateway request did not contribute observed capability %v %v", observed, err)
}

func TestBasicProbeDoesNotAcceptEmptyOrTruncatedSuccess(t *testing.T) {
	for _, tt := range []struct {
		protocol, body string
		want           bool
	}{
		{"chat", `{"choices":[{"message":{"content":""},"finish_reason":"stop"}]}`, false},
		{"chat", `{"choices":[{"message":{"content":"","reasoning_content":"thinking"},"finish_reason":"length"}]}`, false},
		{"chat", `{"choices":[{"message":{"content":"OK","reasoning_content":"thinking"},"finish_reason":"stop"}]}`, true},
		{"responses", `{"status":"completed","output":[],"usage":{"output_tokens":2}}`, false},
		{"messages", `{"content":[{"type":"text","text":"OK"}],"stop_reason":"max_tokens"}`, false},
		{"gemini", `{"candidates":[{"content":{"parts":[{"text":"thinking","thought":true}]},"finishReason":"STOP"}]}`, false},
	} {
		if got := basicReplyUsable([]byte(tt.body), tt.protocol); got != tt.want {
			require.EqualValues(t, tt.want, got, "%v %v %v", tt.protocol, tt.body, got)
		}
	}
}
