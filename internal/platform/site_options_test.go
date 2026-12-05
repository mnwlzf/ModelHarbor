package platform

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSiteOptionsValidation(t *testing.T) {
	for _, o := range []domain.SiteOptions{
		{CustomHeaders: []domain.CustomHeader{{Key: "Authorization", Value: "secret"}}},
		{CustomHeaders: []domain.CustomHeader{{Key: "X-Test", Value: "one\r\ntwo"}}},
		{CustomHeaders: []domain.CustomHeader{{Key: "X-Test", Value: "a"}, {Key: "x-test", Value: "b"}}},
		{ParamOverride: map[string]any{"model": "other"}}, {ParamOverride: map[string]any{"max_tokens": 100}},
		{ParamOverride: map[string]any{"temperature": nil}}, {GlobalWeight: -1},
		{ProxyURL: "http://user:pass@127.0.0.1:8080"},
	} {
		if _, err := ValidateSiteOptions(o); err == nil {
			t.Fatalf("accepted unsafe options: %#v", o)
		}
	}
}

func TestSiteModelsEndpointsHeadersAndFailClosed(t *testing.T) {
	hits := []string{}
	makeServer := func(label string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits = append(hits, label)
			if r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("X-Site") != "configured" {
				t.Error("headers not applied")
			}
			w.Write([]byte(`{"data":[{"id":"model"}]}`))
		}))
	}
	a, b := makeServer("a"), makeServer("b")
	defer a.Close()
	defer b.Close()
	site := domain.Site{BaseURL: "http://panel.test", SiteOptions: domain.SiteOptions{APIEndpoints: []domain.APIEndpoint{{URL: a.URL, Enabled: true}, {URL: b.URL, Enabled: true}}, CustomHeaders: []domain.CustomHeader{{Key: "X-Site", Value: "configured"}}}}
	for i := 0; i < 2; i++ {
		if _, err := ModelsForSite(context.Background(), site, "secret"); err != nil {
			t.Fatal(err)
		}
	}
	if len(hits) != 2 || hits[0] == hits[1] {
		t.Fatal("endpoints not rotated", hits)
	}
	site.APIEndpoints[0].Enabled = false
	site.APIEndpoints[1].Enabled = false
	if _, err := ModelsForSite(context.Background(), site, "secret"); err == nil {
		t.Fatal("all-disabled pool did not fail closed")
	}
}
func TestSiteProxyAndParamIsolation(t *testing.T) {
	calls := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Host != "unreachable.example" {
			t.Error(r.URL)
		}
		w.Write([]byte(`{"data":[]}`))
	}))
	defer proxy.Close()
	site := domain.Site{BaseURL: "http://unreachable.example", SiteOptions: domain.SiteOptions{ProxyURL: proxy.URL}}
	if _, err := ModelsForSite(context.Background(), site, "secret"); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	original := map[string]json.RawMessage{"temperature": json.RawMessage("1"), "model": json.RawMessage(`"m"`)}
	changed := ApplyParamOverride(original, domain.SiteOptions{ParamOverride: map[string]any{"temperature": 0}})
	if string(changed["temperature"]) != "0" || string(original["temperature"]) != "1" {
		t.Fatal("override mutated caller payload")
	}
}
func TestDetectSitePublicMarkers(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/settings/public" {
			w.Write([]byte(`{"code":0,"data":{"site_name":"sample","registration_enabled":false,"email_verify_enabled":false}}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer s.Close()
	if got := DetectSite(context.Background(), domain.Site{BaseURL: s.URL}); got.Platform != "sub2api" {
		t.Fatal(got)
	}
}
