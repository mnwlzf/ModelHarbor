package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// scopeHandler prepares the least state a model-scoped key needs: one live route
// and one route that is currently disabled, which a key must still be able to
// pre-grant before the model goes live.
func scopeHandler(t *testing.T) (http.Handler, *persistence.Store) {
	t.Helper()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "key", "secret", false)
	require.NoError(t, err)
	for _, route := range []domain.Route{
		{Name: "deepseek-chat", Strategy: "balanced", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "actual", Priority: 10}}},
		{Name: "qwen-max", Strategy: "balanced", Enabled: false, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "actual", Priority: 10}}},
	} {
		_, err = store.CreateRoute(ctx, route)
		require.NoError(t, err)
	}
	return h, store
}

func problemCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	return body.Error.Code
}

func keyOf(t *testing.T, w *httptest.ResponseRecorder, want int) domain.KeyPolicy {
	t.Helper()
	require.EqualValues(t, want, w.Code, "%v %v", w.Code, w.Body.String())
	var body struct {
		Key domain.KeyPolicy `json:"key"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	return body.Key
}

func listedKeys(t *testing.T, h http.Handler) []downstreamKeyView {
	t.Helper()
	w := request(h, http.MethodGet, "/api/v1/admin/downstream-keys", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	var rows []downstreamKeyView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rows), w.Body.String())
	return rows
}

// A key can be scoped to model names, and the scope survives a later policy
// update without the operator having to redistribute the secret.
func TestDownstreamKeyModelScopeCreateAndUpdate(t *testing.T) {
	h, _ := scopeHandler(t)
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", `{"name":"deepseek 项目","models":[" deepseek-chat ","deepseek-chat"],"maxRpm":60,"maxInflight":2}`), http.StatusCreated)
	require.Equal(t, []string{"deepseek-chat"}, created.Models, "the allow-list is trimmed and deduplicated")
	require.True(t, created.Enabled)
	require.NotZero(t, created.ID)

	secretPath := fmt.Sprintf("/api/v1/admin/downstream-keys/%d/secret", created.ID)
	w := request(h, http.MethodGet, secretPath, "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	var revealed map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &revealed))
	secret := revealed["secret"]
	require.NotEmpty(t, secret)

	rows := listedKeys(t, h)
	require.Len(t, rows, 1)
	require.Equal(t, []string{"deepseek-chat"}, rows[0].Models)

	// A disabled route is a valid grant: the scope may be prepared before the
	// model is switched on.
	updated := keyOf(t, call(h, http.MethodPut, fmt.Sprintf("/api/v1/admin/downstream-keys/%d", created.ID), `{"name":"deepseek 项目","models":["qwen-max"],"maxRpm":30,"maxInflight":1}`, "test-admin-token"), http.StatusOK)
	require.Equal(t, []string{"qwen-max"}, updated.Models)
	require.Equal(t, created.ID, updated.ID)
	require.Equal(t, created.Prefix, updated.Prefix, "an update keeps the prefix")
	require.Equal(t, created.CreatedAt, updated.CreatedAt, "an update keeps the created time")
	require.True(t, updated.Enabled)
	require.EqualValues(t, 30, updated.MaxRpm)

	rows = listedKeys(t, h)
	require.Equal(t, []string{"qwen-max"}, rows[0].Models, "the list shows the new scope")
	require.True(t, rows[0].HasSecret)

	w = request(h, http.MethodGet, secretPath, "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	revealed = map[string]string{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &revealed))
	require.Equal(t, secret, revealed["secret"], "a policy update must not rotate the secret")

	// Clearing the list restores unrestricted access and still serializes as an
	// array, which is what the UI binds to.
	w = call(h, http.MethodPut, fmt.Sprintf("/api/v1/admin/downstream-keys/%d", created.ID), `{"name":"deepseek 项目","models":[],"maxRpm":0,"maxInflight":0}`, "test-admin-token")
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"models":[]`, w.Body.String())
	require.Empty(t, listedKeys(t, h)[0].Models)
}

// An update may not carry over identity or lifecycle fields from an echoed form:
// a stale payload must not re-enable a key or revive a revoked one.
func TestDownstreamKeyUpdateKeepsIdentityAndState(t *testing.T) {
	h, _ := scopeHandler(t)
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", `{"name":"项目","models":["deepseek-chat"],"maxRpm":10,"maxInflight":1}`), http.StatusCreated)
	path := fmt.Sprintf("/api/v1/admin/downstream-keys/%d", created.ID)
	w := call(h, http.MethodPatch, path, `{"enabled":false}`, "test-admin-token")
	require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())

	updated := keyOf(t, call(h, http.MethodPut, path, `{"id":999,"prefix":"mh_sk_forged","enabled":true,"revoked":false,"createdAt":"2000-01-01T00:00:00Z","name":"改名","models":["qwen-max"],"maxRpm":1,"maxInflight":1}`, "test-admin-token"), http.StatusOK)
	require.Equal(t, created.ID, updated.ID)
	require.Equal(t, created.Prefix, updated.Prefix)
	require.Equal(t, created.CreatedAt, updated.CreatedAt)
	require.False(t, updated.Enabled, "an update must not re-enable a disabled key")
	require.False(t, updated.Revoked)
	require.Equal(t, "改名", updated.Name)

	w = call(h, http.MethodPut, "/api/v1/admin/downstream-keys/999999", `{"name":"没有这个 Key","models":[],"maxRpm":0,"maxInflight":0}`, "test-admin-token")
	require.EqualValues(t, http.StatusNotFound, w.Code, "%v %v", w.Code, w.Body.String())
	require.Equal(t, "key_not_found", problemCode(t, w))
}

// Neither entry point may grant a model that no route provides, and both reject
// the same malformed names with the same code.
func TestDownstreamKeyModelScopeRejectsBadModels(t *testing.T) {
	h, _ := scopeHandler(t)
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", `{"name":"项目","models":[],"maxRpm":10,"maxInflight":1}`), http.StatusCreated)
	path := fmt.Sprintf("/api/v1/admin/downstream-keys/%d", created.ID)
	tooMany := make([]string, 0, domain.MaxTokenModels+1)
	for i := 0; i <= domain.MaxTokenModels; i++ {
		tooMany = append(tooMany, fmt.Sprintf("model-%d", i))
	}
	overflow, err := json.Marshal(map[string]any{"name": "过多", "models": tooMany, "maxRpm": 0, "maxInflight": 0})
	require.NoError(t, err)
	for _, body := range []string{
		`{"name":"坏模型","models":["bad model!"],"maxRpm":0,"maxInflight":0}`,
		`{"name":"不存在","models":["not-a-route"],"maxRpm":0,"maxInflight":0}`,
		`{"name":"空名","models":["  "],"maxRpm":0,"maxInflight":0}`,
		string(overflow),
	} {
		w := post(h, "/api/v1/admin/downstream-keys", body)
		require.EqualValues(t, http.StatusBadRequest, w.Code, "%s -> %v %v", body, w.Code, w.Body.String())
		require.Equal(t, "invalid_models", problemCode(t, w), body)
		w = call(h, http.MethodPut, path, body, "test-admin-token")
		require.EqualValues(t, http.StatusBadRequest, w.Code, "%s -> %v %v", body, w.Code, w.Body.String())
		require.Equal(t, "invalid_models", problemCode(t, w), body)
	}
	// The rejected updates changed nothing: the key is still unrestricted.
	require.Empty(t, listedKeys(t, h)[0].Models)
	require.Equal(t, "项目", listedKeys(t, h)[0].Name)
}
