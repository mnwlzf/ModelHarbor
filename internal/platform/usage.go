// 本文件实现 Sub2API 上游账单（usage）分页读取与严格校验。
//
// 需求编号：MH-SPEC-07 FR-BILL-002（采集范围与端点）、FR-BILL-004（单页提交的严格校验）、
// FR-BILL-007（失败分类与退避）。契约见 docs/plan-m2.md §3.1。
//
// 约束：
//   - 只读上游账单，不写本地额度/价格；金额与倍率以十进制字符串解析，**不经过 float**；
//   - 失败分类稳定（UsageFetchError.Code），错误文本不携带凭证、完整 URL 或上游报文原文
//     （NFR-SEC-010）；
//   - HTTP 超时 20s、不跟随重定向、单响应上限 8 MiB（FR-BILL-003）。
package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"modelharbor/internal/domain"
)

const (
	// usagePath 是 Sub2API 账单端点（FR-BILL-002）。
	usagePath = "/api/v1/usage"
	// usageResponseLimit 是单页响应上限 8 MiB（FR-BILL-003）。
	usageResponseLimit = 8 << 20
	// usageRequestTimeout 是单次分页读取的 HTTP 超时 20s（FR-BILL-003）。
	usageRequestTimeout = 20 * time.Second
	// usageMaxRetryAfter 是 429 Retry-After 的上限 24h（FR-BILL-007）。
	usageMaxRetryAfter = 24 * time.Hour
	// usageDefaultRateLimitBackoff 是 429 的默认退避（FR-BILL-007）。
	usageDefaultRateLimitBackoff = 15 * time.Minute
	// usageMaxCount 是 token/quota 计数的合理上限（防止异常整数撑爆聚合）。
	usageMaxCount = 10_000_000_000
	// usageMaxRequestIDLen 是上游行 request_id 的长度上限。
	usageMaxRequestIDLen = 512
	// usageMaxTextLen 是 service_tier/billing_mode 等文本上下文的长度上限。
	usageMaxTextLen = 64
	// usageMaxTimezoneLen 是 timezone 查询参数的长度上限。
	usageMaxTimezoneLen = 64
)

// 失败分类错误码（稳定标识，供 worker 记 billing_gates 与日志）。
const (
	UsageCodeInvalidSite          = "invalid_site"
	UsageCodeUpstreamUnauthorized = "upstream_unauthorized"
	UsageCodeUpstreamForbidden    = "upstream_forbidden"
	UsageCodeUpstreamRateLimited  = "upstream_rate_limited"
	UsageCodeUpstreamUnavailable  = "upstream_unavailable"
	UsageCodeResponseReadFailed   = "upstream_response_read_failed"
	UsageCodeResponseTooLarge     = "upstream_response_too_large"
	UsageCodeInvalidUsagePayload  = "upstream_invalid_usage_payload"
	UsageCodeInvalidPagination    = "upstream_invalid_pagination"
	UsageCodeInvalidUsageRecord   = "upstream_invalid_usage_record"
	UsageCodeInvalidCost          = "upstream_invalid_cost"
	UsageCodeIgnoredDateFilter    = "upstream_ignored_date_filter"
)

// UsageFetchError 是一次账单分页读取失败的结构化分类（docs/plan-m2.md §3.1）。
// Retry 是建议退避；Pause 表示鉴权/响应非法类需要暂停对应 scope（FR-BILL-007/008）。
type UsageFetchError struct {
	Code  string
	Retry time.Duration
	Pause bool
}

// Sub2APIUsagePage 是一页上游账单与分页元数据（docs/plan-m2.md §3.1）。
// 与 domain.Sub2APIUsagePage 同型（别名）：适配层与持久层共用同一份记录定义。
type Sub2APIUsagePage = domain.Sub2APIUsagePage

// Error 只返回稳定错误码，不含凭证、URL 或上游报文原文（NFR-SEC-010）。
func (e *UsageFetchError) Error() string { return e.Code }

// ---------------------------------------------------------------------------
// 业务时区与关联 ID
// ---------------------------------------------------------------------------

// usageZone 是 usage 查询的 timezone 参数与业务日校验时区。
// 默认取 MODELHARBOR_BUSINESS_ZONE（缺省 Asia/Shanghai）；billing.Worker 构造时
// 用 bizclock 的业务时区覆盖（SetUsageTimezone），保证与切日口径一致。
var usageZone atomic.Pointer[usageZoneState]

