// 本文件为 mockupstream 增加 Sub2API 管理面端点（M4 Wave C；docs/plan-m4.md）。
//
// 覆盖：/api/v1/auth/me、/groups/available、/groups/rates、/usage/dashboard/stats、
// /keys（分页/详情/创建/更新/删除）、/auth/refresh、/v1/sub2api/billing。
// 仅用于测试与本地开发；不参与生产路由。字段形状与 internal/platform/management.go
// （plan-m4 §4）对齐。
package mockupstream

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// ManagementConfig 控制 mock 上游的 Sub2API 管理面。字段零值取合理默认（见 normalize）。
// 测试可在两次请求之间直接修改该结构（例如把某个 Key 的 Status 改为 inactive）以模拟上游变化。
type ManagementConfig struct {
	AccessToken  string
	RefreshToken string
	UserID       int64
	Username     string
	Status       string
	Balance      float64
	// BalanceSet 为 true 时保留 Balance 的原值（包括 0）；false 且 Balance=0 时使用默认 100。
	BalanceSet    bool
	FrozenBalance float64
	Concurrency   int
	RPMLimit      int
	AllowedGroups []int64
	Groups        []ManagementGroupConfig
	// GroupRates 是 /groups/rates 的返回（无覆盖则为空 map）；缺省时由 Groups[].UserRate 推导。
	GroupRates map[int64]float64
	Keys       []ManagementKeyConfig
	NextKeyID  int64

	// 用量统计（/usage/dashboard/stats）。金额为美元；0 是有效值。
	TodayActualCost float64
	TotalActualCost float64
	TodayCost       float64
	TotalCost       float64
	TodayRequests   int64
	TotalRequests   int64
	TodayTokens     int64
	TotalTokens     int64

	// FailPaths 按 "METHOD /path" 注入状态码（如 "GET /api/v1/auth/me": 500）。
	FailPaths map[string]int
	// BillingUnsupported 为 true 时 /v1/sub2api/billing 返回 404（模拟不支持该可选端点）。
	BillingUnsupported bool
}

// ManagementGroupConfig 是 mock 上游的一个分组。
type ManagementGroupConfig struct {
	ID               int64
	Name             string
	Platform         string
	Status           string
	SubscriptionType string
	Rate             *float64
	UserRate         *float64
	PeakEnabled      bool
	PeakStart        string
	PeakEnd          string
	PeakRate         *float64
	RPMLimit         *int
}

// ManagementKeyConfig 是 mock 上游的一个调用 Key。Secret 是完整密钥（用于导入匹配与调用鉴权）。
type ManagementKeyConfig struct {
	ID          int64
	Name        string
	Secret      string
	Status      string
	GroupID     *int64
	Quota       *float64
	QuotaUsed   *float64
	ExpiresAt   string
	IPWhitelist []string
	IPBlacklist []string
	RateLimit5h *float64
	RateLimit1d *float64
	RateLimit7d *float64
	// EffectiveRate 可覆盖 /v1/sub2api/billing 的 effective_rate_multiplier；缺省用分组。
	EffectiveRate *float64
}

func (c *ManagementConfig) normalize() {
	if c.AccessToken == "" {
		c.AccessToken = "mgmt-access-token"
	}
	if c.RefreshToken == "" {
		c.RefreshToken = "mgmt-refresh-token"
	}
	if c.UserID <= 0 {
		c.UserID = 1
	}
	if c.Username == "" {
		c.Username = "mock-user"
	}
	if c.Status == "" {
		c.Status = "active"
	}
	if c.Balance == 0 && !c.BalanceSet {
		c.Balance = 100
	}
	if len(c.Groups) == 0 {
		rate := 1.0
		c.Groups = []ManagementGroupConfig{{
			ID: 1, Name: "default", Platform: "openai", Status: "active",
			SubscriptionType: "standard", Rate: &rate,
		}}
	}
	if c.NextKeyID <= 0 {
		c.NextKeyID = 1000
		for _, key := range c.Keys {
			if key.ID >= c.NextKeyID {
				c.NextKeyID = key.ID + 1
			}
		}
	}
	if c.AllowedGroups == nil {
		for _, group := range c.Groups {
			c.AllowedGroups = append(c.AllowedGroups, group.ID)
		}
	}
}

func floatPtr(v float64) *float64 { return &v }
func intPtr(v int) *int           { return &v }

// managementBearer 返回请求携带的管理 Access Token。
func managementBearer(r *http.Request) string {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
		return parts[1]
	}
	return ""
}

