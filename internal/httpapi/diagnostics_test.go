package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/secure"
)

func TestGatewayAndHTTPUseSameGeneratedIDForRejection(t *testing.T) {
	_, store := handler(t)
	var logs bytes.Buffer
	s := &Server{Store: store, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	r := httptest.NewRequest("POST", "/v1/chat/completions?key=private-key", strings.NewReader(`{"private":"body"}`))
	r.Header.Set("x-request-id", "caller-private-id")
	r.Header.Set("Authorization", "Bearer private-invalid-key")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	id := w.Header().Get("x-request-id")
	require.EqualValues(t, 401, w.Code, "%v %v", w.Code, id)
	require.NotEqualValues(t, "caller-private-id", id, "%v %v", w.Code, id)
	require.True(t, strings.HasPrefix(id, "req_"), "%v %v", w.Code, id)
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var row map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &row), line)
		require.EqualValues(t, id, row["request_id"], "correlation split %v", row)
		if row["msg"] == "http.request_finished" {
			count++
			require.EqualValues(t, "invalid_api_key", row["error_code"], row)
		}
	}
	require.EqualValues(t, 1, count, "missing access completion")
	for _, secret := range []string{"caller-private-id", "private-key", "private-invalid-key", "Authorization"} {
		require.False(t, strings.Contains(logs.String(), secret), secret)
	}
}
func TestAccessWriterPreservesSSEFlushAndCountsBytes(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	w := httptest.NewRecorder()
	s.accessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: hi\n\n"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
	})).ServeHTTP(w, httptest.NewRequest("POST", "/v1/responses", nil))
	require.True(t, w.Flushed, "stream flush broken")
	require.EqualValues(t, "data: hi\n\n", w.Body.String(), "stream flush broken")
	require.True(t, strings.Contains(logs.String(), `"response_bytes":10`), logs.String())
}

type flushFailure struct{ header http.Header }

func (w *flushFailure) Header() http.Header         { return w.header }
func (w *flushFailure) WriteHeader(int)             {}
func (w *flushFailure) Write(p []byte) (int, error) { return len(p), nil }
func (w *flushFailure) FlushError() error           { return errors.New("private-flush-error") }
func TestAccessWriterPropagatesFlushFailure(t *testing.T) {
	w := &diagnosticWriter{ResponseWriter: &flushFailure{header: make(http.Header)}}
	if err := http.NewResponseController(w).Flush(); err == nil {
		require.Error(t, err, "swallowed downstream flush failure")
	}
}
