package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/gateway"
	"modelharbor/internal/platform"
	"modelharbor/internal/protocol"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

type Source struct {
	ID, AccountID, SiteID    int64
	Name, Account, Site, Key string
	Config                   domain.Site
	Models                   []string
}
type Result struct {
	ID       string          `json:"id"`
	Token    int64           `json:"tokenId"`
	Account  int64           `json:"accountId"`
	Site     int64           `json:"siteId"`
	Model    string          `json:"model"`
	Protocol string          `json:"upstreamProtocol"`
	Case     string          `json:"case"`
	Status   string          `json:"status"`
	HTTP     int             `json:"http"`
	Code     string          `json:"code"`
	Duration int64           `json:"durationMs"`
	TTFT     *int64          `json:"ttftMs"`
	Bytes    int             `json:"bytes"`
	Usage    domain.Usage    `json:"usage"`
	Checks   map[string]bool `json:"checks"`
	Error    string          `json:"error,omitempty"`
}

var mu sync.Mutex
var results []Result
var out string

func save(r Result) {
	mu.Lock()
	defer mu.Unlock()
	results = append(results, r)
	raw, _ := json.MarshalIndent(results, "", "  ")
	os.WriteFile(out, raw, 0600)
	fmt.Printf("%s key=%d model=%s protocol=%s case=%s http=%d status=%s checks=%v\n", r.ID, r.Token, r.Model, r.Protocol, r.Case, r.HTTP, r.Status, r.Checks)
}
func payload(model, text string, stream bool) map[string]json.RawMessage {
	m := map[string]any{"model": model, "max_tokens": 768, "stream": stream, "messages": []any{map[string]any{"role": "user", "content": text}}}
	raw, _ := json.Marshal(m)
	var v map[string]json.RawMessage
	json.Unmarshal(raw, &v)
	return v
}
func request(s Source, model, target, name string, p map[string]json.RawMessage, stream bool) (Result, []byte) {
	begin := time.Now()
	base, err := platform.InferenceBase(s.Config)
	r := Result{ID: fmt.Sprintf("K%d-%s-%s-%d", s.ID, target, name, begin.UnixMilli()), Token: s.ID, Account: s.AccountID, Site: s.SiteID, Model: model, Protocol: target, Case: name, Checks: map[string]bool{}}
	if err != nil {
		r.Status = "blocked"
		r.Code = "endpoint_configuration"
		return r, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	client := platform.SiteClient(s.Config, gateway.NewHTTPClient())
	defer client.CloseIdleConnections()
	w := httptest.NewRecorder()
	prepared, prepareErr := protocol.PrepareRequest("chat", p)
	if prepareErr != nil {
		r.Status = "test_invalid_request"
		r.Code = "prepare_failed"
		return r, nil
	}
	converted, convertErr := prepared.Body(target)
	if convertErr != nil {
		r.Status = "conversion_unsupported"
		r.Code = "request_conversion_failed"
		return r, nil
	}
	res := gateway.Relay(ctx, client, w, base, s.Key, "chat", model, platform.ApplyParamOverride(converted, s.Config.SiteOptions), stream, target)
	body := w.Body.Bytes()
	r.Status = res.Status
	r.HTTP = res.HTTPStatus
	r.Code = res.Code
	r.Duration = time.Since(begin).Milliseconds()
	r.TTFT = res.TTFTMs
	r.Bytes = len(body)
	r.Usage = res.Usage
	r.Checks["transport_and_contract"] = res.Status == "succeeded"
	r.Checks["nonempty"] = len(body) > 0
	return r, body
}
func content(body []byte) string {
	var v struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	json.Unmarshal(body, &v)
	if len(v.Choices) > 0 {
		return v.Choices[0].Message.Content
	}
	return ""
}
func run(s Source) {
	if len(os.Args) > 2 && os.Args[2] == "deep" {
		runDeep(s)
		return
	}
	// Every currently enabled catalog model receives a real programming task via Chat.
	for _, m := range s.Models {
		if len(os.Args) > 2 && os.Args[2] == "protocols" {
			break
		}
		r, b := request(s, m, "chat", "coding", payload(m, "Review this Python function for correctness: def avg(xs): return sum(xs)//len(xs). Explain two bugs, then provide a corrected function with empty-input handling and three test cases. Keep it concise but include runnable code.", false), false)
		if r.Status == "succeeded" {
			text := content(b)
			r.Checks["code_present"] = strings.Contains(text, "def ")
			r.Checks["handles_empty"] = strings.Contains(strings.ToLower(text), "empty") || strings.Contains(text, "if not") || strings.Contains(text, "len(")
		}
		save(r)
	}
	if len(s.Models) == 0 {
		return
	}
	m := s.Models[0]
	for _, v := range s.Models {
		if v == "deepseek-v4.1-flash" || v == "gpt-6.1-sol" {
			m = v
		}
	}
	for _, target := range []string{"chat", "messages", "responses"} {
		p := payload(m, "We are planning a synthetic warehouse. Item A needs 3 bolts and item B needs 5 bolts. Order: 7 A and 4 B. Return a JSON object with total_bolts and explanation. No markdown.", false)
		r, b := request(s, m, target, "structured", p, false)
		if r.Status == "succeeded" {
			var answer map[string]any
			err := json.Unmarshal([]byte(strings.TrimSpace(content(b))), &answer)
			r.Checks["valid_json"] = err == nil
			r.Checks["correct_total_41"] = answer["total_bolts"] == float64(41)
		}
		save(r)
		p = payload(m, "Remember the project codename ORCHID-4821. Now explain in three numbered points how to safely retry a payment request without charging twice. End with the codename.", true)
		r, b = request(s, m, target, "streaming", p, true)
		r.Checks["sse_events"] = bytes.Contains(b, []byte("data:"))
		r.Checks["terminal"] = bytes.Contains(b, []byte("[DONE]"))
		save(r)
		p = payload(m, "Use get_stock to retrieve stock for SKU-ALPHA. Do not guess stock. After the tool result, calculate stock minus reserved and answer with the exact available count.", false)
		tools, _ := json.Marshal([]any{map[string]any{"type": "function", "function": map[string]any{"name": "get_stock", "description": "Read synthetic inventory stock", "parameters": map[string]any{"type": "object", "properties": map[string]any{"sku": map[string]any{"type": "string"}}, "required": []string{"sku"}, "additionalProperties": false}}}})
		p["tools"] = tools
		r, b = request(s, m, target, "tool_call", p, false)
		var v struct {
			Choices []struct {
				Message map[string]json.RawMessage `json:"message"`
			} `json:"choices"`
		}
		json.Unmarshal(b, &v)
		var tc []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		}
		if len(v.Choices) > 0 {
			json.Unmarshal(v.Choices[0].Message["tool_calls"], &tc)
		}
		r.Checks["tool_observed"] = len(tc) > 0 && tc[0].Function.Name == "get_stock"
		save(r)
		if r.Status == "succeeded" && r.Checks["tool_observed"] {
			var user []any
			json.Unmarshal(p["messages"], &user)
			user = append(user, v.Choices[0].Message, map[string]any{"role": "tool", "tool_call_id": tc[0].ID, "content": "{\"stock\":37,\"reserved\":9}"})
			p["messages"], _ = json.Marshal(user)
			r, b = request(s, m, target, "tool_roundtrip", p, false)
			r.Checks["correct_available_28"] = strings.Contains(content(b), "28")
			save(r)
		}
		p = payload(m, "Second turn: what was the codename and how many items remain after removing 17 from 52? Return only codename and number.", false)
		p["messages"], _ = json.Marshal([]any{map[string]string{"role": "user", "content": "Project codename is ORCHID-4821; initial inventory 52."}, map[string]string{"role": "assistant", "content": "Understood. ORCHID-4821 has inventory 52."}, map[string]string{"role": "user", "content": "Remove 17. Return the project codename and remaining inventory."}})
		r, b = request(s, m, target, "multi_turn", p, false)
		text := content(b)
		r.Checks["context_retained"] = strings.Contains(text, "ORCHID-4821")
		r.Checks["correct_35"] = strings.Contains(text, "35")
		save(r)
	}
}
func main() {
	if len(os.Args) < 2 {
		panic("output directory required")
	}
	dir := os.Args[1]
	os.MkdirAll(dir, 0700)
	out = filepath.Join(dir, "live-results.json")
	db, err := sql.Open("sqlite", "file:data/modelharbor.db?mode=ro")
	if err != nil {
		panic("cannot open local database")
	}
	defer db.Close()
	raw, err := os.ReadFile("data/master.key")
	if err != nil {
		panic("master key unavailable")
	}
	master, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		panic("invalid master key")
	}
	vault, err := secure.New(master)
	if err != nil {
		panic("invalid vault")
	}
	rows, err := db.Query(`SELECT t.id,t.account_id,s.id,t.name,a.name,s.name,t.credential,s.base_url,s.platform,s.options FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.enabled=1 AND a.enabled=1 AND s.enabled=1 AND t.credential<>'' ORDER BY t.id`)
	if err != nil {
		panic("inventory failed")
	}
	sources := []Source{}
	for rows.Next() {
		var s Source
		var cipher, options string
		if err = rows.Scan(&s.ID, &s.AccountID, &s.SiteID, &s.Name, &s.Account, &s.Site, &cipher, &s.Config.BaseURL, &s.Config.Platform, &options); err != nil {
			panic("inventory row failed")
		}
		json.Unmarshal([]byte(options), &s.Config.SiteOptions)
		s.Key, err = vault.Open(cipher, fmt.Sprintf("token:%d", s.ID))
		if err != nil {
			panic("key decrypt failed")
		}
		sources = append(sources, s)
	}
	rows.Close()
	inventory := []map[string]any{}
	for i := range sources {
		mr, e := db.Query(`SELECT name FROM token_models WHERE token_id=? AND enabled=1 AND available=1 AND manual_disabled=0 ORDER BY name`, sources[i].ID)
		if e != nil {
			panic("models query failed")
		}
		for mr.Next() {
			var name string
			mr.Scan(&name)
			sources[i].Models = append(sources[i].Models, name)
		}
		mr.Close()
		inventory = append(inventory, map[string]any{"tokenId": sources[i].ID, "accountId": sources[i].AccountID, "siteId": sources[i].SiteID, "tokenName": sources[i].Name, "accountName": sources[i].Account, "siteName": sources[i].Site, "models": sources[i].Models})
	}
	b, _ := json.MarshalIndent(inventory, "", "  ")
	os.WriteFile(filepath.Join(dir, "inventory.json"), b, 0600)
	sem := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for _, s := range sources {
		wg.Add(1)
		go func(s Source) { defer wg.Done(); sem <- struct{}{}; defer func() { <-sem }(); run(s) }(s)
	}
	wg.Wait()
	fmt.Printf("COMPLETE results=%d\n", len(results))
}
