package domain

import (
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
