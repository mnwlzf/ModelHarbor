package httpapi

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
)

// Unwrap keeps ResponseController deadlines/streaming working through access logs.
// Response bytes/status are counted, never buffered or inspected.
type diagnosticWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	code   string
	route  string
}

func (w *diagnosticWriter) Unwrap() http.ResponseWriter   { return w.ResponseWriter }
func (w *diagnosticWriter) SetDiagnosticCode(code string) { w.code = code }
func (w *diagnosticWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *diagnosticWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}
func (w *diagnosticWriter) Flush() {
	_ = w.FlushError()
}
func (w *diagnosticWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, id, err := diagnostics.EnsureRequest(r.Context())
		if err != nil {
			problem(w, 503, "request_id_unavailable", "请求标识暂不可用")
			return
		}
		ctx = diagnostics.WithLogger(ctx, s.Logger, "request_id", id)
		r = r.WithContext(ctx)
		w.Header().Set("x-request-id", id)
		out, start := &diagnosticWriter{ResponseWriter: w}, time.Now()
		defer func() {
			status := out.status
			if status == 0 {
				status = 200
			}
			level := slog.LevelInfo
			if status >= 400 {
				level = slog.LevelWarn
			} else if !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/v1/") && !strings.HasPrefix(r.URL.Path, "/v1beta/") {
				level = slog.LevelDebug
			}
			// Patterns are registered constants; never use RequestURI/URL/query,
			// raw Gemini paths, response bodies or request headers as log data.
			route := r.Pattern
			if out.route != "" {
				route = out.route
			}
			if route == "" {
				route = "unmatched"
			}
			method := r.Method
			switch method {
			case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
			default:
				method = "OTHER"
			}
			diagnostics.Log(ctx, level, "http.request_finished", "method", method, "route", route, "http_status", status, "response_bytes", out.bytes, "duration_ms", time.Since(start).Milliseconds(), "error_code", out.code, "context_error", diagnostics.ErrorClass(ctx.Err()))
		}()
		next.ServeHTTP(out, r)
	})
}
