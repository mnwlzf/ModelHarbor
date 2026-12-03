package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestModelsDeduplicatesAndSendsCredential(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Error("wrong path or authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[{"id":"z"},{"id":"a"},{"id":"z"}]}`))
	}))
	defer upstream.Close()
	models, err := Models(context.Background(), upstream.URL, "test-secret")
	if err != nil || !reflect.DeepEqual(models, []string{"a", "z"}) {
		t.Fatalf("models %v error %v", models, err)
	}
}

func TestModelsDoesNotFollowRedirectsOrTreatErrorsAsModels(t *testing.T) {
	for _, kind := range []string{"redirect", "auth", "malformed", "empty-id"} {
		t.Run(kind, func(t *testing.T) {
			var followed bool
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { followed = true; w.Write([]byte(`{"data":[]}`)) }))
			defer target.Close()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch kind {
				case "redirect":
					http.Redirect(w, r, target.URL, 302)
				case "auth":
					w.WriteHeader(401)
				case "malformed":
					w.Write([]byte(`{"success":false}`))
				case "empty-id":
					w.Write([]byte(`{"data":[{"id":""}]}`))
				}
			}))
			defer upstream.Close()
			if _, err := Models(context.Background(), upstream.URL, "secret"); err == nil {
				t.Fatal("invalid model response accepted")
			}
			if followed {
				t.Fatal("credential request followed redirect")
			}
		})
	}
}
