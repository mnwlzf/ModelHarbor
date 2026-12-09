package modelpool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	protocolpkg "modelharbor/internal/protocol"
	"modelharbor/internal/secure"
)

func TestReasoningToolProbesVerifyAllThreeClientChains(t *testing.T) {
	var requests atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"m"}]}`)
			return
		}
		var body protocolpkg.Obj
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		request, err := protocolpkg.DecodeRequest("chat", body)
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
		hasResult, hasThought := false, false
		for _, m := range request.Messages {
			if m.Role == "tool" {
				hasResult = true
			}
			if m.Role == "assistant" && m.Reasoning != "" {
				hasThought = true
			}
		}
		if hasResult && !hasThought {
			t.Error("converted tool return lost preceding reasoning")
			w.WriteHeader(400)
			return
		}
		reply := protocolpkg.Response{ID: "reply", Model: "m", Text: probeMarker, Reasoning: "fixed-probe-thought", Finish: "stop"}
		if len(request.Tools) > 0 && !hasResult {
			reply.Text = ""
			reply.Finish = "tool_calls"
			reply.Calls = []protocolpkg.ToolCall{{ID: "probe-call", Name: "modelharbor_echo", Arguments: `{"value":"harbor-ok"}`}}
		}
		if request.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			delta := protocolpkg.Obj{"reasoning_content": reply.Reasoning, "content": reply.Text}
			if len(reply.Calls) > 0 {
				delta["tool_calls"] = []any{protocolpkg.Obj{"index": 0, "id": "probe-call", "type": "function", "function": protocolpkg.Obj{"name": "modelharbor_echo", "arguments": `{"value":"harbor-ok"}`}}}
			}
			raw, _ := json.Marshal(protocolpkg.Obj{"id": "reply", "choices": []any{protocolpkg.Obj{"index": 0, "delta": delta, "finish_reason": reply.Finish}}})
			io.WriteString(w, "data: "+string(raw)+"\n\ndata: [DONE]\n\n")
			return
		}
		out, err := protocolpkg.EncodeResponse("chat", reply)
		if err != nil {
			t.Error(err)
			return
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer up.Close()
	vault, _ := secure.New(make([]byte, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "reasoning.db"), vault)
	require.NoError(t, err)
	defer store.DB.Close()
	ctx, now := context.Background(), time.Now()
	site, err := store.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: up.URL, Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "k", "test-secret", true)
	require.NoError(t, err)
	err = store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339)})
	require.NoError(t, err)
	cfg, err := store.PoolConfig(ctx, token)
	require.NoError(t, err)
	cfg.Enabled, cfg.AutoProbe, cfg.ProbeReasoning = true, true, true
	cfg.ProbeProfile = "coding"
	// The fixture upstream serves Chat only; protocol discovery would spend two
	// extra probes on endpoints it does not offer.
	cfg.Protocols = []string{"chat"}
	cfg.ProbeClientProtocols = []string{"messages", "responses"}
	cfg.ProbeDailyLimit = 100
	cfg.RefreshMinutes = 1440
	err = store.SetPoolConfig(ctx, token, cfg)
	require.NoError(t, err)
	worker := New(store)
	for i := 0; i < 28; i++ {
		err = worker.Tick(ctx, now.Add(time.Duration(i)*2*time.Minute))
		require.NoError(t, err, "tick %v %v", i, err)
		if i == 8 {
			e, err := store.ProtocolEvidence(ctx, token, "m", "chat", "chat", "reasoning_tools")
			require.NoError(t, err, "first tool turn incorrectly certified closure %v %v", e, err)
			require.NotEqualValues(t, "passed", e.Status, "first tool turn incorrectly certified closure %v %v", e, err)
		}
	}
	require.EqualValues(t, 28, requests.Load(), "unexpected probe request count %v", requests.Load())
	for _, client := range []string{"chat", "messages", "responses"} {
		e, err := store.ProtocolEvidence(ctx, token, "m", client, "chat", "reasoning_tools")
		require.NoError(t, err, "%v %v %v %v", client, "reasoning tool closure missing", e, err)
		require.EqualValues(t, "passed", e.Status, "%v %v %v %v", client, "reasoning tool closure missing", e, err)
	}
	var turns int
	err = store.DB.QueryRow(`SELECT COUNT(*) FROM protocol_probe_turns`).Scan(&turns)
	require.NoError(t, err, "completed synthetic context retained %v %v", turns, err)
	require.EqualValues(t, 0, turns, "completed synthetic context retained %v %v", turns, err)
}
