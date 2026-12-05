package gateway

import (
	"context"
	"net/http"
	"strings"
)

type protocolHeadersKey struct{}
type protocolHeaders struct {
	protocol string
	header   http.Header
}

// Only protocol negotiation headers are eligible for native forwarding.
// Authentication, cookies, routing hints and arbitrary caller headers never pass.
func withProtocolHeaders(ctx context.Context, p string, h http.Header) context.Context {
	out := make(http.Header)
	names := []string{"openai-beta"}
	if p == "messages" {
		names = []string{"anthropic-version", "anthropic-beta"}
	}
	for _, name := range names {
		values := h.Values(name)
		if len(values) == 1 && strings.TrimSpace(values[0]) != "" && len(values[0]) <= 4096 && !strings.ContainsAny(values[0], "\r\n") {
			out.Set(name, values[0])
		}
	}
	return context.WithValue(ctx, protocolHeadersKey{}, protocolHeaders{p, out})
}

func applyProtocolHeaders(ctx context.Context, target string, h http.Header) {
	v, ok := ctx.Value(protocolHeadersKey{}).(protocolHeaders)
	if !ok || v.protocol != target {
		return
	}
	for name, values := range v.header {
		h.Set(name, values[0])
	}
}