type usageZoneState struct {
	name string
	loc  *time.Location
}

func init() {
	SetUsageTimezone(defaultUsageZone())
}

func defaultUsageZone() string {
	if z := strings.TrimSpace(os.Getenv("MODELHARBOR_BUSINESS_ZONE")); z != "" && z != "Local" {
		return z
	}
	return "Asia/Shanghai"
}

// SetUsageTimezone 设置 usage 查询的 IANA 时区名（例如 Asia/Shanghai）；空值或 Local 忽略。
func SetUsageTimezone(name string) {
	name = strings.TrimSpace(name)
	if name == "" || name == "Local" {
		return
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return
	}
	usageZone.Store(&usageZoneState{name: name, loc: loc})
}

// UsageTimezone 返回当前 usage 查询使用的业务时区名。
func UsageTimezone() string {
	if st := usageZone.Load(); st != nil {
		return st.name
	}
	return "UTC"
}

func usageLocation() *time.Location {
	if st := usageZone.Load(); st != nil {
		return st.loc
	}
	return time.UTC
}

// ValidCorrelationID 判断上游返回的 client request id 是否可作为账本关联 ID
// （FR-BILL-001/006）：非空、≤200 字符、无首尾空白、全部为可见 ASCII、不含逗号。
// 不合法/缺失时种子记为 unmatchable，而不是拼出一个永远对不上的 ID。
func ValidCorrelationID(id string) bool {
	if id == "" || len(id) > 200 || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if r < 33 || r > 126 || r == ',' {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// 读取
// ---------------------------------------------------------------------------

// FetchSub2APIUsage 读取 Sub2API 账单的一页（FR-BILL-002/004）：
//
//	GET {base}/api/v1/usage?page&page_size&sort_by=created_at&sort_order=desc
//	    &model&start_date&end_date&timezone=<业务时区>
//
// 响应必须通过严格校验：分页几何、行字段、模型一致、业务日一致、页内 ID 不重复、
// 严格 (created_at,id) 倒序；否则返回带 Pause 的 UsageFetchError，
// 绝不把可疑数据写进账本（"不知道不等于 0"，也不猜测）。
//
// client 为 nil 时使用 20s 超时、不跟随重定向的默认客户端；非 nil 时保留其传输层，
// 仅在未设置 CheckRedirect 时补上"不跟随重定向"（NFR-SEC-006）。
func FetchSub2APIUsage(ctx context.Context, client *http.Client, baseURL, managementCredential, model, day string,
	page, pageSize int) (Sub2APIUsagePage, error) {

	result := Sub2APIUsagePage{}
	if page < 1 || page > 1_000_000 || pageSize < 1 || pageSize > 100 {
		return result, fmt.Errorf("invalid billing pagination arguments")
	}
	if !validDayKey(day) {
		return result, fmt.Errorf("invalid billing day")
	}
	base, err := ValidateSiteURL(baseURL)
	if err != nil {
		return result, &UsageFetchError{Code: UsageCodeInvalidSite, Pause: true}
	}
	u, err := url.Parse(base)
	if err != nil {
		return result, &UsageFetchError{Code: UsageCodeInvalidSite, Pause: true}
	}
	u.Path = strings.TrimRight(u.Path, "/") + usagePath
	q := url.Values{}
	q.Set("page", strconv.Itoa(page))
	q.Set("page_size", strconv.Itoa(pageSize))
	q.Set("sort_by", "created_at")
	q.Set("sort_order", "desc")
	q.Set("model", model)
	q.Set("start_date", day)
	q.Set("end_date", day)
	q.Set("timezone", UsageTimezone())
	u.RawQuery = q.Encode()

	// 账单读取固定 20s 上限（FR-BILL-003）；父 context 更短时以父为准。
	fetchCtx, cancel := context.WithTimeout(ctx, usageRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return result, &UsageFetchError{Code: UsageCodeInvalidSite, Pause: true}
	}
	req.Header.Set("Authorization", "Bearer "+managementCredential)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", adapterUserAgent)

	httpClient := usageHTTPClient(client)
	resp, err := httpClient.Do(req)
	if err != nil {
		// 网络错误/超时/取消：统一为上游不可达，不把底层错误文本写进分类（NFR-SEC-010）。
		return result, &UsageFetchError{Code: UsageCodeUpstreamUnavailable, Retry: 5 * time.Minute}
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return result, &UsageFetchError{Code: UsageCodeUpstreamUnauthorized, Retry: 15 * time.Minute, Pause: true}
	case http.StatusForbidden:
		return result, &UsageFetchError{Code: UsageCodeUpstreamForbidden, Retry: time.Hour, Pause: true}
	case http.StatusTooManyRequests:
		return result, &UsageFetchError{
			Code:  UsageCodeUpstreamRateLimited,
			Retry: retryAfterDuration(resp.Header.Get("Retry-After")),
		}
	default:
		return result, &UsageFetchError{Code: UsageCodeUpstreamUnavailable, Retry: 5 * time.Minute}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, usageResponseLimit+1))
	if err != nil {
		return result, &UsageFetchError{Code: UsageCodeResponseReadFailed, Retry: 5 * time.Minute}
	}
	if len(raw) > usageResponseLimit {
		return result, &UsageFetchError{Code: UsageCodeResponseTooLarge, Retry: 15 * time.Minute}
	}
	return parseSub2APIUsagePage(raw, model, day, page, pageSize)
}

// usageHTTPClient 返回本次调用的客户端：保留调用方的传输层与超时，
// 未设置重定向策略时强制不跟随（NFR-SEC-006）。
func usageHTTPClient(client *http.Client) *http.Client {
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if client == nil {
		return &http.Client{Timeout: usageRequestTimeout, CheckRedirect: noRedirect}
	}
	if client.CheckRedirect != nil {
		return client
	}
	clone := *client
	clone.CheckRedirect = noRedirect
	return &clone
}

// retryAfterDuration 解析 429 的 Retry-After（秒数或 HTTP-date）：
// 下限 15 分钟、上限 24 小时（FR-BILL-007）。
func retryAfterDuration(raw string) time.Duration {
	delay := usageDefaultRateLimitBackoff
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return delay
	}
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if sec < 0 {
			sec = 0
		}
		if sec > int64(usageMaxRetryAfter/time.Second) {
			sec = int64(usageMaxRetryAfter / time.Second)
		}
		if d := time.Duration(sec) * time.Second; d > delay {
			delay = d
		}
		return delay
	}
	if at, err := http.ParseTime(raw); err == nil {
		if d := time.Until(at); d > delay {
			delay = d
		}
	}
	if delay > usageMaxRetryAfter {
		delay = usageMaxRetryAfter
	}
	return delay
}

