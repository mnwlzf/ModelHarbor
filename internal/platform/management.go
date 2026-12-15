// 本文件实现 Sub2API 管理快照同步（5 类 GET + 分页）与共用管理面 HTTP 客户端。
//
// 需求编号：MH-SPEC-02 FR-UP-013/014/015/016/018/019/020、FR-UP-040；
// NFR-SEC-006/010。契约见 docs/plan-m4.md §4。
//
// 约束：
//   - 一次快照 = 5 类 GET 完整成功才返回；任何一项失败由调用方保留旧快照（FR-UP-015）；
//   - 管理请求单请求 15s、同步整体 60s、单响应 ≤4 MiB、不跟随重定向（FR-UP-015）；
//   - 响应信封必须 code==0 且 data 非空；错误不携带上游正文/URL/凭证（NFR-SEC-010）；
//   - 快照只复制白名单字段；密钥保留在内存供导入匹配，带 json:"-"，不落库/不出响应。
package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"modelharbor/internal/domain"
)

const (
	// managementRequestTimeout 是单次管理请求（含读取响应体）的超时（FR-UP-015）。
	managementRequestTimeout = 15 * time.Second
	// managementSyncTimeout 是一次完整快照同步的整体超时（FR-UP-015）。
	managementSyncTimeout = 60 * time.Second
	// managementResponseLimit 是单响应上限 4 MiB（FR-UP-015）。
	managementResponseLimit = 4 << 20
	// managementMaxPages / managementMaxItems 是分页安全上限（FR-UP-015）。
	managementMaxPages = 100
	managementMaxItems = 10000
	// managementPageSize 是请求上游分页时固定使用的页大小（FR-UP-013）。
	managementPageSize = 100
	// managementMaxSecretLen 是管理凭证/调用密钥的长度上限。
	managementMaxSecretLen = 8192
	// managementMaxKeyNameBytes 是上游 Key 名称长度上限（与写回校验一致）。
	managementMaxKeyNameBytes = 200
)

var (
	// errManagementInvalidResponse 表示管理接口的信封/分页/字段格式非法。
	errManagementInvalidResponse = errors.New("Sub2API 管理响应格式或状态无效")
	// errManagementInvalidData 表示快照字段校验失败（整体失败，不返回部分结果）。
	errManagementInvalidData = errors.New("Sub2API 管理数据格式不完整或无效")
	// errManagementRequestFailed 表示管理请求网络失败；错误不携带 URL/凭证/上游正文。
	errManagementRequestFailed = errors.New("Sub2API 管理请求失败")
)

// managementClient 是管理面 HTTP 请求的公共封装：站点地址已规范化、附带站点自定义头。
type managementClient struct {
	site domain.Site
	base string
}

// newManagementClient 校验并规范化站点根地址（FR-UP-001）。
func newManagementClient(site domain.Site) (*managementClient, error) {
	base, err := ValidateSiteURL(site.BaseURL)
	if err != nil {
		return nil, errors.New("Sub2API 站点地址非法")
	}
	return &managementClient{site: site, base: base}, nil
}

// newManagementHTTPClient 返回管理面请求客户端：复用进程传输层，不跟随重定向（NFR-SEC-006）。
// 单请求超时由每次请求的 context 控制（覆盖响应体读取），因此不设置 http.Client.Timeout。
func newManagementHTTPClient() *http.Client {
	return &http.Client{
		Transport: transport(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// do 发送一次管理面请求并返回状态码与响应体。
//
// 约定：
//   - 单请求 15s 超时、响应上限 4 MiB、不跟随重定向（FR-UP-015）；
//   - 仅 2xx 读取响应体；非 2xx 只读少量字节后丢弃，调用方按状态码分类；
//   - credential 为空时不发送 Authorization（/auth/refresh 不带管理凭证）；
//   - 网络/超时/读取失败返回归一化错误，不包含 URL、凭证或上游响应正文（NFR-SEC-010）。
func (c *managementClient) do(ctx context.Context, method, path, credential string, body []byte) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, managementRequestTimeout)
	defer cancel()

	u, err := joinURLWithQuery(c.base, path)
	if err != nil {
		return 0, nil, errManagementRequestFailed
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, u, reader)
	if err != nil {
		return 0, nil, errManagementRequestFailed
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", adapterUserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	if err := ApplyCustomHeaders(req.Header, c.site.Options.CustomHeaders); err != nil {
		return 0, nil, errors.New("Sub2API 站点自定义请求头非法")
	}

	resp, err := newManagementHTTPClient().Do(req)
	if err != nil {
		return 0, nil, managementTransportError(reqCtx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, nil, nil
	}
	raw, err := readLimited(resp.Body, managementResponseLimit)
	if err != nil {
		if reqCtx.Err() != nil {
			return 0, nil, managementTransportError(reqCtx, reqCtx.Err())
		}
		return resp.StatusCode, nil, errors.New("Sub2API 管理响应过大或读取失败")
	}
	return resp.StatusCode, raw, nil
}

// managementTransportError 归一化传输层错误，同时保留可判定的超时/取消语义，
// 供上层把同步失败映射为 sync_timeout（FR-UP-015/040）。
func managementTransportError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("Sub2API 管理请求超时: %w", context.DeadlineExceeded)
	}
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("Sub2API 管理请求已取消: %w", context.Canceled)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("Sub2API 管理请求超时: %w", context.DeadlineExceeded)
	}
	return errManagementRequestFailed
}

