package gateway

import (
	"testing"

	"modelharbor/internal/domain"
)

func micro(v int64) *int64 { return &v }

// A capped key must not reach a per-use billed provider tool even when the
// operator enabled the global switch. The local estimator prices tokens only, so
// the tool would pass the budget and the per-request ceiling while spending real
// money upstream; the capability therefore stays off for capped keys.
func TestPaidServerToolsRefusedForCappedKeys(t *testing.T) {
	t.Setenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS", "1")
	bodies := map[string]string{
		"chat/web_search":         `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`,
		"chat/web_search_options": `{"model":"m","messages":[{"role":"user","content":"hi"}],"web_search_options":{}}`,
		"gemini/google_search":    `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"google_search":{}}]}`,
		"gemini/code_execution":   `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"codeExecution":{}}]}`,
	}
	for name, body := range bodies {
		t.Run(name+"/uncapped", func(t *testing.T) {
			if !requestFeaturesAllowed([]byte(body), domain.KeyPolicy{}) {
				t.Fatalf("uncapped key refused a paid tool the operator enabled: %s", body)
			}
		})
		for _, capped := range []struct {
			name   string
			policy domain.KeyPolicy
		}{
			{"budget", domain.KeyPolicy{BudgetMicro: micro(5000)}},
			{"request_ceiling", domain.KeyPolicy{MaxRequestMicro: micro(5000)}},
		} {
			t.Run(name+"/"+capped.name, func(t *testing.T) {
				if requestFeaturesAllowed([]byte(body), capped.policy) {
					t.Fatalf("capped key (%s) reached an uncounted paid tool: %s", capped.name, body)
				}
			})
		}
	}
}

// Without the operator switch the paid tools stay refused for every key, capped
// or not: the switch is the only way to opt in.
func TestPaidServerToolsRefusedWithoutSwitch(t *testing.T) {
	t.Setenv("MODELHARBOR_ALLOW_PAID_SERVER_TOOLS", "")
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`
	if requestFeaturesAllowed([]byte(body), domain.KeyPolicy{}) {
		t.Fatal("paid tool accepted without the operator switch")
	}
}