// billingDay 返回业务时区自然日 YYYY-MM-DD（与 usage 查询的 timezone 同口径）。
func billingDay(t time.Time) string { return t.In(usageLocation()).Format("2006-01-02") }

func validDayKey(day string) bool {
	if len(day) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", day)
	return err == nil && day[4] == '-' && day[7] == '-'
}

// ---------------------------------------------------------------------------
// 解析与严格校验（FR-BILL-004）
// ---------------------------------------------------------------------------

func invalidPagination() error {
	return &UsageFetchError{Code: UsageCodeInvalidPagination, Retry: 15 * time.Minute}
}

func invalidRecord() error {
	return &UsageFetchError{Code: UsageCodeInvalidUsageRecord, Pause: true}
}

func invalidPayload() error {
	return &UsageFetchError{Code: UsageCodeInvalidUsagePayload, Pause: true}
}

func invalidCost() error {
	return &UsageFetchError{Code: UsageCodeInvalidCost, Pause: true}
}

type usageEnvelope struct {
	Code json.RawMessage `json:"code"`
	Data json.RawMessage `json:"data"`
}

type usageData struct {
	Items    []json.RawMessage `json:"items"`
	Total    *int              `json:"total"`
	Page     *int              `json:"page"`
	PageSize *int              `json:"page_size"`
	Pages    json.RawMessage   `json:"pages"`
}