// parseManagementData 校验管理响应信封 `{code:0,data:...}`（FR-UP-015）。
// 返回已去空白、非空的 data 原文；data 为 null 时原样返回，由调用方决定是否接受。
func parseManagementData(raw []byte) (json.RawMessage, error) {
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil || *envelope.Code != 0 {
		return nil, errManagementInvalidResponse
	}
	data := bytes.TrimSpace(envelope.Data)
	if len(data) == 0 {
		return nil, errManagementInvalidResponse
	}
	return data, nil
}

// getData 发送管理 GET 并返回信封中的 data：
// 401 → ErrManagementUnauthorized；非 200 → 带状态码的错误；code!=0/缺 data → 格式错误。
// allowNull 仅用于 `/groups/rates`：部分上游版本以 null 表示"无倍率覆盖"（不伪造 0/1）。
func (c *managementClient) getData(ctx context.Context, path, credential string, allowNull bool) (json.RawMessage, error) {
	status, raw, err := c.do(ctx, http.MethodGet, path, credential, nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized {
		return nil, ErrManagementUnauthorized
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("Sub2API 管理接口返回 HTTP %d", status)
	}
	data, err := parseManagementData(raw)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(data, []byte("null")) {
		if allowNull {
			return data, nil
		}
		return nil, errManagementInvalidResponse
	}
	return data, nil
}

// managementList 读取分页列表（FR-UP-013/015）：
//   - `/keys` 只接受分页对象；`/groups/available` 允许首页直接返回完整数组；
//   - 每页请求 page/page_size=100/sort_by=id/sort_order=asc；
//   - 校验 items/total/page/page_size 与可选 pages；total ≤ 10000、pages ≤ 100；
//   - 页间 total/page_size 必须一致；空页、缺项、重复页、总数不符 → 整体失败。
func managementList[T any](ctx context.Context, c *managementClient, path, credential string, allowArray bool) ([]T, error) {
	out := make([]T, 0)
	expectedTotal, expectedSize := -1, 0
	for page := 1; page <= managementMaxPages; page++ {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		query := url.Values{
			"page":       {strconv.Itoa(page)},
			"page_size":  {strconv.Itoa(managementPageSize)},
			"sort_by":    {"id"},
			"sort_order": {"asc"},
		}
		data, err := c.getData(ctx, path+sep+query.Encode(), credential, false)
		if err != nil {
			return nil, err
		}
		// 首页直接数组：只对 groups/available 开放（参考实现兼容旧版上游）。
		if allowArray && page == 1 && len(data) > 0 && data[0] == '[' {
			var items []T
			if err := json.Unmarshal(data, &items); err != nil || items == nil || len(items) > managementMaxItems {
				return nil, errors.New("Sub2API 列表数据无效")
			}
			return items, nil
		}
		var body struct {
			Items []T  `json:"items"`
			Total *int `json:"total"`
			Page  *int `json:"page"`
			Size  *int `json:"page_size"`
			Pages *int `json:"pages"`
		}
		if err := json.Unmarshal(data, &body); err != nil || body.Items == nil || body.Total == nil || body.Page == nil || body.Size == nil {
			return nil, errors.New("Sub2API 分页元数据不完整")
		}
		total, size := *body.Total, *body.Size
		if total < 0 || total > managementMaxItems || *body.Page != page || size < 1 || size > 1000 {
			return nil, errors.New("Sub2API 分页元数据无效")
		}
		pages := (total + size - 1) / size
		if pages == 0 {
			pages = 1
		}
		if pages > managementMaxPages || (body.Pages != nil && *body.Pages != pages) {
			return nil, errors.New("Sub2API 分页总数无效")
		}
		if page == 1 {
			expectedTotal, expectedSize = total, size
		} else if total != expectedTotal || size != expectedSize {
			return nil, errors.New("Sub2API 分页集合在同步期间发生变化")
		}
		wanted := size
		if remain := total - len(out); remain < wanted {
			wanted = remain
		}
		if wanted < 0 || len(body.Items) != wanted {
			return nil, errors.New("Sub2API 分页不完整或重复")
		}
		out = append(out, body.Items...)
		if len(out) == total {
			return out, nil
		}
	}
	return nil, errors.New("Sub2API 分页超过安全上限")
}

// 上游管理接口的线上字段（snake_case）；与 domain 的 camelCase 快照类型显式映射。
type managementProfileWire struct {
	ID          int64    `json:"id"`
	Username    string   `json:"username"`
	Status      string   `json:"status"`
	Balance     *float64 `json:"balance"`
	Frozen      *float64 `json:"frozen_balance"`
	Concurrency *int     `json:"concurrency"`
	RPM         *int     `json:"rpm_limit"`
	Groups      []int64  `json:"allowed_groups"`
}

type managementGroupWire struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	Platform     string   `json:"platform"`
	Status       string   `json:"status"`
	Subscription string   `json:"subscription_type"`
	Rate         *float64 `json:"rate_multiplier"`
	RPM          *int     `json:"rpm_limit"`
	PeakEnabled  bool     `json:"peak_rate_enabled"`
	PeakStart    string   `json:"peak_start"`
	PeakEnd      string   `json:"peak_end"`
	PeakRate     *float64 `json:"peak_rate_multiplier"`
}

