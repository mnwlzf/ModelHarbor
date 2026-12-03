package requestauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCredentialAmbiguityMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		headers    http.Header
		admin, ok  bool
	}{
		{"bearer", "/v1/chat/completions", http.Header{"Authorization": {"Bearer test-key"}}, false, true},
		{"duplicate same bearer", "/v1/models", http.Header{"Authorization": {"Bearer test-key", "Bearer test-key"}}, false, false},
		{"duplicate api key", "/v1/messages", http.Header{"X-Api-Key": {"test-key", "other"}}, false, false},
		{"duplicate google key", "/v1beta/models/m:generateContent", http.Header{"X-Goog-Api-Key": {"test-key", "test-key"}}, false, false},
		{"case duplicate header", "/v1/models", http.Header{"Authorization": {"Bearer test-key"}, "authorization": {"Bearer other"}}, false, false},
		{"combined bearer", "/v1/models", http.Header{"Authorization": {"Bearer test-key,Bearer other"}}, false, false},
		{"agreeing sources", "/v1/messages", http.Header{"Authorization": {"Bearer test-key"}, "X-Api-Key": {"test-key"}}, false, true},
		{"conflicting sources", "/v1/messages", http.Header{"Authorization": {"Bearer test-key"}, "X-Api-Key": {"other"}}, false, false},
		{"query", "/v1beta/models/m:generateContent?key=test-key", nil, false, true},
		{"duplicate query", "/v1beta/models/m:generateContent?key=test-key&key=test-key", nil, false, false},
		{"escaped duplicate query", "/v1beta/models/m:generateContent?key=test-key&k%65y=other", nil, false, false},
		{"empty query alongside header", "/v1beta/models/m:generateContent?key=", http.Header{"Authorization": {"Bearer test-key"}}, false, false},
		{"invalid query", "/v1beta/models/m:generateContent?key=%xx", nil, false, false},
		{"non-gemini query", "/v1/models?key=test-key", http.Header{"Authorization": {"Bearer test-key"}}, false, false},
		{"admin bearer", "/api/v1/admin/sites", http.Header{"Authorization": {"Bearer test-key"}}, true, true},
		{"admin duplicate", "/api/v1/admin/sites", http.Header{"Authorization": {"Bearer test-key", "Bearer other"}}, true, false},
		{"admin api key disallowed", "/api/v1/admin/sites", http.Header{"Authorization": {"Bearer test-key"}, "X-Api-Key": {"test-key"}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", tc.path, nil)
			r.Header = tc.headers
			if r.Header == nil {
				r.Header = http.Header{}
			}
			key, ok := Credential(r, !tc.admin, !tc.admin && len(tc.path) > 8 && tc.path[:8] == "/v1beta/")
			if ok != tc.ok || ok && key != "test-key" {
				t.Fatal(key, ok)
			}
		})
	}
}
