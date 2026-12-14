package domain

import (
	"fmt"
	"regexp"
	"strings"
)

// PatternKind 是模型/来源名称规则的语法类型（FR-DK-012）。
type PatternKind string

const (
	PatternExact PatternKind = "exact"
	PatternGlob  PatternKind = "glob"
	PatternRegex PatternKind = "regex"
)

const (
	maxRuleLength          = 200
	maxRulesPerList        = 200
	maxSourceRulesPerLayer = 100
)

// Pattern 是编译后的名称规则。零值不可用；请用 ParsePattern。
type Pattern struct {
	Raw  string
	Kind PatternKind

	literal string
	glob    string
	re      *regexp.Regexp
}

// ParsePattern 实现 FR-DK-012：
//   - 精确名：整串、大小写不敏感；
//   - glob：`*` 任意长度、`?` 单字符，整串匹配；
//   - `re:`：Go RE2，搜索匹配、大小写不敏感；
//   - `/…/flags`：去掉外层斜杠；i 恒开，m/s 保留，g/y/u/v/d 忽略，其它 flags 报错。
func ParsePattern(raw string) (Pattern, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Pattern{}, fmt.Errorf("规则不能为空")
	}
	if len([]rune(raw)) > maxRuleLength {
		return Pattern{}, fmt.Errorf("规则长度不能超过 %d 字符", maxRuleLength)
	}
	switch {
	case strings.HasPrefix(raw, "re:"):
		expr := strings.TrimPrefix(raw, "re:")
		if strings.TrimSpace(expr) == "" {
			return Pattern{}, fmt.Errorf("re: 后缺少表达式")
		}
		re, err := regexp.Compile("(?i)" + expr)
		if err != nil {
			return Pattern{}, fmt.Errorf("正则无法编译（RE2 语法）：%v；要排除某类请改用 exclude", err)
		}
		return Pattern{Raw: raw, Kind: PatternRegex, re: re}, nil
	case strings.HasPrefix(raw, "/"):
		idx := strings.LastIndex(raw[1:], "/")
		if idx < 0 {
			return Pattern{}, fmt.Errorf("字面量正则缺少结尾斜杠")
		}
		expr := raw[1 : 1+idx]
		flags := raw[1+idx+1:]
		if strings.TrimSpace(expr) == "" {
			return Pattern{}, fmt.Errorf("字面量正则缺少表达式")
		}
		var goFlags strings.Builder
		goFlags.WriteString("i")
		for _, f := range flags {
			switch f {
			case 'i':
				// i 恒开
			case 'm', 's':
				goFlags.WriteRune(f)
			case 'g', 'y', 'u', 'v', 'd':
				// 与 JS 兼容但 Go 无对应语义，忽略
			default:
				return Pattern{}, fmt.Errorf("不支持的正则 flag：%c", f)
			}
		}
		re, err := regexp.Compile("(?" + goFlags.String() + ")" + expr)
		if err != nil {
			return Pattern{}, fmt.Errorf("正则无法编译（RE2 语法）：%v", err)
		}
		return Pattern{Raw: raw, Kind: PatternRegex, re: re}, nil
	case strings.ContainsAny(raw, "*?"):
		return Pattern{Raw: raw, Kind: PatternGlob, glob: strings.ToLower(raw)}, nil
	default:
		return Pattern{Raw: raw, Kind: PatternExact, literal: strings.ToLower(raw)}, nil
	}
}

// Matches 大小写不敏感。非法模式不应到达这里；零值返回 false。
func (p Pattern) Matches(name string) bool {
	name = strings.ToLower(name)
	switch p.Kind {
	case PatternExact:
		return p.literal != "" && name == p.literal
	case PatternGlob:
		return globMatch(p.glob, name)
	case PatternRegex:
		return p.re != nil && p.re.MatchString(name)
	default:
		return false
	}
}

func (p Pattern) String() string { return p.Raw }

