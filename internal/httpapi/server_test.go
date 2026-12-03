package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func handler(t *testing.T) (http.Handler, *persistence.Store) {
	t.Helper()
	v, _ := secure.New(bytes.Repeat([]byte{9}, 32))
	s, e := persistence.Open(filepath.Join(t.TempDir(), "test.db"), v)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.DB.Close() })
	return (&Server{Store: s, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler(), s
}
func call(h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAdminAuthAndHealth(t *testing.T) {
	h, _ := handler(t)
	for _, path := range []string{"/api/v1/admin/status", "/api/v1/admin/sites", "/api/v1/admin/routes", "/api/v1/admin/sync-jobs"} {
		if w := call(h, "GET", path, "", ""); w.Code != 401 {
			t.Fatalf("unauthorized %s: %d", path, w.Code)
		}
	}
	if w := call(h, "GET", "/healthz", "", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := call(h, "GET", "/api/v1/admin/status", "", "test-admin-token"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := call(h, "GET", "/api/v1/admin/status", "", "wrong"); w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestCreateSiteEncryptsAndDoesNotExposeKey(t *testing.T) {
	h, s := handler(t)
	body := `{"name":"primary","platform":"sub2api","baseUrl":"https://example.com/","apiKey":"sk-secret"}`
	w := call(h, "POST", "/api/v1/admin/sites", body, "test-admin-token")
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	w = call(h, "GET", "/api/v1/admin/sites", "", "test-admin-token")
	if w.Code != 200 || strings.Contains(w.Body.String(), "sk-secret") {
		t.Fatalf("credential exposed: %s", w.Body.String())
	}
	var stored string
	if e := s.DB.QueryRow(`SELECT credential FROM sites LIMIT 1`).Scan(&stored); e != nil || strings.Contains(stored, "sk-secret") {
		t.Fatal("plaintext credential persisted")
	}
	_, key, e := s.SiteCredential(context.Background(), 1)
	if e != nil || key != "sk-secret" {
		t.Fatal("credential not recoverable")
	}
}

func TestRouteAndPreviewReflectSiteDisable(t *testing.T) {
	h, s := handler(t)
	s.CreateSite(context.Background(), domain.Site{Name: "site", Platform: "new-api", BaseURL: "https://example.com", Enabled: true}, "secret")
	w := call(h, "POST", "/api/v1/admin/routes", `{"name":"claude","strategy":"priority","channels":[{"siteId":1,"upstreamModel":"claude-upstream","priority":10}]}`, "test-admin-token")
	if w.Code != 201 {
		t.Fatalf("route: %s", w.Body.String())
	}
	w = call(h, "POST", "/api/v1/admin/routes/1/preview", "", "test-admin-token")
	var d domain.Decision
	if e := json.Unmarshal(w.Body.Bytes(), &d); e != nil || len(d.Candidates) != 1 || !d.Candidates[0].Eligible {
		t.Fatalf("preview: %s", w.Body.String())
	}
	w = call(h, "PATCH", "/api/v1/admin/sites/1", `{"enabled":false}`, "test-admin-token")
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	w = call(h, "POST", "/api/v1/admin/routes/1/preview", "", "test-admin-token")
	if e := json.Unmarshal(w.Body.Bytes(), &d); e != nil || d.Candidates[0].Eligible {
		t.Fatal("disabled site remained eligible")
	}
}

func TestInputValidationRejectsUnexpectedFieldsAndUnsafeURLs(t *testing.T) {
	h, _ := handler(t)
	for _, body := range []string{`{"name":"site","platform":"one-api","baseUrl":"https://example.com","apiKey":"secret"}`, `{"name":"site","platform":"new-api","baseUrl":"file:///tmp","apiKey":"secret"}`, `{"name":"site","platform":"new-api","baseUrl":"https://user:pass@example.com","apiKey":"secret"}`, `{"name":"site","platform":"new-api","baseUrl":"https://example.com/v1","apiKey":"secret"}`, `{"name":"site","platform":"new-api","baseUrl":"https://example.com","apiKey":"secret","extra":1}`} {
		if w := call(h, "POST", "/api/v1/admin/sites", body, "test-admin-token"); w.Code != 400 {
			t.Fatalf("invalid body accepted: %d", w.Code)
		}
	}
}
