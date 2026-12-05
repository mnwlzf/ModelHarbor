package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// Creating an account with a management credential must bind its upstream identity
// and refuse a second local account for the same upstream user on that site.
func TestAccountCreationBindsAndRejectsDuplicateIdentity(t *testing.T) {
	upstream := identityUpstream(t)
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	if w := post(h, "/api/v1/admin/sites", string(body)); w.Code != http.StatusCreated {
		require.EqualValues(t, http.StatusCreated, w.Code, "site=%d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"first","accessToken":"management-secret"}`); w.Code != http.StatusCreated {
		require.EqualValues(t, http.StatusCreated, w.Code, "first account=%d %s", w.Code, w.Body.String())
	}
	w := post(h, "/api/v1/admin/sites/1/accounts", `{"name":"second","accessToken":"management-secret"}`)
	require.EqualValues(t, http.StatusConflict, w.Code, "duplicate identity accepted: %d %s", w.Code, w.Body.String())
	require.True(t, containsCode(w.Body.Bytes(), "session_identity_bound"), "duplicate identity accepted: %d %s", w.Code, w.Body.String())
	// A different upstream user is still allowed on the same site.
	w = post(h, "/api/v1/admin/sites/1/accounts", `{"name":"other","accessToken":"other-user-secret"}`)
	require.EqualValues(t, http.StatusCreated, w.Code, "distinct identity rejected: %d %s", w.Code, w.Body.String())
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
