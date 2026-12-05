package gateway

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	protocolpkg "modelharbor/internal/protocol"
)

func TestBusinessToolEvidenceRejectsMalformedCallsAndTruncatedReply(t *testing.T) {
	for _, r := range []protocolpkg.Response{
		{Text: "partial", Finish: "length"},
		{Text: "bad call", Calls: []protocolpkg.ToolCall{{ID: "c", Name: "f", Arguments: "{"}}},
		{Calls: []protocolpkg.ToolCall{{ID: "c", Name: "f", Arguments: "{}"}, {ID: "c", Name: "f", Arguments: "{}"}}},
	} {
		if observed := replyEvidence(r, true); len(observed.Features) != 0 || len(observed.Calls) != 0 {
			require.EqualValues(t, 0, len(observed.Features), "unusable reply granted capabilities %v", observed)
			require.EqualValues(t, 0, len(observed.Calls), "unusable reply granted capabilities %v", observed)
		}
	}
	valid := replyEvidence(protocolpkg.Response{Text: "answer", Reasoning: "thought", Finish: "tool_calls", Calls: []protocolpkg.ToolCall{{ID: "c", Name: "f", Arguments: "{}"}}}, true)
	require.True(t, reflect.DeepEqual(valid.Calls, []string{"c"}), valid)
	require.True(t, valid.Reasoning, valid)
}

func TestBusinessEvidenceUsesCurrentToolTurnInsteadOfEntireHistory(t *testing.T) {
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(`{"model":"m","messages":[{"role":"user","content":"first"},{"role":"assistant","tool_calls":[{"id":"old","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"old","content":"old result"},{"role":"assistant","tool_calls":[{"id":"current","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"current","content":"current result"}]}`), &payload))
	if ids := requestToolResults("chat", payload); !reflect.DeepEqual(ids, []string{"current"}) {
		require.True(t, reflect.DeepEqual(ids, []string{"current"}), "historical tool return polluted current proof %v", ids)
	}
}

// P1-12: real traffic carries thinking/signature/cache fields the strict
// decoder rejects. Passive evidence must still extract the current tool-result
// IDs from such a request instead of dropping the observation.
func TestToolResultsParseToleratesRichProtocolFields(t *testing.T) {
	cases := []struct {
		protocol string
		body     string
		want     []string
	}{
		{"chat", `{"model":"m","messages":[{"role":"user","content":"go"},{"role":"assistant","reasoning_content":"think","tool_calls":[{"id":"call-1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call-1","content":"ok"}]}`, []string{"call-1"}},
		{"messages", `{"model":"m","messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"thinking","thinking":"...","signature":"sig"},{"type":"tool_use","id":"toolu_1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok","cache_control":{"type":"ephemeral"}}]}]}`, []string{"toolu_1"}},
		{"responses", `{"model":"m","input":[{"type":"message","role":"user","content":"go"},{"type":"function_call","call_id":"call_2","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"call_2","output":"ok"}]}`, []string{"call_2"}},
		{"gemini", `{"model":"m","contents":[{"role":"user","parts":[{"text":"go"}]},{"role":"model","parts":[{"functionCall":{"id":"gem_1","name":"f","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"gem_1","name":"f","response":{"ok":true}}}]}]}`, []string{"gem_1"}},
	}
	for _, c := range cases {
		var payload map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(c.body), &payload))
		if got := requestToolResults(c.protocol, payload); !reflect.DeepEqual(got, c.want) {
			require.True(t, reflect.DeepEqual(got, c.want), "%s: got %v want %v", c.protocol, got, c.want)
		}
	}
}
