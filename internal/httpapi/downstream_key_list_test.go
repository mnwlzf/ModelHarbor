package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// A key starts versioned, every successful policy write advances the version, and
// an edit that echoes a version the row no longer carries is refused instead of
// silently discarding the other edit. A request without a version keeps the
// historical last-write-wins behaviour so older clients keep working.
func TestDownstreamKeyUpdateDetectsStaleVersion(t *testing.T) {
	s, store := catalogServer(t)
	h := s.Handler()
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", `{"name":"项目","maxRpm":10,"maxInflight":1}`), http.StatusCreated)
	require.EqualValues(t, 1, created.Version, "a new policy starts at version 1")
	path := fmt.Sprintf("/api/v1/admin/downstream-keys/%d", created.ID)

	first := keyOf(t, call(h, http.MethodPut, path, `{"name":"项目 v2","version":1,"models":[],"maxRpm":20,"maxInflight":2}`, "test-admin-token"), http.StatusOK)
	require.EqualValues(t, 2, first.Version)
	require.EqualValues(t, 20, first.MaxRpm)

	conflict := call(h, http.MethodPut, path, `{"name":"项目 v3","version":1,"models":[],"maxRpm":30,"maxInflight":3}`, "test-admin-token")
	require.EqualValues(t, http.StatusConflict, conflict.Code, "%v %v", conflict.Code, conflict.Body.String())
	require.Equal(t, "version_conflict", problemCode(t, conflict))
	require.Contains(t, conflict.Body.String(), "这个 Key 已被别人修改，请刷新后重试")
	stored, err := store.DownstreamKey(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, "项目 v2", stored.Name, "a refused write must not change anything")
	require.EqualValues(t, 2, stored.Version)

	// A client that knows nothing about versions still wins: that is the behaviour
	// every existing caller and test relies on.
	legacy := keyOf(t, call(h, http.MethodPut, path, `{"name":"项目 v4","models":[],"maxRpm":40,"maxInflight":4}`, "test-admin-token"), http.StatusOK)
	require.EqualValues(t, 3, legacy.Version)
	current := keyOf(t, call(h, http.MethodPut, path, `{"name":"项目 v5","version":3,"models":[],"maxRpm":50,"maxInflight":5}`, "test-admin-token"), http.StatusOK)
	require.EqualValues(t, 4, current.Version)
	require.EqualValues(t, 50, current.MaxRpm)

	rows := listedKeys(t, h)
	require.Len(t, rows, 1)
	require.EqualValues(t, 4, rows[0].Version)
}

// A scope is stored as the only model authorization: the legacy exact-name list is
// cleared so the two can never disagree, and a pattern is accepted without
// matching any existing route (the preview reports that case as a warning).
func TestDownstreamKeyScopeReplacesLegacyList(t *testing.T) {
	s, store := catalogServer(t)
	h := s.Handler()
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", `{"name":"模式","scope":{"mode":"allow","allow":[" deepseek-* ","deepseek-*"]},"models":["not-a-route"],"maxRpm":10,"maxInflight":1}`), http.StatusCreated)
	require.NotNil(t, created.Scope)
	require.Equal(t, domain.ModelScopeAllow, created.Scope.Mode)
	require.Equal(t, []string{"deepseek-*"}, created.Scope.Allow, "patterns are trimmed and de-duplicated")
	require.Empty(t, created.Models, "a scope clears the legacy list")
	require.NotNil(t, created.Models, "the legacy field stays an array, not null")

	path := fmt.Sprintf("/api/v1/admin/downstream-keys/%d", created.ID)
	updated := keyOf(t, call(h, http.MethodPut, path, `{"name":"模式","scope":{"mode":"all","exclude":["*-preview"]},"maxRpm":10,"maxInflight":1}`, "test-admin-token"), http.StatusOK)
	require.NotNil(t, updated.Scope)
	require.Equal(t, domain.ModelScopeAll, updated.Scope.Mode)
	require.Equal(t, []string{"*-preview"}, updated.Scope.Exclude)
	require.Empty(t, updated.Models)

	stored, err := store.DownstreamKey(context.Background(), created.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.Scope)
	require.Equal(t, []string{"*-preview"}, stored.Scope.Exclude)
	require.Empty(t, stored.Models)
	require.True(t, stored.AllowsModel("deepseek-chat"))
	require.False(t, stored.AllowsModel("qwen-max-preview"))

	rows := listedKeys(t, h)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].Scope)
	require.Equal(t, "全部模型 · 1 条排除", rows[0].ModelsSummary)

	for _, body := range []string{
		`{"name":"坏","scope":{"mode":"maybe"},"maxRpm":0,"maxInflight":0}`,
		`{"name":"坏","scope":{"mode":"allow","allow":["re:("]},"maxRpm":0,"maxInflight":0}`,
		`{"name":"坏","scope":{"mode":"allow","allow":[""]},"maxRpm":0,"maxInflight":0}`,
	} {
		w := post(h, "/api/v1/admin/downstream-keys", body)
		require.EqualValues(t, http.StatusBadRequest, w.Code, "%s -> %v %v", body, w.Code, w.Body.String())
		require.Equal(t, "invalid_scope_models", problemCode(t, w), body)
		w = call(h, http.MethodPut, path, body, "test-admin-token")
		require.EqualValues(t, http.StatusBadRequest, w.Code, "%s -> %v %v", body, w.Code, w.Body.String())
		require.Equal(t, "invalid_scope_models", problemCode(t, w), body)
	}
	// Nothing was written by the rejected drafts.
	stored, err = store.DownstreamKey(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, "模式", stored.Name)
	require.Equal(t, []string{"*-preview"}, stored.Scope.Exclude)
}

