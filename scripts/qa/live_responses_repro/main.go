// Synthetic live probe: read-only DB/vault, bounded upstream calls, structure-only evidence.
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
	"sort"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/platform"
	"modelharbor/internal/protocol"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

type obj = map[string]any

const report = ".tmp/live-acceptance-20261204/responses-repro.json"

func raw(v any) map[string]json.RawMessage {
	b, _ := json.Marshal(v)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	return m
}
func str(v any) string { s, _ := v.(string); return s }
func safeType(v any) string {
	s := str(v)
	if len(s) == 0 || len(s) > 80 {
		return "[nonstandard]"
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-", c)) {
			return "[nonstandard]"
		}
	}
	return s
}
func kind(v any) string {
	if v == nil {
		return "null"
	}
	switch v.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	}
	return "other"
}
func describe(b []byte, ct string) obj {
	r := obj{"content_type": strings.Split(ct, ";")[0], "raw_size": len(b)}
	trim := bytes.TrimSpace(b)
	if bytes.HasPrefix(trim, []byte("event:")) || bytes.HasPrefix(trim, []byte("data:")) {
		r["wire_format"] = "SSE"
		seen := map[string]bool{}
		events := []string{}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "event:") {
				t := safeType(strings.TrimSpace(strings.TrimPrefix(line, "event:")))
				if !seen[t] {
					seen[t] = true
					events = append(events, t)
				}
			}
		}
		r["event_types"] = events
		return r
	}
	var v obj
	if json.Unmarshal(b, &v) != nil || v == nil {
		r["wire_format"] = "other"
		return r
	}
	r["wire_format"] = "JSON"
	keys := []string{}
	for k := range v {
		keys = append(keys, safeType(k))
	}
	sort.Strings(keys)
	r["top_level_keys"] = keys
	for _, k := range []string{"object", "status"} {
		if s, ok := v[k].(string); ok {
			r[k] = safeType(s)
		}
	}
	if err, ok := v["error"]; ok {
		r["error_value_kind"] = kind(err)
		if m, ok := err.(map[string]any); ok {
			for _, k := range []string{"type", "code"} {
				if x, ok := m[k]; ok {
					if s, ok := x.(string); ok {
						r["error_"+k] = safeType(s)
					} else {
						r["error_"+k+"_kind"] = kind(x)
					}
				}
			}
		}
	}
	types := []string{}
	if items, ok := v["output"].([]any); ok {
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				types = append(types, safeType(m["type"]))
			}
		}
	}
	r["output_item_types"] = types
	return r
}

type replay struct {
	body   []byte
	header http.Header
	status int
}

