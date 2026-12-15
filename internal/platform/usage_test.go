package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// FR-BILL-002/004：合法分页被精确解析；query 参数、凭证注入、十进制字符串不走 float。
func TestFetchSub2APIUsageSuccess(t *testing.T) {
	SetUsageTimezone("Asia/Shanghai")
	defer SetUsageTimezone("Asia/Shanghai")

	var gotQuery map[string]string
	var gotAuth, gotAccept, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{}
		for k := range r.URL.Query() {
			gotQuery[k] = r.URL.Query().Get(k)
		}
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		// 两行严格倒序；模型大小写与请求不同；金额含极小值/科学计数法/数字/空值。
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
			{"id":102,"request_id":"client:aaa","model":"DeepSeek-V4-Pro","created_at":"2026-12-15T10:00:00Z",
			 "input_tokens":1000,"output_tokens":500,"cache_read_tokens":200,"cache_creation_tokens":100,
			 "quota":77,"duration_ms":1234,
			 "actual_cost":"0.000000000000000001","total_cost":7.68e-7,
			 "input_cost":"0.0001","output_cost":"0.0002","cache_read_cost":null,"cache_creation_cost":"0",
			 "rate_multiplier":"1.5","long_context_billing_applied":true,"service_tier":"default","billing_mode":"balance"},
			{"id":101,"request_id":"client:bbb","model":"deepseek-v4-pro","created_at":"2026-12-15T09:00:00Z",
			 "input_tokens":3,"output_tokens":5,"cache_read_tokens":0,"cache_creation_tokens":0,
			 "quota":null,"duration_ms":null,
			 "actual_cost":null,"total_cost":null,"input_cost":null,"output_cost":null,
			 "cache_read_cost":null,"cache_creation_cost":null,"rate_multiplier":null}
		],"total":2,"page":1,"page_size":20,"pages":1}}`)
	}))
	defer srv.Close()

	page, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "mgmt-secret", "deepseek-v4-pro", "2026-12-15", 1, 20)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotPath != "/api/v1/usage" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer mgmt-secret" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotAccept != "application/json" {
		t.Fatalf("Accept = %q", gotAccept)
	}
	wantQuery := map[string]string{
		"page": "1", "page_size": "20", "sort_by": "created_at", "sort_order": "desc",
		"model": "deepseek-v4-pro", "start_date": "2026-12-15", "end_date": "2026-12-15",
		"timezone": "Asia/Shanghai",
	}
	for k, want := range wantQuery {
		if gotQuery[k] != want {
			t.Fatalf("query %s = %q, want %q (all=%v)", k, gotQuery[k], want, gotQuery)
		}
	}
	if page.Total != 2 || page.Page != 1 || page.PageSize != 20 || len(page.Records) != 2 {
		t.Fatalf("page meta = %+v", page)
	}
	first := page.Records[0]
	if first.ID != 102 || first.RequestID != "client:aaa" || first.Model != "DeepSeek-V4-Pro" {
		t.Fatalf("first record = %+v", first)
	}
	// 极小金额保持精确，不退化成 0（AGENTS.md §3 / FR-BILL-019）。
	if first.ActualCostUSD == nil || *first.ActualCostUSD != "0.000000000000000001" {
		t.Fatalf("actual_cost = %v, want exact tiny decimal", first.ActualCostUSD)
	}
	// 科学计数法按十进制精确规范化。
	if first.ListedCostUSD == nil || *first.ListedCostUSD != "0.000000768" {
		t.Fatalf("total_cost = %v, want 0.000000768", first.ListedCostUSD)
	}
	if first.CacheReadCostUSD != nil {
		t.Fatalf("null cost must stay nil, got %q", *first.CacheReadCostUSD)
	}
	if first.CacheCreationCostUSD == nil || *first.CacheCreationCostUSD != "0" {
		t.Fatalf("real zero must be kept: %v", first.CacheCreationCostUSD)
	}
	if first.RateMultiplier == nil || *first.RateMultiplier != "1.5" {
		t.Fatalf("rate = %v", first.RateMultiplier)
	}
	if first.InputTokens == nil || *first.InputTokens != 1000 || first.OutputTokens == nil || *first.OutputTokens != 500 {
		t.Fatalf("tokens = %v/%v", first.InputTokens, first.OutputTokens)
	}
	if first.QuotaUnits == nil || *first.QuotaUnits != 77 || first.RequestTimeMs == nil || *first.RequestTimeMs != 1234 {
		t.Fatalf("quota/duration = %v/%v", first.QuotaUnits, first.RequestTimeMs)
	}
	if first.LongContextBillingApplied == nil || !*first.LongContextBillingApplied {
		t.Fatalf("long context flag missing: %v", first.LongContextBillingApplied)
	}
	if first.ServiceTier != "default" || first.BillingMode != "balance" {
		t.Fatalf("pricing context = %q/%q", first.ServiceTier, first.BillingMode)
	}
	second := page.Records[1]
	if second.ActualCostUSD != nil || second.ListedCostUSD != nil || second.RateMultiplier != nil {
		t.Fatalf("missing/null amounts must stay nil: %+v", second)
	}
	if second.QuotaUnits != nil || second.RequestTimeMs != nil {
		t.Fatalf("null counts must stay nil: %+v", second)
	}
	if second.InputTokens == nil || *second.InputTokens != 3 || second.CacheReadTokens == nil || *second.CacheReadTokens != 0 {
		t.Fatalf("second tokens = %+v", second)
	}
}

// FR-BILL-004：业务日按请求时区判断；UTC 前一日 16:30 属于 Asia/Shanghai 的次日。
func TestFetchSub2APIUsageBusinessDayBoundary(t *testing.T) {
	SetUsageTimezone("Asia/Shanghai")
	defer SetUsageTimezone("Asia/Shanghai")

	body := `{"code":0,"data":{"items":[
		{"id":2,"request_id":"client:b","model":"m","created_at":"2026-12-15T16:30:00Z","input_tokens":1,"output_tokens":1},
		{"id":1,"request_id":"client:a","model":"m","created_at":"2026-12-14T16:30:00Z","input_tokens":1,"output_tokens":1}
	],"total":2,"page":1,"page_size":20}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	// 2026-12-15 业务日包含 12-14T16:30Z（= 12-15 00:30 +08），但不包含 12-15T16:30Z（= 12-16 00:30 +08）。
	_, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "c", "m", "2026-12-15", 1, 20)
	var fetchErr *UsageFetchError
	if !errors.As(err, &fetchErr) || fetchErr.Code != UsageCodeIgnoredDateFilter || !fetchErr.Pause {
		t.Fatalf("err = %#v, want ignored_date_filter pause", err)
	}

	// 把两行都放进 12-15：应通过，且按 created_at 倒序。
	body = `{"code":0,"data":{"items":[
		{"id":2,"request_id":"client:b","model":"m","created_at":"2026-12-15T16:00:00Z","input_tokens":1,"output_tokens":1},
		{"id":1,"request_id":"client:a","model":"m","created_at":"2026-12-14T16:30:00Z","input_tokens":1,"output_tokens":1}
	],"total":2,"page":1,"page_size":20}}`
	// 12-15T16:00Z = 12-16 00:00 +08，仍不属于 12-15；改用 12-15T15:59Z。
	body = strings.Replace(body, "2026-12-15T16:00:00Z", "2026-12-15T15:59:00Z", 1)
	if _, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "c", "m", "2026-12-15", 1, 20); err != nil {
		t.Fatalf("both rows in business day should pass: %v", err)
	}
}

