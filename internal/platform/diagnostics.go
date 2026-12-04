package platform

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"modelharbor/internal/diagnostics"
)

// Only fixed operation labels reach the logger. Request URL, query, auth,
// cookies and provider error bodies are deliberately never inspected for logs.
func diagnosticDo(client *http.Client, req *http.Request, operation string) (*http.Response, error) {
	ctx, start := req.Context(), time.Now()
	diagnostics.Log(ctx, slog.LevelDebug, "platform.http_started", "upstream_operation", operation)
	res, err := client.Do(req)
	status := 0
	if res != nil {
		status = res.StatusCode
	}
	level := slog.LevelDebug
	if err != nil || status >= 400 {
		level = slog.LevelWarn
	}
	diagnostics.Log(ctx, level, "platform.http_headers", "upstream_operation", operation, "upstream_http_status", status, "headers_ms", time.Since(start).Milliseconds(), "error_class", diagnostics.ErrorClass(err))
	return res, err
}
func managementOperation(path string) string {
	name, _, _ := strings.Cut(path, "?")
	switch name {
	case "/auth/me":
		return "management_profile"
	case "/auth/refresh":
		return "management_refresh"
	case "/keys":
		return "management_keys"
	case "/groups/available":
		return "management_groups"
	case "/groups/rates":
		return "management_group_rates"
	case "/subscriptions/active":
		return "management_subscriptions"
	default:
		return "management_request"
	}
}
