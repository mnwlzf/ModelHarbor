package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUsagePageValidationAndNoSecrets(t *testing.T) {
	for _, mode := range []string{"ok", "negative", "wrong_page", "unsorted", "html", "redirect", "auth", "rate"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer only-management" {
					t.Error("incorrect auth")
				}
				switch mode {
				case "auth":
					w.WriteHeader(401)
					return
				case "rate":
					w.Header().Set("Retry-After", "7200")
					w.WriteHeader(429)
					return
				case "html":
					w.Header().Set("Content-Type", "text/html")
					_, _ = w.Write([]byte("<html>challenge only-management</html>"))
					return
				case "redirect":
					http.Redirect(w, r, "https://example.invalid/?only-management", 302)
					return
				}
				page := 1
				if mode == "wrong_page" {
					page = 2
				}
				actual := 0.000000000000123456
				if mode == "negative" {
					actual = -1
				}
				records := []any{map[string]any{"id": 1, "request_id": "exact-id", "model": "model", "created_at": "2026-12-03T09:00:00Z", "input_tokens": 10, "output_tokens": 2, "cache_read_tokens": 0, "cache_creation_tokens": 0, "actual_cost": actual, "total_cost": 1}}
				if mode == "unsorted" {
					records = append(records, records[0])
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": page, "page_size": 200, "items": records, "total": len(records)}})
			}))
			defer srv.Close()
			client := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			result, err := FetchSub2APIUsage(context.Background(), client, srv.URL, "only-management", "model", "2026-12-03", 1, 200)
			if mode == "ok" {
				if err != nil || len(result.Records) != 1 || result.Records[0].ActualCostUSD == nil || *result.Records[0].ActualCostUSD != "0.000000000000123456" {
					t.Fatal(result, err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted invalid source", result)
			}
			var failure *UsageFetchError
			if !errors.As(err, &failure) {
				t.Fatal(err)
			}
			if mode == "rate" && failure.Retry < 2*time.Hour {
				t.Fatal("ignored Retry-After")
			}
			if mode == "html" && !failure.Pause {
				t.Fatal("challenge did not pause")
			}
		})
	}
}
