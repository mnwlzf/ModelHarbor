package domain

import (
	"fmt"
	"strings"
)

// SourceSet 实现来源授权（FR-DK-017~020）：
// 三级 ID 与三层名称规则都取并集；任意一层命中即授权；空约束=不限。
type SourceSet struct {
	siteIDs    map[int64]struct{}
	accountIDs map[int64]struct{}
	tokenIDs   map[int64]struct{}

	siteRules    []Pattern
	accountRules []Pattern
	tokenRules   []Pattern
}

func NewSourceSet(p KeyPolicy) (*SourceSet, error) {
	set := &SourceSet{
		siteIDs:    idSet(p.SiteIDs),
		accountIDs: idSet(p.AccountIDs),
		tokenIDs:   idSet(p.TokenIDs),
	}
	var err error
	if set.siteRules, err = compileLayer("site", p.SourceRules.Site); err != nil {
		return nil, err
	}
	if set.accountRules, err = compileLayer("account", p.SourceRules.Account); err != nil {
		return nil, err
	}
	if set.tokenRules, err = compileLayer("token", p.SourceRules.Token); err != nil {
		return nil, err
	}
	return set, nil
}

func compileLayer(layer string, rules []string) ([]Pattern, error) {
	if len(rules) > maxSourceRulesPerLayer {
		return nil, Invalid(CodeInvalidScope, "来源规则 %s 每层最多 %d 条", layer, maxSourceRulesPerLayer)
	}
	out := make([]Pattern, 0, len(rules))
	for _, raw := range rules {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		p, err := ParsePattern(raw)
		if err != nil {
			return nil, Invalid(CodeInvalidScope, "来源规则 %s:%q：%s", layer, raw, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func idSet(ids []int64) map[int64]struct{} {
	if len(ids) == 0 {
		return nil
	}
	out := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

// Configured 表示是否配置了任何来源约束；未配置 = 不限（与参考实现一致）。
func (s *SourceSet) Configured() bool {
	return len(s.siteIDs) > 0 || len(s.accountIDs) > 0 || len(s.tokenIDs) > 0 ||
		len(s.siteRules) > 0 || len(s.accountRules) > 0 || len(s.tokenRules) > 0
}

// Allows 只回答"是否在授权范围内"；能否真正使用由路由/证据层再判（FR-DK-021）。
func (s *SourceSet) Allows(src Source) bool {
	if !s.Configured() {
		return true
	}
	if _, ok := s.siteIDs[src.SiteID]; ok && src.SiteID != 0 {
		return true
	}
	if _, ok := s.accountIDs[src.AccountID]; ok && src.AccountID != 0 {
		return true
	}
	if _, ok := s.tokenIDs[src.TokenID]; ok && src.TokenID != 0 {
		return true
	}
	if src.SiteName != "" && matchAny(s.siteRules, src.SiteName) {
		return true
	}
	if src.AccountName != "" && matchAny(s.accountRules, src.AccountName) {
		return true
	}
	if src.TokenName != "" && matchAny(s.tokenRules, src.TokenName) {
		return true
	}
	return false
}

func matchAny(rules []Pattern, name string) bool {
	for _, r := range rules {
		if r.Matches(name) {
			return true
		}
	}
	return false
}

// Validate 校验 KeyPolicy 的静态约束（MH-SPEC-03 §3 / FR-DK-028）。
// 不检查"模型是否属于已存在路由"（需要目录事实，由 HTTP 层补充）。
func (p *KeyPolicy) Validate() error {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return Invalid(CodeInvalidKeyPolicy, "请配置名称、非负限流（0 表示无限制）和有效的来源/倍率/金额范围")
	}
	if len([]rune(name)) > 200 {
		return Invalid(CodeInvalidKeyPolicy, "名称不能超过 200 字符")
	}
	if p.ExpiresAt != nil && p.ExpiresAt.IsZero() {
		return Invalid(CodeInvalidExpiry, "到期时间非法")
	}
	if p.MaxRPM < 0 || p.MaxRPM > 100000 {
		return Invalid(CodeInvalidKeyPolicy, "每分钟请求上限必须在 0–100000 之间")
	}
	if p.MaxInflight < 0 || p.MaxInflight > 1000 {
		return Invalid(CodeInvalidKeyPolicy, "并发上限必须在 0–1000 之间")
	}
	if p.MinRate != nil && *p.MinRate < 0 || p.MaxRate != nil && *p.MaxRate < 0 {
		return Invalid(CodeInvalidKeyPolicy, "倍率不能为负")
	}
	if p.MinRate != nil && p.MaxRate != nil && *p.MinRate > *p.MaxRate {
		return Invalid(CodeInvalidKeyPolicy, "最小倍率不能大于最大倍率")
	}
	if p.BudgetMicro != nil && *p.BudgetMicro < 0 {
		return Invalid(CodeInvalidKeyPolicy, "预算不能为负")
	}
	if p.MaxRequestMicro != nil && *p.MaxRequestMicro < 0 {
		return Invalid(CodeInvalidKeyPolicy, "单请求上限不能为负")
	}
	if p.Strategy != "" && !StrategyValid(p.Strategy) {
		return Invalid(CodeInvalidKeyPolicy, "调度策略非法：%s", p.Strategy)
	}
	if len(p.SiteIDs) > 1000 || len(p.AccountIDs) > 1000 || len(p.TokenIDs) > 1000 {
		return Invalid(CodeInvalidScope, "三级来源 ID 各最多 1000 条")
	}
	if err := validateIDs(p.SiteIDs); err != nil {
		return Invalid(CodeInvalidScope, "站点 ID 非法：%s", err)
	}
	if err := validateIDs(p.AccountIDs); err != nil {
		return Invalid(CodeInvalidScope, "账号 ID 非法：%s", err)
	}
	if err := validateIDs(p.TokenIDs); err != nil {
		return Invalid(CodeInvalidScope, "上游 Key ID 非法：%s", err)
	}
	for layer, rules := range map[string][]string{
		"site": p.SourceRules.Site, "account": p.SourceRules.Account, "token": p.SourceRules.Token,
	} {
		if len(rules) > maxSourceRulesPerLayer {
			return Invalid(CodeInvalidScope, "来源规则 %s 每层最多 %d 条", layer, maxSourceRulesPerLayer)
		}
		for _, raw := range rules {
			if _, err := ParsePattern(raw); err != nil {
				return Invalid(CodeInvalidScope, "来源规则 %s:%q：%s", layer, raw, err)
			}
		}
	}
	if p.Scope != nil {
		s := p.Scope.Normalize()
		if err := s.Validate(); err != nil {
			return err
		}
	}
	if len(p.Models) > 1000 {
		return Invalid(CodeInvalidModels, "旧版模型名单最多 1000 条")
	}
	for _, m := range p.Models {
		if !ValidModelName(m) {
			return Invalid(CodeInvalidModels, "模型名非法：%s", truncate(m, 64))
		}
	}
	return nil
}

func validateIDs(ids []int64) error {
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return fmt.Errorf("必须是正整数")
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("包含重复记录")
		}
		seen[id] = struct{}{}
	}
	return nil
}

// StrategyValid 校验调度策略名（FR-DK-009 / FR-RT-011）。
func StrategyValid(s string) bool {
	switch s {
	case StrategyPriority, StrategyRoundRobin, StrategyFairShare,
		StrategyCostFirst, StrategyStable, StrategyBalanced:
		return true
	}
	return false
}

// ValidModelName 校验模型名（FR-DK-014）。
func ValidModelName(name string) bool {
	if len(name) == 0 || len(name) > 200 {
		return false
	}
	for i, r := range name {
		if i == 0 {
			if !isAlphaNum(r) {
				return false
			}
			continue
		}
		if isAlphaNum(r) || r == '.' || r == '_' || r == ':' || r == '/' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func isAlphaNum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// RateWithin 判定有效倍率窗口（FR-DK-023）。rate=nil 表示无证据。
func (p KeyPolicy) RateWithin(rate *float64) (bool, string) {
	if p.MinRate == nil && p.MaxRate == nil {
		return true, ""
	}
	if rate == nil {
		return false, ReasonRateUnknown
	}
	if p.MinRate != nil && *rate < *p.MinRate {
		return false, ReasonRateBelowMinimum
	}
	if p.MaxRate != nil && *rate > *p.MaxRate {
		return false, ReasonRateAboveMaximum
	}
	return true, ""
}
