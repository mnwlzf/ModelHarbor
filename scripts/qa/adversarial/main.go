package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

type finding struct {
	Name     string `json:"name"`
	Expected string `json:"expected"`
	HTTP     int    `json:"http,omitempty"`
	Status   string `json:"status,omitempty"`
	Calls    int    `json:"calls"`
	Pass     bool   `json:"pass"`
	Detail   string `json:"detail,omitempty"`
}

func main() {
	if !run() {
		os.Exit(1)
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func run() bool {
	ctx := context.Background()
	folder, err := os.MkdirTemp("", "modelharbor-negative-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(folder)
	vault, err := secure.New(bytes.Repeat([]byte{8}, 32))
	must(err)
	s, err := persistence.Open(filepath.Join(folder, "test.db"), vault)
	if err != nil {
		panic(err)
	}
	defer s.DB.Close()
	var mode string
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Client-Request-ID", fmt.Sprintf("case-%d", calls))
		switch mode {
		case "html":
			io.WriteString(w, "<html>private-upstream-secret</html>")
		case "error200":
			io.WriteString(w, `{"error":{"message":"private-upstream-secret"}}`)
		case "emptychoices":
			io.WriteString(w, `{"choices":[]}`)
		case "nullchoice":
			io.WriteString(w, `{"choices":[null]}`)
		case "failedresponses":
			io.WriteString(w, `{"object":"response","status":"failed","error":{"message":"private-upstream-secret"}}`)
		case "streamnotSSE":
			io.WriteString(w, `{"choices":[]}`)
		case "streaminvalid":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\n\ndata: [DONE]\n\n")
		case "streamdoneonly":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: [DONE]\n\n")
		case "streambroken":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		default:
			io.WriteString(w, `{"model":"actual","choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		}
	}))
	defer srv.Close()
	site, err := s.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: srv.URL, Enabled: true})
	must(err)
	acc, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	must(err)
	token, err := s.CreateAccountToken(ctx, acc, "k", "private-upstream-secret", true)
	must(err)
	_, err = s.RefreshTokenModels(ctx, token, []string{"actual"}, true)
	must(err)
	snapshot, err := s.ProtocolSnapshot(ctx, token)
	must(err)
	for _, p := range []string{"chat", "messages", "responses"} {
		// Capability evidence gates every channel now, including fixtures used by
		// the SSE and conversion checks.
		for _, feature := range []string{"basic", "streaming", "tools", "tool_roundtrip", "streaming_tools", "reasoning", "streaming_reasoning", "reasoning_tools", "continuation"} {
			must(s.SaveProtocolEvidence(ctx, token, "actual", p, p, feature, "passed", "", "test", snapshot, time.Now(), time.Hour))
		}
	}
	rate := 1.
	must(s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), MaxAccountInflight: 2, MaxKeyInflight: 2}))
	rid, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "actual"}}})
	must(err)
	routes, err := s.Routes(ctx)
	must(err)
	must(s.SetRouteGatewaySettings(ctx, rid, domain.RouteGatewaySettings{Version: routes[0].Version, Strategy: "priority", MaxAttempts: 2, TimeoutSeconds: 10, Channels: []domain.ChannelGatewaySettings{{ChannelID: routes[0].Channels[0].ID, Protocol: "chat", Protocols: []string{"chat", "messages", "responses"}, Weight: 1}}}))
	_, key, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "test", RouteIDs: []int64{rid}, MaxRpm: 1000, MaxInflight: 2})
	must(err)
	e := gateway.New(s)
	results := []finding{}
	cases := []struct {
		name, body, protocol, source string
		want                         int
		extra                        http.Header
	}{
		{"empty Chat choices is not success", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`, "chat", "emptychoices", 502, nil},
		{"null Chat choice is not success", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`, "chat", "nullchoice", 502, nil},
		{"200 HTML not replayed", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`, "chat", "html", 502, nil},
		{"200 error envelope not replayed", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`, "chat", "error200", 502, nil},
		{"failed Responses not replayed", `{"model":"public","max_output_tokens":8,"input":"hello"}`, "responses", "failedresponses", 502, nil},
		{"SSE Content-Type mismatch", `{"model":"public","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, "chat", "streamnotSSE", 502, nil},
		{"SSE invalid JSON not replayed", `{"model":"public","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, "chat", "streaminvalid", 200, nil},
		{"SSE terminal without content fails log", `{"model":"public","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, "chat", "streamdoneonly", 200, nil},
		{"SSE early EOF fails log", `{"model":"public","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, "chat", "streambroken", 200, nil},
		{"duplicate model fields rejected", `{"model":"forbidden","model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`, "chat", "ok", 400, nil},
		{"duplicate output cap rejected", `{"model":"public","max_tokens":999999,"max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`, "chat", "ok", 400, nil},
		{"wrong messages type rejected", `{"model":"public","max_tokens":8,"messages":42}`, "chat", "ok", 400, nil},
		{"missing messages rejected", `{"model":"public","max_tokens":8}`, "chat", "ok", 400, nil},
		{"duplicate auth rejected", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`, "chat", "ok", 401, http.Header{"Authorization": {"Bearer " + key, "Bearer invalid"}}},
	}
	for _, tc := range cases {
		// Local test-only cooldown reset: each probe exercises an independent request.
		_, err = s.DB.Exec("DELETE FROM gateway_cooldowns")
		must(err)
		mode = tc.source
		calls = 0
		path := map[string]string{"chat": "/v1/chat/completions", "responses": "/v1/responses"}[tc.protocol]
		req := httptest.NewRequest("POST", path, bytes.NewBufferString(tc.body))
		req.Header.Set("Authorization", "Bearer "+key)
		for k, v := range tc.extra {
			req.Header[k] = v
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		status := ""
		if id := w.Header().Get("X-Request-ID"); id != "" {
			d, er := s.ProxyRequestDetail(ctx, id)
			// Rejected-before-admission requests now have trace IDs too, without
			// creating chargeable request records. Only these cases may be absent.
			if errors.Is(er, sql.ErrNoRows) && (tc.want == 400 || tc.want == 401) && calls == 0 {
				status = "rejected_before_admission"
			} else {
				must(er)
				status = d.Request.Status
			}
		}
		pass := w.Code == tc.want
		if tc.source != "ok" {
			pass = pass && calls == 1 && (status == "outcome_unknown" || status == "stream_interrupted")
		}
		if tc.want == 400 || tc.want == 401 {
			pass = pass && calls == 0
		}
		if bytes.Contains(w.Body.Bytes(), []byte("private-upstream-secret")) {
			pass = false
		}
		results = append(results, finding{Name: tc.name, Expected: fmt.Sprintf("HTTP %d; reject invalid requests before network, errors never replay", tc.want), HTTP: w.Code, Status: status, Calls: calls, Pass: pass})
	}
	// Provider contract tests: synthetic data only, no real credentials.
	for _, tc := range []struct{ name, payload string }{
		{"usage missing total", `{"code":0,"data":{"items":[],"page":1,"page_size":20}}`},
		{"usage total null", `{"code":0,"data":{"items":[],"total":null,"page":1,"page_size":20}}`},
		{"usage inconsistent pages", `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":20,"pages":12}}`},
		{"usage duplicate total", `{"code":0,"data":{"items":[],"total":50,"total":0,"page":1,"page_size":20}}`},
		{"usage negative tokens", `{"code":0,"data":{"items":[{"id":1,"request_id":"client:id","model":"m","created_at":"2026-12-03T09:00:00Z","input_tokens":-1}],"total":1,"page":1,"page_size":20}}`},
	} {
		raw := tc.payload
		u := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, raw)
		}))
		_, er := platform.FetchSub2APIUsage(ctx, u.Client(), u.URL, "fake-management", "m", "2026-12-03", 1, 20)
		u.Close()
		f := finding{Name: tc.name, Expected: "reject ambiguous or incomplete provider contract", Pass: er != nil}
		if er != nil {
			f.Detail = er.Error()
		}
		results = append(results, f)
	}
	if err := json.NewEncoder(os.Stdout).Encode(results); err != nil {
		panic(err)
	}
	for _, result := range results {
		if !result.Pass {
			return false
		}
	}
	return true
}
