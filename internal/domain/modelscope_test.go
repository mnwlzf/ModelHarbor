package domain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestModelScopeAllowsAnchorsPatterns(t *testing.T) {
	scope := &ModelScope{Mode: ModelScopeAllow, Allow: []string{"deepseek"}}
	if !scope.Allows("deepseek") {
		t.Fatal("exact pattern must match the exact name")
	}
	if scope.Allows("deepseek-v4-pro") {
		t.Fatal("a bare pattern must not act as a prefix: deepseek != deepseek-v4-pro")
	}
}

func TestModelScopeIsCaseInsensitive(t *testing.T) {
	scope := &ModelScope{Mode: ModelScopeAllow, Allow: []string{"DeepSeek-V4.1-Flash"}}
	if !scope.Allows("deepseek-v4.1-flash") {
		t.Fatal("model names differ in case across providers; matching must ignore it")
	}
}

func TestModelScopeGlob(t *testing.T) {
	scope := &ModelScope{Mode: ModelScopeAllow, Allow: []string{"deepseek-*", "gpt-?"}}
	for _, name := range []string{"deepseek-v4-pro", "deepseek-v4.1-flash", "gpt-4"} {
		if !scope.Allows(name) {
			t.Fatalf("%s must match the glob list", name)
		}
	}
	for _, name := range []string{"deepseek", "gpt-4o", "qwen-max"} {
		if scope.Allows(name) {
			t.Fatalf("%s must not match the glob list", name)
		}
	}
}

func TestModelScopeRegexPattern(t *testing.T) {
	scope := &ModelScope{Mode: ModelScopeAllow, Allow: []string{"re:^qwen-(max|plus)$"}}
	if !scope.Allows("qwen-max") || !scope.Allows("qwen-plus") {
		t.Fatal("regex alternative must match")
	}
	if scope.Allows("qwen-max-preview") {
		t.Fatal("regex patterns are anchored, so a suffix must not match")
	}
}

func TestModelScopeExcludeWins(t *testing.T) {
	scope := &ModelScope{Mode: ModelScopeAll, Exclude: []string{"*-preview", "gpt-6"}}
	if !scope.Allows("deepseek-v4-pro") {
		t.Fatal("mode=all must allow the rest of the catalog")
	}
	if scope.Allows("deepseek-v4-pro-preview") || scope.Allows("gpt-6") {
		t.Fatal("an exclusion must win over both mode=all and mode=allow")
	}
	allowed := &ModelScope{Mode: ModelScopeAllow, Allow: []string{"deepseek-*"}, Exclude: []string{"*-preview"}}
	if allowed.Allows("deepseek-v4-pro-preview") {
		t.Fatal("exclusion must win over an explicit allowance")
	}
}

func TestModelScopeUnknownModeDenies(t *testing.T) {
	scope := &ModelScope{Mode: "yolo", Allow: []string{"*"}}
	if scope.Allows("deepseek-v4-pro") {
		t.Fatal("an unknown mode is a policy nobody wrote; it must not authorize everything")
	}
}

func TestModelScopeNilIsUnrestricted(t *testing.T) {
	var scope *ModelScope
	if !scope.Allows("anything") {
		t.Fatal("a nil scope means the legacy unrestricted policy")
	}
}

func TestModelScopeNormalize(t *testing.T) {
	clean, err := (&ModelScope{Mode: " allow ", Allow: []string{" deepseek-* ", "deepseek-*", "re:^gpt-4o$"}}).Normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if clean.Mode != ModelScopeAllow || len(clean.Allow) != 2 || clean.Allow[0] != "deepseek-*" {
		t.Fatalf("normalize did not trim/dedupe: %+v", clean)
	}
	if _, err = (&ModelScope{Mode: ""}).Normalize(); err == nil {
		t.Fatal("a missing mode must be rejected")
	}
	if _, err = (&ModelScope{Mode: "nope"}).Normalize(); err == nil {
		t.Fatal("an unknown mode must be rejected")
	}
	if _, err = (&ModelScope{Mode: ModelScopeAllow, Allow: []string{"re:("}}).Normalize(); err == nil {
		t.Fatal("an uncompilable regex must be rejected")
	}
	if _, err = (&ModelScope{Mode: ModelScopeAllow, Allow: []string{"   "}}).Normalize(); err == nil {
		t.Fatal("a blank pattern must be rejected")
	}
	tooLong := strings.Repeat("a", maxModelScopePattern+1)
	if _, err = (&ModelScope{Mode: ModelScopeAllow, Allow: []string{tooLong}}).Normalize(); err == nil {
		t.Fatal("an oversized pattern must be rejected")
	}
	all, err := (&ModelScope{Mode: ModelScopeAll, Allow: []string{"deepseek-*"}}).Normalize()
	if err != nil {
		t.Fatalf("normalize all: %v", err)
	}
	if len(all.Allow) != 0 {
		t.Fatal("mode=all must drop allow patterns so the stored policy matches its behaviour")
	}
}

