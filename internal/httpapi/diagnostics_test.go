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
	if w.Code != 401 || id == "caller-private-id" || !strings.HasPrefix(id, "req_") {
		t.Fatal(w.Code, id)
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) != nil {
			t.Fatal(line)
		}
		if row["request_id"] != id {
			t.Fatal("correlation split", row)
		}
		if row["msg"] == "http.request_finished" {
			count++
			if row["error_code"] != "invalid_api_key" {
				t.Fatal(row)
			}
		}
	}
	if count != 1 {
		t.Fatal("missing access completion")
	}
	for _, secret := range []string{"caller-private-id", "private-key", "private-invalid-key", "Authorization"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal(secret)
		}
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
	if !w.Flushed || w.Body.String() != "data: hi\n\n" {
		t.Fatal("stream flush broken")
	}
	if !strings.Contains(logs.String(), `"response_bytes":10`) {
		t.Fatal(logs.String())
	}
}

type flushFailure struct{ header http.Header }

func (w *flushFailure) Header() http.Header         { return w.header }
func (w *flushFailure) WriteHeader(int)             {}
func (w *flushFailure) Write(p []byte) (int, error) { return len(p), nil }
func (w *flushFailure) FlushError() error           { return errors.New("private-flush-error") }
func TestAccessWriterPropagatesFlushFailure(t *testing.T) {
	w := &diagnosticWriter{ResponseWriter: &flushFailure{header: make(http.Header)}}
	if err := http.NewResponseController(w).Flush(); err == nil {
		t.Fatal("swallowed downstream flush failure")
	}
}