// parseSub2APIUsagePage 解析并校验一页 usage 响应（FR-BILL-004）。
// 校验失败一律拒绝整页：可疑数据不入账本，不做"尽力而为"的截断。
func parseSub2APIUsagePage(raw []byte, model, day string, wantPage, wantSize int) (Sub2APIUsagePage, error) {
	result := Sub2APIUsagePage{}
	var env usageEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return result, invalidPayload()
	}
	// code 必须明确为 0（上游不同版本可能给数字 0 或字符串 "0"）。
	if !isJSONZero(env.Code) || len(env.Data) == 0 || string(env.Data) == "null" {
		return result, invalidPayload()
	}
	var d usageData
	if err := json.Unmarshal(env.Data, &d); err != nil {
		return result, invalidPayload()
	}
	// items 必须存在且非 null（空页用 []）；缺失/为 null 视为非法报文。
	if d.Items == nil || d.Total == nil || d.Page == nil || d.PageSize == nil {
		return result, invalidPayload()
	}
	if *d.Page != wantPage || *d.PageSize != wantSize || *d.Total < 0 {
		return result, invalidPagination()
	}
	if len(d.Items) > wantSize || len(d.Items) != min(wantSize, max(0, *d.Total-(wantPage-1)*wantSize)) {
		return result, invalidPagination()
	}
	// pages 是可选冗余字段；出现时校验它等于 ceil(total/size)（空页算 1 页）。
	if len(d.Pages) > 0 && string(d.Pages) != "null" {
		var pages *int
		expected := *d.Total / wantSize
		if *d.Total%wantSize != 0 {
			expected++
		}
		if expected == 0 {
			expected = 1
		}
		if json.Unmarshal(d.Pages, &pages) != nil || pages == nil || *pages != expected {
			return result, invalidPagination()
		}
	}

	result = Sub2APIUsagePage{
		Records:  make([]domain.Sub2APIUsageRecord, 0, len(d.Items)),
		Total:    *d.Total,
		Page:     *d.Page,
		PageSize: *d.PageSize,
	}

	var (
		prevTime time.Time
		prevID   int64
		seen     = make(map[int64]struct{}, len(d.Items))
	)
	wantModel := strings.TrimSpace(model)
	for i, rawItem := range d.Items {
		var row map[string]json.RawMessage
		if err := json.Unmarshal(rawItem, &row); err != nil || row == nil {
			return Sub2APIUsagePage{}, invalidPayload()
		}
		rec, at, err := parseUsageRecord(row, wantModel, day)
		if err != nil {
			return Sub2APIUsagePage{}, err
		}
		if _, dup := seen[rec.ID]; dup {
			return Sub2APIUsagePage{}, invalidRecord()
		}
		seen[rec.ID] = struct{}{}
		// 严格 (created_at,id) 倒序：后一行必须严格更旧（时间更早，或同时间 ID 更小）。
		if i > 0 && !positionOlder(at, rec.ID, prevTime, prevID) {
			return Sub2APIUsagePage{}, invalidRecord()
		}
		prevTime, prevID = at, rec.ID
		result.Records = append(result.Records, rec)
	}
	return result, nil
}

// positionOlder 判断 (at,id) 是否严格早于 (otherAt,otherID)。
func positionOlder(at time.Time, id int64, otherAt time.Time, otherID int64) bool {
	if at.Before(otherAt) {
		return true
	}
	if at.After(otherAt) {
		return false
	}
	return id < otherID
}

