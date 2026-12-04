package platform

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"modelharbor/internal/diagnostics"
)

func TestPlatformHTTPDiagnosticsExcludeURLAuthAndProviderError(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		w.Write([]byte("private-provider-error"))
	}))
	defer up.Close()
	var logs bytes.Buffer
	ctx := diagnostics.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), "request_id", "req_test")
	req, _ := http.NewRequestWithContext(ctx, "GET", up.URL+"/private-path?token=private-query-secret", nil)
	req.Header.Set("Authorization", "Bearer private-token")
	res, err := diagnosticDo(up.Client(), req, "billing_page")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if !strings.Contains(logs.String(), `"upstream_http_status":429`) || !strings.Contains(logs.String(), `"request_id":"req_test"`) {
		t.Fatal(logs.String())
	}
	for _, secret := range []string{up.URL, "private-path", "private-query-secret", "private-provider-error", "private-token", "Authorization"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("sensitive upstream diagnostics", secret)
		}
	}
}
