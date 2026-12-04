package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestGatewayDiagnosticLogsCorrelateFailoverWithoutSecretsOrBodies(t *testing.T) {
	var logs bytes.Buffer
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		success(w)
	}, 2)
	e.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	const prompt = "private-user-prompt-should-not-be-logged"
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"`+prompt+`"}]}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	output := logs.String()
	for _, event := range []string{"gateway.request_admitted", "gateway.attempt_started", "gateway.attempt_finished", "gateway.cooldown_applied", "gateway.failover_decision", "gateway.request_finished"} {
		if !strings.Contains(output, event) {
			t.Fatalf("missing diagnostic event %s: %s", event, output)
		}
	}
	if !strings.Contains(output, `"route_id":`+formatID(route.ID)) || !strings.Contains(output, `"request_id":"`+lastDetail(t, e).Request.ID+`"`) {
		t.Fatalf("missing correlation ids: %s", output)
	}
	for _, secret := range []string{key, "upstream-secret-1", "upstream-secret-2", prompt, "Authorization", "private"} {
		if strings.Contains(output, secret) {
			t.Fatalf("sensitive content in logs (%q): %s", secret, output)
		}
	}
}

func formatID(id int64) string { return strconv.FormatInt(id, 10) }

func TestRejectedRequestHasGeneratedIDAndNoRawQueryOrAuth(t *testing.T) {
	e, _, _, _ := setup(t, func(http.ResponseWriter, *http.Request) { t.Fatal("rejected request reached provider") }, 1)
	var logs bytes.Buffer
	e.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	r := httptest.NewRequest("POST", "/v1/messages?api_key=private-query-secret", strings.NewReader(`{"private":"private-body"}`))
	r.Header.Set("Authorization", "Bearer private-auth-secret")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	id := w.Header().Get("x-request-id")
	if w.Code != 401 || !strings.HasPrefix(id, "req_") {
		t.Fatal("untraceable rejection", w.Code, id)
	}
	var event map[string]any
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["request_id"] != id || event["error_code"] != "invalid_api_key" {
		t.Fatal("missing rejection correlation", event)
	}
	for _, secret := range []string{"private-query-secret", "private-auth-secret", "private-body", "api_key="} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("secret in rejection log")
		}
	}
}

func TestConversionDiagnosticIdentifiesReasoningWithoutChangingPublicError(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(strconv.FormatBool(stream), func(t *testing.T) {
			e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if !stream {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"upstream-private-id","choices":[{"message":{"role":"assistant","content":"public text","reasoning_content":"private-reasoning"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`))
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"private-reasoning\"}}]}\n\ndata: [DONE]\n\n"))
			}, 1)
			cfg, err := e.Store.RouteGatewaySettings(context.Background(), route)
			if err != nil {
				t.Fatal(err)
			}
			cfg.AllowConversion = true
			cfg.Channels[0].Protocols = []string{"chat"}
			cfg.Channels[0].Protocol = "chat"
			if err = e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			e.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
			w := invoke(e, key, "/v1/messages", `{"model":"public","stream":`+strconv.FormatBool(stream)+`,"max_tokens":32,"messages":[{"role":"user","content":"private-prompt"}]}`)
			d := lastDetail(t, e)
			want := "upstream_response_conversion_failed"
			diagnostic := "upstream_response_conversion_unsupported_reasoning"
			if stream {
				want = "upstream_stream_conversion_failed"
				diagnostic = "upstream_stream_conversion_unsupported_reasoning"
			}
			if len(d.Attempts) != 1 || d.Request.ErrorCode != want || !strings.Contains(logs.String(), diagnostic) {
				t.Fatalf("incorrect classification: %d %s %s", w.Code, want, logs.String())
			}
			for _, secret := range []string{"private-reasoning", "private-prompt", "upstream-private-id", key, "upstream-secret-1"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatalf("secret leaked: %s", secret)
				}
			}
		})
	}
}
