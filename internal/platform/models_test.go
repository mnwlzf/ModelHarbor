package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"modelharbor/internal/domain"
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

func TestModelsForSiteFallsBackToNativeCatalogs(t *testing.T) {
	anthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "sk-ant" || r.Header.Get("anthropic-version") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
	}))
	defer anthropic.Close()
	models, err := ModelsForSite(context.Background(), domain.Site{BaseURL: anthropic.URL}, "sk-ant")
	if err != nil || !reflect.DeepEqual(models, []string{"claude-sonnet-4-5"}) {
		t.Fatalf("anthropic models %v error %v", models, err)
	}

	gemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("x-goog-api-key") != "sk-gemini" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro"},{"name":"models/gemini-2.5-flash"}]}`))
	}))
	defer gemini.Close()
	models, err = ModelsForSite(context.Background(), domain.Site{BaseURL: gemini.URL}, "sk-gemini")
	want := []string{"gemini-2.5-flash", "gemini-2.5-pro"}
	if err != nil || !reflect.DeepEqual(models, want) {
		t.Fatalf("gemini models %v error %v want %v", models, err, want)
	}
}

func TestModelsForSiteFallsBackWhenOpenAIShapeIsEmpty(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"data":[]}`))
		case "/v1beta/models":
			if r.Header.Get("x-goog-api-key") != "sk-gemini" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]},{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	models, err := ModelsForSite(context.Background(), domain.Site{BaseURL: upstream.URL}, "sk-gemini")
	if err != nil || !reflect.DeepEqual(models, []string{"gemini-2.5-pro"}) {
		t.Fatalf("empty OpenAI catalog did not fall back: %v %v", models, err)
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
