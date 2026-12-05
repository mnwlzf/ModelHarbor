package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"modelharbor/internal/domain"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func testHandler(t *testing.T) http.Handler {
	t.Helper()
	v, _ := secure.New(bytes.Repeat([]byte{9}, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "test.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	return (&Server{Store: store, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler()
}

func request(h http.Handler, method, path, body string, authenticated bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if authenticated {
		r.Header.Set("Authorization", "Bearer test-admin-token")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	return request(h, http.MethodPost, path, body, true)
}

func TestHTTPAccessLogsCorrelateWithoutURLQueryOrResponseBody(t *testing.T) {
	vault, _ := secure.New(bytes.Repeat([]byte{3}, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "access.db"), vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	var logs bytes.Buffer
	h := (&Server{Store: store, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}).Handler()
	r := httptest.NewRequest("GET", "/healthz?api_key=private-query-secret", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	id := w.Header().Get("x-request-id")
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, id)
	require.True(t, strings.HasPrefix(id, "req_"), "%v %v", w.Code, id)
	var event map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) == nil && row["msg"] == "http.request_finished" {
			event = row
		}
	}
	require.NotNil(t, event, "%v %v", event, logs.String())
	require.EqualValues(t, id, event["request_id"], "%v %v", event, logs.String())
	require.EqualValues(t, "GET /healthz", event["route"], "%v %v", event, logs.String())
	require.EqualValues(t, float64(200), event["http_status"], "%v %v", event, logs.String())
	require.False(t, strings.Contains(logs.String(), "private-query-secret"), "access log exposed URL query %v", logs.String())
	require.False(t, strings.Contains(logs.String(), "api_key="), "access log exposed URL query %v", logs.String())
}

// Keep the original package test helpers available to focused integration tests.
func handler(t *testing.T) (http.Handler, *persistence.Store) {
	t.Helper()
	v, _ := secure.New(bytes.Repeat([]byte{9}, 32))
	store, err := persistence.Open(filepath.Join(t.TempDir(), "test.db"), v)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	return (&Server{Store: store, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler(), store
}

func call(h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	if token == "test-admin-token" {
		return request(h, method, path, body, true)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAdminAuthentication(t *testing.T) {
	h := testHandler(t)
	if w := request(h, http.MethodGet, "/api/v1/admin/sites", "", false); w.Code != http.StatusUnauthorized {
		require.EqualValues(t, http.StatusUnauthorized, w.Code, w.Code)
	}
	if w := request(h, http.MethodGet, "/api/v1/admin/sites", "", true); w.Code != http.StatusOK {
		require.EqualValues(t, http.StatusOK, w.Code, w.Code)
	}
	if w := request(h, http.MethodGet, "/healthz", "", false); w.Code != http.StatusOK {
		require.EqualValues(t, http.StatusOK, w.Code, w.Code)
	}
}

func TestModelsUseTheSelectedAccountKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Account creation verifies the management credential identity first.
		if r.URL.Path == "/api/v1/auth/me" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 11, "username": "owner", "status": "active"}})
			return
		}
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		model := ""
		switch r.Header.Get("Authorization") {
		case "Bearer key-alice":
			model = "alice-model"
		case "Bearer key-bob":
			model = "bob-model"
		default:
			t.Error("management credential or unrelated key used for model discovery")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": model}}})
	}))
	defer upstream.Close()
	h := testHandler(t)
	body, _ := json.Marshal(map[string]string{"name": "site", "platform": "sub2api", "baseUrl": upstream.URL})
	if w := post(h, "/api/v1/admin/sites", string(body)); w.Code != 201 {
		require.EqualValues(t, 201, w.Code, w.Body.String())
	}
	post(h, "/api/v1/admin/sites/1/accounts", "{\"name\":\"alice\",\"accessToken\":\"management-alice\"}")
	post(h, "/api/v1/admin/sites/1/accounts", "{\"name\":\"bob\",\"accessToken\":\"management-bob\"}")
	post(h, "/api/v1/admin/accounts/1/tokens", "{\"name\":\"main\",\"apiKey\":\"key-alice\"}")
	post(h, "/api/v1/admin/accounts/2/tokens", "{\"name\":\"main\",\"apiKey\":\"key-bob\"}")
	for _, sample := range []struct{ path, model string }{{"/api/v1/admin/tokens/1/models", "alice-model"}, {"/api/v1/admin/tokens/2/models", "bob-model"}} {
		w := post(h, sample.path, `{"enableNew":true}`)
		var result struct{ Models []string }
		if err := json.Unmarshal(w.Body.Bytes(), &result); w.Code != 200 || err != nil || len(result.Models) != 1 || result.Models[0] != sample.model {
			require.EqualValues(t, 200, w.Code, "wrong key model: %d %s %v", w.Code, w.Body.String(), err)
			require.NoError(t, err, "wrong key model: %d %s %v", w.Code, w.Body.String(), err)
			require.EqualValues(t, 1, len(result.Models), "wrong key model: %d %s %v", w.Code, w.Body.String(), err)
			require.EqualValues(t, sample.model, result.Models[0], "wrong key model: %d %s %v", w.Code, w.Body.String(), err)
		}
	}
}

