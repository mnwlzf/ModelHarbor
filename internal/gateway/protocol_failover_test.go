package gateway

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A protocol endpoint the upstream does not serve is a discovery verdict, not a
// channel failure: the same request must continue on the same channel through a
// protocol the upstream does speak, and the verdict must persist so later
// requests plan straight to the working protocol.
func TestMissingProtocolEndpointFailsOverToConversion(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	e, key, _, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"ok","model":"actual","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5}}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
	}, 1)
	// Conversion is the fallback this request is supposed to take once the native
	// endpoint is proven absent.
	routes, err := e.Store.Routes(context.Background())
	require.NoError(t, err)
	cfg := *routes[0].Gateway
	cfg.AllowConversion = true
	require.NoError(t, e.Store.SetRouteGatewaySettings(context.Background(), routes[0].ID, cfg))

	w := invoke(e, key, "/v1/messages", `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	require.EqualValues(t, 200, w.Code, w.Body.String())

	mu.Lock()
	got := append([]string{}, paths...)
	mu.Unlock()
	require.Equal(t, []string{"/v1/messages", "/v1/chat/completions"}, got, "native failure did not fail over")

	blocked, err := e.Store.ProtocolUnsupported(context.Background(), tokens[0], "actual", "messages", time.Now())
	require.NoError(t, err)
	require.True(t, blocked, "absent endpoint was not recorded as unsupported")

	detail := lastDetail(t, e)
	require.EqualValues(t, 2, len(detail.Attempts), "attempt log %+v", detail.Attempts)
	require.EqualValues(t, "messages", detail.Attempts[0].UpstreamProtocol)
	require.EqualValues(t, "chat", detail.Attempts[1].UpstreamProtocol)

	// The next request plans straight to Chat: no second 404 per request.
	mu.Lock()
	paths = nil
	mu.Unlock()
	w = invoke(e, key, "/v1/messages", `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"again"}]}`)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	mu.Lock()
	got = append([]string{}, paths...)
	mu.Unlock()
	require.Equal(t, []string{"/v1/chat/completions"}, got, "known-absent protocol was retried")
}