// The frontend rejects a `re:` rule the browser would accept but RE2 refuses, so
// that the local preview never blesses a rule the server can never store. Both
// sides read this one list: every "unsupported" entry must really be refused by
// Go's regexp, and every "supported" entry must really compile. An entry that
// RE2 accepts in the first list would make the editor block a savable rule.
func TestRegexpSyntaxFixtureMatchesRE2(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "regexp-syntax.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture struct {
		Unsupported []struct {
			Pattern string `json:"pattern"`
			Token   string `json:"token"`
		} `json:"unsupported"`
		Supported []string `json:"supported"`
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if len(fixture.Unsupported) == 0 || len(fixture.Supported) == 0 {
		t.Fatal("the fixture must exercise both lists")
	}
	for _, entry := range fixture.Unsupported {
		body := strings.TrimPrefix(entry.Pattern, RegexPatternPrefix)
		if _, err := regexp.Compile("(?i)^(?:" + body + ")$"); err == nil {
			t.Errorf("%s: RE2 accepts it, so the frontend must not reject it", entry.Pattern)
		}
		_, err := compilePattern(entry.Pattern)
		if err == nil {
			t.Fatalf("%s: compilePattern must refuse it", entry.Pattern)
		}
		for _, want := range []string{"无法编译", "RE2 正则不支持", "排除规则"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: message must mention %q, got %v", entry.Pattern, want, err)
			}
		}
	}
	for _, pattern := range fixture.Supported {
		if _, err := compilePattern(pattern); err != nil {
			t.Errorf("%s: RE2 accepts it, so it must stay valid: %v", pattern, err)
		}
	}
}

// A rule copied from JavaScript fails on the server with a parser dump that names
// a construct, not a consequence. The operator has to learn from the message that
// the rule can never be saved and which supported spelling means the same thing.
func TestRegexpUnsupportedSyntaxIsExplained(t *testing.T) {
	_, err := compilePattern(`re:/^gpt-(?!.*image)/i`)
	if err == nil {
		t.Fatal("a negative lookahead is not RE2 syntax")
	}
	for _, want := range []string{"无法编译", "JS 字面量", "`(?!`", "排除规则", "invalid or unsupported Perl syntax"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message must mention %q, got %v", want, err)
		}
	}
	// Without the literal slashes only the syntax is at fault.
	_, err = compilePattern(`re:^gpt-(?!.*image)$`)
	if err == nil || strings.Contains(err.Error(), "JS 字面量") || !strings.Contains(err.Error(), "`(?!`") {
		t.Fatalf("a bare lookahead must be explained without the literal hint: %v", err)
	}
	// Backreferences and lookbehind take the same route.
	if _, err = compilePattern(`re:(gpt)\1`); err == nil || !strings.Contains(err.Error(), "`\\1`") {
		t.Fatalf("a backreference must be named in the message: %v", err)
	}
	if _, err = compilePattern(`re:(?<=gpt-)4o`); err == nil || !strings.Contains(err.Error(), "`(?<=") {
		t.Fatalf("a lookbehind must be named in the message: %v", err)
	}
	// An ordinary syntax error is none of the parser's "unsupported" family and
	// keeps the parser's own words.
	_, err = compilePattern(`re:(`)
	if err == nil || !strings.Contains(err.Error(), "missing closing )") || strings.Contains(err.Error(), "RE2 正则不支持") {
		t.Fatalf("an unclosed group must keep the raw parser message: %v", err)
	}
	// A rule the parser rejects is still never a match, and it does not disable
	// the rules next to it.
	only := &ModelScope{Mode: ModelScopeAllow, Allow: []string{`re:/^gpt-(?!.*image)/i`}}
	if only.Allows("gpt-4o") {
		t.Fatal("an uncompilable rule must match nothing")
	}
	mixed := &ModelScope{Mode: ModelScopeAll, Exclude: []string{`re:/^gpt-(?!.*image)/i`, "*-preview"}}
	if !mixed.Allows("gpt-4o") || mixed.Allows("gpt-4o-preview") {
		t.Fatal("an uncompilable exclusion must exclude nothing while the valid one still applies")
	}
}

func TestKeyPolicyAllowsModel(t *testing.T) {
	legacy := KeyPolicy{}
	if !legacy.AllowsModel("anything") {
		t.Fatal("an empty legacy list stays unrestricted")
	}
	exact := KeyPolicy{Models: []string{"deepseek-v4-pro"}}
	if !exact.AllowsModel("deepseek-v4-pro") || exact.AllowsModel("deepseek-v4.1-flash") {
		t.Fatal("the legacy list matches exact names only")
	}
	scoped := KeyPolicy{Models: []string{"stale-name"}, Scope: &ModelScope{Mode: ModelScopeAllow, Allow: []string{"deepseek-*"}}}
	if !scoped.AllowsModel("deepseek-v4-pro") {
		t.Fatal("a stored scope must win over the legacy list")
	}
	if scoped.AllowsModel("stale-name") {
		t.Fatal("the legacy list must be ignored once a scope exists")
	}
}
