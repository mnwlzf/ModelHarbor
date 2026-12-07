package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// enableConversion lets the fixture route translate protocols; by default it only
// serves its own protocol natively.
func enableConversion(t *testing.T, e *Engine, route domain.Route) {
	t.Helper()
	ctx := context.Background()
	cfg, err := e.Store.RouteGatewaySettings(ctx, route)
	require.NoError(t, err)
	cfg.AllowConversion = true
	require.NoError(t, e.Store.SetRouteGatewaySettings(ctx, route.ID, cfg))
}

// A base64 image survives a cross-protocol hop: the Gemini upstream receives an
// inlineData part instead of a request that quietly lost its image.
func TestCrossProtocolImageReachesUpstream(t *testing.T) {
	var seen string
	var calls atomic.Int32
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		seen = string(raw)
		dialectReply(w, r)
	}, 1)
	useGeminiProtocol(t, e, route)
	enableConversion(t, e, route)
	path, body := imageRequest("chat", sampleImageBase64(t))
	w := invoke(e, key, path, body)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.EqualValues(t, 1, calls.Load())
	require.Contains(t, seen, `"inlineData"`, "image was dropped by the conversion: %s", seen)
	require.Contains(t, seen, `"mimeType":"image/png"`, seen)
}

// A remote image URL that Gemini cannot express is our adapter's limit. It must
// be answered as a conversion error, never recorded as "this model cannot do
// images" and never sent upstream.
func TestMediaConversionFailureIsNotAModelVerdict(t *testing.T) {
	var calls atomic.Int32
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		t.Errorf("unconvertible image reached upstream: %s", r.URL.Path)
	}, 1)
	useGeminiProtocol(t, e, route)
	enableConversion(t, e, route)
	body := `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"https://x.test/a.png"}}]}]}`
	w := invoke(e, key, "/v1/chat/completions", body)
	require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "media_conversion_unsupported", w.Body.String())
	require.Contains(t, w.Body.String(), "暂不支持图片转换", "readable message missing: %s", w.Body.String())
	require.EqualValues(t, 0, calls.Load())

	ev, err := e.Store.ProtocolEvidence(context.Background(), tokens[0], "actual", "chat", "gemini", "multimodal")
	require.NoError(t, err)
	require.NotEqualValues(t, "failed", ev.Status, "a conversion limit was written as a model verdict: %+v", ev)
}

// The same request still works natively: a Chat upstream receives the image_url
// part unchanged.
func TestRemoteImageIsForwardedOnTheNativePath(t *testing.T) {
	var seen string
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seen = string(raw)
		success(w)
	}, 1)
	body := `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"https://x.test/a.png"}}]}]}`
	w := invoke(e, key, "/v1/chat/completions", body)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.True(t, strings.Contains(seen, "https://x.test/a.png"), seen)
}
