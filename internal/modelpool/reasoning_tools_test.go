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
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	ctx, now := context.Background(), time.Now()
	site, err := store.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: up.URL, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateAccountToken(ctx, account, "k", "test-secret", true)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	cfg, err := store.PoolConfig(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled, cfg.AutoProbe, cfg.ProbeReasoning = true, true, true
	cfg.ProbeProfile = "coding"
	cfg.ProbeClientProtocols = []string{"messages", "responses"}
	cfg.ProbeDailyLimit = 100
	cfg.RefreshMinutes = 1440
	if err = store.SetPoolConfig(ctx, token, cfg); err != nil {
		t.Fatal(err)
	}
	worker := New(store)
	for i := 0; i < 28; i++ {
		if err = worker.Tick(ctx, now.Add(time.Duration(i)*2*time.Minute)); err != nil {
			t.Fatal("tick", i, err)
		}
		if i == 8 {
			e, err := store.ProtocolEvidence(ctx, token, "m", "chat", "chat", "reasoning_tools")
			if err != nil || e.Status == "passed" {
				t.Fatal("first tool turn incorrectly certified closure", e, err)
			}
		}
	}
	if requests.Load() != 28 {
		t.Fatal("unexpected probe request count", requests.Load())
	}
	for _, client := range []string{"chat", "messages", "responses"} {
		e, err := store.ProtocolEvidence(ctx, token, "m", client, "chat", "reasoning_tools")
		if err != nil || e.Status != "passed" {
			t.Fatal(client, "reasoning tool closure missing", e, err)
		}
	}
	var turns int
	if err = store.DB.QueryRow(`SELECT COUNT(*) FROM protocol_probe_turns`).Scan(&turns); err != nil || turns != 0 {
		t.Fatal("completed synthetic context retained", turns, err)
	}
}
