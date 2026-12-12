package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": page, "page_size": 20, "items": records, "total": len(records)}})
			}))
			defer srv.Close()
			client := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			result, err := FetchSub2APIUsage(context.Background(), client, srv.URL, "only-management", "model", "2026-12-03", 1, 20)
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

func TestUsageTimeSortAcceptsLowerIDAtLaterTimeAndTiesUseID(t *testing.T) {
	for _, bad := range []bool{false, true} {
		t.Run(fmt.Sprint(bad), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("sort_by") != "created_at" || r.URL.Query().Get("sort_order") != "desc" {
					t.Error(r.URL.Query())
				}
				items := []any{
					map[string]any{"id": 2, "request_id": "client:a", "model": "m", "created_at": "2026-12-03T09:00:01Z"},
					map[string]any{"id": 100, "request_id": "client:b", "model": "m", "created_at": "2026-12-03T09:00:00Z"},
					map[string]any{"id": 99, "request_id": "client:c", "model": "m", "created_at": "2026-12-03T09:00:00Z"},
				}
				if bad {
					items[1], items[2] = items[2], items[1]
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items, "page": 1, "page_size": 20, "total": 3}})
			}))
			defer srv.Close()
			_, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "secret", "m", "2026-12-03", 1, 20, "time_desc")
			if (err != nil) != bad {
				t.Fatal(err)
			}
		})
	}
}

// The provider prices every token class and multiplies the sum by the row's rate.
// Those fields are the only record of how a bill was reached, so they must survive
// parsing — including the exponent form the smallest amounts use (7.68e-7).
func TestUsagePageReadsPerClassCostsAndRate(t *testing.T) {
	row := `{"id":828692,"request_id":"client:b220a219","model":"deepseek-v4.1-flash",` +
		`"created_at":"2026-12-07T15:01:37Z","input_tokens":212,"output_tokens":3802,` +
		`"cache_read_tokens":256,"cache_creation_tokens":0,"input_cost":0.0000318,` +
		`"output_cost":0.0022812,"cache_read_cost":7.68e-7,"cache_creation_cost":0,` +
		`"total_cost":0.002313768,"actual_cost":0.0001156884,"rate_multiplier":0.05}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"page":1,"page_size":20,"total":1,"items":[` + row + `]}}`))
	}))
	defer srv.Close()
	result, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "secret", "deepseek-v4.1-flash", "2026-12-07", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	r := result.Records[0]
	for _, c := range []struct {
		name string
		got  *string
		want string
	}{
		{"input_cost", r.InputCostUSD, "0.0000318"},
		{"output_cost", r.OutputCostUSD, "0.0022812"},
		{"cache_read_cost", r.CacheReadCostUSD, "0.000000768"},
		{"cache_creation_cost", r.CacheCreationCostUSD, "0"},
		{"total_cost", r.ListedCostUSD, "0.002313768"},
		{"actual_cost", r.ActualCostUSD, "0.0001156884"},
		{"rate_multiplier", r.RateMultiplier, "0.05"},
	} {
		if c.got == nil || *c.got != c.want {
			t.Fatalf("%s=%v want %s", c.name, c.got, c.want)
		}
	}
}

// The pricing context explains a unit price (image share, long-context tier,
// service tier, billing mode) but never decides an amount, so it is read
// leniently: a value this build cannot read stays unknown instead of failing a
// page whose money fields are perfectly valid.
func TestUsagePageReadsPricingContextWithoutFailingOnOddValues(t *testing.T) {
	row := `{"id":828693,"request_id":"client:b220a220","model":"gpt-image-2","created_at":"2026-12-07T15:01:37Z",` +
		`"input_tokens":1000,"output_tokens":100,"image_input_tokens":400,"image_output_tokens":0,` +
		`"input_cost":0.0018,"output_cost":0.0015,"total_cost":0.0033,"actual_cost":0.0033,"rate_multiplier":1,` +
		`"service_tier":"priority","billing_mode":"token","long_context_billing_applied":true}`
	odd := `{"id":828694,"request_id":"client:b220a221","model":"gpt-image-2","created_at":"2026-12-07T15:01:38Z",` +
		`"input_tokens":10,"output_tokens":2,"image_input_tokens":"many","image_output_tokens":-4,` +
		`"service_tier":123,"long_context_billing_applied":"yes","actual_cost":0.001,"total_cost":0.001,"rate_multiplier":1}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"page":1,"page_size":20,"total":2,"items":[` + row + `,` + odd + `]}}`))
	}))
	defer srv.Close()
	result, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "secret", "gpt-image-2", "2026-12-07", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Records) != 2 {
		t.Fatalf("records=%d", len(result.Records))
	}
	first := result.Records[0]
	if first.ImageInput == nil || *first.ImageInput != 400 || first.ImageOutput == nil || *first.ImageOutput != 0 {
		t.Fatalf("image tokens=%v/%v", first.ImageInput, first.ImageOutput)
	}
	if !first.LongContext || first.ServiceTier != "priority" || first.BillingMode != "token" {
		t.Fatalf("context=%+v", first)
	}
	second := result.Records[1]
	if second.ImageInput != nil || second.ImageOutput != nil || second.LongContext || second.ServiceTier != "" {
		t.Fatalf("an unreadable value must stay unknown: %+v", second)
	}
	if second.ActualCostUSD == nil || *second.ActualCostUSD != "0.001" {
		t.Fatalf("the money fields of the same row must survive: %+v", second)
	}
}
