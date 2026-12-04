package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"modelharbor/internal/domain"
)

func TestKeyWriteIdentityRequiresExactSecretAndUniqueFields(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		pass       bool
	}{
		{"valid", `{"id":17,"key":"actual-secret"}`, true},
		{"wrong-id", `{"id":18,"key":"actual-secret"}`, false},
		{"wrong-key", `{"id":17,"key":"another-secret"}`, false},
		{"masked", `{"id":17,"key":"actual-***"}`, false},
		{"duplicate", `{"id":18,"id":17,"key":"actual-secret"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/v1/keys/17" || r.Header.Get("Authorization") != "Bearer management" {
					t.Error("wrong ownership verification request")
					w.WriteHeader(400)
					return
				}
				w.Write([]byte(`{"code":0,"data":` + tc.body + `}`))
			}))
			defer up.Close()
			err := VerifySub2APIKeyIdentity(context.Background(), domain.Site{BaseURL: up.URL}, "management", 17, "actual-secret")
			if (err == nil) != tc.pass {
				t.Fatal("unexpected identity result", err)
			}
		})
	}
}