// FR-BILL-004：分页几何与报文形态的严格校验。
func TestFetchSub2APIUsagePaginationValidation(t *testing.T) {
	SetUsageTimezone("UTC")
	defer SetUsageTimezone("Asia/Shanghai")

	cases := []struct {
		name string
		body string
		code string
		page int
		size int
	}{
		{name: "bad json", body: `{`, code: UsageCodeInvalidUsagePayload},
		{name: "missing code", body: `{"data":{"items":[],"total":0,"page":1,"page_size":20}}`, code: UsageCodeInvalidUsagePayload},
		{name: "nonzero code", body: `{"code":1,"data":{"items":[],"total":0,"page":1,"page_size":20}}`, code: UsageCodeInvalidUsagePayload},
		{name: "missing items", body: `{"code":0,"data":{"total":0,"page":1,"page_size":20}}`, code: UsageCodeInvalidUsagePayload},
		{name: "null items", body: `{"code":0,"data":{"items":null,"total":0,"page":1,"page_size":20}}`, code: UsageCodeInvalidUsagePayload},
		{name: "missing total", body: `{"code":0,"data":{"items":[],"page":1,"page_size":20}}`, code: UsageCodeInvalidUsagePayload},
		{name: "page echo mismatch", body: `{"code":0,"data":{"items":[],"total":0,"page":2,"page_size":20}}`, code: UsageCodeInvalidPagination},
		{name: "page_size echo mismatch", body: `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":10}}`, code: UsageCodeInvalidPagination},
		{name: "negative total", body: `{"code":0,"data":{"items":[],"total":-1,"page":1,"page_size":20}}`, code: UsageCodeInvalidPagination},
		{name: "short page", body: `{"code":0,"data":{"items":[],"total":2,"page":1,"page_size":20}}`, code: UsageCodeInvalidPagination},
		{name: "overflow page", body: `{"code":0,"data":{"items":[{"id":1,"request_id":"client:a","model":"m","created_at":"2026-12-15T00:00:00Z","input_tokens":1,"output_tokens":1}],"total":0,"page":1,"page_size":20}}`, code: UsageCodeInvalidPagination},
		{name: "pages mismatch", body: `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":20,"pages":2}}`, code: UsageCodeInvalidPagination},
		{name: "item not object", body: `{"code":0,"data":{"items":["x"],"total":1,"page":1,"page_size":20}}`, code: UsageCodeInvalidUsagePayload},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			page, size := tc.page, tc.size
			if page == 0 {
				page, size = 1, 20
			}
			_, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "c", "m", "2026-12-15", page, size)
			var fetchErr *UsageFetchError
			if !errors.As(err, &fetchErr) {
				t.Fatalf("err = %v, want UsageFetchError %s", err, tc.code)
			}
			if fetchErr.Code != tc.code {
				t.Fatalf("code = %q, want %q", fetchErr.Code, tc.code)
			}
			if tc.code == UsageCodeInvalidPagination && fetchErr.Retry < time.Minute {
				t.Fatalf("pagination errors must suggest backoff, got %s", fetchErr.Retry)
			}
			if tc.code == UsageCodeInvalidUsagePayload && !fetchErr.Pause {
				t.Fatalf("invalid payload must pause the scope")
			}
		})
	}
}

