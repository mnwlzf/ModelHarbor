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

// Allows reports whether the key may call this model name. Glob patterns are
// case-insensitive and anchored at both ends, so `deepseek` authorizes exactly
// `deepseek` — never `deepseek-v4-pro`. A `re:` rule keeps the meaning every
// regex engine gives it: it *searches* the name (like grep), so `re:gpt-` matches
// `gpt-6-astra` and an operator who wants the whole name writes `^…$`. Exclusions
// win over allowances.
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

// compilePattern turns a scope pattern into a case-insensitive regexp. Glob
// patterns are anchored at both ends (a glob says "this whole name"). A `re:`
// pattern is not: it is compiled exactly as written and matched with
// Regexp.MatchString, which searches — the behaviour an operator gets from any
// other regex tool. Writing `^…$` still pins the whole name.
//
// Go's regexp package is RE2: no backtracking, so a hostile pattern degrades to
// a compile error rather than a runaway request.
func compilePattern(pattern string) (*regexp.Regexp, error) {
	if strings.HasPrefix(pattern, RegexPatternPrefix) {
		body := strings.TrimSpace(strings.TrimPrefix(pattern, RegexPatternPrefix))
		if body == "" {
			return nil, fmt.Errorf("正则规则「%s」缺少表达式", pattern)
		}
		// `/…/flags` is how every regex site hands a pattern over. RE2 would read
		// the slashes and the flag letters as ordinary characters, so unwrap the
		// literal instead of refusing it.
		expr, flags, wrapped := splitRegexLiteral(body)
		if wrapped {
			if expr == "" {
				return nil, fmt.Errorf("正则规则「%s」缺少表达式", pattern)
			}
			extra, err := regexpFlags(pattern, flags)
			if err != nil {
				return nil, err
			}
			body, flags = expr, extra
		} else {
			flags = ""
		}
		re, err := regexp.Compile("(?i" + flags + ")(?:" + body + ")")
		if err != nil {
			return nil, fmt.Errorf("正则规则「%s」无法编译：%s", pattern, explainRegexpError(err))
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

// jsLiteral matches a JavaScript regexp literal (`/body/flags`). Operators paste
// these from regex testers, so they are unwrapped rather than refused.
var jsLiteral = regexp.MustCompile(`^/(.*)/([A-Za-z]*)$`)

// splitRegexLiteral reports whether body is a `/…/flags` literal and, if so,
// returns the expression and the lower-cased flag letters. The greedy `.*`
// keeps slashes inside the expression (`/^v1\\/models$/i`).
func splitRegexLiteral(body string) (expr, flags string, ok bool) {
	m := jsLiteral.FindStringSubmatch(body)
	if m == nil {
		return body, "", false
	}
	return strings.TrimSpace(m[1]), strings.ToLower(m[2]), true
}

// regexpFlags maps JS literal flags onto RE2 inline flags. `i` is always on for
// scope rules; `m` and `s` change the match, the rest (g, y, u, v, d) only affect
// a JS engine's bookkeeping and are accepted as no-ops so pasted literals work.
func regexpFlags(pattern, flags string) (string, error) {
	var out strings.Builder
	for _, flag := range flags {
		switch flag {
		case 'i', 'd', 'g', 'u', 'v', 'y':
			// `i` is already on for every scope rule; the rest only steer a JS
			// engine's own bookkeeping, so a pasted literal keeps working.
		case 'm', 's':
			if !strings.ContainsRune(out.String(), flag) {
				out.WriteRune(flag)
			}
		default:
			return "", fmt.Errorf("正则规则「%s」的 flags「%c」不支持；可用 i（本规则默认开启）、m、s", pattern, flag)
		}
	}
	return out.String(), nil
}

// regexpToken pulls the offending construct out of a RE2 parser error, which ends
// with it in backticks: "invalid or unsupported Perl syntax: `(?!`".
var regexpToken = regexp.MustCompile("`([^`]*)`\\s*$")

// explainRegexpError rewrites the RE2 parser's "this syntax does not exist"
// failures into something an operator can act on. The parser names a construct in
// English; the operator needs to know that the rule can never be saved and what to
// write instead. The frontend (web/src/modelmatch.ts) reports the same wording
// before the request is sent. Every other failure keeps the parser's message.
func explainRegexpError(err error) string {
	raw := err.Error()
	if !strings.Contains(raw, "invalid or unsupported Perl syntax") &&
		!strings.Contains(raw, "invalid named capture") &&
		!strings.Contains(raw, "invalid escape sequence") {
		return raw
	}
	var b strings.Builder
	token := "这种写法"
	if m := regexpToken.FindStringSubmatch(raw); m != nil && m[1] != "" {
		token = "`" + m[1] + "`"
	}
	fmt.Fprintf(&b, "RE2 正则不支持 %s 这类语法（没有先行/后行断言、反向引用、原子组等）；", token)
	b.WriteString("要表达「除了…之外」请改用排除规则，例如允许 `gpt-*` 并排除 `*image*`")
	fmt.Fprintf(&b, "（原始报错：%s）", raw)
	return b.String()
}