// managementGate 处理管理面公共前置：配置存在、鉴权、失败注入。返回 false 表示已写响应。
func (s *Server) managementGate(w http.ResponseWriter, r *http.Request) (*ManagementConfig, bool) {
	if s.opts.Management == nil {
		s.writeJSON(w, http.StatusNotFound, map[string]any{"code": 404, "message": "management api not configured"})
		return nil, false
	}
	cfg := s.opts.Management
	cfg.normalize()
	if status, ok := cfg.FailPaths[r.Method+" "+r.URL.Path]; ok && status > 0 {
		s.writeManagementError(w, status, "injected failure")
		return nil, false
	}
	if r.URL.Path == "/api/v1/auth/refresh" {
		return cfg, true
	}
	if managementBearer(r) != cfg.AccessToken {
		s.writeManagementError(w, http.StatusUnauthorized, "management unauthorized")
		return nil, false
	}
	return cfg, true
}

func (s *Server) writeManagementError(w http.ResponseWriter, status int, message string) {
	s.writeJSON(w, status, map[string]any{"code": status, "message": message})
}

func (s *Server) writeManagementOK(w http.ResponseWriter, data any) {
	s.writeJSON(w, http.StatusOK, map[string]any{"code": 0, "data": data})
}

func (s *Server) buildManagementMux(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/auth/me", s.handleManagementMe)
	mux.HandleFunc("POST /api/v1/auth/refresh", s.handleManagementRefresh)
	mux.HandleFunc("GET /api/v1/groups/available", s.handleManagementGroups)
	mux.HandleFunc("GET /api/v1/groups/rates", s.handleManagementGroupRates)
	mux.HandleFunc("GET /api/v1/usage/dashboard/stats", s.handleManagementStats)
	mux.HandleFunc("GET /api/v1/keys", s.handleManagementKeys)
	mux.HandleFunc("POST /api/v1/keys", s.handleManagementCreateKey)
	mux.HandleFunc("GET /api/v1/keys/{id}", s.handleManagementKey)
	mux.HandleFunc("PUT /api/v1/keys/{id}", s.handleManagementUpdateKey)
	mux.HandleFunc("DELETE /api/v1/keys/{id}", s.handleManagementDeleteKey)
	mux.HandleFunc("GET /v1/sub2api/billing", s.handleManagementBilling)
}

func (s *Server) handleManagementMe(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	s.writeManagementOK(w, map[string]any{
		"id":             cfg.UserID,
		"username":       cfg.Username,
		"status":         cfg.Status,
		"balance":        cfg.Balance,
		"frozen_balance": cfg.FrozenBalance,
		"concurrency":    cfg.Concurrency,
		"rpm_limit":      cfg.RPMLimit,
		"allowed_groups": cfg.AllowedGroups,
	})
}

func (s *Server) handleManagementRefresh(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeManagementError(w, http.StatusBadRequest, "invalid refresh request")
		return
	}
	if body.RefreshToken == "" || body.RefreshToken != cfg.RefreshToken {
		s.writeManagementError(w, http.StatusUnauthorized, "invalid refresh token")
		return
	}
	s.mu.Lock()
	s.managementRefreshSeq++
	seq := s.managementRefreshSeq
	nextAccess := fmt.Sprintf("mock-access-%d", seq)
	nextRefresh := fmt.Sprintf("mock-refresh-%d", seq)
	cfg.AccessToken = nextAccess
	cfg.RefreshToken = nextRefresh
	s.mu.Unlock()
	s.writeManagementOK(w, map[string]any{
		"access_token":  nextAccess,
		"refresh_token": nextRefresh,
		"expires_in":    3600,
		"token_type":    "Bearer",
	})
}

func (s *Server) handleManagementGroups(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	page, err := usageInt(r.URL.Query().Get("page"), 1)
	if err != nil || page < 1 {
		s.writeManagementError(w, http.StatusBadRequest, "invalid page")
		return
	}
	pageSize, err := usageInt(r.URL.Query().Get("page_size"), 100)
	if err != nil || pageSize < 1 || pageSize > 1000 {
		s.writeManagementError(w, http.StatusBadRequest, "invalid page_size")
		return
	}
	items := make([]map[string]any, 0, len(cfg.Groups))
	for _, g := range cfg.Groups {
		rate := g.Rate
		if rate == nil {
			rate = floatPtr(1)
		}
		item := map[string]any{
			"id":                   g.ID,
			"name":                 g.Name,
			"platform":             defaultString(g.Platform, "openai"),
			"status":               defaultString(g.Status, "active"),
			"subscription_type":    defaultString(g.SubscriptionType, "standard"),
			"rate_multiplier":      rate,
			"rpm_limit":            g.RPMLimit,
			"peak_rate_enabled":    g.PeakEnabled,
			"peak_start":           g.PeakStart,
			"peak_end":             g.PeakEnd,
			"peak_rate_multiplier": g.PeakRate,
		}
		items = append(items, item)
	}
	total := len(items)
	pages := (total + pageSize - 1) / pageSize
	if pages == 0 {
		pages = 1
	}
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	s.writeManagementOK(w, map[string]any{
		"items":     items[start:end],
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"pages":     pages,
	})
}

