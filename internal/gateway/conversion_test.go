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

	"github.com/stretchr/testify/require"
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
					require.NoError(t, e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg))
					input := protocolpkg.Request{Model: "public", Max: 32, Stream: stream, Messages: []protocolpkg.Message{{Role: "user", Text: "hello"}}}
					o, err := protocolpkg.EncodeRequest(down, input)
					require.NoError(t, err)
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
					require.EqualValues(t, "billing-id", d.Attempts[0].UpstreamRequestID, "correlation lost across protocols: %+v", d.Attempts[0])
					require.EqualValues(t, "client-correlation-id", d.Attempts[0].UpstreamClientRequestID, "correlation lost across protocols: %+v", d.Attempts[0])
					require.EqualValues(t, 200, w.Code, "%d %s %+v", w.Code, w.Body.String(), d)
					require.EqualValues(t, "succeeded", d.Request.Status, "%d %s %+v", w.Code, w.Body.String(), d)
					require.EqualValues(t, 1, len(d.Attempts), "%d %s %+v", w.Code, w.Body.String(), d)
					require.EqualValues(t, up, d.Attempts[0].UpstreamProtocol, "%d %s %+v", w.Code, w.Body.String(), d)
					require.EqualValues(t, down, d.Attempts[0].Protocol, "%d %s %+v", w.Code, w.Body.String(), d)
					require.True(t, strings.Contains(w.Body.String(), "OK"), "%d %s %+v", w.Code, w.Body.String(), d)
					require.NotNil(t, d.Attempts[0].Usage.Input, "usage missing %+v", d.Attempts[0])
					require.EqualValues(t, 10, *d.Attempts[0].Usage.Input, "usage missing %+v", d.Attempts[0])
					require.NotNil(t, d.Attempts[0].Usage.Output, "usage missing %+v", d.Attempts[0])
					require.EqualValues(t, 2, *d.Attempts[0].Usage.Output, "usage missing %+v", d.Attempts[0])
					if !stream {
						var body protocolpkg.Obj
						require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
						r, err := protocolpkg.DecodeResponse(down, body)
						require.NoError(t, err, "%v %v %v", r, err, w.Body.String())
						require.EqualValues(t, "OK", r.Text, "%v %v %v", r, err, w.Body.String())
						require.EqualValues(t, "public", r.Model, "%v %v %v", r, err, w.Body.String())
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
	require.NoError(t, e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg))
	if w := invoke(e, key, "/v1/messages", `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`); w.Code != 503 {
		require.EqualValues(t, 503, w.Code, "%v %v", w.Code, w.Body.String())
	}
	cfg, err := e.Store.RouteGatewaySettings(context.Background(), route)
	require.NoError(t, err)
	cfg.AllowConversion = true
	require.NoError(t, e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg))
	w := invoke(e, key, "/v1/messages", `{"model":"public","max_tokens":32,"thinking":{"type":"enabled","budget_tokens":16},"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, 400, w.Code, "%v %v", w.Code, w.Body.String())
	d := lastDetail(t, e)
	require.EqualValues(t, 0, d.Request.AttemptCount, d)
}
func TestGeminiParseUsageAndNullCounters(t *testing.T) {
	u := ParseUsage([]byte(`{"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":3,"thoughtsTokenCount":4,"cachedContentTokenCount":5}}`), "gemini", domain.Usage{})
	require.NotNil(t, u.Input, u)
	require.EqualValues(t, 15, *u.Input, u)
	require.NotNil(t, u.Output, u)
	require.EqualValues(t, 7, *u.Output, u)
	require.EqualValues(t, 5, *u.CacheRead, u)
	u = ParseUsage([]byte(`{"usage":{"input_tokens":null,"output_tokens":null}}`), "messages", domain.Usage{})
	require.Nil(t, u.Input, "null became zero")
	require.Nil(t, u.Output, "null became zero")
	u = ParseUsage([]byte(`{"usage":{"input_tokens":10,"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":4}}}`), "messages", domain.Usage{})
	require.NotNil(t, u.CacheWrite, u)
	require.EqualValues(t, 7, *u.CacheWrite, u)
}
