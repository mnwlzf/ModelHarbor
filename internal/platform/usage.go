package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
)

type UsageFetchError struct {
	Code  string
	Retry time.Duration
	Pause bool
}

func (e *UsageFetchError) Error() string { return e.Code }

type Sub2APIUsagePage struct {
	Records               []domain.Sub2APIUsageRecord
	Total, Page, PageSize int
}

func FetchSub2APIUsage(ctx context.Context, client *http.Client, base, management, model, day string, page, size int, sorting ...string) (Sub2APIUsagePage, error) {
	result := Sub2APIUsagePage{}
	normalized, err := NormalizeURL(base)
	if err != nil {
		return result, &UsageFetchError{Code: "invalid_site", Pause: true}
	}
	if page < 1 || page > 1000000 || size < 1 || size > 100 {
		return result, fmt.Errorf("invalid pagination")
	}
	order := "asc"
	if len(sorting) > 0 {
		order = sorting[0]
	}
	timeOrder := order == "time_desc"
	if order != "asc" && order != "desc" && !timeOrder {
		return result, fmt.Errorf("invalid sorting")
	}
	sortBy := "id"
	if timeOrder {
		sortBy, order = "created_at", "desc"
	}
	u, _ := url.Parse(normalized)
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/usage"
	q := url.Values{"page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(size)}, "sort_by": {sortBy}, "sort_order": {order}, "model": {model}, "start_date": {day}, "end_date": {day}, "timezone": {bizclock.Name()}}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return result, err
	}
	req.Header.Set("Authorization", "Bearer "+management)
	req.Header.Set("Accept", "application/json")
	response, err := diagnosticDo(client, req, "billing_page")
	if err != nil {
		return result, &UsageFetchError{Code: "upstream_unavailable", Retry: 5 * time.Minute}
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case 401:
		return result, &UsageFetchError{Code: "upstream_unauthorized", Pause: true, Retry: 15 * time.Minute}
	case 403:
		return result, &UsageFetchError{Code: "upstream_forbidden", Pause: true, Retry: time.Hour}
	case 429:
		delay := 15 * time.Minute
		if sec, e := strconv.ParseInt(response.Header.Get("Retry-After"), 10, 64); e == nil && sec >= 0 {
			if sec > 86400 {
				sec = 86400
			}
			delay = max(delay, time.Duration(sec)*time.Second)
		} else if at, e := http.ParseTime(response.Header.Get("Retry-After")); e == nil {
			delay = max(delay, time.Until(at))
		}
		return result, &UsageFetchError{Code: "upstream_rate_limited", Retry: delay}
	}
	if response.StatusCode != 200 {
		return result, &UsageFetchError{Code: "upstream_unavailable", Retry: 5 * time.Minute}
	}
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		return result, &UsageFetchError{Code: "upstream_defense_or_invalid_response", Pause: true, Retry: time.Hour}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 8*1024*1024+1))
	if err != nil {
		return result, &UsageFetchError{Code: "upstream_response_read_failed", Retry: 5 * time.Minute}
	}
	if len(raw) > 8*1024*1024 {
		return result, &UsageFetchError{Code: "upstream_response_too_large", Retry: 15 * time.Minute}
	}
	var envelope struct {
		Code *int `json:"code"`
		Data struct {
			Items []json.RawMessage `json:"items"`
			Total *int              `json:"total"`
			Page  *int              `json:"page"`
			Size  *int              `json:"page_size"`
			Pages json.RawMessage   `json:"pages"`
		} `json:"data"`
	}
	if jsonsafe.Unmarshal(raw, &envelope) != nil || envelope.Code == nil || *envelope.Code != 0 || envelope.Data.Items == nil {
		return result, &UsageFetchError{Code: "upstream_invalid_usage_payload", Pause: true}
	}
	d := envelope.Data
	if d.Page == nil || d.Size == nil || d.Total == nil || *d.Page != page || *d.Size != size || *d.Total < 0 || len(d.Items) > size || len(d.Items) != min(size, max(0, *d.Total-(page-1)*size)) {
		return result, &UsageFetchError{Code: "upstream_invalid_pagination", Retry: 15 * time.Minute}
	}
	if len(d.Pages) > 0 {
		var pages *int
		expected := *d.Total / size
		if *d.Total%size != 0 {
			expected++
		}
		if expected == 0 {
			expected = 1
		}
		if json.Unmarshal(d.Pages, &pages) != nil || pages == nil || *pages != expected {
			return result, &UsageFetchError{Code: "upstream_invalid_pagination", Retry: 15 * time.Minute}
		}
	}
	result = Sub2APIUsagePage{Records: []domain.Sub2APIUsageRecord{}, Total: *d.Total, Page: *d.Page, PageSize: *d.Size}
	last := int64(0)
	var lastAt time.Time
	ids := map[int64]bool{}
	for _, raw := range d.Items {
		var row map[string]json.RawMessage
		if json.Unmarshal(raw, &row) != nil {
			return result, &UsageFetchError{Code: "upstream_invalid_usage_record", Pause: true}
		}
		var r domain.Sub2APIUsageRecord
		_ = json.Unmarshal(row["id"], &r.ID)
		_ = json.Unmarshal(row["request_id"], &r.RequestID)
		_ = json.Unmarshal(row["model"], &r.Model)
		_ = json.Unmarshal(row["created_at"], &r.CreatedAt)
		if r.ID <= 0 || ids[r.ID] || !timeOrder && last > 0 && (order == "asc" && r.ID <= last || order == "desc" && r.ID >= last) || r.Model != model || len(r.RequestID) > 512 {
			return result, &UsageFetchError{Code: "upstream_invalid_usage_record", Pause: true}
		}
		ids[r.ID] = true
		at, e := time.Parse(time.RFC3339Nano, r.CreatedAt)
		if e != nil || at.Year() < 2000 || at.Year() > 2200 || bizclock.DayKey(at) != day {
			return result, &UsageFetchError{Code: "upstream_ignored_date_filter", Pause: true}
		}
		if timeOrder && last > 0 && (at.After(lastAt) || at.Equal(lastAt) && r.ID >= last) {
			return result, &UsageFetchError{Code: "upstream_invalid_usage_record", Pause: true}
		}
		last, lastAt = r.ID, at
		read := func(name string) (*int64, error) {
			value := row[name]
			if value == nil || string(value) == "null" {
				return nil, nil
			}
			var n int64
			if json.Unmarshal(value, &n) != nil || n < 0 || n > 10000000000 {
				return nil, fmt.Errorf("invalid count")
			}
			return &n, nil
		}
		for _, field := range []struct {
			name   string
			target **int64
		}{{"input_tokens", &r.Input}, {"output_tokens", &r.Output}, {"cache_read_tokens", &r.CacheRead}, {"cache_creation_tokens", &r.CacheCreation}, {"quota", &r.QuotaUnits}, {"duration_ms", &r.RequestTimeMs}} {
			*field.target, err = read(field.name)
			if err != nil {
				return result, &UsageFetchError{Code: "upstream_invalid_usage_record", Pause: true}
			}
		}
		decimal := func(name string) (*string, error) {
			v := row[name]
			if v == nil || string(v) == "null" {
				return nil, nil
			}
			s := strings.TrimSpace(string(v))
			var quoted string
			if json.Unmarshal(v, &quoted) == nil {
				s = quoted
			}
			// big.Rat accepts plain decimals and JSON exponent form (7.68e-7), so
			// the provider's smallest amounts keep their exact value.
			n, ok := new(big.Rat).SetString(s)
			if !ok || n.Sign() < 0 || len(s) > 100 {
				return nil, fmt.Errorf("invalid decimal")
			}
			out := strings.TrimRight(strings.TrimRight(n.FloatString(18), "0"), ".")
			if out == "" {
				out = "0"
			}
			return &out, nil
		}
		for _, field := range []struct {
			name   string
			target **string
		}{
			{"actual_cost", &r.ActualCostUSD},
			{"total_cost", &r.ListedCostUSD},
			{"input_cost", &r.InputCostUSD},
			{"output_cost", &r.OutputCostUSD},
			{"cache_read_cost", &r.CacheReadCostUSD},
			{"cache_creation_cost", &r.CacheCreationCostUSD},
			{"rate_multiplier", &r.RateMultiplier},
		} {
			*field.target, err = decimal(field.name)
			if err != nil {
				return result, &UsageFetchError{Code: "upstream_invalid_cost", Pause: true}
			}
		}
		// Pricing context only. None of these fields decides an amount, so a value
		// this build cannot read leaves it unknown instead of failing the page: a
		// sweep that already works must not stop because an upstream added a field
		// in a shape we did not expect.
		optionalCount := func(name string) *int64 {
			value := row[name]
			if value == nil || string(value) == "null" {
				return nil
			}
			var n int64
			if json.Unmarshal(value, &n) != nil || n < 0 || n > 10000000000 {
				return nil
			}
			return &n
		}
		optionalText := func(name string, limit int) string {
			value := row[name]
			if value == nil || string(value) == "null" {
				return ""
			}
			var text string
			if json.Unmarshal(value, &text) != nil {
				return ""
			}
			text = strings.TrimSpace(text)
			if len(text) > limit {
				return ""
			}
			return text
		}
		r.ImageInput, r.ImageOutput = optionalCount("image_input_tokens"), optionalCount("image_output_tokens")
		r.ServiceTier, r.BillingMode = optionalText("service_tier", 64), optionalText("billing_mode", 64)
		if value := row["long_context_billing_applied"]; value != nil && string(value) != "null" {
			var applied bool
			if json.Unmarshal(value, &applied) == nil {
				r.LongContext = applied
			}
		}
		result.Records = append(result.Records, r)
	}
	return result, nil
}
