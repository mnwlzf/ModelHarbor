// Live synthetic-only differential tool test. No management writes or credential/URL logging.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/platform"
	"modelharbor/internal/protocol"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

const model = "deepseek-v4.1-flash"
const output = ".tmp/live-acceptance-20261204/tool-repro.json"

type obj = map[string]any

func raw(v any) map[string]json.RawMessage {
	b, _ := json.Marshal(v)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	return m
}
func text(v any) string { s, _ := v.(string); return s }
func object(v any) obj  { m, _ := v.(map[string]any); return m }
func list(v any) []any  { a, _ := v.([]any); return a }
func safe(s, key, base string) string {
	if strings.Contains(s, key) || strings.Contains(s, base) || strings.Contains(s, "://") {
		return "[redacted unexpected sensitive content]"
	}
	r := []rune(s)
	if len(r) > 600 {
		s = string(r[:600]) + "…"
	}
	return s
}

type capture struct {
	next     http.RoundTripper
	response []byte
	http     int
}

func (c *capture) CloseIdleConnections() {
	if closer, ok := c.next.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := c.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	c.http = res.StatusCode
	b, e := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	_ = res.Body.Close()
	if e != nil {
		return nil, e
	}
	c.response = b
	res.Body = io.NopCloser(bytes.NewReader(b))
	return res, nil
}
func shape(p map[string]json.RawMessage) obj {
	var v obj
	b, _ := json.Marshal(p)
	_ = json.Unmarshal(b, &v)
	rows := []any{}
	for _, m := range list(v["messages"]) {
		x := object(m)
		z := obj{"role": x["role"]}
		if _, ok := x["content"].(string); ok {
			z["content_type"] = "string"
		} else {
			kinds := []any{}
			for _, c := range list(x["content"]) {
				block := object(c)
				a := obj{"type": block["type"]}
				if block["type"] == "tool_result" {
					a["synthetic_result_preserved"] = block["content"] == "{\"stock\":37,\"reserved\":9}"
					a["tool_use_id_present"] = text(block["tool_use_id"]) != ""
				}
				if block["type"] == "tool_use" {
					a["name"] = block["name"]
					a["input"] = block["input"]
				}
				kinds = append(kinds, a)
			}
			z["blocks"] = kinds
		}
		z["chat_tool_calls"] = len(list(x["tool_calls"]))
		z["chat_tool_call_id_present"] = text(x["tool_call_id"]) != ""
		if x["role"] == "tool" {
			z["synthetic_result_preserved"] = x["content"] == "{\"stock\":37,\"reserved\":9}"
		}
		rows = append(rows, z)
	}
	toolShapes := []any{}
	for _, t := range list(v["tools"]) {
		x := object(t)
		toolShapes = append(toolShapes, obj{"native_name_present": text(x["name"]) != "", "chat_function_present": x["function"] != nil, "input_schema_present": x["input_schema"] != nil})
	}
	return obj{"messages": rows, "tools": toolShapes, "max_tokens": v["max_tokens"]}
}
func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	db, e := sql.Open("sqlite", "file:data/modelharbor.db?mode=ro")
	if e != nil {
		panic("read-only DB unavailable")
	}
	defer db.Close()
	b, e := os.ReadFile("data/master.key")
	if e != nil {
		panic("vault unavailable")
	}
	master, e := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if e != nil {
		panic("vault decode failed")
	}
	vault, e := secure.New(master)
	if e != nil {
		panic("vault init failed")
	}
	results := []obj{}
	save := func(r obj) {
		results = append(results, r)
		b, _ := json.MarshalIndent(results, "", "  ")
		if os.WriteFile(output, b, 0600) != nil {
			panic("report write failed")
		}
		fmt.Printf("key=%v case=%v turn=%v http=%v status=%v correct28=%v\n", r["key"], r["case"], r["turn"], r["http"], r["status"], r["correct_28"])
	}
	for _, id := range []int64{2, 4} {
		var site domain.Site
		var cipher, options string
		if db.QueryRow(`SELECT t.credential,s.base_url,s.platform,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, id).Scan(&cipher, &site.BaseURL, &site.Platform, &options) != nil {
			panic("source lookup failed")
		}
		_ = json.Unmarshal([]byte(options), &site.SiteOptions)
		key, e := vault.Open(cipher, fmt.Sprintf("token:%d", id))
		if e != nil {
			panic("vault open failed")
		}
		base, e := platform.InferenceBase(site)
		if e != nil {
			panic("base configuration invalid")
		}
		for _, converted := range []bool{false, true} {
			name := "legacy_direct_relay_unconverted"
			if converted {
				name = "production_prepared_messages"
			}
			p := raw(obj{"model": model, "max_tokens": 768, "stream": false, "messages": []any{obj{"role": "user", "content": "Use get_stock to retrieve stock for SKU-ALPHA. Do not guess stock. After the tool result, calculate stock minus reserved and answer with the exact available count."}}, "tools": []any{obj{"type": "function", "function": obj{"name": "get_stock", "description": "Read synthetic inventory stock", "parameters": obj{"type": "object", "properties": obj{"sku": obj{"type": "string"}}, "required": []string{"sku"}, "additionalProperties": false}}}}})
			for turn := 1; turn <= 2; turn++ {
				send := platform.ApplyParamOverride(p, site.SiteOptions)
				r := obj{"key": id, "model": model, "case": name, "turn": turn, "client_protocol": "chat", "upstream_protocol": "messages"}
				if converted {
					prepared, err := protocol.PrepareRequest("chat", send)
					if err != nil {
						r["status"] = "prepare_failed"
						save(r)
						break
					}
					send, err = prepared.Body("messages")
					if err != nil {
						r["status"] = "convert_failed"
						save(r)
						break
					}
				}
				r["request_shape"] = shape(send)
				client := platform.SiteClient(site, gateway.NewHTTPClient())
				cap := &capture{next: client.Transport}
				client.Transport = cap
				ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
				w := httptest.NewRecorder()
				start := time.Now()
				result := gateway.Relay(ctx, client, w, base, key, "chat", model, send, false, "messages")
				cancel()
				client.CloseIdleConnections()
				r["http"] = result.HTTPStatus
				r["code"] = result.Code
				r["status"] = result.Status
				r["duration_ms"] = time.Since(start).Milliseconds()
				var native obj
				_ = json.Unmarshal(cap.response, &native)
				nativeText := ""
				nativeKinds := []any{}
				for _, item := range list(native["content"]) {
					block := object(item)
					nativeKinds = append(nativeKinds, block["type"])
					if block["type"] == "text" {
						nativeText += text(block["text"])
					}
				}
				r["upstream_content_block_types"] = nativeKinds
				r["upstream_stop_reason"] = native["stop_reason"]
				r["synthetic_upstream_text_excerpt"] = safe(nativeText, key, base)
				var chat obj
				_ = json.Unmarshal(w.Body.Bytes(), &chat)
				choices := list(chat["choices"])
				if len(choices) == 0 {
					save(r)
					break
				}
				ch := object(choices[0])
				message := object(ch["message"])
				answer := text(message["content"])
				r["finish_reason"] = ch["finish_reason"]
				r["synthetic_chat_text_excerpt"] = safe(answer, key, base)
				r["correct_28"] = strings.Contains(answer, "28")
				r["upstream_text_equals_chat_text"] = nativeText == answer
				calls := list(message["tool_calls"])
				r["tool_call_count"] = len(calls)
				args := []any{}
				for _, c := range calls {
					f := object(object(c)["function"])
					a := text(f["arguments"])
					if a != "{\"sku\":\"SKU-ALPHA\"}" {
						var x obj
						if json.Unmarshal([]byte(a), &x) == nil && x["sku"] == "SKU-ALPHA" && len(x) == 1 {
							a = "{\"sku\":\"SKU-ALPHA\"}"
						} else {
							a = "[redacted non-synthetic arguments]"
						}
					}
					args = append(args, obj{"name": safe(text(f["name"]), key, base), "arguments": a})
				}
				r["tool_args"] = args
				save(r)
				if turn == 2 || len(calls) == 0 || text(object(object(calls[0])["function"])["name"]) != "get_stock" {
					break
				}
				var history []any
				_ = json.Unmarshal(p["messages"], &history)
				history = append(history, message, obj{"role": "tool", "tool_call_id": object(calls[0])["id"], "content": "{\"stock\":37,\"reserved\":9}"})
				p["messages"], _ = json.Marshal(history)
			}
		}
	}
}