func (s *Server) handleManagementGroupRates(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	rates := map[string]float64{}
	for id, rate := range cfg.GroupRates {
		rates[strconv.FormatInt(id, 10)] = rate
	}
	if len(rates) == 0 {
		for _, g := range cfg.Groups {
			if g.UserRate != nil {
				rates[strconv.FormatInt(g.ID, 10)] = *g.UserRate
			}
		}
	}
	s.writeManagementOK(w, rates)
}

func (s *Server) handleManagementStats(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	s.writeManagementOK(w, map[string]any{
		"today_actual_cost": cfg.TodayActualCost,
		"total_actual_cost": cfg.TotalActualCost,
		"today_cost":        cfg.TodayCost,
		"total_cost":        cfg.TotalCost,
		"today_requests":    cfg.TodayRequests,
		"total_requests":    cfg.TotalRequests,
		"today_tokens":      cfg.TodayTokens,
		"total_tokens":      cfg.TotalTokens,
	})
}

func managementKeyJSON(cfg *ManagementConfig, key ManagementKeyConfig) map[string]any {
	quota := key.Quota
	if quota == nil {
		quota = floatPtr(0)
	}
	used := key.QuotaUsed
	if used == nil {
		used = floatPtr(0)
	}
	return map[string]any{
		"id":            key.ID,
		"user_id":       cfg.UserID,
		"name":          key.Name,
		"key":           key.Secret,
		"status":        defaultString(key.Status, "active"),
		"group_id":      key.GroupID,
		"quota":         quota,
		"quota_used":    used,
		"expires_at":    key.ExpiresAt,
		"ip_whitelist":  defaultStrings(key.IPWhitelist),
		"ip_blacklist":  defaultStrings(key.IPBlacklist),
		"rate_limit_5h": key.RateLimit5h,
		"rate_limit_1d": key.RateLimit1d,
		"rate_limit_7d": key.RateLimit7d,
	}
}

func (s *Server) handleManagementKeys(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	page, err := usageInt(r.URL.Query().Get("page"), 1)
	if err != nil || page < 1 {
		s.writeManagementError(w, http.StatusBadRequest, "invalid page")
		return
	}
	pageSize, err := usageInt(r.URL.Query().Get("page_size"), 100)
	if err != nil || pageSize < 1 || pageSize > 1000 {
		s.writeManagementError(w, http.StatusBadRequest, "invalid page_size")
		return
	}
	items := make([]map[string]any, 0, len(cfg.Keys))
	for _, key := range cfg.Keys {
		items = append(items, managementKeyJSON(cfg, key))
	}
	total := len(items)
	pages := (total + pageSize - 1) / pageSize
	if pages == 0 {
		pages = 1
	}
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	s.writeManagementOK(w, map[string]any{
		"items":     items[start:end],
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"pages":     pages,
	})
}

func (s *Server) findManagementKey(cfg *ManagementConfig, id int64) *ManagementKeyConfig {
	for i := range cfg.Keys {
		if cfg.Keys[i].ID == id {
			return &cfg.Keys[i]
		}
	}
	return nil
}

func (s *Server) handleManagementKey(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeManagementError(w, http.StatusBadRequest, "invalid key id")
		return
	}
	key := s.findManagementKey(cfg, id)
	if key == nil {
		s.writeManagementError(w, http.StatusNotFound, "key not found")
		return
	}
	data := managementKeyJSON(cfg, *key)
	if key.GroupID != nil {
		for _, g := range cfg.Groups {
			if g.ID == *key.GroupID {
				rate := g.Rate
				if rate == nil {
					rate = floatPtr(1)
				}
				data["group"] = map[string]any{
					"id":                g.ID,
					"subscription_type": defaultString(g.SubscriptionType, "standard"),
					"rate_multiplier":   rate,
				}
				break
			}
		}
	}
	s.writeManagementOK(w, data)
}

