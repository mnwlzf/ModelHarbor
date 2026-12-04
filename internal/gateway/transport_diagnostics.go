package gateway

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http/httptrace"
	"sync"
	"time"

	"modelharbor/internal/diagnostics"
)

// httptrace callbacks may execute on transport goroutines. Keep timings guarded
// and omit host/IP, URL, TLS certificate details and raw transport errors.
func traceTransport(ctx context.Context) context.Context {
	if !diagnostics.Enabled(ctx, slog.LevelDebug) {
		return ctx
	}
	var mu sync.Mutex
	var dns, tlsStart time.Time
	connect := map[string]time.Time{}
	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { mu.Lock(); dns = time.Now(); mu.Unlock() },
		DNSDone: func(v httptrace.DNSDoneInfo) {
			mu.Lock()
			at := dns
			mu.Unlock()
			diagnostics.Log(ctx, slog.LevelDebug, "gateway.transport_dns", "duration_ms", elapsed(at), "error_class", diagnostics.ErrorClass(v.Err))
		},
		ConnectStart: func(network, addr string) { mu.Lock(); connect[network+addr] = time.Now(); mu.Unlock() },
		ConnectDone: func(network, addr string, err error) {
			mu.Lock()
			at := connect[network+addr]
			delete(connect, network+addr)
			mu.Unlock()
			diagnostics.Log(ctx, slog.LevelDebug, "gateway.transport_connect", "duration_ms", elapsed(at), "error_class", diagnostics.ErrorClass(err))
		},
		TLSHandshakeStart: func() { mu.Lock(); tlsStart = time.Now(); mu.Unlock() },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			mu.Lock()
			at := tlsStart
			mu.Unlock()
			diagnostics.Log(ctx, slog.LevelDebug, "gateway.transport_tls", "duration_ms", elapsed(at), "error_class", diagnostics.ErrorClass(err))
		},
		GotConn: func(v httptrace.GotConnInfo) {
			diagnostics.Log(ctx, slog.LevelDebug, "gateway.transport_connection", "reused", v.Reused, "was_idle", v.WasIdle, "idle_ms", v.IdleTime.Milliseconds())
		},
		WroteRequest: func(v httptrace.WroteRequestInfo) {
			diagnostics.Log(ctx, slog.LevelDebug, "gateway.transport_request_written", "error_class", diagnostics.ErrorClass(v.Err))
		},
	}
	return httptrace.WithClientTrace(ctx, trace)
}
func elapsed(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return time.Since(at).Milliseconds()
}
func deadlineRemaining(ctx context.Context) int64 {
	if at, ok := ctx.Deadline(); ok {
		return time.Until(at).Milliseconds()
	}
	return -1
}
