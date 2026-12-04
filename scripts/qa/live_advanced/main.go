package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

func main() {
	db, err := sql.Open("sqlite", "file:data/modelharbor.db?mode=ro")
	if err != nil {
		panic("database unavailable")
	}
	defer db.Close()
	raw, _ := os.ReadFile("data/master.key")
	master, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	vault, _ := secure.New(master)
	results := []map[string]any{}
	save := func(r map[string]any) {
		results = append(results, r)
		b, _ := json.MarshalIndent(results, "", "  ")
		os.WriteFile(".tmp/live-acceptance-20261204/advanced-results.json", b, 0600)
		fmt.Println(r)
	}
	for _, id := range []int64{1, 2, 4, 5, 6} {
		var cipher, options string
		var site domain.Site
		if err = db.QueryRow(`SELECT t.credential,s.base_url,s.platform,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, id).Scan(&cipher, &site.BaseURL, &site.Platform, &options); err != nil {
			continue
		}
		json.Unmarshal([]byte(options), &site.SiteOptions)
		key, e := vault.Open(cipher, fmt.Sprintf("token:%d", id))
		if e != nil {
			continue
		}
		base, e := platform.InferenceBase(site)
		if e != nil {
			continue
		}
		client := platform.SiteClient(site, gateway.NewHTTPClient())
		model := "gpt-6.1-sol"
		if id == 2 || id == 4 || id == 5 {
			model = "deepseek-v4.1-flash"
		}
		call := func(name, path string, p map[string]any) (map[string]any, map[string]json.RawMessage) {
			b, _ := json.Marshal(p)
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "POST", base+path, bytes.NewReader(b))
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", "application/json")
			start := time.Now()
			res, err := client.Do(req)
			r := map[string]any{"tokenId": id, "model": model, "case": name, "durationMs": time.Since(start).Milliseconds()}
			v := map[string]json.RawMessage{}
			if err != nil {
				r["status"] = "transport_error"
				return r, v
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
			r["http"] = res.StatusCode
			r["bytes"] = len(body)
			json.Unmarshal(body, &v)
			r["status"] = "failed"
			if res.StatusCode == 200 {
				r["status"] = "http_success"
			}
			return r, v
		}
		marker := fmt.Sprintf("SYNTHETIC-PROJECT-%d-ALPHA", id)
		r, v := call("native_responses_continuation_start", "/v1/responses", map[string]any{"model": model, "input": "Remember the project marker " + marker + ". We have 52 synthetic inventory items and reserve 17. Briefly acknowledge the marker and available count.", "max_output_tokens": 512, "store": true})
		var parent string
		json.Unmarshal(v["id"], &parent)
		r["id_present"] = parent != ""
		save(r)
		if parent != "" {
			r, v = call("native_responses_continuation_followup", "/v1/responses", map[string]any{"model": model, "previous_response_id": parent, "input": "What was the project marker and how many inventory items are unreserved? Do not invent another marker.", "max_output_tokens": 512, "store": true})
			s := string(v["output"])
			r["context_retained"] = strings.Contains(s, marker)
			r["correct_35"] = strings.Contains(s, "35")
			save(r)
		}
		r, v = call("native_reasoning", "/v1/chat/completions", map[string]any{"model": model, "messages": []any{map[string]string{"role": "user", "content": "A service retries payments with a different idempotency key on each retry. Explain the failure mode and a safe design. Provide a concise final checklist."}}, "max_tokens": 1024, "reasoning_effort": "low"})
		var choices []struct {
			Message map[string]json.RawMessage `json:"message"`
		}
		json.Unmarshal(v["choices"], &choices)
		observed := false
		content := false
		if len(choices) > 0 {
			observed = len(choices[0].Message["reasoning_content"]) > 2 || len(choices[0].Message["reasoning"]) > 2
			content = len(choices[0].Message["content"]) > 2
		}
		r["reasoning_observed"] = observed
		r["answer_observed"] = content
		save(r)
		// Real cancellation sends no state-changing tool calls; close after first bytes.
		ctx, cancel := context.WithCancel(context.Background())
		b, _ := json.Marshal(map[string]any{"model": model, "messages": []any{map[string]string{"role": "user", "content": "Write a numbered 30-step synthetic deployment checklist, one sentence per step."}}, "max_tokens": 1536, "stream": true})
		req, _ := http.NewRequestWithContext(ctx, "POST", base+"/v1/chat/completions", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		start := time.Now()
		res, err := client.Do(req)
		r = map[string]any{"tokenId": id, "model": model, "case": "stream_cancel", "status": "transport_error"}
		if err == nil {
			buf := make([]byte, 1024)
			n, _ := res.Body.Read(buf)
			cancel()
			res.Body.Close()
			r["http"] = res.StatusCode
			r["received_before_cancel"] = n
			r["status"] = "client_cancelled"
			r["cancel_durationMs"] = time.Since(start).Milliseconds()
		} else {
			cancel()
		}
		save(r)
		client.CloseIdleConnections()
	}
}
