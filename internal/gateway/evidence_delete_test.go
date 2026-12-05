package gateway

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	protocolpkg "modelharbor/internal/protocol"
)

// Capabilities are evidence per transport: a streamed reply must not certify the
// non-streaming path, and a bare tool call without text must not certify basic.
func TestReplyEvidenceSeparatesCapabilities(t *testing.T) {
	streamed := replyEvidence(protocolpkg.Response{Text: "hello", Finish: "stop"}, true)
	for _, f := range streamed.Features {
		require.NotEqualValues(t, "basic", f, "streamed reply certified basic: %+v", streamed.Features)
	}
	require.True(t, hasFeature(streamed.Features, "streaming"), "streamed reply missing streaming: %+v", streamed.Features)
	toolOnly := replyEvidence(protocolpkg.Response{Calls: []protocolpkg.ToolCall{{ID: "call_1", Name: "f", Arguments: "{}"}}, Finish: "tool_calls"}, false)
	require.False(t, hasFeature(toolOnly.Features, "basic"), "tool-only reply certified basic: %+v", toolOnly.Features)
	require.True(t, hasFeature(toolOnly.Features, "tools"), "tool-only reply missing tools: %+v", toolOnly.Features)
	plain := replyEvidence(protocolpkg.Response{Text: "hi", Finish: "stop"}, false)
	require.True(t, hasFeature(plain.Features, "basic"), "plain reply features wrong: %+v", plain.Features)
	require.False(t, hasFeature(plain.Features, "streaming"), "plain reply features wrong: %+v", plain.Features)
}

func hasFeature(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// An explicit `"max_tokens": null` means "unspecified" and must be accepted.
func TestNullOutputLimitIsAccepted(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	body := `{"model":"public","max_tokens":null,"messages":[{"role":"user","content":"hi"}]}`
	if w := invoke(e, key, "/v1/chat/completions", body); w.Code != http.StatusOK {
		require.EqualValues(t, http.StatusOK, w.Code, "status=%d body=%s", w.Code, w.Body.String())
	}
}

// A key referenced only by retired channels must be deletable.
func TestTokenDeleteAllowsRetiredReferences(t *testing.T) {
	e, _, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	current, err := e.Store.Routes(ctx)
	require.NoError(t, err, "routes=%d err=%v", len(current), err)
	require.EqualValues(t, 1, len(current), "routes=%d err=%v", len(current), err)
	// The maintenance path retires channels before rebuilding a route; simulate
	// that state directly because a route cannot be saved without candidates.
	_, err = e.Store.DB.Exec(`UPDATE route_channels SET retired=1 WHERE token_id=?`, tokens[0])
	require.NoError(t, err)
	loaded := current[0]
	routed, err := e.Store.TokenRouted(ctx, tokens[0])
	require.NoError(t, err, "retired reference still counted: %v %v", routed, err)
	require.False(t, routed, "retired reference still counted: %v %v", routed, err)
	err = e.Store.DeleteAccountToken(ctx, tokens[0])
	require.NoError(t, err, "delete refused: %v", err)
	var left int
	err = e.Store.DB.QueryRow(`SELECT COUNT(*) FROM route_channels WHERE token_id=?`, tokens[0]).Scan(&left)
	require.NoError(t, err, "historical channel rows left: %d %v", left, err)
	require.EqualValues(t, 0, left, "historical channel rows left: %d %v", left, err)
	var settings int
	err = e.Store.DB.QueryRow(`SELECT COUNT(*) FROM route_gateway_settings WHERE route_id=?`, loaded.ID).Scan(&settings)
	require.NoError(t, err, "route settings damaged: %d %v", settings, err)
	require.EqualValues(t, 1, settings, "route settings damaged: %d %v", settings, err)
	_ = domain.KeyPolicy{}
}
