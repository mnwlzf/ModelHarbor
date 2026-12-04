package gateway

import (
	"context"
	"encoding/json"
	"io"
	"modelharbor/internal/domain"
	protocolpkg "modelharbor/internal/protocol"
	"net/http"
	"strings"
	"testing"
)

func TestGatewayAllProtocolPairsAndStreams(t *testing.T) {
	protocols := []string{"chat", "messages", "responses", "gemini"}
	for _, up := range protocols {
		for _, down := range protocols {
			for _, stream := range []bool{false, true} {
				name := up + "-to-" + down
				if stream {
					name += "-stream"
				}
				t.Run(name, func(t *testing.T) {
					e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
						if up == "gemini" {
							if !strings.HasPrefix(r.URL.Path, "/v1beta/models/actual:") {
								t.Error(r.URL.Path)
							}
							if r.Header.Get("x-goog-api-key") != "upstream-secret-1" {
								t.Error("wrong google credential")
							}
						} else if r.Header.Get("Authorization") != "Bearer upstream-secret-1" {
							t.Error("wrong credential")
						}
						var request protocolpkg.Obj
						if json.NewDecoder(r.Body).Decode(&request) != nil {
							t.Error("invalid upstream request")
						}
						if up == "gemini" {
							request["model"] = "actual"
						}
						encoded, _ := json.Marshal(request)
						var raw map[string]json.RawMessage
						_ = json.Unmarshal(encoded, &raw)
						normalized, err := protocolpkg.DecodeRequest(up, request)
						if err != nil || len(normalized.Messages) == 0 || normalized.Messages[0].Text != "hello" {
							t.Error("request mapping", up, err, string(encoded))
						}
						result := protocolpkg.Response{ID: "up-id", Model: "actual", Text: "OK", Finish: "stop", Input: ptr(10), Output: ptr(2), Read: ptr(0)}
						w.Header().Set("x-request-id", "billing-id")
						w.Header().Set("X-Client-Request-ID", "client-correlation-id")
						if !stream {
							w.Header().Set("Content-Type", "application/json")
							o, err := protocolpkg.EncodeResponse(up, result)
							if err != nil {
								t.Fatal(err)
							}
							_ = json.NewEncoder(w).Encode(o)
							return
						}
						w.Header().Set("Content-Type", "text/event-stream")
						source := []string{`{"id":"up-id","choices":[{"index":0,"delta":{"role":"assistant","content":"OK"}}]}`, `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":0}}}`, "[DONE]"}
						adapter := protocolpkg.NewStream("chat", up, "actual")
						for _, v := range source {
							chunks, err := adapter.Push(v, "")
							if err != nil {
								t.Fatal(err)
							}
							for _, c := range chunks {
								_, _ = io.WriteString(w, c)
							}
						}
						chunks, err := adapter.End()
						if err != nil {
							t.Fatal(err)
						}
						for _, c := range chunks {
							_, _ = io.WriteString(w, c)
						}
					}, 1)
					cfg, _ := e.Store.RouteGatewaySettings(context.Background(), route)
					cfg.AllowConversion = true
					for i := range cfg.Channels {
						cfg.Channels[i].Protocol = up
						cfg.Channels[i].Protocols = []string{up}
					}
					if err := e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg); err != nil {
						t.Fatal(err)
					}
					input := protocolpkg.Request{Model: "public", Max: 32, Stream: stream, Messages: []protocolpkg.Message{{Role: "user", Text: "hello"}}}
					o, err := protocolpkg.EncodeRequest(down, input)
					if err != nil {
						t.Fatal(err)
					}
					path := map[string]string{"chat": "/v1/chat/completions", "messages": "/v1/messages", "responses": "/v1/responses"}[down]
					if down == "gemini" {
						path = "/v1beta/models/public:generateContent"
						if stream {
							path = "/v1beta/models/public:streamGenerateContent?alt=sse"
						}
					}
					raw, _ := json.Marshal(o)
					w := invoke(e, key, path, string(raw))
					d := lastDetail(t, e)
					if d.Attempts[0].UpstreamRequestID != "billing-id" || d.Attempts[0].UpstreamClientRequestID != "client-correlation-id" {
						t.Fatalf("correlation lost across protocols: %+v", d.Attempts[0])
					}
					if w.Code != 200 || d.Request.Status != "succeeded" || len(d.Attempts) != 1 || d.Attempts[0].UpstreamProtocol != up || d.Attempts[0].Protocol != down || !strings.Contains(w.Body.String(), "OK") {
						t.Fatalf("%d %s %+v", w.Code, w.Body.String(), d)
					}
					if d.Attempts[0].Usage.Input == nil || *d.Attempts[0].Usage.Input != 10 || d.Attempts[0].Usage.Output == nil || *d.Attempts[0].Usage.Output != 2 {
						t.Fatalf("usage missing %+v", d.Attempts[0])
					}
					if !stream {
						var body protocolpkg.Obj
						if json.Unmarshal(w.Body.Bytes(), &body) != nil {
							t.Fatal(w.Body.String())
						}
						r, err := protocolpkg.DecodeResponse(down, body)
						if err != nil || r.Text != "OK" || r.Model != "public" {
							t.Fatal(r, err, w.Body.String())
						}
					}
				})
			}
		}
	}
}
func TestConversionDisabledAndUnsupportedFieldsNeverCallUpstream(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("unexpected upstream") }, 1)
	cfg, _ := e.Store.RouteGatewaySettings(context.Background(), route)
	for i := range cfg.Channels {
		cfg.Channels[i].Protocol = "chat"
		cfg.Channels[i].Protocols = []string{"chat"}
	}
	if err := e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg); err != nil {
		t.Fatal(err)
	}
	if w := invoke(e, key, "/v1/messages", `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`); w.Code != 503 {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg, err := e.Store.RouteGatewaySettings(context.Background(), route)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowConversion = true
	if err := e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg); err != nil {
		t.Fatal(err)
	}
	w := invoke(e, key, "/v1/messages", `{"model":"public","max_tokens":32,"thinking":{"type":"enabled","budget_tokens":16},"messages":[{"role":"user","content":"hello"}]}`)
	if w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	d := lastDetail(t, e)
	if d.Request.AttemptCount != 0 {
		t.Fatal(d)
	}
}
func TestGeminiParseUsageAndNullCounters(t *testing.T) {
	u := ParseUsage([]byte(`{"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":3,"thoughtsTokenCount":4,"cachedContentTokenCount":5}}`), "gemini", domain.Usage{})
	if u.Input == nil || *u.Input != 15 || u.Output == nil || *u.Output != 7 || *u.CacheRead != 5 {
		t.Fatal(u)
	}
	u = ParseUsage([]byte(`{"usage":{"input_tokens":null,"output_tokens":null}}`), "messages", domain.Usage{})
	if u.Input != nil || u.Output != nil {
		t.Fatal("null became zero")
	}
	u = ParseUsage([]byte(`{"usage":{"input_tokens":10,"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":4}}}`), "messages", domain.Usage{})
	if u.CacheWrite == nil || *u.CacheWrite != 7 {
		t.Fatal(u)
	}
}
