package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

// Creating an account with a management credential must bind its upstream identity
// and refuse a second local account for the same upstream user on that site.
func TestAccountCreationBindsAndRejectsDuplicateIdentity(t *testing.T) {
	upstream := identityUpstream(t)
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	if w := post(h, "/api/v1/admin/sites", string(body)); w.Code != http.StatusCreated {
		t.Fatalf("site=%d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"first","accessToken":"management-secret"}`); w.Code != http.StatusCreated {
		t.Fatalf("first account=%d %s", w.Code, w.Body.String())
	}
	w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"second","accessToken":"management-secret"}`)
	if w.Code != http.StatusConflict || !containsCode(w.Body.Bytes(), "session_identity_bound") {
		t.Fatalf("duplicate identity accepted: %d %s", w.Code, w.Body.String())
	}
	// A different upstream user is still allowed on the same site.
	if w = post(h, "/api/v1/admin/sites/1/accounts", `{"name":"other","accessToken":"other-user-secret"}`); w.Code != http.StatusCreated {
		t.Fatalf("distinct identity rejected: %d %s", w.Code, w.Body.String())
	}
}

func containsCode(body []byte, code string) bool {
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	return envelope.Error.Code == code
}
