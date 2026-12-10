package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// connectedAccount creates a Sub2API site, one account and syncs it, so the
// account owns upstream keys and is bound to an upstream user.
func connectedAccount(t *testing.T) (http.Handler, string) {
	t.Helper()
	upstream := identityUpstream(t)
	t.Cleanup(upstream.Close)
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/sites", string(body)).Code)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/sites/1/accounts", `{"name":"account","accessToken":"management-secret"}`).Code)
	require.EqualValues(t, http.StatusOK, post(h, "/api/v1/admin/accounts/1/sync", "").Code)
	return h, "/api/v1/admin/accounts/1"
}

// Upstream re-issues the access token and its refresh token as one set. The page
// submits both, so both must be stored in one request; rotating the access token
// alone still drops the refresh token that belonged to the previous credential.
func TestCredentialSetRotationStoresBothTokens(t *testing.T) {
	h, base := connectedAccount(t)

	w := request(h, "PUT", base, `{"name":"account","accessToken":"management-secret-2","refreshToken":"refresh-secret-2"}`, true)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"refreshToken":"stored"`)
	require.NotContains(t, w.Body.String(), "refresh-secret-2")
	require.NotContains(t, w.Body.String(), "management-secret-2")

	w = request(h, "GET", base+"/session", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"hasRefreshToken":true`)
	require.Contains(t, w.Body.String(), `"upstreamUserId":7`)
	require.NotContains(t, w.Body.String(), "refresh-secret-2")
	// A renewal is the same upstream user, so the synced snapshot survives.
	w = request(h, "GET", base+"/management", "", true)
	require.NotContains(t, w.Body.String(), `"snapshot":null`, w.Body.String())

	// Same access token, new refresh token: only the refresh half changes.
	w = request(h, "PUT", base, `{"name":"account","accessToken":"management-secret-2","refreshToken":"refresh-secret-3"}`, true)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"refreshToken":"stored"`)
	w = request(h, "GET", base+"/session", "", true)
	require.Contains(t, w.Body.String(), `"hasRefreshToken":true`)
	require.NotContains(t, w.Body.String(), "refresh-secret-3")

	// The billing page writes the same set through its own endpoint.
	w = request(h, "PUT", base+"/credential", `{"accessToken":"management-secret-3","refreshToken":"refresh-secret-4"}`, true)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"refreshToken":"stored"`)
	w = request(h, "GET", base+"/session", "", true)
	require.Contains(t, w.Body.String(), `"hasRefreshToken":true`)
	require.NotContains(t, w.Body.String(), "refresh-secret-4")

	// Access token alone: the refresh token of the previous credential is dropped.
	w = request(h, "PUT", base, `{"name":"account","accessToken":"management-secret-4"}`, true)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"refreshToken":"cleared"`)
	w = request(h, "GET", base+"/session", "", true)
	require.Contains(t, w.Body.String(), `"hasRefreshToken":false`)
}

// A refresh token is only usable on a session bound to a verified upstream user,
// so a credential set whose access token cannot be verified is refused as a
// whole: nothing is written and the stored credential keeps working.
func TestCredentialSetRefusesRefreshTokenWithoutVerifiedIdentity(t *testing.T) {
	h, base := connectedAccount(t)

	w := request(h, "PUT", base, `{"name":"account","accessToken":"unreachable-secret","refreshToken":"refresh-secret-2"}`, true)
	require.EqualValues(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "credential_set_unverified")
	w = request(h, "GET", base+"/session", "", true)
	require.Contains(t, w.Body.String(), `"hasRefreshToken":false`)
	require.EqualValues(t, http.StatusOK, post(h, base+"/sync", "").Code, "refused credential set replaced the stored credential")

	// The billing endpoint owns the same rule.
	w = request(h, "PUT", base+"/credential", `{"accessToken":"rejected-secret","refreshToken":"refresh-secret-2"}`, true)
	require.EqualValues(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "credential_set_unverified")
}

// A platform without managed sessions has nowhere to keep a refresh token.
func TestCredentialSetRefusesRefreshTokenOnLegacyPlatform(t *testing.T) {
	upstream := identityUpstream(t)
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "legacy", "platform": "new-api", "baseUrl": upstream.URL})
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/sites", string(body)).Code)
	require.EqualValues(t, http.StatusCreated, post(h, "/api/v1/admin/sites/1/accounts", `{"name":"account","accessToken":"management-secret"}`).Code)

	w := request(h, "PUT", "/api/v1/admin/accounts/1", `{"name":"account","accessToken":"management-secret-2","refreshToken":"refresh-secret-2"}`, true)
	require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "credential_set_unsupported")
}

func TestCredentialSetRejectsMalformedInput(t *testing.T) {
	h, base := connectedAccount(t)
	for name, body := range map[string]string{
		"refresh without access": `{"name":"account","refreshToken":"refresh-secret-2"}`,
		"newline in refresh":     `{"name":"account","accessToken":"management-secret-2","refreshToken":"refresh\nsecret"}`,
		"zero expiry":            `{"name":"account","accessToken":"management-secret-2","refreshToken":"refresh-secret-2","tokenExpiresAt":0}`,
		"whitespace access":      `{"name":"account","accessToken":"  ","refreshToken":"refresh-secret-2"}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := request(h, "PUT", base, body, true)
			require.EqualValues(t, http.StatusBadRequest, w.Code, w.Body.String())
			w = request(h, "GET", base+"/session", "", true)
			require.Contains(t, w.Body.String(), `"hasRefreshToken":false`)
		})
	}
}
