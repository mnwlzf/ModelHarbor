package jsonsafe

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRejectAmbiguousDocuments(t *testing.T) {
	type embedded struct {
		Enabled bool `json:"enabled"`
	}
	type config struct {
		Total int `json:"total"`
		Data  struct {
			Page int `json:"page"`
		} `json:"data"`
		*embedded
	}
	for _, raw := range []string{`{"total":1,"total":2}`, `{"total":1,"TOTAL":2}`, `{"to\u0074al":1,"total":2}`, `{"data":{"page":1,"PAGE":2}}`, `{"x":[{"y":1,"y":2}]}`, `{} {}`, `{"x":`, strings.Repeat("[", 130) + "0" + strings.Repeat("]", 130)} {
		var v config
		if Unmarshal([]byte(raw), &v) == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
func TestPreserveCaseSensitiveMapKeysAndLargeIntegers(t *testing.T) {
	var v struct {
		Raw        json.RawMessage `json:"raw"`
		Parameters map[string]any  `json:"parameters"`
	}
	if err := Unmarshal([]byte(`{"raw":{"n":9007199254740993},"parameters":{"City":1,"city":2}}`), &v); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(v.Raw), "9007199254740993") || len(v.Parameters) != 2 {
		t.Fatal(v)
	}
}
