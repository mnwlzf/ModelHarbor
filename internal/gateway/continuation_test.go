package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

func TestResponsesContinuationPinsSourceAndScopesToolsToKey(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			var calls atomic.Int64
			e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Authorization") != "Bearer upstream-secret-1" {
					t.Error("continuation changed source")
				}
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				if body["store"] != true {
					t.Error("state not persisted")
				}
				id := "up-first"
				output := []any{map[string]any{"type": "function_call", "call_id": "call-1", "name": "echo", "arguments": "{}"}}
				if previous, ok := body["previous_response_id"]; ok {
					if previous != "up-first" {
						t.Error("wrong upstream state", previous)
					}
					id = "up-next"
					output = []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "done"}}}}
				}
				response := map[string]any{"id": id, "object": "response", "status": "completed", "model": "actual", "output": output, "usage": map[string]any{"input_tokens": 12, "output_tokens": 3}}
				if body["previous_response_id"] != nil {
					response["previous_response_id"] = body["previous_response_id"]
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					created := map[string]any{"id": id, "object": "response", "status": "in_progress", "model": "actual", "output": []any{}}
					a, _ := json.Marshal(map[string]any{"type": "response.created", "response": created})
					b, _ := json.Marshal(map[string]any{"type": "response.completed", "response": response})
					fmt.Fprintf(w, "event: response.created\ndata: %s\n\nevent: response.completed\ndata: %s\n\n", a, b)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(response)
			}, 2)
			ctx := context.Background()
			cfg, _ := e.Store.RouteGatewaySettings(ctx, route)
			cfg.AllowContinuation = true
			cfg.AllowConversion = true
			require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
			body := fmt.Sprintf(`{"model":"public","input":"hi","max_output_tokens":20,"store":true,"stream":%t}`, stream)
			w := invoke(e, key, "/v1/responses", body)
			require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
			local := ""
			if !stream {
				var response map[string]any
				json.Unmarshal(w.Body.Bytes(), &response)
				local, _ = response["id"].(string)
			} else {
				for _, line := range strings.Split(w.Body.String(), "\n") {
					if strings.HasPrefix(line, "data: ") {
						var event struct {
							Response struct {
								ID string `json:"id"`
							} `json:"response"`
						}
						json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event)
						if event.Response.ID != "" {
							require.False(t, local != "" && local != event.Response.ID, "stream id changed")
							local = event.Response.ID
						}
					}
				}
			}
			require.True(t, strings.HasPrefix(local, "resp_mh_"), "upstream id exposed %v", w.Body.String())
			require.False(t, strings.Contains(w.Body.String(), "up-first"), "upstream id exposed %v", w.Body.String())
			_, other, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "other", RouteIDs: []int64{route.ID}, MaxRpm: 100, MaxInflight: 2})
			require.NoError(t, err)
			follow := fmt.Sprintf(`{"model":"public","previous_response_id":%q,"input":[{"type":"function_call_output","call_id":"call-1","output":"result"}],"max_output_tokens":20,"stream":%t}`, local, stream)
			if got := invoke(e, other, "/v1/responses", follow); got.Code == 200 {
				require.NotEqualValues(t, 200, got.Code, "state leaked to another key")
			}
			require.EqualValues(t, 1, calls.Load(), "unauthorized followup reached upstream")
			if got := invoke(e, key, "/v1/responses", strings.Replace(follow, "call-1", "unknown-tool", 1)); got.Code == 200 {
				require.NotEqualValues(t, 200, got.Code, "orphan tool output accepted")
			}
			require.EqualValues(t, 1, calls.Load(), "invalid tool reached upstream")
			// Make source two cheaper/higher-priority after the first turn. The
			// continuation must remain with the originally selected Key.
			_, err = e.Store.DB.Exec(`UPDATE route_channels SET priority=-10 WHERE token_id=?`, tokens[1])
			require.NoError(t, err)
			got := invoke(e, key, "/v1/responses", follow)
			require.EqualValues(t, 200, got.Code, "%v %v", got.Code, got.Body.String())
			require.True(t, strings.Contains(got.Body.String(), "done"), "%v %v", got.Code, got.Body.String())
			require.False(t, strings.Contains(got.Body.String(), "up-first"), "parent state id not isolated %v", got.Body.String())
			require.True(t, strings.Contains(got.Body.String(), local), "parent state id not isolated %v", got.Body.String())
			require.EqualValues(t, 2, calls.Load(), "wrong attempt count")
			err = e.Store.ToggleAccountToken(ctx, tokens[0], false)
			require.NoError(t, err)
			got = invoke(e, key, "/v1/responses", follow)
			require.NotEqualValues(t, 200, got.Code, "disabled source reused")
			require.EqualValues(t, 2, calls.Load(), "failed over stateful request")
		})
	}
}

