package domain

import (
	"fmt"
	"strings"
)

// SourceRules authorize sources by NAME instead of by immutable identity. They are
// the source-side twin of ModelScope: a pattern an operator writes once keeps
// admitting whatever appears later, so a new upstream key (or a renamed account)
// does not need the distributed key to be edited again. The rules are stored as
// rules — never expanded into a snapshotted id list, because an expansion is
// exactly what stops a new key from being admitted.
//
// Syntax is shared with ModelScope: an exact name, shell-style glob (`*`, `?`), or
// `re:` for a RE2 regular expression. Globs match the whole name; a `re:` rule
// searches it (write `^…$` to pin it). Matching is case-insensitive.
type SourceRules struct {
	Site    []string `json:"site,omitempty"`
	Account []string `json:"account,omitempty"`
	Token   []string `json:"token,omitempty"`
}

// maxSourceRulesPerLevel bounds one level: every planning pass evaluates these
// patterns against every candidate, so an unbounded list is a DoS lever.
const maxSourceRulesPerLevel = 100

// Empty reports whether no rule is configured at any level.
func (r SourceRules) Empty() bool {
	return len(r.Site) == 0 && len(r.Account) == 0 && len(r.Token) == 0
}

// Normalize trims and de-duplicates each level and rejects a rule set an operator
// could not have meant: an empty pattern, an oversized list, or a regexp that does
// not compile. A pattern that turns out to match nothing is accepted on purpose:
// it may be waiting for the entity it describes to appear.
func (r SourceRules) Normalize() (SourceRules, error) {
	site, err := normalizeSourcePatterns(r.Site)
	if err != nil {
		return SourceRules{}, err
	}
	account, err := normalizeSourcePatterns(r.Account)
	if err != nil {
		return SourceRules{}, err
	}
	token, err := normalizeSourcePatterns(r.Token)
	if err != nil {
		return SourceRules{}, err
	}
	return SourceRules{Site: site, Account: account, Token: token}, nil
}

func normalizeSourcePatterns(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > maxSourceRulesPerLevel {
		return nil, fmt.Errorf("来源规则每层最多 %d 条", maxSourceRulesPerLevel)
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		pattern := strings.TrimSpace(raw)
		if pattern == "" {
			return nil, fmt.Errorf("来源规则不能为空")
		}
		if len(pattern) > maxModelScopePattern {
			return nil, fmt.Errorf("来源规则「%s…」超过 %d 个字符", pattern[:16], maxModelScopePattern)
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

// matchesName reports whether any rule of one level matches this display name.
// An empty name never matches: a rule says "this name", not "anything unnamed".
func matchesName(rules []string, name string) bool {
	if len(rules) == 0 || name == "" {
		return false
	}
	for _, rule := range rules {
		if patternMatches(rule, name) {
			return true
		}
	}
	return false
}

func containsID(ids []int64, id int64) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

// SourceRestricted reports whether the policy restricts sources at all. Every
// empty list plus no rule means "any source", which is what every key issued
// before source rules existed decodes to.
func (p KeyPolicy) SourceRestricted() bool {
	return len(p.SiteIDs)+len(p.AccountIDs)+len(p.TokenIDs) > 0 || !p.SourceRules.Empty()
}

// AllowsSource reports whether one (site, account, upstream key) triple is inside
// the policy's source authorization.
//
// The three levels are a UNION, not an intersection: every selected node is its
// own branch (a whole site, a whole account, or one key), and a branch is admitted
// as soon as it matches. "Site A" plus "one account of site B" therefore means
// A entirely plus that account — the old intersection reading made such a
// selection match nothing at all and the distributed key could not serve a single
// request.
//
// Identity and name rules are also a union within a level: an operator can pick
// today's keys by id and let tomorrow's in by name.
//
// This is authorization only. Whether a specific request may actually use the
// admitted source is decided by the routing layer (enabled state, credentials,
// billing evidence, cooldowns, budget, concurrency, protocol and model proof).
func (p KeyPolicy) AllowsSource(siteID, accountID, tokenID int64, siteName, accountName, tokenName string) bool {
	if !p.SourceRestricted() {
		return true
	}
	return containsID(p.SiteIDs, siteID) || matchesName(p.SourceRules.Site, siteName) ||
		containsID(p.AccountIDs, accountID) || matchesName(p.SourceRules.Account, accountName) ||
		containsID(p.TokenIDs, tokenID) || matchesName(p.SourceRules.Token, tokenName)
}
