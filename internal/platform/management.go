package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/jsonsafe"
)

const managementLimit = 4 * 1024 * 1024

// SyncSub2API returns an all-or-nothing, whitelisted snapshot. The caller must
// retain the last good snapshot on any error; no partial results are returned.
// Management credentials are user-session tokens, never inference API keys.
func SyncSub2API(ctx context.Context, base, management string) (domain.ManagementSnapshot, error) {
	return SyncSub2APIForSite(ctx, domain.Site{BaseURL: base}, management)
}
func SyncSub2APIForSite(ctx context.Context, site domain.Site, management string) (domain.ManagementSnapshot, error) {
	base := site.BaseURL
	fail := func() (domain.ManagementSnapshot, error) {
		return domain.ManagementSnapshot{}, fmt.Errorf("Sub2API 管理数据格式不完整或无效")
	}
	normalized, err := NormalizeURL(base)
	if err != nil {
		return fail()
	}
	if strings.TrimSpace(management) == "" || strings.ContainsAny(management, "\r\n") || len(management) > 8192 {
		return fail()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	c := managementClient{base: normalized, token: management, http: ManagementClient(site)}
	defer c.http.CloseIdleConnections()
	var profile struct {
		ID          int64    `json:"id"`
		Username    string   `json:"username"`
		Status      string   `json:"status"`
		Balance     *float64 `json:"balance"`
		Frozen      *float64 `json:"frozen_balance"`
		Concurrency *int     `json:"concurrency"`
		RPM         *int     `json:"rpm_limit"`
		Groups      []int64  `json:"allowed_groups"`
	}
	if err := c.get(ctx, "/auth/me", &profile); err != nil {
		return domain.ManagementSnapshot{}, err
	}
	if profile.ID <= 0 || (profile.Status != "active" && profile.Status != "disabled") || profile.Balance == nil || !finite(*profile.Balance) || !nonnegative(profile.Frozen) || !nonnegativeInt(profile.Concurrency) || !nonnegativeInt(profile.RPM) {
		return fail()
	}
	groups, err := managementList[managementGroup](ctx, &c, "/groups/available", true)
	if err != nil {
		return domain.ManagementSnapshot{}, err
	}
	var rates map[string]float64
	if err := c.get(ctx, "/groups/rates", &rates); err != nil {
		return domain.ManagementSnapshot{}, err
	}
	// A null map is used by some versions for no overrides; preserve nil user rates.
	for id, rate := range rates {
		n, e := strconv.ParseInt(id, 10, 64)
		if e != nil || n <= 0 || !finite(rate) || rate < 0 {
			return fail()
		}
	}
	snapshot := domain.ManagementSnapshot{Source: "sub2api-management", SyncedAt: time.Now().UTC().Format(time.RFC3339Nano), Groups: []domain.ManagementGroup{}, Keys: []domain.ManagementKey{}}
	snapshot.Profile = domain.ManagementProfile{ID: profile.ID, Username: profile.Username, Status: profile.Status, Balance: profile.Balance, FrozenBalance: profile.Frozen, Concurrency: profile.Concurrency, RPMLimit: profile.RPM, AllowedGroups: profile.Groups}
	groupIDs := map[int64]bool{}
	for _, g := range groups {
		if g.ID <= 0 || groupIDs[g.ID] || g.Name == "" || g.Platform == "" || g.Status == "" || g.Rate == nil || !nonnegative(g.Rate) || !nonnegative(g.PeakRate) || !nonnegativeInt(g.RPM) {
			return fail()
		}
		groupIDs[g.ID] = true
		var userRate *float64
		if r, ok := rates[strconv.FormatInt(g.ID, 10)]; ok {
			v := r
			userRate = &v
		}
		snapshot.Groups = append(snapshot.Groups, domain.ManagementGroup{ID: g.ID, Name: g.Name, Platform: g.Platform, Status: g.Status, SubscriptionType: g.Subscription, Rate: g.Rate, UserRate: userRate, PeakEnabled: g.PeakEnabled, PeakStart: g.PeakStart, PeakEnd: g.PeakEnd, PeakRate: g.PeakRate, RPMLimit: g.RPM})
	}
	var usage struct {
		TodayActual   *float64 `json:"today_actual_cost"`
		TotalActual   *float64 `json:"total_actual_cost"`
		TodayCost     *float64 `json:"today_cost"`
		TotalCost     *float64 `json:"total_cost"`
		TodayRequests *int64   `json:"today_requests"`
		TotalRequests *int64   `json:"total_requests"`
		TodayTokens   *int64   `json:"today_tokens"`
		TotalTokens   *int64   `json:"total_tokens"`
	}
	// Ask for the business zone by name. The upstream ignores this parameter today
	// (see the note below), but sending the configured zone keeps the request
	// honest and makes the behaviour obvious if the provider starts honouring it.
	statsPath := "/usage/dashboard/stats?timezone=" + url.QueryEscape(bizclock.Name())
	if err := c.get(ctx, statsPath, &usage); err != nil {
		return domain.ManagementSnapshot{}, err
	}
	if usage.TodayActual == nil || usage.TotalActual == nil || usage.TodayCost == nil || usage.TotalCost == nil || !nonnegative(usage.TodayActual) || !nonnegative(usage.TotalActual) || !nonnegative(usage.TodayCost) || !nonnegative(usage.TotalCost) || usage.TodayRequests == nil || usage.TotalRequests == nil || usage.TodayTokens == nil || usage.TotalTokens == nil || *usage.TodayRequests < 0 || *usage.TotalRequests < 0 || *usage.TodayTokens < 0 || *usage.TotalTokens < 0 {
		return fail()
	}
	// This upstream endpoint ignores the timezone parameter; "today" follows its server.
	snapshot.Usage = domain.ManagementUsage{Timezone: "upstream-server", TodayActualCost: usage.TodayActual, TotalActualCost: usage.TotalActual, TodayOriginalCost: usage.TodayCost, TotalOriginalCost: usage.TotalCost, TodayRequests: usage.TodayRequests, TotalRequests: usage.TotalRequests, TodayTokens: usage.TodayTokens, TotalTokens: usage.TotalTokens}
	keys, err := managementList[managementKey](ctx, &c, "/keys", false)
	if err != nil {
		return domain.ManagementSnapshot{}, err
	}
	ids := map[int64]bool{}
	secrets := map[string]bool{}
	for _, k := range keys {
		if k.ID <= 0 || ids[k.ID] || k.UserID != profile.ID || k.Name == "" || k.Status == "" || !validManagementSecret(k.Secret) || secrets[k.Secret] || k.Quota == nil || k.QuotaUsed == nil || !nonnegative(k.Quota) || !nonnegative(k.QuotaUsed) || !nonnegative(k.Limit5h) || !nonnegative(k.Limit1d) || !nonnegative(k.Limit7d) || k.GroupID != nil && *k.GroupID <= 0 {
			return fail()
		}
		if k.ExpiresAt != "" {
			if _, err := time.Parse(time.RFC3339, k.ExpiresAt); err != nil {
				return fail()
			}
		}
		ids[k.ID] = true
		secrets[k.Secret] = true
		snapshot.Keys = append(snapshot.Keys, domain.ManagementKey{ID: k.ID, Name: k.Name, GroupID: k.GroupID, Status: k.Status, Quota: k.Quota, QuotaUsed: k.QuotaUsed, ExpiresAt: k.ExpiresAt, IPWhitelist: k.Whitelist, IPBlacklist: k.Blacklist, RateLimit5h: k.Limit5h, RateLimit1d: k.Limit1d, RateLimit7d: k.Limit7d, Secret: k.Secret})
	}
	return snapshot, nil
}

type managementGroup struct {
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
type managementKey struct {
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
type managementClient struct {
	base, token string
	http        *http.Client
}

func (c *managementClient) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/v1"+path, nil)
	if err != nil {
		return fmt.Errorf("Sub2API 管理请求无效")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	res, err := diagnosticDo(c.http, req, managementOperation(path))
	if err != nil {
		return fmt.Errorf("Sub2API 管理请求失败、超时或已取消")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return ErrManagementUnauthorized
	}
	if res.StatusCode != 200 {
		return fmt.Errorf("Sub2API 管理接口返回 HTTP %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, managementLimit+1))
	if err != nil || len(raw) > managementLimit {
		return fmt.Errorf("Sub2API 管理响应过大或读取失败")
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if jsonsafe.Unmarshal(raw, &envelope) != nil || envelope.Code == nil || *envelope.Code != 0 || len(envelope.Data) == 0 {
		return fmt.Errorf("Sub2API 管理响应格式或状态无效")
	}
	if err := jsonsafe.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("Sub2API 管理数据格式不兼容")
	}
	return nil
}

// Arrays are accepted only for groups/available, whose source contract is a
// complete array. Paginated versions must supply consistent explicit metadata.
func managementList[T any](ctx context.Context, c *managementClient, path string, allowArray bool) ([]T, error) {
	out := []T{}
	expectedTotal, expectedSize := -1, 0
	for page := 1; page <= 100; page++ {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		var raw json.RawMessage
		query := url.Values{"page": {strconv.Itoa(page)}, "page_size": {"100"}, "sort_by": {"id"}, "sort_order": {"asc"}}
		if err := c.get(ctx, path+sep+query.Encode(), &raw); err != nil {
			return nil, err
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && trimmed[0] == '[' && allowArray && page == 1 {
			if jsonsafe.Unmarshal(raw, &out) != nil || out == nil || len(out) > 10000 {
				return nil, fmt.Errorf("Sub2API 分组列表无效")
			}
			return out, nil
		}
		var data struct {
			Items []T  `json:"items"`
			Total *int `json:"total"`
			Page  *int `json:"page"`
			Size  *int `json:"page_size"`
			Pages *int `json:"pages"`
		}
		if jsonsafe.Unmarshal(raw, &data) != nil || data.Items == nil || data.Total == nil || data.Page == nil || data.Size == nil || *data.Total < 0 || *data.Total > 10000 || *data.Page != page || *data.Size < 1 || *data.Size > 1000 {
			return nil, fmt.Errorf("Sub2API 分页元数据不完整")
		}
		total, size := *data.Total, *data.Size
		pages := (total + size - 1) / size
		if pages == 0 {
			pages = 1
		}
		if pages > 100 || data.Pages != nil && *data.Pages != pages {
			return nil, fmt.Errorf("Sub2API 分页总数无效")
		}
		if page == 1 {
			expectedTotal = total
			expectedSize = size
		} else if total != expectedTotal || size != expectedSize {
			return nil, fmt.Errorf("Sub2API 分页集合在同步期间发生变化")
		}
		wanted := size
		if remain := total - len(out); remain < wanted {
			wanted = remain
		}
		if wanted < 0 || len(data.Items) != wanted {
			return nil, fmt.Errorf("Sub2API 分页不完整或重复")
		}
		out = append(out, data.Items...)
		if len(out) == total {
			return out, nil
		}
	}
	return nil, fmt.Errorf("Sub2API 分页超过安全上限")
}
func finite(v float64) bool       { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func nonnegative(v *float64) bool { return v == nil || finite(*v) && *v >= 0 }
func nonnegativeInt(v *int) bool  { return v == nil || *v >= 0 }
func validManagementSecret(s string) bool {
	if len(s) < 8 || len(s) > 8192 || strings.TrimSpace(s) != s || strings.ContainsAny(s, "*… \r\n\t") || strings.Contains(s, "...") {
		return false
	}
	for _, r := range s {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}