// parseUsageRecord 解析并校验一行 usage 记录。
func parseUsageRecord(row map[string]json.RawMessage, wantModel, day string) (domain.Sub2APIUsageRecord, time.Time, error) {
	var rec domain.Sub2APIUsageRecord
	if raw, ok := row["id"]; !ok || json.Unmarshal(raw, &rec.ID) != nil || rec.ID <= 0 {
		return rec, time.Time{}, invalidRecord()
	}
	if raw, ok := row["request_id"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &rec.RequestID) != nil {
			return rec, time.Time{}, invalidRecord()
		}
	}
	if len(rec.RequestID) > usageMaxRequestIDLen {
		return rec, time.Time{}, invalidRecord()
	}
	if raw, ok := row["model"]; ok {
		if json.Unmarshal(raw, &rec.Model) != nil {
			return rec, time.Time{}, invalidRecord()
		}
	}
	rec.Model = strings.TrimSpace(rec.Model)
	// 模型必须与查询一致（大小写不敏感）：上游忽略 model 过滤时拒绝整页。
	if !strings.EqualFold(rec.Model, wantModel) {
		return rec, time.Time{}, invalidRecord()
	}
	if raw, ok := row["created_at"]; ok {
		if json.Unmarshal(raw, &rec.CreatedAt) != nil {
			return rec, time.Time{}, invalidRecord()
		}
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.CreatedAt))
	if err != nil || at.Year() < 2000 || at.Year() > 2200 {
		return rec, time.Time{}, invalidRecord()
	}
	// 业务日必须等于查询日：上游若忽略日期过滤，行会落在别的业务日（FR-BILL-002）。
	if billingDay(at) != day {
		return rec, time.Time{}, &UsageFetchError{Code: UsageCodeIgnoredDateFilter, Pause: true}
	}

	// 计数字段：缺失/null 保持 nil；类型/范围非法拒绝整页（不猜测）。
	count := func(name string, required bool) (*int64, error) {
		raw, ok := row[name]
		if !ok || string(raw) == "null" {
			return nil, nil
		}
		var n int64
		if err := json.Unmarshal(raw, &n); err != nil || n < 0 || n > usageMaxCount {
			if required {
				return nil, invalidRecord()
			}
			return nil, nil
		}
		return &n, nil
	}
	for _, field := range []struct {
		name  string
		dst   **int64
		count bool
	}{
		{"input_tokens", &rec.InputTokens, true},
		{"output_tokens", &rec.OutputTokens, true},
		{"cache_read_tokens", &rec.CacheReadTokens, true},
		{"cache_creation_tokens", &rec.CacheCreationTokens, true},
		{"quota", &rec.QuotaUnits, true},
		{"duration_ms", &rec.RequestTimeMs, true},
	} {
		value, e := count(field.name, field.count)
		if e != nil {
			return rec, time.Time{}, e
		}
		*field.dst = value
	}
	// 图片 token 只用于定价上下文：读不出保持未知，不因可选字段拒绝整页。
	rec.ImageInputTokens, _ = count("image_input_tokens", false)
	rec.ImageOutputTokens, _ = count("image_output_tokens", false)

	// 金额/倍率：十进制字符串（数字也接受），全程 big.Rat，不经过 float；null/缺失保持 nil。
	decimal := func(name string) (*string, error) {
		raw, ok := row[name]
		if !ok || string(raw) == "null" {
			return nil, nil
		}
		text := strings.TrimSpace(string(raw))
		var quoted string
		if json.Unmarshal(raw, &quoted) == nil {
			text = quoted
		}
		value, e := domain.NormalizeDecimalString(text)
		if e != nil {
			return nil, invalidCost()
		}
		return value, nil
	}
	for _, field := range []struct {
		name string
		dst  **string
	}{
		{"actual_cost", &rec.ActualCostUSD},
		{"total_cost", &rec.ListedCostUSD},
		{"input_cost", &rec.InputCostUSD},
		{"output_cost", &rec.OutputCostUSD},
		{"cache_read_cost", &rec.CacheReadCostUSD},
		{"cache_creation_cost", &rec.CacheCreationCostUSD},
		{"rate_multiplier", &rec.RateMultiplier},
	} {
		value, e := decimal(field.name)
		if e != nil {
			return rec, time.Time{}, e
		}
		*field.dst = value
	}

	// 定价上下文（长上下文标记/服务档位/计费模式）：读不出留空，不决定金额。
	if raw, ok := row["long_context_billing_applied"]; ok && string(raw) != "null" {
		var applied bool
		if json.Unmarshal(raw, &applied) == nil {
			rec.LongContextBillingApplied = &applied
		}
	}
	rec.ServiceTier = optionalUsageText(row["service_tier"])
	rec.BillingMode = optionalUsageText(row["billing_mode"])
	return rec, at, nil
}

// optionalUsageText 读取可选文本上下文：类型非法/超长返回空串。
func optionalUsageText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	text = strings.TrimSpace(text)
	if len(text) > usageMaxTextLen {
		return ""
	}
	return text
}

// ClassifyUsageError 把任意错误归类为 UsageFetchError：已知分类原样返回，
// 其它一律按上游不可达（5 分钟）处理（FR-BILL-007）。
func ClassifyUsageError(err error) *UsageFetchError {
	var fetchErr *UsageFetchError
	if errors.As(err, &fetchErr) && fetchErr != nil {
		return fetchErr
	}
	return &UsageFetchError{Code: UsageCodeUpstreamUnavailable, Retry: 5 * time.Minute}
}