func (s *Server) handleManagementCreateKey(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	var body struct {
		Name    string `json:"name"`
		GroupID *int64 `json:"group_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Name) == "" {
		s.writeManagementError(w, http.StatusBadRequest, "invalid key creation request")
		return
	}
	if body.GroupID == nil || *body.GroupID <= 0 {
		s.writeManagementError(w, http.StatusBadRequest, "group_id required")
		return
	}
	found := false
	for _, g := range cfg.Groups {
		if g.ID == *body.GroupID {
			found = true
			break
		}
	}
	if !found {
		s.writeManagementError(w, http.StatusBadRequest, "group not found")
		return
	}
	s.mu.Lock()
	id := cfg.NextKeyID
	cfg.NextKeyID++
	s.managementKeySeq++
	secret := fmt.Sprintf("sk-mock-%d-%d", id, s.managementKeySeq)
	s.mu.Unlock()
	cfg.Keys = append(cfg.Keys, ManagementKeyConfig{
		ID: id, Name: strings.TrimSpace(body.Name), Secret: secret,
		Status: "active", GroupID: body.GroupID,
	})
	s.writeManagementOK(w, map[string]any{
		"id":       id,
		"key":      secret,
		"name":     strings.TrimSpace(body.Name),
		"status":   "active",
		"group_id": *body.GroupID,
	})
}

func (s *Server) handleManagementUpdateKey(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeManagementError(w, http.StatusBadRequest, "invalid key id")
		return
	}
	key := s.findManagementKey(cfg, id)
	if key == nil {
		s.writeManagementError(w, http.StatusNotFound, "key not found")
		return
	}
	var body struct {
		Name      *string  `json:"name"`
		Status    *string  `json:"status"`
		Quota     *float64 `json:"quota"`
		ExpiresAt *string  `json:"expires_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeManagementError(w, http.StatusBadRequest, "invalid key update")
		return
	}
	if body.Name != nil {
		key.Name = strings.TrimSpace(*body.Name)
	}
	if body.Status != nil {
		key.Status = *body.Status
	}
	if body.Quota != nil {
		key.Quota = body.Quota
	}
	if body.ExpiresAt != nil {
		key.ExpiresAt = *body.ExpiresAt
	}
	s.writeManagementOK(w, managementKeyJSON(cfg, *key))
}

func (s *Server) handleManagementDeleteKey(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.managementGate(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeManagementError(w, http.StatusBadRequest, "invalid key id")
		return
	}
	for i := range cfg.Keys {
		if cfg.Keys[i].ID == id {
			cfg.Keys = append(cfg.Keys[:i], cfg.Keys[i+1:]...)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	s.writeManagementError(w, http.StatusNotFound, "key not found")
}

// handleManagementBilling 模拟可选端点 GET /v1/sub2api/billing（Bearer 调用密钥）。
func (s *Server) handleManagementBilling(w http.ResponseWriter, r *http.Request) {
	if s.opts.Management == nil {
		s.writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	cfg := s.opts.Management
	cfg.normalize()
	if cfg.BillingUnsupported {
		s.writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	token := bearerToken(r)
	if token == "" {
		s.writeUnauthorized(w)
		return
	}
	for _, key := range cfg.Keys {
		if key.Secret != token {
			continue
		}
		var group *ManagementGroupConfig
		if key.GroupID != nil {
			for i := range cfg.Groups {
				if cfg.Groups[i].ID == *key.GroupID {
					group = &cfg.Groups[i]
					break
				}
			}
		}
		groupRate := 1.0
		effective := 1.0
		if group != nil {
			if group.Rate != nil {
				groupRate = *group.Rate
			}
			effective = groupRate
			if group.UserRate != nil {
				effective = *group.UserRate
			}
		}
		if key.EffectiveRate != nil {
			effective = *key.EffectiveRate
		}
		if math.IsNaN(effective) || math.IsInf(effective, 0) {
			effective = 0
		}
		s.writeJSON(w, http.StatusOK, map[string]any{
			"object":                    "sub2api.key_billing",
			"schema_version":            1,
			"billing_scope":             "token",
			"effective_rate_multiplier": effective,
			"group_rate_multiplier":     groupRate,
		})
		return
	}
	s.writeUnauthorized(w)
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func defaultStrings(value []string) []string {
	if value == nil {
		return []string{}
	}
	return value
}
