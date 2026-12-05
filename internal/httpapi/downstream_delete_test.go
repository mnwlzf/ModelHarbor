package httpapi

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

func TestDeleteDownstreamKeyHidesAndBlocksIt(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "m")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, "key", "sk-call", true)
	require.NoError(t, err)
	routeID, err := store.CreateRoute(ctx, domain.Route{Name: "route", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: token, UpstreamModel: "m"}}})
	require.NoError(t, err)
	w := post(h, "/api/v1/admin/downstream-keys", `{"name":"tool","routeIds":[`+strconv.FormatInt(routeID, 10)+`],"maxRpm":10,"maxInflight":2}`)
	require.EqualValues(t, 201, w.Code, "create=%d %s", w.Code, w.Body.String())
	var created struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	err = json.Unmarshal(w.Body.Bytes(), &created)
	require.NoError(t, err, "%v %v", err, w.Body.String())
	require.NotEqualValues(t, "", created.Secret, "%v %v", err, w.Body.String())
	_, err = store.AuthenticateDownstream(ctx, created.Secret)
	require.NoError(t, err, "fresh key rejected: %v", err)
	path := "/api/v1/admin/downstream-keys/" + strconv.FormatInt(created.Key.ID, 10)
	w = request(h, "DELETE", path, "", false)
	require.EqualValues(t, 401, w.Code, "unauthorized delete=%d", w.Code)
	w = request(h, "DELETE", path, "", true)
	require.EqualValues(t, 200, w.Code, "delete=%d %s", w.Code, w.Body.String())
	// Hidden from the list and no longer authenticates.
	w = request(h, "GET", "/api/v1/admin/downstream-keys", "", true)
	require.EqualValues(t, 200, w.Code, "list after delete=%s", w.Body.String())
	require.EqualValues(t, "[]\n", w.Body.String(), "list after delete=%s", w.Body.String())
	_, err = store.AuthenticateDownstream(ctx, created.Secret)
	require.Error(t, err, "deleted key still authenticates")
	// History rows still reference the key id, so the row must survive.
	var rows int
	err = store.DB.QueryRow(`SELECT COUNT(*) FROM downstream_keys WHERE id=?`, created.Key.ID).Scan(&rows)
	require.NoError(t, err, "soft delete removed the row: %d %v", rows, err)
	require.EqualValues(t, 1, rows, "soft delete removed the row: %d %v", rows, err)
	w = request(h, "DELETE", path, "", true)
	require.EqualValues(t, 404, w.Code, "repeat delete=%d", w.Code)
	w = request(h, "PATCH", path, `{"enabled":true}`, true)
	require.NotEqualValues(t, 200, w.Code, "deleted key can be re-enabled: %s", w.Body.String())
}