func (r replay) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: r.status, Header: r.header.Clone(), Body: io.NopCloser(bytes.NewReader(r.body))}, nil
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
		if os.WriteFile(report, b, 0600) != nil {
			panic("report write failed")
		}
		fmt.Printf("key=%v case=%v http=%v wire=%v\n", r["key"], r["case"], r["http"], r["native"])
	}
	for _, id := range []int64{1, 6, 2} {
		var site domain.Site
		var cipher, options string
		if db.QueryRow(`SELECT t.credential,s.base_url,s.platform,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, id).Scan(&cipher, &site.BaseURL, &site.Platform, &options) != nil {
			panic("source lookup failed")
		}
		if json.Unmarshal([]byte(options), &site.SiteOptions) != nil {
			panic("site options invalid")
		}
		key, e := vault.Open(cipher, fmt.Sprintf("token:%d", id))
		if e != nil {
			panic("vault open failed")
		}
		base, e := platform.InferenceBase(site)
		if e != nil {
			panic("base invalid")
		}
		client := platform.SiteClient(site, gateway.NewHTTPClient())
		call := func(name, model string, p map[string]json.RawMessage) (obj, []byte, http.Header, int) {
			payload, _ := json.Marshal(p)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
			defer cancel()
			req, e := http.NewRequestWithContext(ctx, "POST", base+"/v1/responses", bytes.NewReader(payload))
			if e != nil {
				panic("request invalid")
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
			r := obj{"key": id, "case": name, "model": model, "stream": false, "upstream_protocol": "responses"}
			start := time.Now()
			res, e := client.Do(req)
			if e != nil {
				r["transport_error"] = true
				return r, nil, nil, 0
			}
			defer res.Body.Close()
			body, e := io.ReadAll(io.LimitReader(res.Body, 32*1024*1024+1))
			r["duration_ms"] = time.Since(start).Milliseconds()
			r["http"] = res.StatusCode
			r["read_ok"] = e == nil && len(body) <= 32*1024*1024
			r["native"] = describe(body, res.Header.Get("Content-Type"))
			return r, body, res.Header, res.StatusCode
		}
		if id == 1 || id == 6 {
			model := "gpt-6.1-sol"
			p := raw(obj{"model": model, "stream": false, "max_tokens": 256, "messages": []any{obj{"role": "user", "content": "Synthetic acceptance check. Reply with the single word READY."}}})
			p = platform.ApplyParamOverride(p, site.SiteOptions)
			prepared, e := protocol.PrepareRequest("chat", p)
			if e != nil {
				panic("prepare failed")
			}
			send, e := prepared.Body("responses")
			if e != nil {
				panic("request conversion failed")
			}
			r, body, headers, status := call("prepared_chat_to_native_responses", model, send)
			if status != 0 {
				for _, clientProtocol := range []string{"responses", "chat"} {
					w := httptest.NewRecorder()
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					rr := gateway.Relay(ctx, &http.Client{Transport: replay{body, headers, status}}, w, "http://synthetic.invalid", "synthetic", clientProtocol, model, send, false, "responses")
					cancel()
					r["offline_relay_"+clientProtocol] = obj{"status": rr.Status, "code": rr.Code, "committed": rr.Committed}
					if clientProtocol == "chat" {
						delete(w.Header(), "Authorization")
					}
				}
			}
			save(r)
		} else {
			model := "deepseek-v4.1-flash"
			marker := "SYNTHETIC-PROJECT-2-ALPHA"
			input := func(text string) []any {
				return []any{obj{"type": "message", "role": "user", "content": []any{obj{"type": "input_text", "text": text}}}}
			}
			p := raw(obj{"model": model, "stream": false, "input": input("Remember project marker " + marker + ". Synthetic inventory has 52 items and 17 reserved. Briefly acknowledge marker and unreserved count."), "max_output_tokens": 1024, "store": true})
			// Validate native request semantics without converting native input to chat.
			prepared, e := protocol.PrepareRequest("responses", p)
			if e != nil {
				panic("native prepare failed")
			}
			send, e := prepared.Body("responses")
			if e != nil {
				panic("native body failed")
			}
			r, body, _, status := call("native_responses_structured_input_start", model, send)
			var v obj
			_ = json.Unmarshal(body, &v)
			parent := str(v["id"])
			r["id_present"] = parent != ""
			r["native_input_shape"] = "message/user/content:input_text"
			save(r)
			if status == 200 && v["object"] == "response" && v["status"] == "completed" && parent != "" {
				p = raw(obj{"model": model, "stream": false, "previous_response_id": parent, "input": input("What was the project marker and how many inventory items are unreserved?"), "max_output_tokens": 1024, "store": true})
				r, body, _, _ = call("native_responses_structured_input_followup", model, p)
				_ = json.Unmarshal(body, &v)
				content := []string{}
				if items, ok := v["output"].([]any); ok {
					for _, item := range items {
						if m, ok := item.(map[string]any); ok {
							if blocks, ok := m["content"].([]any); ok {
								for _, block := range blocks {
									if c, ok := block.(map[string]any); ok && c["type"] == "output_text" {
										content = append(content, str(c["text"]))
									}
								}
							}
						}
					}
				}
				s := strings.Join(content, "\n")
				r["context_marker_retained"] = strings.Contains(s, marker)
				r["correct_35"] = strings.Contains(s, "35")
				r["output_text_present"] = s != ""
				save(r)
			}
		}
		client.CloseIdleConnections()
	}
}