// The legacy exact-name path is unchanged: a name that belongs to no route is
// still refused, because that list is an exact grant, not a pattern.
func TestDownstreamKeyLegacyModelsStillRequireARoute(t *testing.T) {
	s, store := catalogServer(t)
	siteID := seedSite(t, store, "自己")
	accountID := seedAccount(t, store, siteID, "zf")
	token := seedToken(t, store, accountID, "ds", "sk-ds")
	seedRoute(t, store, "known-model", true, domain.Channel{TokenID: token, UpstreamModel: "actual"})
	s.bumpCatalog()

	h := s.Handler()
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", `{"name":"精确","models":["known-model"],"maxRpm":0,"maxInflight":0}`), http.StatusCreated)
	require.Nil(t, created.Scope)
	require.Equal(t, []string{"known-model"}, created.Models)

	w := post(h, "/api/v1/admin/downstream-keys", `{"name":"精确","models":["no-such-route"],"maxRpm":0,"maxInflight":0}`)
	require.EqualValues(t, http.StatusBadRequest, w.Code, "%v %v", w.Code, w.Body.String())
	require.Equal(t, "invalid_models", problemCode(t, w))
}

// The list answers "how much of this key is real" without a request per key: the
// last use comes from one aggregate, the source counts from the shared tree and the
// visible count from the same judgement /v1/models applies.
func TestDownstreamKeyListReportsUsageSourcesAndScope(t *testing.T) {
	s, store := catalogServer(t)
	siteA := seedSite(t, store, "自己")
	siteB := seedSite(t, store, "备用")
	accountA := seedAccount(t, store, siteA, "zf")
	accountB := seedAccount(t, store, siteB, "zf2")
	tokenA := seedToken(t, store, accountA, "ds", "sk-a")
	tokenB := seedToken(t, store, accountA, "spare", "sk-b")
	tokenC := seedToken(t, store, accountB, "c", "sk-c")
	for _, token := range []int64{tokenA, tokenB, tokenC} {
		seedBilling(t, store, token, "balance", time.Now().Add(time.Hour), 1)
	}
	seedModelSetting(t, store, tokenA, "upstream-a", true, true)
	seedModelSetting(t, store, tokenB, "upstream-b", true, true)
	seedModelSetting(t, store, tokenC, "upstream-c", true, true)
	routeA := seedRoute(t, store, "model-a", true, domain.Channel{TokenID: tokenA, UpstreamModel: "upstream-a"})
	seedRoute(t, store, "model-b", true, domain.Channel{TokenID: tokenB, UpstreamModel: "upstream-b"})
	seedRoute(t, store, "model-c", true, domain.Channel{TokenID: tokenC, UpstreamModel: "upstream-c"})
	s.bumpCatalog()

	h := s.Handler()
	scoped := keyOf(t, post(h, "/api/v1/admin/downstream-keys", fmt.Sprintf(`{"name":"范围","scope":{"mode":"allow","allow":["model-*"],"exclude":["model-b"]},"tokenIds":[%d,%d],"maxRpm":10,"maxInflight":1}`, tokenA, tokenC)), http.StatusCreated)
	unrestricted := keyOf(t, post(h, "/api/v1/admin/downstream-keys", `{"name":"全部","maxRpm":10,"maxInflight":1}`), http.StatusCreated)

	started := time.Now().Add(-90 * time.Minute).UTC().Truncate(time.Second)
	_, err := store.DB.Exec(`INSERT INTO proxy_requests(id,key_id,route_id,started_at,status,reserved_micro,settled_micro,data) VALUES(?,?,?,?,?,?,?,?)`,
		"req-list-1", scoped.ID, routeA, started.Format("2006-01-02T15:04:05.000000000Z"), "succeeded", 10, 20, "{}")
	require.NoError(t, err)

	rows := listedKeys(t, h)
	require.Len(t, rows, 2)
	// The list is newest first, so the key created last comes first.
	require.Equal(t, unrestricted.ID, rows[0].ID)
	require.Equal(t, "全部模型", rows[0].ModelsSummary)
	require.Equal(t, sourcesSummaryView{Sites: 2, Accounts: 2, Tokens: 3}, rows[0].SourcesSummary)
	require.EqualValues(t, 3, rows[0].VisibleModelCount)
	require.Empty(t, rows[0].LastUsedAt, "an unused key reports an empty timestamp")

	require.Equal(t, scoped.ID, rows[1].ID)
	require.EqualValues(t, 1, rows[1].Version)
	require.Equal(t, "1 条允许 · 1 条排除", rows[1].ModelsSummary)
	require.Equal(t, sourcesSummaryView{Sites: 2, Accounts: 2, Tokens: 2}, rows[1].SourcesSummary)
	require.EqualValues(t, 2, rows[1].VisibleModelCount, "only the keys in scope can carry a model")
	require.EqualValues(t, 1, rows[1].RequestCount)
	require.EqualValues(t, 30, rows[1].UsedMicro)
	require.NotEmpty(t, rows[1].LastUsedAt)
	lastUsed, err := time.Parse(time.RFC3339, rows[1].LastUsedAt)
	require.NoError(t, err, "lastUsedAt must be RFC3339: %q", rows[1].LastUsedAt)
	require.True(t, lastUsed.Equal(started), "lastUsedAt must be the request start: %q vs %s", rows[1].LastUsedAt, started)

	// The list carries the policy, never the credential.
	listed := call(h, http.MethodGet, "/api/v1/admin/downstream-keys", "", "test-admin-token")
	require.NotContains(t, listed.Body.String(), `"secret"`)
	var raw []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &raw))
	require.Len(t, raw, 2)
}
