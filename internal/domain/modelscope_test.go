package domain

import "testing"

func TestModelScopeSemantics(t *testing.T) {
	scope := ModelScope{Mode: "allow", Allow: []string{"deepseek-*", "re:^qwen-(max|plus)$"}, Exclude: []string{"*-preview"}}
	cases := map[string]bool{
		"deepseek-v4-pro":     true,
		"DeepSeek-V4-Pro":     true,
		"deepseek-v4-preview": false,
		"qwen-max":            true,
		"qwen-plus":           true,
		"qwen-plus-2025":      false,
		"qwen-turbo":          false,
		"gpt-6":               false,
	}
	for model, want := range cases {
		if got := scope.Allows(model); got != want {
			t.Fatalf("Allows(%q)=%v want %v", model, got, want)
		}
	}
}

func TestModelScopeAllIgnoresAllow(t *testing.T) {
	scope := ModelScope{Mode: "all", Allow: []string{"never"}, Exclude: []string{"*-flash"}}
	if !scope.Allows("anything") {
		t.Fatal("mode=all should allow anything except exclude")
	}
	if scope.Allows("gemini-flash") {
		t.Fatal("exclude must win over all")
	}
}

func TestPatternGlobAnchored(t *testing.T) {
	p, err := ParsePattern("deepseek-*")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Matches("deepseek-v4-pro") || p.Matches("x-deepseek-v4-pro") {
		t.Fatal("glob must match the whole string")
	}
	q, err := ParsePattern("a?c")
	if err != nil {
		t.Fatal(err)
	}
	if !q.Matches("abc") || q.Matches("ac") || q.Matches("abbc") {
		t.Fatal("? must match exactly one character")
	}
}

func TestSourceScopeUnion(t *testing.T) {
	policy := KeyPolicy{
		SiteIDs:     []int64{1},
		SourceRules: SourceRules{Token: []string{"prod-*"}},
	}
	set, err := NewSourceSet(policy)
	if err != nil {
		t.Fatal(err)
	}
	if !set.Allows(Source{SiteID: 1}) {
		t.Fatal("site id must authorize")
	}
	if !set.Allows(Source{SiteID: 9, TokenName: "prod-east"}) {
		t.Fatal("token name rule must authorize independently")
	}
	if set.Allows(Source{SiteID: 9, TokenName: "dev-east"}) {
		t.Fatal("unlisted source must not authorize")
	}
}

func TestRateWindowUnknown(t *testing.T) {
	min := 0.5
	policy := KeyPolicy{MinRate: &min}
	ok, reason := policy.RateWithin(nil)
	if ok || reason != ReasonRateUnknown {
		t.Fatalf("unknown rate must be excluded, got %v %s", ok, reason)
	}
	rate := 0.4
	ok, reason = policy.RateWithin(&rate)
	if ok || reason != ReasonRateBelowMinimum {
		t.Fatalf("below minimum, got %v %s", ok, reason)
	}
	rate = 0.8
	if ok, _ = policy.RateWithin(&rate); !ok {
		t.Fatal("within range should pass")
	}
}

func TestValidateKeyPolicy(t *testing.T) {
	p := KeyPolicy{Name: "agent", Enabled: true, Scope: &ModelScope{Mode: "allow", Allow: []string{"re:(?!"}}}
	if err := p.Validate(); err == nil {
		t.Fatal("lookahead must be rejected")
	}
	bad := KeyPolicy{Name: "agent", Enabled: true, MaxRPM: 100001}
	if err := bad.Validate(); err == nil {
		t.Fatal("rpm above limit must be rejected")
	}
	ok := KeyPolicy{Name: "agent", Enabled: true, Scope: &ModelScope{Mode: "all"}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid policy rejected: %v", err)
	}
}