func TestOneSiteHasManyAccountsAndEachAccountHasManyKeys(t *testing.T) {
	h := testHandler(t)
	if w := post(h, "/api/v1/admin/sites", "{\"name\":\"main\",\"platform\":\"sub2api\",\"baseUrl\":\"https://example.com\"}"); w.Code != http.StatusCreated {
		require.EqualValues(t, http.StatusCreated, w.Code, "site: %d %s", w.Code, w.Body.String())
	}
	for _, name := range []string{"alice", "bob"} {
		body, _ := json.Marshal(map[string]string{"name": name})
		if w := post(h, "/api/v1/admin/sites/1/accounts", string(body)); w.Code != http.StatusCreated {
			require.EqualValues(t, http.StatusCreated, w.Code, "account %s: %d %s", name, w.Code, w.Body.String())
		}
	}
	for _, key := range []struct{ account, name, value string }{{"1", "work", "sk-work"}, {"1", "backup", "sk-backup"}, {"2", "personal", "sk-personal"}} {
		body, _ := json.Marshal(map[string]string{"name": key.name, "apiKey": key.value})
		if w := post(h, "/api/v1/admin/accounts/"+key.account+"/tokens", string(body)); w.Code != http.StatusCreated {
			require.EqualValues(t, http.StatusCreated, w.Code, "key %s: %d %s", key.name, w.Code, w.Body.String())
		}
	}
	w := request(h, http.MethodGet, "/api/v1/admin/sites", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, "site list exposed key: %s", w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "sk-work"), "site list exposed key: %s", w.Body.String())
	var sites []struct {
		AccountCount int
		KeyCount     int
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sites); err != nil || len(sites) != 1 || sites[0].AccountCount != 2 || sites[0].KeyCount != 3 {
		require.NoError(t, err, "bad site summary: %+v %v", sites, err)
		require.EqualValues(t, 1, len(sites), "bad site summary: %+v %v", sites, err)
		require.EqualValues(t, 2, sites[0].AccountCount, "bad site summary: %+v %v", sites, err)
		require.EqualValues(t, 3, sites[0].KeyCount, "bad site summary: %+v %v", sites, err)
	}
	w = request(h, http.MethodGet, "/api/v1/admin/sites/1/accounts", "", true)
	var accounts []struct {
		ID       int64
		Name     string
		KeyCount int
	}
	if err := json.Unmarshal(w.Body.Bytes(), &accounts); err != nil || len(accounts) != 2 || accounts[0].Name != "alice" || accounts[0].KeyCount != 2 || accounts[1].Name != "bob" || accounts[1].KeyCount != 1 {
		require.NoError(t, err, "bad account hierarchy: %+v %v", accounts, err)
		require.EqualValues(t, 2, len(accounts), "bad account hierarchy: %+v %v", accounts, err)
		require.EqualValues(t, "alice", accounts[0].Name, "bad account hierarchy: %+v %v", accounts, err)
		require.EqualValues(t, 2, accounts[0].KeyCount, "bad account hierarchy: %+v %v", accounts, err)
		require.EqualValues(t, "bob", accounts[1].Name, "bad account hierarchy: %+v %v", accounts, err)
		require.EqualValues(t, 1, accounts[1].KeyCount, "bad account hierarchy: %+v %v", accounts, err)
	}
}

