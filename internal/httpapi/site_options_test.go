package httpapi

import (
	"encoding/json"
	"modelharbor/internal/domain"
	"strings"
	"testing"
)

func TestSiteEditorOptionsRoundTripAndLegacyEdit(t *testing.T) {
	h := testHandler(t)
	body := `{"name":"configured","platform":"sub2api","baseUrl":"http://panel.example","proxyUrl":"http://127.0.0.1:8888","apiEndpoints":[{"url":"http://api.example","enabled":true}],"customHeaders":[{"key":"User-Agent","value":"browser"}],"customHeadersOverrideRequestHeaders":true,"paramOverride":{"temperature":0},"globalWeight":2}`
	if w := post(h, "/api/v1/admin/sites", body); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	w := request(h, "GET", "/api/v1/admin/sites", "", true)
	var sites []domain.Site
	if err := json.Unmarshal(w.Body.Bytes(), &sites); err != nil || len(sites) != 1 || sites[0].GlobalWeight != 2 || len(sites[0].APIEndpoints) != 1 {
		t.Fatal(err, w.Body.String())
	}
	if w := request(h, "PUT", "/api/v1/admin/sites/1", `{"name":"renamed","baseUrl":"http://panel.example"}`, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request(h, "GET", "/api/v1/admin/sites", "", true)
	if !strings.Contains(w.Body.String(), `"globalWeight":2`) || !strings.Contains(w.Body.String(), `"proxyUrl":"http://127.0.0.1:8888"`) {
		t.Fatal("legacy edit cleared options", w.Body.String())
	}
	for _, invalid := range []string{`{"name":"bad","platform":"sub2api","baseUrl":"http://panel.example","customHeaders":[{"key":"Authorization","value":"secret"}]}`, `{"name":"bad","platform":"sub2api","baseUrl":"http://panel.example","paramOverride":{"model":"other"}}`} {
		if w := post(h, "/api/v1/admin/sites", invalid); w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
