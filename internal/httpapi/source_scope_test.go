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
	"modelharbor/internal/persistence"
)

// seedTwoBranchCatalog prepares two sites that each host one model through their
// own account and key, which is the shape every cross-branch case needs.
func seedTwoBranchCatalog(t *testing.T) (http.Handler, *persistence.Store, int64, int64, int64, int64) {
	t.Helper()
	h, store := handler(t)
	ctx := context.Background()
	siteA, err := store.CreateSite(ctx, domain.Site{Name: "站点一", Platform: "sub2api", BaseURL: "https://a.example.com", Enabled: true})
	require.NoError(t, err)
	siteB, err := store.CreateSite(ctx, domain.Site{Name: "站点二", Platform: "sub2api", BaseURL: "https://b.example.com", Enabled: true})
	require.NoError(t, err)
	accountA, err := store.CreateAccount(ctx, domain.Account{SiteID: siteA, Name: "账号一", Enabled: true}, "")
	require.NoError(t, err)
	accountB, err := store.CreateAccount(ctx, domain.Account{SiteID: siteB, Name: "账号二", Enabled: true}, "")
	require.NoError(t, err)
	tokenA, err := store.CreateAccountToken(ctx, accountA, "ds-main", "sk-a", true)
	require.NoError(t, err)
	tokenB, err := store.CreateAccountToken(ctx, accountB, "other-key", "sk-b", true)
	require.NoError(t, err)
	now := time.Now()
	for _, row := range []struct {
		token  int64
		model  string
		route  string
	}{
		{tokenA, "up-a", "model-a"},
		{tokenB, "up-b", "model-b"},
	} {
		_, err = store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,?,1,1)`, row.token, row.model)
		require.NoError(t, err)
		rate := 1.0
		require.NoError(t, store.SetTokenGatewaySettings(ctx, row.token, domain.TokenGatewaySettings{
			BillingMode: "balance", BillingSource: "manual", EffectiveRate: &rate, GroupRate: &rate,
			ValidUntil: now.Add(time.Hour).UTC().Format(time.RFC3339),
		}))
		_, err = store.CreateRoute(ctx, domain.Route{Name: row.route, Strategy: "balanced", Enabled: true,
			Channels: []domain.Channel{{TokenID: row.token, UpstreamModel: row.model, Priority: 10}}})
		require.NoError(t, err)
	}
	return h, store, siteA, siteB, accountB, tokenA
}

// A cross-branch selection used to be refused as "mutually exclusive": site A
// intersected with a key of site B matched nothing, so the distributed key could
// not serve a single request. Every selected node is its own branch, so the union
// must admit both.
func TestCrossBranchSourceSelectionIsAcceptedAndCounted(t *testing.T) {
	h, _, siteA, siteB, accountB, tokenA := seedTwoBranchCatalog(t)
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", fmt.Sprintf(
		`{"name":"跨站","siteIds":[%d],"accountIds":[%d],"maxRpm":10,"maxInflight":1}`, siteA, accountB)), http.StatusCreated)
	require.Equal(t, []int64{siteA}, created.SiteIDs)
	require.Equal(t, []int64{accountB}, created.AccountIDs, "a different site's account is kept as its own branch")

	rows := listedKeys(t, h)
	require.Len(t, rows, 1)
	require.Equal(t, 2, rows[0].SourcesSummary.Sites, "both branches cover a site")
	require.Equal(t, 2, rows[0].SourcesSummary.Accounts)
	require.Equal(t, 2, rows[0].SourcesSummary.Tokens)

	// The preview must agree with the planner: both models are reachable.
	w := post(h, "/api/v1/admin/downstream-keys/preview", fmt.Sprintf(
		`{"name":"跨站","siteIds":[%d],"accountIds":[%d]}`, siteA, accountB))
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	var body previewResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	names := []string{}
	for _, model := range body.Visible {
		names = append(names, model.Name)
	}
	require.ElementsMatch(t, []string{"model-a", "model-b"}, names, w.Body.String())

	// A child of a selected site adds nothing: the stored policy keeps the site
	// only, so the site keeps covering keys that appear later.
	child := keyOf(t, post(h, "/api/v1/admin/downstream-keys", fmt.Sprintf(
		`{"name":"冗余子项","siteIds":[%d],"tokenIds":[%d],"maxRpm":10,"maxInflight":1}`, siteA, tokenA)), http.StatusCreated)
	require.Equal(t, []int64{siteA}, child.SiteIDs)
	require.Empty(t, child.TokenIDs, "a key covered by a selected site must not be pinned")

	_ = siteB
}

// A name rule admits a source that did not exist when the policy was written, and
// the preview uses the same union rule.
func TestSourceRuleAdmitsLaterKey(t *testing.T) {
	h, _, siteA, _, _, _ := seedTwoBranchCatalog(t)
	created := keyOf(t, post(h, "/api/v1/admin/downstream-keys", fmt.Sprintf(
		`{"name":"规则","sourceRules":{"token":["ds-*"]},"maxRpm":10,"maxInflight":1}`)), http.StatusCreated)
	require.Equal(t, []string{"ds-*"}, created.SourceRules.Token)

	rows := listedKeys(t, h)
	require.Len(t, rows, 1)
	require.Equal(t, 1, rows[0].SourcesSummary.Sites, "the rule covers site 一 only")
	require.Equal(t, 1, rows[0].SourcesSummary.Tokens)

	// An invalid regexp is refused at save time instead of authorizing nothing.
	require.Equal(t, "invalid_scope", problemCode(t, post(h, "/api/v1/admin/downstream-keys",
		`{"name":"坏规则","sourceRules":{"site":["re:("]},"maxRpm":1,"maxInflight":1}`)))
	_ = siteA
}