// FR-BILL-004：行级严格校验（模型、日期、倒序、ID 唯一、金额/计数类型）。
func TestFetchSub2APIUsageRecordValidation(t *testing.T) {
	SetUsageTimezone("UTC")
	defer SetUsageTimezone("Asia/Shanghai")

	row := func(id int64, created, model string, extra string) string {
		base := fmt.Sprintf(`{"id":%d,"request_id":"client:%d","model":%q,"created_at":%q,"input_tokens":1,"output_tokens":1`, id, id, model, created)
		if extra != "" {
			base += "," + extra
		}
		return base + "}"
	}
	wrap := func(rows ...string) string {
		return fmt.Sprintf(`{"code":0,"data":{"items":[%s],"total":%d,"page":1,"page_size":20}}`, strings.Join(rows, ","), len(rows))
	}

	cases := []struct {
		name  string
		body  string
		code  string
		pause bool
	}{
		{
			name: "model mismatch",
			body: wrap(row(2, "2026-12-15T10:00:00Z", "other-model", "")),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
		{
			name: "ascending order",
			body: wrap(row(1, "2026-12-15T09:00:00Z", "m", ""), row(2, "2026-12-15T10:00:00Z", "m", "")),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
		{
			name: "same position repeated",
			body: wrap(row(2, "2026-12-15T10:00:00Z", "m", ""), row(2, "2026-12-15T10:00:00Z", "m", "")),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
		{
			name: "duplicate id different time",
			body: wrap(row(2, "2026-12-15T10:00:00Z", "m", ""), row(2, "2026-12-15T09:00:00Z", "m", "")),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
		{
			name: "non-positive id",
			body: wrap(row(0, "2026-12-15T10:00:00Z", "m", "")),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
		{
			name: "unparseable created_at",
			body: wrap(row(2, "yesterday", "m", "")),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
		{
			name: "year out of range",
			body: wrap(row(2, "1999-12-15T10:00:00Z", "m", "")),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
		{
			name: "wrong business day",
			body: wrap(row(2, "2026-12-14T10:00:00Z", "m", "")),
			code: UsageCodeIgnoredDateFilter, pause: true,
		},
		{
			name: "negative cost",
			body: wrap(row(2, "2026-12-15T10:00:00Z", "m", `"actual_cost":"-0.1"`)),
			code: UsageCodeInvalidCost, pause: true,
		},
		{
			name: "garbage cost",
			body: wrap(row(2, "2026-12-15T10:00:00Z", "m", `"total_cost":"abc"`)),
			code: UsageCodeInvalidCost, pause: true,
		},
		{
			name: "empty cost string",
			body: wrap(row(2, "2026-12-15T10:00:00Z", "m", `"actual_cost":""`)),
			code: UsageCodeInvalidCost, pause: true,
		},
		{
			name: "negative tokens",
			body: wrap(strings.Replace(row(2, "2026-12-15T10:00:00Z", "m", ""), `"input_tokens":1`, `"input_tokens":-1`, 1)),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
		{
			name: "fractional token count",
			body: wrap(strings.Replace(row(2, "2026-12-15T10:00:00Z", "m", ""), `"output_tokens":1`, `"output_tokens":1.5`, 1)),
			code: UsageCodeInvalidUsageRecord, pause: true,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "c", "m", "2026-12-15", 1, 20)
			var fetchErr *UsageFetchError
			if !errors.As(err, &fetchErr) {
				t.Fatalf("err = %v, want %s", err, tc.code)
			}
			if fetchErr.Code != tc.code {
				t.Fatalf("code = %q, want %q", fetchErr.Code, tc.code)
			}
			if fetchErr.Pause != tc.pause {
				t.Fatalf("pause = %v, want %v", fetchErr.Pause, tc.pause)
			}
		})
	}
}

// FR-BILL-007：HTTP 状态分类、429 Retry-After、网络错误、不跟随重定向。
func TestFetchSub2APIUsageHTTPFailures(t *testing.T) {
	SetUsageTimezone("UTC")
	defer SetUsageTimezone("Asia/Shanghai")

	cases := []struct {
		name       string
		status     int
		retryAfter string
		code       string
		pause      bool
		retryMin   time.Duration
		retryMax   time.Duration
	}{
		{name: "401", status: 401, code: UsageCodeUpstreamUnauthorized, pause: true, retryMin: 15 * time.Minute, retryMax: 15 * time.Minute},
		{name: "403", status: 403, code: UsageCodeUpstreamForbidden, pause: true, retryMin: time.Hour, retryMax: time.Hour},
		{name: "429 default", status: 429, code: UsageCodeUpstreamRateLimited, retryMin: 15 * time.Minute, retryMax: 15 * time.Minute},
		{name: "429 short Retry-After floors at 15m", status: 429, retryAfter: "5", code: UsageCodeUpstreamRateLimited, retryMin: 15 * time.Minute, retryMax: 15 * time.Minute},
		{name: "429 long Retry-After honored", status: 429, retryAfter: "7200", code: UsageCodeUpstreamRateLimited, retryMin: 2 * time.Hour, retryMax: 2 * time.Hour},
		{name: "429 huge Retry-After capped at 24h", status: 429, retryAfter: "90000", code: UsageCodeUpstreamRateLimited, retryMin: 24 * time.Hour, retryMax: 24 * time.Hour},
		{name: "500", status: 500, code: UsageCodeUpstreamUnavailable, retryMin: 5 * time.Minute, retryMax: 5 * time.Minute},
		{name: "502", status: 502, code: UsageCodeUpstreamUnavailable, retryMin: 5 * time.Minute, retryMax: 5 * time.Minute},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				http.Error(w, "upstream error body must not leak", tc.status)
			}))
			defer srv.Close()
			_, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "c", "m", "2026-12-15", 1, 20)
			var fetchErr *UsageFetchError
			if !errors.As(err, &fetchErr) {
				t.Fatalf("err = %v, want %s", err, tc.code)
			}
			if fetchErr.Code != tc.code || fetchErr.Pause != tc.pause {
				t.Fatalf("got %+v, want code=%s pause=%v", fetchErr, tc.code, tc.pause)
			}
			if fetchErr.Retry < tc.retryMin || fetchErr.Retry > tc.retryMax {
				t.Fatalf("retry = %s, want [%s,%s]", fetchErr.Retry, tc.retryMin, tc.retryMax)
			}
			if strings.Contains(fetchErr.Error(), "secret") || strings.Contains(fetchErr.Error(), "http") {
				t.Fatalf("error text must not leak credentials/URL: %q", fetchErr.Error())
			}
		})
	}
}

