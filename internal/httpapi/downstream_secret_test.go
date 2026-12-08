package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// Handing a key to a downstream tool must not depend on the one-time dialog:
// the secret can be read again, a lost one can be rotated, and the list never
// carries the credential itself.
func TestDownstreamKeySecretCanBeReadAgainAndRotated(t *testing.T) {
	h, store := handler(t)
	created := call(h, http.MethodPost, "/api/v1/admin/downstream-keys", `{"name":"下游工具","maxRpm":60,"maxInflight":4}`, "test-admin-token")
	require.EqualValues(t, 201, created.Code, "%v %v", created.Code, created.Body.String())
	var issued struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &issued))
	// The handed-out key is the standard `sk-` shape other gateways issue, so a
	// client that checks the prefix accepts it without a compatibility shim.
	require.True(t, strings.HasPrefix(issued.Secret, "sk-"), issued.Secret)
	require.Len(t, issued.Secret, len("sk-")+64)
	require.Equal(t, "no-store", created.Header().Get("Cache-Control"))

	shown := call(h, http.MethodGet, "/api/v1/admin/downstream-keys/"+itoa(issued.Key.ID)+"/secret", "", "test-admin-token")
	require.EqualValues(t, 200, shown.Code, "%v %v", shown.Code, shown.Body.String())
	require.Equal(t, "no-store", shown.Header().Get("Cache-Control"))
	var revealed struct {
		Secret string `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(shown.Body.Bytes(), &revealed))
	require.Equal(t, issued.Secret, revealed.Secret)
	auth, err := store.AuthenticateDownstream(t.Context(), revealed.Secret)
	require.NoError(t, err)
	require.Equal(t, issued.Key.ID, auth.ID)

	// The list exposes whether a key can be shown, never the key itself.
	list := call(h, http.MethodGet, "/api/v1/admin/downstream-keys", "", "test-admin-token")
	require.EqualValues(t, 200, list.Code)
	require.NotContains(t, list.Body.String(), issued.Secret)
	var rows []struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		HasSecret    bool   `json:"hasSecret"`
		RequestCount int64  `json:"requestCount"`
		UsedMicro    int64  `json:"usedMicro"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &rows))
	require.Len(t, rows, 1)
	require.True(t, rows[0].HasSecret)
	require.Equal(t, "下游工具", rows[0].Name)
	require.EqualValues(t, 0, rows[0].RequestCount)

	rotated := call(h, http.MethodPost, "/api/v1/admin/downstream-keys/"+itoa(issued.Key.ID)+"/rotate", "{}", "test-admin-token")
	require.EqualValues(t, 200, rotated.Code, "%v %v", rotated.Code, rotated.Body.String())
	require.Equal(t, "no-store", rotated.Header().Get("Cache-Control"))
	var next struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(rotated.Body.Bytes(), &next))
	require.NotEqual(t, issued.Secret, next.Secret)
	require.Equal(t, "下游工具", next.Key.Name)
	require.EqualValues(t, 60, next.Key.MaxRpm)
	_, err = store.AuthenticateDownstream(t.Context(), issued.Secret)
	require.Error(t, err, "the replaced secret must stop working")
	auth, err = store.AuthenticateDownstream(t.Context(), next.Secret)
	require.NoError(t, err)
	require.Equal(t, issued.Key.ID, auth.ID)

	if w := call(h, http.MethodGet, "/api/v1/admin/downstream-keys/999999/secret", "", "test-admin-token"); w.Code != 404 {
		require.EqualValues(t, 404, w.Code, w.Body.String())
	}
	if w := call(h, http.MethodGet, "/api/v1/admin/downstream-keys/"+itoa(issued.Key.ID)+"/secret", "", next.Secret); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, "a client key must not read secrets")
	}
}

// A key issued before secrets were stored reports a clear conflict instead of
// an empty secret, and rotation is the supported way out.
func TestLegacyDownstreamKeyReportsUnavailableSecret(t *testing.T) {
	h, store := handler(t)
	created := call(h, http.MethodPost, "/api/v1/admin/downstream-keys", `{"name":"旧 Key"}`, "test-admin-token")
	require.EqualValues(t, 201, created.Code, "%v %v", created.Code, created.Body.String())
	var issued struct {
		Key domain.KeyPolicy `json:"key"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &issued))
	_, err := store.DB.Exec(`UPDATE downstream_keys SET secret='' WHERE id=?`, issued.Key.ID)
	require.NoError(t, err)

	w := call(h, http.MethodGet, "/api/v1/admin/downstream-keys/"+itoa(issued.Key.ID)+"/secret", "", "test-admin-token")
	require.EqualValues(t, 409, w.Code, "%v %v", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "secret_unavailable")
	require.NotContains(t, w.Body.String(), `"secret"`)

	rotated := call(h, http.MethodPost, "/api/v1/admin/downstream-keys/"+itoa(issued.Key.ID)+"/rotate", "{}", "test-admin-token")
	require.EqualValues(t, 200, rotated.Code, "%v %v", rotated.Code, rotated.Body.String())
	shown := call(h, http.MethodGet, "/api/v1/admin/downstream-keys/"+itoa(issued.Key.ID)+"/secret", "", "test-admin-token")
	require.EqualValues(t, 200, shown.Code, "%v %v", shown.Code, shown.Body.String())
}
