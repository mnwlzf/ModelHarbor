package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

func keyTableFixture(t *testing.T) (http.Handler, *persistence.Store, int64) {
	t.Helper()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "workbuddy-deepseek", "sk-7efabc123456789a5b1", false)
	require.NoError(t, err)
	groupID := int64(3)
	rate := 0.05
	snapshot := domain.ManagementSnapshot{
		Source:  "sub2api-management",
		Profile: domain.ManagementProfile{ID: 5},
		Groups:  []domain.ManagementGroup{{ID: groupID, Name: "deepseek", Platform: "deepseek", Status: "active", Rate: &rate}},
		Keys:    []domain.ManagementKey{{ID: 9, Name: "upstream", GroupID: &groupID, Status: "active", Secret: "sk-7efabc123456789a5b1"}},
	}
	err = store.SaveManagementSnapshot(ctx, account, snapshot, "management-secret")
	require.NoError(t, err)
	// Keep these assertions local-only: without a management credential the
	// toggle must not attempt an upstream write.
	_, err = store.DB.Exec(`UPDATE accounts SET credential='' WHERE id=?`, account)
	require.NoError(t, err)
	return h, store, token
}

func TestTokenListShowsMaskedSecretAndUpstreamGroup(t *testing.T) {
	h, _, tokenID := keyTableFixture(t)
	w := request(h, "GET", "/api/v1/admin/accounts/1/tokens", "", true)
	require.EqualValues(t, 200, w.Code, "%d %s", w.Code, w.Body.String())
	body := w.Body.String()
	require.False(t, strings.Contains(body, "sk-7efabc123456789a5b1"), "list leaked the full credential")
	var items []domain.AccountToken
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil || len(items) != 1 {
		require.NoError(t, err, "%v %v", err, body)
		require.EqualValues(t, 1, len(items), "%v %v", err, body)
	}
	item := items[0]
	require.EqualValues(t, "sk-7ef****a5b1", item.SecretHint, "hint=%q", item.SecretHint)
	require.EqualValues(t, "site", item.SiteName, "metadata missing: %+v", item)
	require.EqualValues(t, "deepseek", item.GroupName, "metadata missing: %+v", item)
	require.EqualValues(t, "deepseek", item.GroupPlatform, "metadata missing: %+v", item)
	require.NotNil(t, item.GroupRate, "group rate missing: %+v", item)
	require.EqualValues(t, 0.05, *item.GroupRate, "group rate missing: %+v", item)
	require.NotNil(t, item.GroupID, "group rate missing: %+v", item)
	require.EqualValues(t, 3, *item.GroupID, "group rate missing: %+v", item)
	require.NotEqualValues(t, "", item.UpdatedAt, "updatedAt missing")
	w = request(h, "GET", "/api/v1/admin/accounts/1/tokens", "", false)
	require.EqualValues(t, 401, w.Code, "unauthorized list=%d", w.Code)
	// Toggling the key must move its update time forward.
	before := item.UpdatedAt
	w = request(h, "PATCH", "/api/v1/admin/tokens/"+itoa(tokenID), `{"enabled":false}`, true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	w = request(h, "GET", "/api/v1/admin/accounts/1/tokens", "", true)
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil || items[0].UpdatedAt < before {
		require.NoError(t, err, "updatedAt not advanced: %s -> %s", before, items[0].UpdatedAt)
		require.GreaterOrEqual(t, items[0].UpdatedAt, before, "updatedAt not advanced: %s -> %s", before, items[0].UpdatedAt)
	}
}

// Upstream invocation keys never appear in a list response. An administrator
// can still reveal one key at a time, uncached, to hand it to a tool.
func TestTokenSecretIsNotListedButCanBeRevealedByAdmin(t *testing.T) {
	h, store, tokenID := keyTableFixture(t)
	path := "/api/v1/admin/tokens/" + itoa(tokenID) + "/secret"
	w := request(h, "GET", path, "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "sk-7efabc123456789a5b1") {
		require.EqualValues(t, 200, w.Code, "reveal failed: %d %s", w.Code, w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), "sk-7efabc123456789a5b1"), "reveal must return the stored credential")
	}
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	if w := request(h, "GET", path, "", false); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, "reveal must require the administrator token: %d %s", w.Code, w.Body.String())
	}
	if w := request(h, "GET", "/api/v1/admin/tokens/999999/secret", "", true); w.Code != 404 {
		require.EqualValues(t, 404, w.Code, "unknown key: %d %s", w.Code, w.Body.String())
	}
	if w := request(h, "GET", "/api/v1/admin/accounts/1/tokens", "", true); w.Code != 200 || strings.Contains(w.Body.String(), "sk-7efabc123456789a5b1") {
		require.EqualValues(t, 200, w.Code, "list leaked the credential: %s", w.Body.String())
		require.False(t, strings.Contains(w.Body.String(), "sk-7efabc123456789a5b1"), "list leaked the credential: %s", w.Body.String())
	}
	var hints int
	if err := store.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE credential<>''`).Scan(&hints); err != nil || hints == 0 {
		require.NoError(t, err, "credential storage missing: %d %v", hints, err)
		require.NotEqualValues(t, 0, hints, "credential storage missing: %d %v", hints, err)
	}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
