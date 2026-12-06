package platform

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"modelharbor/internal/domain"
)

// validate must normalize the receiver, not a copy: the trimmed name is what
// payload() sends upstream.
func TestKeyPatchValidateTrimsNameForPayload(t *testing.T) {
	name := "  renamed key  "
	patch := KeyPatch{Name: &name}
	if err := patch.validate(); err != nil {
		t.Fatal(err)
	}
	if got := patch.payload()["name"]; got != "renamed key" {
		t.Fatalf("payload name=%v", got)
	}
	status := "paused"
	if err := (&KeyPatch{Status: &status}).validate(); err == nil {
		t.Fatal("invalid status accepted")
	}
}

// 401 means the credential is no longer accepted; 403 means it is accepted but the
// user may not create keys. Sharing one error reported a permission problem as an
// expired credential and sent operators to re-authenticate for nothing.
func TestKeyAdminDistinguishesForbiddenFromUnauthorized(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{http.StatusUnauthorized, ErrManagementUnauthorized},
		{http.StatusForbidden, ErrManagementForbidden},
	} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		_, err := CreateSub2APIKey(context.Background(), domain.Site{BaseURL: upstream.URL}, "management-secret", "new-key", 4)
		upstream.Close()
		if !errors.Is(err, tc.want) {
			t.Fatalf("HTTP %d mapped to %v, want %v", tc.status, err, tc.want)
		}
		if tc.status == http.StatusForbidden && errors.Is(err, ErrManagementUnauthorized) {
			t.Fatalf("403 still reported as an expired credential: %v", err)
		}
	}
}

// A 404 on the collection endpoint means the upstream key API path is wrong, not
// that "the key no longer exists": reporting ErrKeyGone there sent operators
// looking for a deleted key instead of a misconfigured site.
func TestKeyAdminCreateDoesNotReportMissingKeyOn404(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()
	_, err := CreateSub2APIKey(context.Background(), domain.Site{BaseURL: upstream.URL}, "management-secret", "new-key", 4)
	if err == nil || errors.Is(err, ErrKeyGone) {
		t.Fatalf("collection 404 reported as a gone key: %v", err)
	}
	// The same status on a call that addresses one existing key still means gone.
	_, err = sub2apiKeyRequest(context.Background(), domain.Site{BaseURL: upstream.URL}, "management-secret", http.MethodPatch, "/api/v1/keys/77", map[string]any{"name": "x"})
	if !errors.Is(err, ErrKeyGone) {
		t.Fatalf("key-scoped 404 lost its meaning: %v", err)
	}
}