func TestResponseBindingExpiryAndCredentialChange(t *testing.T) {
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {}, 1)
	ctx := context.Background()
	cfg, _ := e.Store.RouteGatewaySettings(ctx, route)
	cfg.AllowContinuation = true
	cfg.AllowConversion = true
	e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg)
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	require.NoError(t, err)
	snapshot, err := e.Store.ProtocolSnapshot(ctx, tokens[0])
	require.NoError(t, err)
	now := time.Now()
	v := persistence.ResponseBinding{KeyID: p.ID, RouteID: route.ID, ChannelID: route.Channels[0].ID, TokenID: tokens[0], Model: "actual", UpstreamID: "up", InputBound: 100, Snapshot: snapshot}
	id, err := e.Store.SaveResponseBinding(ctx, v, now)
	require.NoError(t, err)
	_, err = e.Store.ResponseBinding(ctx, id, p.ID, now.Add(time.Hour))
	require.Error(t, err, "expired response accepted")
	sealed, err := e.Store.Vault.Seal("changed", fmt.Sprintf("token:%d", tokens[0]))
	require.NoError(t, err)
	_, err = e.Store.DB.Exec(`UPDATE account_tokens SET credential=? WHERE id=?`, sealed, tokens[0])
	require.NoError(t, err)
	_, err = e.Store.ResponseBinding(ctx, id, p.ID, now)
	require.Error(t, err, "changed key inherited session")
}

func TestContinuationFailuresNeverReplayOrLeaveUsableState(t *testing.T) {
	for _, mode := range []string{"created-only", "changed-id", "null-output", "bad-status", "auth", "rate", "server"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64
			e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch mode {
				case "auth":
					w.WriteHeader(401)
					return
				case "rate":
					w.WriteHeader(429)
					return
				case "server":
					w.WriteHeader(503)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"up\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
				if mode == "created-only" {
					return
				}
				id, status, output := "up", "completed", "[]"
				if mode == "changed-id" {
					id = "different"
				}
				if mode == "null-output" {
					output = "null"
				}
				if mode == "bad-status" {
					status = "in_progress"
				}
				fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"status\":%q,\"output\":%s,\"usage\":{\"input_tokens\":7,\"output_tokens\":2}}}\n\n", id, status, output)
			}, 2)
			ctx := context.Background()
			cfg, _ := e.Store.RouteGatewaySettings(ctx, route)
			cfg.AllowContinuation, cfg.AllowConversion = true, true
			require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
			invoke(e, key, "/v1/responses", `{"model":"public","input":"hi","store":true,"stream":true,"max_output_tokens":20}`)
			require.EqualValues(t, 1, calls.Load(), "stateful request replayed %v", calls.Load())
			var count int
			if err := e.Store.DB.QueryRow(`SELECT COUNT(*) FROM response_bindings`).Scan(&count); err != nil || count != 0 {
				require.NoError(t, err, "failed stream retained state %v %v", count, err)
				require.EqualValues(t, 0, count, "failed stream retained state %v %v", count, err)
			}
			if mode == "changed-id" || mode == "null-output" || mode == "bad-status" {
				var usage string
				if err := e.Store.DB.QueryRow(`SELECT json_extract(data,'$.usage') FROM proxy_attempts ORDER BY rowid DESC LIMIT 1`).Scan(&usage); err != nil || !strings.Contains(usage, `"output":2`) {
					require.NoError(t, err, "terminal usage lost %v %v", usage, err)
					require.True(t, strings.Contains(usage, `"output":2`), "terminal usage lost %v %v", usage, err)
				}
			}
		})
	}
}