type managementUsageWire struct {
	TodayActual   *float64 `json:"today_actual_cost"`
	TotalActual   *float64 `json:"total_actual_cost"`
	TodayCost     *float64 `json:"today_cost"`
	TotalCost     *float64 `json:"total_cost"`
	TodayRequests *int64   `json:"today_requests"`
	TotalRequests *int64   `json:"total_requests"`
	TodayTokens   *int64   `json:"today_tokens"`
	TotalTokens   *int64   `json:"total_tokens"`
}

type managementKeyWire struct {
	ID        int64    `json:"id"`
	UserID    int64    `json:"user_id"`
	Name      string   `json:"name"`
	Secret    string   `json:"key"`
	Status    string   `json:"status"`
	GroupID   *int64   `json:"group_id"`
	Quota     *float64 `json:"quota"`
	QuotaUsed *float64 `json:"quota_used"`
	ExpiresAt string   `json:"expires_at"`
	Whitelist []string `json:"ip_whitelist"`
	Blacklist []string `json:"ip_blacklist"`
	Limit5h   *float64 `json:"rate_limit_5h"`
	Limit1d   *float64 `json:"rate_limit_1d"`
	Limit7d   *float64 `json:"rate_limit_7d"`
}

// SyncSub2APIForSite 读取 Sub2API 管理快照（FR-UP-013/015）。
//
// 所有数据完整且通过校验才返回；任何一项失败都返回零值快照与错误，调用方据此保留旧快照。
// 管理凭证只用于本次请求，不进入快照、错误或日志。
func SyncSub2APIForSite(ctx context.Context, site domain.Site, management string) (domain.ManagementSnapshot, error) {
	snapshot, err := syncSub2APIForSite(ctx, site, management)
	if err != nil {
		return domain.ManagementSnapshot{}, err
	}
	return snapshot, nil
}

