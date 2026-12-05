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

	"github.com/stretchr/testify/require"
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
	e.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	const prompt = "private-user-prompt-should-not-be-logged"
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"`+prompt+`"}]}`)
	require.EqualValues(t, 200, w.Code, "%d %s", w.Code, w.Body.String())
	output := logs.String()
	for _, event := range []string{"gateway.request_received", "gateway.request_admitted", "gateway.candidate_selected", "gateway.upstream_started", "gateway.upstream_headers", "gateway.relay_finished", "gateway.attempt_started", "gateway.attempt_finished", "gateway.attempt_settled", "gateway.cooldown_applied", "gateway.failover_decision", "gateway.reservation_finalized", "gateway.request_finished"} {
		require.True(t, strings.Contains(output, event), "missing diagnostic event %s: %s", event, output)
	}
	require.True(t, strings.Contains(output, `"route_id":`+formatID(route.ID)), "missing correlation ids: %s", output)
	require.True(t, strings.Contains(output, `"request_id":"`+lastDetail(t, e).Request.ID+`"`), "missing correlation ids: %s", output)
	for _, secret := range []string{key, "upstream-secret-1", "upstream-secret-2", prompt, "Authorization", "private", "http://127.0.0.1"} {
		require.False(t, strings.Contains(output, secret), "sensitive content in logs (%q): %s", secret, output)
	}
}

func TestUpstreamIDsAreHashLinkedButNeverLoggedRaw(t *testing.T) {
	var logs bytes.Buffer
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-request-id", "private-request-id")
		w.Header().Set("x-client-request-id", "private-billing-id")
		success(w)
	}, 1)
	e.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	}
	for _, secret := range []string{"private-request-id", "private-billing-id", key, "upstream-secret-1"} {
		require.False(t, strings.Contains(logs.String(), secret), "raw correlation or credential leaked %v", secret)
	}
	require.True(t, strings.Contains(logs.String(), "upstream_request_ref"), "missing safe ID references %v", logs.String())
	require.True(t, strings.Contains(logs.String(), "billing_ref"), "missing safe ID references %v", logs.String())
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
	require.EqualValues(t, 401, w.Code, "untraceable rejection %v %v", w.Code, id)
	require.True(t, strings.HasPrefix(id, "req_"), "untraceable rejection %v %v", w.Code, id)
	var event map[string]any
	decoder := json.NewDecoder(strings.NewReader(logs.String()))
	for decoder.More() {
		var row map[string]any
		require.NoError(t, decoder.Decode(&row))
		if row["msg"] == "gateway.request_rejected" {
			event = row
		}
	}
	require.EqualValues(t, id, event["request_id"], "missing rejection correlation %v", event)
	require.EqualValues(t, "invalid_api_key", event["error_code"], "missing rejection correlation %v", event)
	for _, secret := range []string{"private-query-secret", "private-auth-secret", "private-body", "api_key="} {
		require.False(t, strings.Contains(logs.String(), secret), "secret in rejection log")
	}
}

func TestVisibleReasoningConversionNeverLogsBody(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(strconv.FormatBool(stream), func(t *testing.T) {
			e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if !stream {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id":"upstream-private-id","choices":[{"message":{"role":"assistant","content":"public text","reasoning_content":"private-reasoning"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`))
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				// A real OpenAI stream always names a finish reason; the gateway now
				// refuses to invent "stop" for a stream that never reported one.
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"private-reasoning\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			}, 1)
			cfg, err := e.Store.RouteGatewaySettings(context.Background(), route)
			require.NoError(t, err)
			cfg.AllowConversion = true
			cfg.Channels[0].Protocols = []string{"chat"}
			cfg.Channels[0].Protocol = "chat"
			err = e.Store.SetRouteGatewaySettings(context.Background(), route.ID, cfg)
			require.NoError(t, err)
			var logs bytes.Buffer
			e.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
			w := invoke(e, key, "/v1/messages", `{"model":"public","stream":`+strconv.FormatBool(stream)+`,"max_tokens":32,"messages":[{"role":"user","content":"private-prompt"}]}`)
			d := lastDetail(t, e)
			require.EqualValues(t, 1, len(d.Attempts), "reasoning was lost: %d %s", w.Code, w.Body.String())
			require.EqualValues(t, "succeeded", d.Request.Status, "reasoning was lost: %d %s", w.Code, w.Body.String())
			require.EqualValues(t, 200, w.Code, "reasoning was lost: %d %s", w.Code, w.Body.String())
			require.True(t, strings.Contains(w.Body.String(), "private-reasoning"), "reasoning was lost: %d %s", w.Code, w.Body.String())
			for _, secret := range []string{"private-reasoning", "private-prompt", "upstream-private-id", key, "upstream-secret-1"} {
				require.False(t, strings.Contains(logs.String(), secret), "secret leaked: %s", secret)
			}
		})
	}
}
