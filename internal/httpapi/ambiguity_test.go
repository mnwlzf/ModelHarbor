package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAdminRejectsAmbiguousAuthenticationAndJSON(t *testing.T) {
	h, s := handler(t)
	r := httptest.NewRequest("GET", "/api/v1/admin/sites", nil)
	r.Header["Authorization"] = []string{"Bearer test-admin-token", "Bearer bad"}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.EqualValues(t, 401, w.Code, w.Code)
	for _, raw := range []string{`{"name":"first","name":"last","platform":"sub2api","baseUrl":"https://example.test"}`, `{"name":"first","NAME":"last","platform":"sub2api","baseUrl":"https://example.test"}`, `{"name":"test","platform":"sub2api","baseUrl":"https://example.test","paramOverride":{"temperature":0,"temperature":1}}`} {
		r = httptest.NewRequest("POST", "/api/v1/admin/sites", strings.NewReader(raw))
		r.Header.Set("Authorization", "Bearer test-admin-token")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.EqualValues(t, http.StatusBadRequest, w.Code, "%v %v", w.Code, w.Body.String())
	}
	var n int
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM sites").Scan(&n); err != nil || n != 0 {
		require.NoError(t, err, "ambiguous payload wrote data %v %v", n, err)
		require.EqualValues(t, 0, n, "ambiguous payload wrote data %v %v", n, err)
	}
}
