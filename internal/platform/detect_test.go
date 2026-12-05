package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"modelharbor/internal/domain"
)

func TestDetectSiteRecognizesNewAPIAndRedirects(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"version":"v0.8.9","system_name":"Relay","quota_per_unit":500000}}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer upstream.Close()
	// A redirecting front host must still resolve through the canonical target.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, upstream.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirector.Close()
	for _, base := range []string{upstream.URL, redirector.URL} {
		got := DetectSite(context.Background(), domain.Site{BaseURL: base})
		if got.Platform != "new-api" {
			t.Fatalf("%s => %+v", base, got)
		}
	}
}

// Cross-origin detection redirects are followed (front hosts commonly send
// callers to a canonical panel), but site custom headers must not leak there.
func TestDetectSiteDoesNotForwardCustomHeadersAcrossOrigins(t *testing.T) {
	var leaked atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Site") != "" {
			leaked.Store(true)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirector.Close()
	DetectSite(context.Background(), domain.Site{BaseURL: redirector.URL, SiteOptions: domain.SiteOptions{GlobalWeight: 1, CustomHeaders: []domain.CustomHeader{{Key: "X-Site", Value: "secret"}}}})
	if leaked.Load() {
		t.Fatal("custom header followed a cross-origin redirect")
	}
}

func TestDetectSiteReportsBlockedOrUnknown(t *testing.T) {
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer blocked.Close()
	got := DetectSite(context.Background(), domain.Site{BaseURL: blocked.URL})
	if got.Platform != "unknown" || !strings.Contains(got.Detail, "403") {
		t.Fatalf("blocked => %+v", got)
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	}))
	defer empty.Close()
	got = DetectSite(context.Background(), domain.Site{BaseURL: empty.URL})
	if got.Platform != "unknown" || got.Detail == "" {
		t.Fatalf("unknown => %+v", got)
	}
}