func syncSub2APIForSite(ctx context.Context, site domain.Site, management string) (domain.ManagementSnapshot, error) {
	fail := func() (domain.ManagementSnapshot, error) {
		return domain.ManagementSnapshot{}, errManagementInvalidData
	}
	// 管理凭证是用户会话令牌；空白/换行/超长直接拒绝，不发请求。
	if !ValidSessionSecret(management) {
		return fail()
	}
	c, err := newManagementClient(site)
	if err != nil {
		return fail()
	}
	syncCtx, cancel := context.WithTimeout(ctx, managementSyncTimeout)
	defer cancel()

	// 1) 账号资料：/api/v1/auth/me
	profileData, err := c.getData(syncCtx, "/api/v1/auth/me", management, false)
	if err != nil {
		return domain.ManagementSnapshot{}, err
	}
	var profile managementProfileWire
	if err := json.Unmarshal(profileData, &profile); err != nil {
		return fail()
	}
	if profile.ID <= 0 ||
		(profile.Status != "active" && profile.Status != "disabled") ||
		profile.Balance == nil || !finite(*profile.Balance) ||
		!nonNegative(profile.Frozen) || !nonNegativeInt(profile.Concurrency) || !nonNegativeInt(profile.RPM) {
		return fail()
	}

	// 2) 可用分组：/api/v1/groups/available（首页允许数组，也接受分页对象）
	groups, err := managementList[managementGroupWire](syncCtx, c, "/api/v1/groups/available", management, true)
	if err != nil {
		return domain.ManagementSnapshot{}, err
	}
	// 3) 用户分组覆盖倍率：/api/v1/groups/rates（null / 空对象 = 无覆盖，保持 userRate 为 nil）
	ratesData, err := c.getData(syncCtx, "/api/v1/groups/rates", management, true)
	if err != nil {
		return domain.ManagementSnapshot{}, err
	}
	rates := map[string]*float64{}
	if !bytes.Equal(ratesData, []byte("null")) {
		if err := json.Unmarshal(ratesData, &rates); err != nil {
			return fail()
		}
	}
	for id, rate := range rates {
		n, parseErr := strconv.ParseInt(id, 10, 64)
		if parseErr != nil || n <= 0 {
			return fail()
		}
		// null 覆盖值按"无覆盖"处理（不伪造 0）；非法数值整体失败。
		if rate != nil && (!finite(*rate) || *rate < 0) {
			return fail()
		}
	}

	snapshot := domain.ManagementSnapshot{
		Source:   "sub2api-management",
		SyncedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Groups:   make([]domain.ManagementGroup, 0, len(groups)),
		Keys:     make([]domain.ManagementKey, 0),
	}
	snapshot.Profile = domain.ManagementProfile{
		ID:            profile.ID,
		Username:      profile.Username,
		Balance:       profile.Balance,
		FrozenBalance: profile.Frozen,
		Concurrency:   profile.Concurrency,
		RPMLimit:      profile.RPM,
		Status:        profile.Status,
		AllowedGroups: profile.Groups,
	}

	groupIDs := make(map[int64]struct{}, len(groups))
	for _, g := range groups {
		// 必填字段完整且非负；重复分组 ID 整体失败（FR-UP-015）。
		if g.ID <= 0 || g.Name == "" || g.Platform == "" || g.Status == "" ||
			g.Rate == nil || !nonNegative(g.Rate) || !nonNegative(g.PeakRate) || !nonNegativeInt(g.RPM) {
			return fail()
		}
		if _, dup := groupIDs[g.ID]; dup {
			return fail()
		}
		groupIDs[g.ID] = struct{}{}
		var userRate *float64
		if r, ok := rates[strconv.FormatInt(g.ID, 10)]; ok && r != nil {
			v := *r
			userRate = &v
		}
		snapshot.Groups = append(snapshot.Groups, domain.ManagementGroup{
			ID:               g.ID,
			Name:             g.Name,
			Platform:         g.Platform,
			Status:           g.Status,
			SubscriptionType: g.Subscription,
			Rate:             g.Rate,
			UserRate:         userRate,
			PeakEnabled:      g.PeakEnabled,
			PeakStart:        g.PeakStart,
			PeakEnd:          g.PeakEnd,
			PeakRate:         g.PeakRate,
			RPMLimit:         g.RPM,
		})
	}

	// 4) 用量统计：/api/v1/usage/dashboard/stats（带业务时区名；上游可能忽略，timezone 固定记 upstream-server）
	statsPath := "/api/v1/usage/dashboard/stats?timezone=" + url.QueryEscape(UsageTimezone())
	usageData, err := c.getData(syncCtx, statsPath, management, false)
	if err != nil {
		return domain.ManagementSnapshot{}, err
	}
	var usage managementUsageWire
	if err := json.Unmarshal(usageData, &usage); err != nil {
		return fail()
	}
	if usage.TodayActual == nil || usage.TotalActual == nil || usage.TodayCost == nil || usage.TotalCost == nil ||
		!nonNegative(usage.TodayActual) || !nonNegative(usage.TotalActual) || !nonNegative(usage.TodayCost) || !nonNegative(usage.TotalCost) ||
		usage.TodayRequests == nil || usage.TotalRequests == nil || usage.TodayTokens == nil || usage.TotalTokens == nil ||
		*usage.TodayRequests < 0 || *usage.TotalRequests < 0 || *usage.TodayTokens < 0 || *usage.TotalTokens < 0 {
		return fail()
	}
	snapshot.Usage = domain.ManagementUsage{
		Timezone:          "upstream-server",
		TodayActualCost:   usage.TodayActual,
		TotalActualCost:   usage.TotalActual,
		TodayOriginalCost: usage.TodayCost,
		TotalOriginalCost: usage.TotalCost,
		TodayRequests:     usage.TodayRequests,
		TotalRequests:     usage.TotalRequests,
		TodayTokens:       usage.TodayTokens,
		TotalTokens:       usage.TotalTokens,
	}

	// 5) 调用 Key 列表：/api/v1/keys（完整分页）
	keys, err := managementList[managementKeyWire](syncCtx, c, "/api/v1/keys", management, false)
	if err != nil {
		return domain.ManagementSnapshot{}, err
	}
	keyIDs := make(map[int64]struct{}, len(keys))
	secrets := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if k.ID <= 0 || k.UserID != profile.ID ||
			!validManagementKeyName(k.Name) || strings.TrimSpace(k.Status) == "" ||
			!validManagementSecret(k.Secret) ||
			k.Quota == nil || k.QuotaUsed == nil ||
			!nonNegative(k.Quota) || !nonNegative(k.QuotaUsed) ||
			!nonNegative(k.Limit5h) || !nonNegative(k.Limit1d) || !nonNegative(k.Limit7d) ||
			(k.GroupID != nil && *k.GroupID <= 0) {
			return fail()
		}
		if _, dup := keyIDs[k.ID]; dup {
			return fail()
		}
		if _, dup := secrets[k.Secret]; dup {
			return fail()
		}
		if k.ExpiresAt != "" {
			if _, err := time.Parse(time.RFC3339, k.ExpiresAt); err != nil {
				return fail()
			}
		}
		keyIDs[k.ID] = struct{}{}
		secrets[k.Secret] = struct{}{}
		snapshot.Keys = append(snapshot.Keys, domain.ManagementKey{
			ID:          k.ID,
			Name:        k.Name,
			GroupID:     k.GroupID,
			Status:      k.Status,
			Quota:       k.Quota,
			QuotaUsed:   k.QuotaUsed,
			ExpiresAt:   k.ExpiresAt,
			IPWhitelist: k.Whitelist,
			IPBlacklist: k.Blacklist,
			RateLimit5h: k.Limit5h,
			RateLimit1d: k.Limit1d,
			RateLimit7d: k.Limit7d,
			Secret:      k.Secret,
		})
	}
	return snapshot, nil
}

// finite 报告 float 是否有限（NaN/Inf 不得作为金额或倍率）。
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// nonNegative 报告可选数值是否缺省或有限且非负。
func nonNegative(v *float64) bool { return v == nil || (finite(*v) && *v >= 0) }

// nonNegativeInt 报告可选整数是否缺省或非负。
func nonNegativeInt(v *int) bool { return v == nil || *v >= 0 }

// validManagementKeyName 校验上游 Key 名称：去空白后非空、不超长、不含控制字符。
func validManagementKeyName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > managementMaxKeyNameBytes {
		return false
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validManagementSecret 校验上游返回的调用 Key 是完整密钥而非掩码/空白/控制字符（FR-UP-013/015）。
// 计划未规定最小长度，这里不设长度下限；拒绝 `*`、`…`、`...` 掩码形态与任何非可打印 ASCII。
func validManagementSecret(s string) bool {
	if s == "" || len(s) > managementMaxSecretLen {
		return false
	}
	if strings.TrimSpace(s) != s || strings.ContainsAny(s, "*…") || strings.Contains(s, "...") {
		return false
	}
	for _, r := range s {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}