func (p Pattern) TypeLabel() string {
	switch p.Kind {
	case PatternGlob:
		return "通配"
	case PatternRegex:
		return "正则"
	default:
		return "精确名"
	}
}

// globMatch 整串匹配：* 任意长度，? 单个字符；不做路径分隔符特判
// （模型名可能含 `/`，规格要求整串匹配）。
func globMatch(pattern, s string) bool {
	p := []rune(pattern)
	t := []rune(s)
	// 迭代式带星号回溯，避免递归深度问题。
	pi, ti := 0, 0
	star := -1
	match := 0
	for ti < len(t) {
		if pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]) {
			pi++
			ti++
			continue
		}
		if pi < len(p) && p[pi] == '*' {
			star = pi
			match = ti
			pi++
			continue
		}
		if star >= 0 {
			pi = star + 1
			match++
			ti = match
			continue
		}
		return false
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// ModelScope 是 scope 字段（FR-DK-011）。
type ModelScope struct {
	Mode    string   `json:"mode"`
	Allow   []string `json:"allow,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
}

// Normalize 统一小写模式、去空白；mode=all 时清空 allow（FR-DK-011）。
func (s ModelScope) Normalize() ModelScope {
	s.Mode = strings.ToLower(strings.TrimSpace(s.Mode))
	s.Allow = TrimSpaceAll(s.Allow)
	s.Exclude = TrimSpaceAll(s.Exclude)
	if s.Mode == "all" {
		s.Allow = nil
	}
	return s
}

func (s ModelScope) Validate() error {
	if s.Mode != "all" && s.Mode != "allow" {
		return Invalid(CodeInvalidScopeModel, "模型范围模式必须是 all 或 allow")
	}
	if len(s.Allow) > maxRulesPerList || len(s.Exclude) > maxRulesPerList {
		return Invalid(CodeInvalidScopeModel, "模型规则允许/排除各最多 %d 条", maxRulesPerList)
	}
	for _, rule := range s.Allow {
		if _, err := ParsePattern(rule); err != nil {
			return Invalid(CodeInvalidScopeModel, "允许规则 %q：%s", rule, err)
		}
	}
	for _, rule := range s.Exclude {
		if _, err := ParsePattern(rule); err != nil {
			return Invalid(CodeInvalidScopeModel, "排除规则 %q：%s", rule, err)
		}
	}
	return nil
}

// Allows 实现 exclude 优先、all 忽略 allow、非法规则安全不匹配。
func (s ModelScope) Allows(model string) bool {
	for _, rule := range s.Exclude {
		if p, err := ParsePattern(rule); err == nil && p.Matches(model) {
			return false
		}
	}
	if s.Mode == "all" {
		return true
	}
	for _, rule := range s.Allow {
		if p, err := ParsePattern(rule); err == nil && p.Matches(model) {
			return true
		}
	}
	return false
}

// Explain 返回是否可见与命中的规则，供预演接口使用（FR-DK-033）。
func (s ModelScope) Explain(model string) (bool, string, string) {
	for _, rule := range s.Exclude {
		if p, err := ParsePattern(rule); err == nil && p.Matches(model) {
			return false, "", rule
		}
	}
	if s.Mode == "all" {
		return true, "", ""
	}
	for _, rule := range s.Allow {
		if p, err := ParsePattern(rule); err == nil && p.Matches(model) {
			return true, rule, ""
		}
	}
	return false, "", ""
}

// ModelsAllow 兼容旧版 models 精确名单（FR-DK-013）：空名单=不限。
// scope 非 nil 时由 scope 说了算。
func (p KeyPolicy) ModelsAllow(model string) (bool, string, string) {
	if p.Scope != nil {
		return p.Scope.Explain(model)
	}
	if len(p.Models) == 0 {
		return true, "", ""
	}
	for _, m := range p.Models {
		if strings.EqualFold(m, model) {
			return true, m, ""
		}
	}
	return false, "", "models"
}