// FR-BILL-003 / NFR-SEC-006：不跟随重定向；网络错误归为 upstream_unavailable。
func TestFetchSub2APIUsageNoRedirectAndNetworkError(t *testing.T) {
	SetUsageTimezone("UTC")
	defer SetUsageTimezone("Asia/Shanghai")

	var targetHits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/usage" {
			http.Redirect(w, r, "/somewhere", http.StatusFound)
			return
		}
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	_, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "c", "m", "2026-12-15", 1, 20)
	var fetchErr *UsageFetchError
	if !errors.As(err, &fetchErr) || fetchErr.Code != UsageCodeUpstreamUnavailable {
		t.Fatalf("redirect err = %#v, want upstream_unavailable", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target was followed %d times", targetHits.Load())
	}

	// 关闭的服务器 → 网络错误 → upstream_unavailable 5m。
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	_, err = FetchSub2APIUsage(context.Background(), nil, closedURL, "c", "m", "2026-12-15", 1, 20)
	fetchErr = nil
	if !errors.As(err, &fetchErr) || fetchErr.Code != UsageCodeUpstreamUnavailable || fetchErr.Retry != 5*time.Minute {
		t.Fatalf("network err = %#v, want upstream_unavailable/5m", err)
	}
}

// FR-BILL-003：单响应超过 8 MiB 拒绝。
func TestFetchSub2APIUsageResponseTooLarge(t *testing.T) {
	SetUsageTimezone("UTC")
	defer SetUsageTimezone("Asia/Shanghai")

	pad := strings.Repeat("x", usageResponseLimit+1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":20,"pad":"`+pad+`"}}`)
	}))
	defer srv.Close()
	_, err := FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "c", "m", "2026-12-15", 1, 20)
	var fetchErr *UsageFetchError
	if !errors.As(err, &fetchErr) || fetchErr.Code != UsageCodeResponseTooLarge {
		t.Fatalf("err = %#v, want response_too_large", err)
	}
}

