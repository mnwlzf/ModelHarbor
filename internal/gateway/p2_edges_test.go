package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	protocolpkg "modelharbor/internal/protocol"
)

// A route deadline is a gateway timeout. Reporting it as 502 told clients the
// upstream answered badly, which changes how they retry.
func TestDownstreamStatusMapsDeadlineToGatewayTimeout(t *testing.T) {
	require.EqualValues(t, http.StatusGatewayTimeout, downstreamStatus("request_deadline_exceeded", 0))
	// The generic fallback still keeps upstream semantics.
	require.EqualValues(t, http.StatusBadGateway, downstreamStatus("upstream_http_error", 0))
}

// A Responses assistant turn is a `function_call`, usually without any message.
// Walking past it reported the previous round's outputs as this round's results.
func TestRequestToolResultsStopAtAssistantFunctionCall(t *testing.T) {
	payload := map[string]json.RawMessage{
		"input": json.RawMessage(`[
			{"type":"message","role":"user","content":"first"},
			{"type":"function_call","call_id":"old-1","name":"f","arguments":"{}"},
			{"type":"function_call_output","call_id":"old-1","output":"old"},
			{"type":"function_call","call_id":"new-2","name":"f","arguments":"{}"},
			{"type":"function_call_output","call_id":"new-2","output":"new"}
		]`),
	}
	got := requestToolResults("responses", payload)
	require.Equal(t, []string{"new-2"}, got, "stale tool results leaked into the current round")
}

// The client's own protocol is what it asked for: a later conversion candidate's
// failure must not replace the native reason, which used to surface as a 400
// "protocol_conversion_unsupported" on a route that was merely unprobed.
func TestCandidateProtocolKeepsNativeReason(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	// gate.policy=strict is the one mode where missing evidence is still a reason
	// the caller must be told about; the balanced default admits the native path.
	// Remove the native evidence so the client's own protocol is not ready.
	_, err := e.Store.DB.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=? AND client_protocol='chat' AND upstream_protocol='chat'`, tokens[0])
	require.NoError(t, err)
	settings := domain.ChannelGatewaySettings{ChannelID: route.Channels[0].ID, Protocol: "chat", Protocols: []string{"chat", "gemini"}, Weight: 1}
	// A reasoning request cannot be converted to Gemini, so the conversion
	// candidate fails with a conversion error.
	prepared := protocolpkg.RequirementPreview("chat", protocolpkg.Requirements{Reasoning: true})
	_, reason, err := e.candidateProtocol(ctx, route.Channels[0], settings, "chat", true, prepared, gatePolicy{strict: true})
	require.NoError(t, err)
	require.Equal(t, "model_probe_required", reason, "conversion failure hid the native reason")
}
