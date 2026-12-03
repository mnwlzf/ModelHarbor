package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestModelCatalogPolicyAndLocalProbeTargets(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[{"id":"a"},{"id":"b"}]}`))
	}))
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	post(h, "/api/v1/admin/sites", string(body))
	post(h, "/api/v1/admin/sites/1/accounts", `{"name":"one"}`)
	post(h, "/api/v1/admin/accounts/1/tokens", `{"name":"one","apiKey":"secret"}`)
	base := "/api/v1/admin/tokens/1"
	for _, sample := range []struct{ method, path string }{{"GET", base + "/models"}, {"POST", base + "/models"}, {"PATCH", base + "/models"}, {"GET", base + "/probe-targets"}} {
		if w := request(h, sample.method, sample.path, `{}`, false); w.Code != 401 {
			t.Fatalf("unauthorized %s: %d", sample.path, w.Code)
		}
	}
	if w := request(h, "GET", base+"/models", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"entries":[]`) {
		t.Fatalf("empty catalog %s", w.Body.String())
	}
	if w := post(h, base+"/models", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"models":[]`) {
		t.Fatalf("default unsafe %s", w.Body.String())
	}
	if w := request(h, "PATCH", base+"/models", `{"models":["a"],"enabled":true}`, true); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := post(h, base+"/models", `{"enableNew":true}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"models":["a"]`) {
		t.Fatalf("refresh lost intent %s", w.Body.String())
	}
	before := calls.Load()
	if w := request(h, "GET", base+"/probe-targets", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"models":["a"]`) {
		t.Fatalf("probe %s", w.Body.String())
	}
	if calls.Load() != before {
		t.Fatal("probe contacted upstream")
	}
	for _, body := range []string{`{"models":[],"enabled":false}`, `{"models":["a","a"],"enabled":false}`, `{"models":["bad name"],"enabled":false}`, `{"models":["a"]}`, `{"models":["a","unknown"],"enabled":true}`, `{"models":null,"enabled":false}`, `{"models":["a"],"enabled":null}`, `{"models":["a"],"enabled":false,"extra":1}`} {
		if w := request(h, "PATCH", base+"/models", body, true); w.Code != 400 {
			t.Fatalf("invalid batch accepted %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if w := request(h, "GET", base+"/models", "", true); !strings.Contains(w.Body.String(), `"models":["a"]`) {
		t.Fatal("invalid batch changed intent", w.Body.String())
	}
	if w := post(h, "/api/v1/admin/routes", `{"name":"legacy","strategy":"priority","channels":[{"tokenId":1,"upstreamModel":"a","priority":1}]}`); w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	request(h, "PATCH", base+"/models", `{"models":["a","future"],"enabled":false}`, true)
	if w := post(h, "/api/v1/admin/routes", `{"name":"blocked","strategy":"priority","channels":[{"tokenId":1,"upstreamModel":"future","priority":1}]}`); w.Code != 400 {
		t.Fatal("disabled route accepted", w.Body.String())
	}
	if w := post(h, "/api/v1/admin/routes/1/preview", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"eligible":false`) {
		t.Fatal("disabled preview eligible", w.Body.String())
	}
	if w := post(h, "/api/v1/admin/routes", `{"name":"compatible","strategy":"priority","channels":[{"tokenId":1,"upstreamModel":"unknown","priority":1}]}`); w.Code != 201 {
		t.Fatal("unknown compatibility lost", w.Body.String())
	}
	request(h, "PATCH", "/api/v1/admin/accounts/1", `{"enabled":false}`, true)
	if w := request(h, "GET", base+"/probe-targets", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"models":[]`) {
		t.Fatal(w.Body.String())
	}
	for _, path := range []string{"models", "probe-targets"} {
		if w := request(h, "GET", "/api/v1/admin/tokens/999/"+path, "", true); w.Code != 404 {
			t.Fatalf("missing token status %d", w.Code)
		}
	}
}