// FR-BILL-002：站点地址非法与调用参数非法都不联网。
func TestFetchSub2APIUsageInvalidInputs(t *testing.T) {
	page, err := FetchSub2APIUsage(context.Background(), nil, "ftp://bad", "c", "m", "2026-12-15", 1, 20)
	if len(page.Records) != 0 {
		t.Fatalf("page must be empty on error")
	}
	var fetchErr *UsageFetchError
	if !errors.As(err, &fetchErr) || fetchErr.Code != UsageCodeInvalidSite || !fetchErr.Pause {
		t.Fatalf("invalid site err = %#v", err)
	}
	if _, err := FetchSub2APIUsage(context.Background(), nil, "http://127.0.0.1:1", "c", "m", "2026-12-15", 0, 20); err == nil {
		t.Fatal("page=0 must be rejected")
	}
	if _, err := FetchSub2APIUsage(context.Background(), nil, "http://127.0.0.1:1", "c", "m", "2026-12-15", 1, 101); err == nil {
		t.Fatal("page_size>100 must be rejected")
	}
	if _, err := FetchSub2APIUsage(context.Background(), nil, "http://127.0.0.1:1", "c", "m", "not-a-day", 1, 20); err == nil {
		t.Fatal("invalid day must be rejected")
	}
	// 空页合法（total=0, items=[]）。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":20}}`)
	}))
	defer srv.Close()
	page, err = FetchSub2APIUsage(context.Background(), srv.Client(), srv.URL, "c", "m", "2026-12-15", 1, 20)
	if err != nil || page.Total != 0 || page.Records == nil || len(page.Records) != 0 {
		t.Fatalf("empty page: %+v err=%v", page, err)
	}
}

func TestValidCorrelationID(t *testing.T) {
	cases := map[string]bool{
		"abc-123":                true,
		"client_xyz.9":           true,
		"":                       false,
		" leading":               false,
		"trailing ":              false,
		"has space":              false,
		"has,comma":              false,
		"line\nbreak":            false,
		strings.Repeat("a", 201): false,
		strings.Repeat("a", 200): true,
	}
	for id, want := range cases {
		if got := ValidCorrelationID(id); got != want {
			t.Fatalf("ValidCorrelationID(%q) = %v, want %v", id, got, want)
		}
	}
}

// 保证测试里的 JSON 期望不会因编码器转义而失真。
func TestUsageJSONRoundTrip(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"k": "v"})
	if err != nil || string(raw) != `{"k":"v"}` {
		t.Fatalf("unexpected json round trip: %s %v", raw, err)
	}
}
