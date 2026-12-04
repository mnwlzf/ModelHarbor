package gateway

import (
	"encoding/json"
	"reflect"
	"testing"

	protocolpkg "modelharbor/internal/protocol"
)

func TestBusinessToolEvidenceRejectsMalformedCallsAndTruncatedReply(t *testing.T) {
	for _, r := range []protocolpkg.Response{
		{Text: "partial", Finish: "length"},
		{Text: "bad call", Calls: []protocolpkg.ToolCall{{ID: "c", Name: "f", Arguments: "{"}}},
		{Calls: []protocolpkg.ToolCall{{ID: "c", Name: "f", Arguments: "{}"}, {ID: "c", Name: "f", Arguments: "{}"}}},
	} {
		if observed := replyEvidence(r, true); len(observed.Features) != 0 || len(observed.Calls) != 0 {
			t.Fatal("unusable reply granted capabilities", observed)
		}
	}
	valid := replyEvidence(protocolpkg.Response{Text: "answer", Reasoning: "thought", Finish: "tool_calls", Calls: []protocolpkg.ToolCall{{ID: "c", Name: "f", Arguments: "{}"}}}, true)
	if !reflect.DeepEqual(valid.Calls, []string{"c"}) || !valid.Reasoning {
		t.Fatal(valid)
	}
}

func TestBusinessEvidenceUsesCurrentToolTurnInsteadOfEntireHistory(t *testing.T) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"model":"m","messages":[{"role":"user","content":"first"},{"role":"assistant","tool_calls":[{"id":"old","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"old","content":"old result"},{"role":"assistant","tool_calls":[{"id":"current","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"current","content":"current result"}]}`), &payload); err != nil {
		t.Fatal(err)
	}
	if ids := requestToolResults("chat", payload); !reflect.DeepEqual(ids, []string{"current"}) {
		t.Fatal("historical tool return polluted current proof", ids)
	}
}