func TestRouteCandidatesSelectSpecificAccountKey(t *testing.T) {
	h, store := handler(t)
	post(h, "/api/v1/admin/sites", "{\"name\":\"main\",\"platform\":\"new-api\",\"baseUrl\":\"https://example.com\"}")
	post(h, "/api/v1/admin/sites/1/accounts", "{\"name\":\"alice\"}")
	post(h, "/api/v1/admin/accounts/1/tokens", "{\"name\":\"production\",\"apiKey\":\"sk-production\",\"isDefault\":true}")
	post(h, "/api/v1/admin/accounts/1/tokens", "{\"name\":\"backup\",\"apiKey\":\"sk-backup\"}")
	body := "{\"name\":\"model\",\"strategy\":\"priority\",\"channels\":[{\"tokenId\":1,\"upstreamModel\":\"upstream-a\",\"priority\":10},{\"tokenId\":2,\"upstreamModel\":\"upstream-b\",\"priority\":20}]}"
	w := post(h, "/api/v1/admin/routes", body)
	require.EqualValues(t, http.StatusMethodNotAllowed, w.Code, "manual creation accepted: %d", w.Code)
	_, err := store.CreateRoute(context.Background(), domain.Route{Name: "model", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: 1, UpstreamModel: "upstream-a", Priority: 10}, {TokenID: 2, UpstreamModel: "upstream-b", Priority: 20}}})
	require.NoError(t, err)
	w = request(h, http.MethodPost, "/api/v1/admin/routes/1/preview", "", true)
	var result struct {
		Candidates []struct {
			TokenID     int64
			AccountName string
			TokenName   string
			Eligible    bool
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Candidates) != 2 || result.Candidates[0].TokenID != 1 || result.Candidates[0].AccountName != "alice" || result.Candidates[0].TokenName != "production" || !result.Candidates[0].Eligible {
		require.NoError(t, err, "bad key-specific preview: %+v %s %v", result, w.Body.String(), err)
		require.EqualValues(t, 2, len(result.Candidates), "bad key-specific preview: %+v %s %v", result, w.Body.String(), err)
		require.EqualValues(t, 1, result.Candidates[0].TokenID, "bad key-specific preview: %+v %s %v", result, w.Body.String(), err)
		require.EqualValues(t, "alice", result.Candidates[0].AccountName, "bad key-specific preview: %+v %s %v", result, w.Body.String(), err)
		require.EqualValues(t, "production", result.Candidates[0].TokenName, "bad key-specific preview: %+v %s %v", result, w.Body.String(), err)
		require.True(t, result.Candidates[0].Eligible, "bad key-specific preview: %+v %s %v", result, w.Body.String(), err)
	}
	w = post(h, "/api/v1/admin/routes", "{\"name\":\"bad\",\"strategy\":\"priority\",\"channels\":[{\"tokenId\":999,\"upstreamModel\":\"model\",\"priority\":1}]}")
	require.EqualValues(t, http.StatusMethodNotAllowed, w.Code, "unknown key accepted: %d %s", w.Code, w.Body.String())
}

