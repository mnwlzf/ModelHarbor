package gateway

import (
	"context"
	"net/http"
	"testing"

	"modelharbor/internal/domain"
	protocolpkg "modelharbor/internal/protocol"
)

// Capabilities are evidence per transport: a streamed reply must not certify the
// non-streaming path, and a bare tool call without text must not certify basic.
func TestReplyEvidenceSeparatesCapabilities(t *testing.T) {
	streamed := replyEvidence(protocolpkg.Response{Text: "hello", Finish: "stop"}, true)
	for _, f := range streamed.Features {
		if f == "basic" {
			t.Fatalf("streamed reply certified basic: %+v", streamed.Features)
		}
	}
	if !hasFeature(streamed.Features, "streaming") {
		t.Fatalf("streamed reply missing streaming: %+v", streamed.Features)
	}
	toolOnly := replyEvidence(protocolpkg.Response{Calls: []protocolpkg.ToolCall{{ID: "call_1", Name: "f", Arguments: "{}"}}, Finish: "tool_calls"}, false)
	if hasFeature(toolOnly.Features, "basic") {
		t.Fatalf("tool-only reply certified basic: %+v", toolOnly.Features)
	}
	if !hasFeature(toolOnly.Features, "tools") {
		t.Fatalf("tool-only reply missing tools: %+v", toolOnly.Features)
	}
	plain := replyEvidence(protocolpkg.Response{Text: "hi", Finish: "stop"}, false)
	if !hasFeature(plain.Features, "basic") || hasFeature(plain.Features, "streaming") {
		t.Fatalf("plain reply features wrong: %+v", plain.Features)
	}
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
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// A key referenced only by retired channels must be deletable.
func TestTokenDeleteAllowsRetiredReferences(t *testing.T) {
	e, _, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	current, err := e.Store.Routes(ctx)
	if err != nil || len(current) != 1 {
		t.Fatalf("routes=%d err=%v", len(current), err)
	}
	// The maintenance path retires channels before rebuilding a route; simulate
	// that state directly because a route cannot be saved without candidates.
	if _, err = e.Store.DB.Exec(`UPDATE route_channels SET retired=1 WHERE token_id=?`, tokens[0]); err != nil {
		t.Fatal(err)
	}
	loaded := current[0]
	routed, err := e.Store.TokenRouted(ctx, tokens[0])
	if err != nil || routed {
		t.Fatalf("retired reference still counted: %v %v", routed, err)
	}
	if err = e.Store.DeleteAccountToken(ctx, tokens[0]); err != nil {
		t.Fatalf("delete refused: %v", err)
	}
	var left int
	if err = e.Store.DB.QueryRow(`SELECT COUNT(*) FROM route_channels WHERE token_id=?`, tokens[0]).Scan(&left); err != nil || left != 0 {
		t.Fatalf("historical channel rows left: %d %v", left, err)
	}
	var settings int
	if err = e.Store.DB.QueryRow(`SELECT COUNT(*) FROM route_gateway_settings WHERE route_id=?`, loaded.ID).Scan(&settings); err != nil || settings != 1 {
		t.Fatalf("route settings damaged: %d %v", settings, err)
	}
	_ = domain.KeyPolicy{}
}
