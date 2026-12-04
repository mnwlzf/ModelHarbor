package modelpool

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func TestContinuationProbeRequiresRealMemoryAndSharesVisitBudget(t *testing.T) {
	for _, remembers := range []bool{true, false} {
		t.Run(fmt.Sprint(remembers), func(t *testing.T) {
			var calls atomic.Int64
			marker := ""
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path == "/v1/models" {
					fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
					return
				}
				if r.URL.Path != "/v1/responses" {
					t.Error("unexpected endpoint", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				var o map[string]any
				json.NewDecoder(r.Body).Decode(&o)
				text := "OK"
				if o["store"] == true {
					input, _ := o["input"].(string)
					if o["previous_response_id"] == nil {
						marker = strings.TrimSuffix(strings.TrimPrefix(input, "Remember this exact code: "), ". Reply OK.")
						if !strings.HasPrefix(marker, "probe_") {
							t.Error("missing random test marker")
						}
					} else {
						if o["previous_response_id"] != "up-test" || strings.Contains(input, marker) {
							t.Error("followup did not actually test stored context")
						}
						if remembers {
							text = marker
						}
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"id": "up-test", "object": "response", "status": "completed", "output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}}, "usage": map[string]any{"input_tokens": 10, "output_tokens": 3}})
			}))
			defer up.Close()
			vault, _ := secure.New(make([]byte, 32))
			s, err := persistence.Open(filepath.Join(t.TempDir(), "probe.db"), vault)
			if err != nil {
				t.Fatal(err)
			}
			defer s.DB.Close()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx, now := context.Background(), time.Now()
			site, err := s.CreateSite(ctx, domain.Site{Name: "mock", Platform: "sub2api", BaseURL: up.URL, Enabled: true})
			must(err)
			account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
			must(err)
			token, err := s.CreateAccountToken(ctx, account, "key", "test-only", true)
			must(err)
			rate := 1.0
			must(s.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{BillingMode: "balance", EffectiveRate: &rate, ValidUntil: now.Add(24 * time.Hour).Format(time.RFC3339)}))
			cfg, err := s.PoolConfig(ctx, token)
			must(err)
			cfg.Enabled, cfg.AutoProbe, cfg.ProbeContinuation = true, true, true
			cfg.Protocols, cfg.ProbeProfile, cfg.RefreshMinutes, cfg.ProbeDailyLimit = []string{"responses"}, "coding", 1440, 2
			must(s.SetPoolConfig(ctx, token, cfg))
			worker := New(s)
			must(worker.Tick(ctx, now))
			must(worker.Tick(ctx, now.Add(2*time.Minute)))
			snapshot, err := s.ProtocolSnapshot(ctx, token)
			must(err)
			for _, feature := range []string{"streaming", "tools", "tool_roundtrip", "streaming_tools"} {
				must(s.SaveProtocolEvidence(ctx, token, "m", "responses", "responses", feature, "passed", "", "test", snapshot, now, time.Hour))
			}
			must(worker.Tick(ctx, now.Add(4*time.Minute)))
			start, err := s.ProtocolEvidence(ctx, token, "m", "responses", "responses", "continuation")
			must(err)
			if start.Status == "passed" {
				t.Fatal("first turn falsely proved continuation")
			}
			before := calls.Load()
			must(worker.Tick(ctx, now.Add(4*time.Minute)))
			if calls.Load() != before {
				t.Fatal("origin gate bypass")
			}
			must(worker.Tick(ctx, now.Add(6*time.Minute)))
			if calls.Load() != 3 {
				t.Fatal("continuation bypassed daily generation limit", calls.Load())
			}
			var pending int
			must(s.DB.QueryRow(`SELECT COUNT(*) FROM protocol_probe_states`).Scan(&pending))
			if pending != 1 {
				t.Fatal("budget pause lost pending probe context")
			}
			cfg, err = s.PoolConfig(ctx, token)
			must(err)
			cfg.ProbeDailyLimit = 3
			must(s.SetPoolConfig(ctx, token, cfg))
			must(worker.Tick(ctx, now.Add(8*time.Minute)))
			// Saving configuration schedules a catalog refresh, which consumes its
			// own visit; continuation resumes on the next gated visit.
			must(worker.Tick(ctx, now.Add(10*time.Minute)))
			evidence, err := s.ProtocolEvidence(ctx, token, "m", "responses", "responses", "continuation")
			must(err)
			want := "failed"
			if remembers {
				want = "passed"
			}
			if evidence.Status != want {
				t.Fatal("wrong continuation evidence", evidence)
			}
			var count int
			must(s.DB.QueryRow(`SELECT COUNT(*) FROM protocol_probe_states`).Scan(&count))
			if count != 0 {
				t.Fatal("completed probe context retained")
			}
			must(worker.Tick(ctx, now.Add(12*time.Minute)))
			if calls.Load() != 5 {
				t.Fatal("daily limit bypassed or missing visit", calls.Load())
			}
			var visits int
			must(s.DB.QueryRow(`SELECT SUM(request_count) FROM model_pool_visits WHERE token_id=?`, token).Scan(&visits))
			if visits != 5 {
				t.Fatal("catalog and generation visits incorrectly counted", visits)
			}
		})
	}
}