func TestSiteRejectsAmbiguousCredentialAndUnsafeURL(t *testing.T) {
	h := testHandler(t)
	for _, body := range []string{
		"{\"name\":\"site\",\"platform\":\"one-api\",\"baseUrl\":\"https://example.com\"}",
		"{\"name\":\"site\",\"platform\":\"new-api\",\"baseUrl\":\"file:///tmp\"}",
		"{\"name\":\"site\",\"platform\":\"new-api\",\"baseUrl\":\"https://user:pass@example.com\"}",
		"{\"name\":\"site\",\"platform\":\"new-api\",\"baseUrl\":\"https://example.com/v1\"}",
		"{\"name\":\"site\",\"platform\":\"new-api\",\"baseUrl\":\"https://example.com\",\"apiKey\":\"sk-misplaced\"}",
	} {
		if w := post(h, "/api/v1/admin/sites", body); w.Code != http.StatusBadRequest {
			require.EqualValues(t, http.StatusBadRequest, w.Code, "invalid site accepted: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestDisabledAccountOrKeyExcludesOnlyItsOwnCandidates(t *testing.T) {
	h, store := handler(t)
	post(h, "/api/v1/admin/sites", "{\"name\":\"main\",\"platform\":\"new-api\",\"baseUrl\":\"https://example.com\"}")
	post(h, "/api/v1/admin/sites/1/accounts", "{\"name\":\"alice\"}")
	post(h, "/api/v1/admin/sites/1/accounts", "{\"name\":\"bob\"}")
	post(h, "/api/v1/admin/accounts/1/tokens", "{\"name\":\"main\",\"apiKey\":\"sk-alice\"}")
	post(h, "/api/v1/admin/accounts/1/tokens", "{\"name\":\"backup\",\"apiKey\":\"sk-backup\"}")
	post(h, "/api/v1/admin/accounts/2/tokens", "{\"name\":\"main\",\"apiKey\":\"sk-bob\"}")
	id, err := store.CreateRoute(context.Background(), domain.Route{Name: "model", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: 1, UpstreamModel: "model", Priority: 10}, {TokenID: 2, UpstreamModel: "model", Priority: 20}, {TokenID: 3, UpstreamModel: "model", Priority: 30}}})
	require.NoError(t, err)
	_, _ = store.DB.Exec(`UPDATE routes SET managed=1 WHERE id=?`, id)
	w := request(h, http.MethodPost, "/api/v1/admin/routes/"+strconv.FormatInt(id, 10)+"/preview", "", true)
	request(h, http.MethodPatch, "/api/v1/admin/tokens/1", "{\"enabled\":false}", true)
	w = request(h, http.MethodPost, "/api/v1/admin/routes/1/preview", "", true)
	var result struct {
		Candidates []struct {
			Eligible bool
			Reason   string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Candidates) != 3 || result.Candidates[0].Eligible || !result.Candidates[1].Eligible || !result.Candidates[2].Eligible {
		require.NoError(t, err, "key disable affected sibling: %s", w.Body.String())
		require.EqualValues(t, 3, len(result.Candidates), "key disable affected sibling: %s", w.Body.String())
		require.False(t, result.Candidates[0].Eligible, "key disable affected sibling: %s", w.Body.String())
		require.True(t, result.Candidates[1].Eligible, "key disable affected sibling: %s", w.Body.String())
		require.True(t, result.Candidates[2].Eligible, "key disable affected sibling: %s", w.Body.String())
	}
	request(h, http.MethodPatch, "/api/v1/admin/accounts/1", "{\"enabled\":false}", true)
	w = request(h, http.MethodPost, "/api/v1/admin/routes/1/preview", "", true)
	json.Unmarshal(w.Body.Bytes(), &result)
	require.False(t, result.Candidates[0].Eligible, "account isolation failed: %s", w.Body.String())
	require.False(t, result.Candidates[1].Eligible, "account isolation failed: %s", w.Body.String())
	require.True(t, result.Candidates[2].Eligible, "account isolation failed: %s", w.Body.String())
	request(h, http.MethodPatch, "/api/v1/admin/accounts/1", "{\"enabled\":true}", true)
	w = request(h, http.MethodPost, "/api/v1/admin/routes/1/preview", "", true)
	json.Unmarshal(w.Body.Bytes(), &result)
	require.False(t, result.Candidates[0].Eligible, "account reenable changed key intent: %s", w.Body.String())
	require.True(t, result.Candidates[1].Eligible, "account reenable changed key intent: %s", w.Body.String())
}