func TestContinuationRespectsInitialContextLimitAndLivePermissions(t *testing.T) {
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("rejected request reached upstream") }, 1)
	ctx := context.Background()
	cfg, _ := e.Store.RouteGatewaySettings(ctx, route)
	cfg.AllowContinuation, cfg.AllowConversion, cfg.MaxContextTokens = true, true, 100
	require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
	w := invoke(e, key, "/v1/responses", `{"model":"public","input":"hi","store":true,"max_output_tokens":20}`)
	require.EqualValues(t, 400, w.Code, "%v %v", w.Code, w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), "continuation_context_limit"), "%v %v", w.Code, w.Body.String())
	cfg.MaxContextTokens = 20000000
	routes, err := e.Store.Routes(ctx)
	require.NoError(t, err)
	for _, current := range routes {
		if current.ID == route.ID {
			cfg.Version = current.Version
		}
	}
	require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
	p, _ := e.Store.AuthenticateDownstream(ctx, key)
	snapshot, _ := e.Store.ProtocolSnapshot(ctx, tokens[0])
	id, err := e.Store.SaveResponseBinding(ctx, persistence.ResponseBinding{KeyID: p.ID, RouteID: route.ID, ChannelID: route.Channels[0].ID, TokenID: tokens[0], Model: "actual", UpstreamID: "up", InputBound: 100, Snapshot: snapshot}, time.Now())
	require.NoError(t, err)
	follow := fmt.Sprintf(`{"model":"public","previous_response_id":%q,"input":"next","store":"bad","max_output_tokens":20}`, id)
	if got := invoke(e, key, "/v1/responses", follow); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_store") {
		require.EqualValues(t, 400, got.Code, "%v %v", got.Code, got.Body.String())
		require.True(t, strings.Contains(got.Body.String(), "invalid_store"), "%v %v", got.Code, got.Body.String())
	}
	cfg.AllowContinuation = false
	routes, err = e.Store.Routes(ctx)
	require.NoError(t, err)
	for _, current := range routes {
		if current.ID == route.ID {
			cfg.Version = current.Version
		}
	}
	require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
	if _, err := e.Store.ResponseBinding(ctx, id, p.ID, time.Now()); err == nil {
		require.Error(t, err, "disabled continuation remained usable")
	}
}

func TestResponseBindingsSurviveRestartAndEnforceCapacity(t *testing.T) {
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {}, 1)
	ctx, now := context.Background(), time.Now()
	cfg, err := e.Store.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	cfg.AllowContinuation = true
	err = e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg)
	require.NoError(t, err)
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	require.NoError(t, err)
	snapshot, err := e.Store.ProtocolSnapshot(ctx, tokens[0])
	require.NoError(t, err)
	v := persistence.ResponseBinding{KeyID: p.ID, RouteID: route.ID, ChannelID: route.Channels[0].ID, TokenID: tokens[0], Model: "actual", UpstreamID: "up", InputBound: 100, Snapshot: snapshot}
	id, err := e.Store.SaveResponseBinding(ctx, v, now)
	require.NoError(t, err)
	// Continuation is only supported on automatically generated routes. The
	// generic gateway fixture creates a legacy/manual route, so mark it as a
	// managed fixture before the restart exercises persistence rather than the
	// legacy-route shutdown migration.
	_, err = e.Store.DB.ExecContext(ctx, `UPDATE routes SET managed=1 WHERE id=?`, route.ID)
	require.NoError(t, err)
	var path string
	err = e.Store.DB.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path)
	require.NoError(t, err)
	vault := e.Store.Vault
	err = e.Store.DB.Close()
	require.NoError(t, err)
	s, err := persistence.Open(path, vault)
	require.NoError(t, err)
	defer s.DB.Close()
	_, err = s.ResponseBinding(ctx, id, p.ID, now)
	require.NoError(t, err, "restart lost valid state %v", err)
	_, err = s.ResponseBinding(ctx, id, p.ID+100, now)
	require.Error(t, err, "restart lost key isolation")
	_, err = s.DB.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<999) INSERT INTO response_bindings SELECT id||n,key_id,route_id,channel_id,token_id,model,upstream_id,credential,endpoint,tool_ids,input_bound,expires_at,created_at,ready,base_url FROM response_bindings CROSS JOIN seq WHERE id=?`, id)
	require.NoError(t, err)
	_, err = s.SaveResponseBinding(ctx, v, now)
	require.Error(t, err, "per-key capacity exceeded")
	_, err = s.ResponseBinding(ctx, id, p.ID, now)
	require.NoError(t, err, "capacity pressure evicted active session %v", err)
	_, err = s.DB.Exec(`UPDATE response_bindings SET expires_at=?`, now.Unix())
	require.NoError(t, err)
	_, err = s.SaveResponseBinding(ctx, v, now)
	require.NoError(t, err, "expired capacity not reclaimed %v", err)
	var count int
	err = s.DB.QueryRow(`SELECT COUNT(*) FROM response_bindings`).Scan(&count)
	require.NoError(t, err, "%v %v", count, err)
	require.EqualValues(t, 1, count, "%v %v", count, err)
}
