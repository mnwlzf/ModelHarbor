package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestModelNameResolverCaseAndChain(t *testing.T) {
	// FR-POOL-036：仅大小写/空白不同即为同一规范名，无需显式映射。
	r := NewModelNameResolver([]ModelNameMapping{
		{Alias: " Vendor-Flash ", Target: " DeepSeek-V4.1-Flash "},
		{Alias: "vendor-old", Target: "Vendor-Flash"},
		{Alias: "self-alias", Target: "SELF-ALIAS"},
	})
	got := r.Canonical("  DeepSeek-v4.1-flash  ")
	if got != "deepseek-v4.1-flash" {
		t.Fatalf("case canonical = %q, want deepseek-v4.1-flash", got)
	}
	if got := r.Canonical("VENDOR-OLD"); got != "deepseek-v4.1-flash" {
		t.Fatalf("chain canonical = %q, want deepseek-v4.1-flash", got)
	}
	if got := r.Canonical("self-alias"); got != "self-alias" {
		t.Fatalf("self mapping canonical = %q, want self-alias", got)
	}
	if got := r.Canonical("  "); got != "" {
		t.Fatalf("blank canonical = %q, want empty", got)
	}
}

func TestValidateModelMappings(t *testing.T) {
	cases := []struct {
		name string
		list []ModelNameMapping
		ok   bool
	}{
		{"valid-chain", []ModelNameMapping{{Alias: "A", Target: "B"}, {Alias: "b", Target: "c"}}, true},
		{"self-allowed", []ModelNameMapping{{Alias: "A", Target: " a "}}, true},
		{"empty-alias", []ModelNameMapping{{Alias: " ", Target: "b"}}, false},
		{"empty-target", []ModelNameMapping{{Alias: "a", Target: ""}}, false},
		{"control", []ModelNameMapping{{Alias: "a\x00b", Target: "c"}}, false},
		{"too-long", []ModelNameMapping{{Alias: strings.Repeat("a", MaxModelMappingNameRunes+1), Target: "b"}}, false},
		{"two-cycle", []ModelNameMapping{{Alias: "a", Target: "b"}, {Alias: "b", Target: "a"}}, false},
		{"three-cycle", []ModelNameMapping{{Alias: "a", Target: "b"}, {Alias: "b", Target: "c"}, {Alias: "c", Target: "a"}}, false},
		{"duplicate", []ModelNameMapping{{Alias: "A", Target: "b"}, {Alias: "a", Target: "c"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			list := append([]ModelNameMapping(nil), tc.list...)
			err := ValidateModelMappings(list)
			if tc.ok {
				if err != nil {
					t.Fatalf("ValidateModelMappings: %v", err)
				}
				for _, item := range list {
					if item.Alias != NormalizeModelName(item.Alias) || item.Target != NormalizeModelName(item.Target) {
						t.Fatalf("mapping not normalized: %+v", item)
					}
				}
				return
			}
			var invalid *ValidationError
			if !errors.As(err, &invalid) || invalid.Code != CodeInvalidModelMapping {
				t.Fatalf("error = %v, want invalid_model_mapping", err)
			}
		})
	}
}

func TestValidateModelMappingNameLength(t *testing.T) {
	if err := ValidateModelMappingName(strings.Repeat("a", MaxModelMappingNameRunes)); err != nil {
		t.Fatalf("exact max should pass: %v", err)
	}
}
