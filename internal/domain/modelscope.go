package domain

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Model scope modes. A scope is either unrestricted ("all") or an allow-list of
// patterns ("allow"). Exclusions apply to both modes: an operator can grant the
// whole catalog and still carve out the preview or image models.
const (
	ModelScopeAll   = "all"
	ModelScopeAllow = "allow"
	// RegexPatternPrefix marks a pattern as a regular expression. Everything else
	// is a shell-style glob: `*` matches any run of characters, `?` matches one.
	RegexPatternPrefix = "re:"
	// maxModelScopePatterns bounds a single policy: the list is compiled on the
	// request path for every model listing, so an unbounded scope is a DoS lever.
	maxModelScopePatterns = 200
	maxModelScopePattern  = 200
)

// ModelScope is the model-level authorization of a client key. It replaces the
// exact-name allow list (KeyPolicy.Models) while keeping that field readable for
// policies written before patterns existed.
type ModelScope struct {
	Mode    string   `json:"mode"`
	Allow   []string `json:"allow,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
}

// Allows reports whether the key may call this model name. Matching is
// case-insensitive and always anchored at both ends, so `deepseek` authorizes
// exactly `deepseek` — never `deepseek-v4-pro`. Exclusions win over allowances.
func (s *ModelScope) Allows(name string) bool {
	if s == nil {
		return true
	}
	for _, pattern := range s.Exclude {
		if patternMatches(pattern, name) {
			return false
		}
	}
	switch s.Mode {
	case ModelScopeAll:
		return true
	case ModelScopeAllow:
		for _, pattern := range s.Allow {
			if patternMatches(pattern, name) {
				return true
			}
		}
		return false
	default:
		// An unknown mode is a policy the operator never wrote; the safe reading is
		// "nothing authorized" rather than "everything authorized".
		return false
	}
}

// Validate rejects a scope an operator could not have meant: an unknown mode, an
// empty pattern, an oversized list, or a regexp that does not compile. It also
// returns the normalized copy (trimmed, de-duplicated, order preserved).
func (s *ModelScope) Normalize() (ModelScope, error) {
	if s == nil {
		return ModelScope{Mode: ModelScopeAll}, nil
	}
	out := ModelScope{Mode: strings.TrimSpace(s.Mode)}
	if out.Mode == "" {
		return ModelScope{}, fmt.Errorf("模型范围缺少 mode（all 或 allow）")
	}
	if out.Mode != ModelScopeAll && out.Mode != ModelScopeAllow {
		return ModelScope{}, fmt.Errorf("模型范围 mode「%s」无效，只支持 all 或 allow", out.Mode)
	}
	allow, err := normalizePatterns(s.Allow)
	if err != nil {
		return ModelScope{}, err
	}
	exclude, err := normalizePatterns(s.Exclude)
	if err != nil {
		return ModelScope{}, err
	}
	out.Allow, out.Exclude = allow, exclude
	if out.Mode == ModelScopeAll {
		// Allow patterns are dead weight in "all" mode; dropping them keeps the
		// stored policy honest about what it actually authorizes.
		out.Allow = nil
	}
	return out, nil
}

func normalizePatterns(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > maxModelScopePatterns {
		return nil, fmt.Errorf("模型规则最多 %d 条", maxModelScopePatterns)
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		pattern := strings.TrimSpace(raw)
		if pattern == "" {
			return nil, fmt.Errorf("模型规则不能为空")
		}
		if len(pattern) > maxModelScopePattern {
			return nil, fmt.Errorf("模型规则「%s…」超过 %d 个字符", pattern[:16], maxModelScopePattern)
		}
		if seen[pattern] {
			continue
		}
		if _, err := compilePattern(pattern); err != nil {
			return nil, err
		}
		seen[pattern] = true
		out = append(out, pattern)
	}
	return out, nil
}

// compiledPatterns caches one regexp per pattern string. Scopes are compared
// against every model of a listing, so recompiling per (model, pattern) pair
// would turn a five-rule policy into thousands of compilations.
var compiledPatterns sync.Map // pattern string -> *regexp.Regexp

func patternMatches(pattern, name string) bool {
	compiled, ok := compiledPatterns.Load(pattern)
	if !ok {
		re, err := compilePattern(pattern)
		if err != nil {
			return false
		}
		compiled, _ = compiledPatterns.LoadOrStore(pattern, re)
	}
	return compiled.(*regexp.Regexp).MatchString(name)
}

// compilePattern turns a scope pattern into an anchored, case-insensitive
// regexp. Go's regexp package is RE2: no backtracking, so a hostile pattern
// degrades to a compile error rather than a runaway request.
func compilePattern(pattern string) (*regexp.Regexp, error) {
	if strings.HasPrefix(pattern, RegexPatternPrefix) {
		body := strings.TrimSpace(strings.TrimPrefix(pattern, RegexPatternPrefix))
		if body == "" {
			return nil, fmt.Errorf("正则规则「%s」缺少表达式", pattern)
		}
		re, err := regexp.Compile("(?i)^(?:" + body + ")$")
		if err != nil {
			return nil, fmt.Errorf("正则规则「%s」无法编译：%v", pattern, err)
		}
		return re, nil
	}
	var b strings.Builder
	b.WriteString("(?i)^")
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("规则「%s」无法编译：%v", pattern, err)
	}
	return re, nil
}
