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
			if err := e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg); err != nil {
				t.Fatal(err)
			}
			body := fmt.Sprintf(`{"model":"public","input":"hi","max_output_tokens":20,"store":true,"stream":%t}`, stream)
			w := invoke(e, key, "/v1/responses", body)
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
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
							if local != "" && local != event.Response.ID {
								t.Fatal("stream id changed")
							}
							local = event.Response.ID
						}
					}
				}
			}
			if !strings.HasPrefix(local, "resp_mh_") || strings.Contains(w.Body.String(), "up-first") {
				t.Fatal("upstream id exposed", w.Body.String())
			}
			_, other, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "other", RouteIDs: []int64{route.ID}, MaxRpm: 100, MaxInflight: 2})
			if err != nil {
				t.Fatal(err)
			}
			follow := fmt.Sprintf(`{"model":"public","previous_response_id":%q,"input":[{"type":"function_call_output","call_id":"call-1","output":"result"}],"max_output_tokens":20,"stream":%t}`, local, stream)
			if got := invoke(e, other, "/v1/responses", follow); got.Code == 200 {
				t.Fatal("state leaked to another key")
			}
			if calls.Load() != 1 {
				t.Fatal("unauthorized followup reached upstream")
			}
			if got := invoke(e, key, "/v1/responses", strings.Replace(follow, "call-1", "unknown-tool", 1)); got.Code == 200 {
				t.Fatal("orphan tool output accepted")
			}
			if calls.Load() != 1 {
				t.Fatal("invalid tool reached upstream")
			}
			// Make source two cheaper/higher-priority after the first turn. The
			// continuation must remain with the originally selected Key.
			_, err = e.Store.DB.Exec(`UPDATE route_channels SET priority=-10 WHERE token_id=?`, tokens[1])
			if err != nil {
				t.Fatal(err)
			}
			got := invoke(e, key, "/v1/responses", follow)
			if got.Code != 200 || !strings.Contains(got.Body.String(), "done") {
				t.Fatal(got.Code, got.Body.String())
			}
			if strings.Contains(got.Body.String(), "up-first") || !strings.Contains(got.Body.String(), local) {
				t.Fatal("parent state id not isolated", got.Body.String())
			}
			if calls.Load() != 2 {
				t.Fatal("wrong attempt count")
			}
			if err = e.Store.ToggleAccountToken(ctx, tokens[0], false); err != nil {
				t.Fatal(err)
			}
			if got = invoke(e, key, "/v1/responses", follow); got.Code == 200 {
				t.Fatal("disabled source reused")
			}
			if calls.Load() != 2 {
				t.Fatal("failed over stateful request")
			}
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
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := e.Store.ProtocolSnapshot(ctx, tokens[0])
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	v := persistence.ResponseBinding{KeyID: p.ID, RouteID: route.ID, ChannelID: route.Channels[0].ID, TokenID: tokens[0], Model: "actual", UpstreamID: "up", InputBound: 100, Snapshot: snapshot}
	id, err := e.Store.SaveResponseBinding(ctx, v, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Store.ResponseBinding(ctx, id, p.ID, now.Add(time.Hour)); err == nil {
		t.Fatal("expired response accepted")
	}
	sealed, err := e.Store.Vault.Seal("changed", fmt.Sprintf("token:%d", tokens[0]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Store.DB.Exec(`UPDATE account_tokens SET credential=? WHERE id=?`, sealed, tokens[0]); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Store.ResponseBinding(ctx, id, p.ID, now); err == nil {
		t.Fatal("changed key inherited session")
	}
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
			if err := e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg); err != nil {
				t.Fatal(err)
			}
			invoke(e, key, "/v1/responses", `{"model":"public","input":"hi","store":true,"stream":true,"max_output_tokens":20}`)
			if calls.Load() != 1 {
				t.Fatal("stateful request replayed", calls.Load())
			}
			var count int
			if err := e.Store.DB.QueryRow(`SELECT COUNT(*) FROM response_bindings`).Scan(&count); err != nil || count != 0 {
				t.Fatal("failed stream retained state", count, err)
			}
			if mode == "changed-id" || mode == "null-output" || mode == "bad-status" {
				var usage string
				if err := e.Store.DB.QueryRow(`SELECT json_extract(data,'$.usage') FROM proxy_attempts ORDER BY rowid DESC LIMIT 1`).Scan(&usage); err != nil || !strings.Contains(usage, `"output":2`) {
					t.Fatal("terminal usage lost", usage, err)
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
	if err := e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg); err != nil {
		t.Fatal(err)
	}
	w := invoke(e, key, "/v1/responses", `{"model":"public","input":"hi","store":true,"max_output_tokens":20}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "continuation_context_limit") {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg.MaxContextTokens = 20000000
	routes, err := e.Store.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range routes {
		if current.ID == route.ID {
			cfg.Version = current.Version
		}
	}
	if err := e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg); err != nil {
		t.Fatal(err)
	}
	p, _ := e.Store.AuthenticateDownstream(ctx, key)
	snapshot, _ := e.Store.ProtocolSnapshot(ctx, tokens[0])
	id, err := e.Store.SaveResponseBinding(ctx, persistence.ResponseBinding{KeyID: p.ID, RouteID: route.ID, ChannelID: route.Channels[0].ID, TokenID: tokens[0], Model: "actual", UpstreamID: "up", InputBound: 100, Snapshot: snapshot}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	follow := fmt.Sprintf(`{"model":"public","previous_response_id":%q,"input":"next","store":"bad","max_output_tokens":20}`, id)
	if got := invoke(e, key, "/v1/responses", follow); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_store") {
		t.Fatal(got.Code, got.Body.String())
	}
	cfg.AllowContinuation = false
	routes, err = e.Store.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range routes {
		if current.ID == route.ID {
			cfg.Version = current.Version
		}
	}
	if err := e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.ResponseBinding(ctx, id, p.ID, time.Now()); err == nil {
		t.Fatal("disabled continuation remained usable")
	}
}

func TestResponseBindingsSurviveRestartAndEnforceCapacity(t *testing.T) {
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {}, 1)
	ctx, now := context.Background(), time.Now()
	cfg, err := e.Store.RouteGatewaySettings(ctx, route)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowContinuation = true
	if err = e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg); err != nil {
		t.Fatal(err)
	}
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := e.Store.ProtocolSnapshot(ctx, tokens[0])
	if err != nil {
		t.Fatal(err)
	}
	v := persistence.ResponseBinding{KeyID: p.ID, RouteID: route.ID, ChannelID: route.Channels[0].ID, TokenID: tokens[0], Model: "actual", UpstreamID: "up", InputBound: 100, Snapshot: snapshot}
	id, err := e.Store.SaveResponseBinding(ctx, v, now)
	if err != nil {
		t.Fatal(err)
	}
	// Continuation is only supported on automatically generated routes. The
	// generic gateway fixture creates a legacy/manual route, so mark it as a
	// managed fixture before the restart exercises persistence rather than the
	// legacy-route shutdown migration.
	if _, err = e.Store.DB.ExecContext(ctx, `UPDATE routes SET managed=1 WHERE id=?`, route.ID); err != nil {
		t.Fatal(err)
	}
	var path string
	if err = e.Store.DB.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	vault := e.Store.Vault
	if err = e.Store.DB.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := persistence.Open(path, vault)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	if _, err = s.ResponseBinding(ctx, id, p.ID, now); err != nil {
		t.Fatal("restart lost valid state", err)
	}
	if _, err = s.ResponseBinding(ctx, id, p.ID+100, now); err == nil {
		t.Fatal("restart lost key isolation")
	}
	_, err = s.DB.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<999) INSERT INTO response_bindings SELECT id||n,key_id,route_id,channel_id,token_id,model,upstream_id,credential,endpoint,tool_ids,input_bound,expires_at,created_at,ready,base_url FROM response_bindings CROSS JOIN seq WHERE id=?`, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveResponseBinding(ctx, v, now); err == nil {
		t.Fatal("per-key capacity exceeded")
	}
	if _, err = s.ResponseBinding(ctx, id, p.ID, now); err != nil {
		t.Fatal("capacity pressure evicted active session", err)
	}
	if _, err = s.DB.Exec(`UPDATE response_bindings SET expires_at=?`, now.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveResponseBinding(ctx, v, now); err != nil {
		t.Fatal("expired capacity not reclaimed", err)
	}
	var count int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM response_bindings`).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
