package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"modelharbor/internal/domain"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRouteLifecycleAPIAndCrossEditorConflicts(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.com", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	require.NoError(t, err)
	key, err := s.CreateAccountToken(ctx, account, "key", "secret", false)
	require.NoError(t, err)
	body := fmt.Sprintf(`{"name":"public","strategy":"balanced","channels":[{"tokenId":%d,"upstreamModel":"actual","priority":10}]}`, key)
	if w := post(h, "/api/v1/admin/routes", body); w.Code != 405 {
		require.EqualValues(t, 405, w.Code, "%v %v", w.Code, w.Body.String())
	}
	id, err := s.CreateRoute(ctx, domain.Route{Name: "public", Strategy: "balanced", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "actual", Priority: 10}}})
	require.NoError(t, err)
	legacyEndpoint := "/api/v1/admin/routes/" + fmt.Sprint(id)
	if w := request(h, "PATCH", legacyEndpoint, `{"version":1,"enabled":true}`, true); w.Code != 409 {
		require.EqualValues(t, 409, w.Code, "legacy route enabled %v", w.Code)
	}
	if w := request(h, "PUT", legacyEndpoint, `{"version":1,"enabled":true,"strategy":"priority","channels":[]}`, true); w.Code != 409 {
		require.EqualValues(t, 409, w.Code, "legacy route editable %v", w.Code)
	}
	_, err = s.DB.Exec(`UPDATE routes SET managed=1 WHERE id=?`, id)
	require.NoError(t, err)
	endpoint := "/api/v1/admin/routes/" + fmt.Sprint(id)
	if w := request(h, http.MethodPut, endpoint, `{"version":1}`, false); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, w.Code)
	}
	if w := request(h, "PUT", endpoint, `{"version":1,"enabled":true,"name":"not allowed","strategy":"priority","channels":[]}`, true); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, "%v %v", w.Code, w.Body.String())
	}
	routes, _ := s.Routes(ctx)
	channel := routes[0].Channels[0].ID
	updated := fmt.Sprintf(`{"version":1,"enabled":true,"strategy":"stable_first","channels":[{"channelId":%d,"priority":5,"disabled":true}]}`, channel)
	if w := request(h, "PUT", endpoint, updated, true); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	}
	if w := request(h, "PUT", endpoint, updated, true); w.Code != 409 {
		require.EqualValues(t, 409, w.Code, "%v %v", w.Code, w.Body.String())
	}
	w := request(h, "GET", endpoint+"/gateway", "", true)
	var cfg domain.RouteGatewaySettings
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	require.Nil(t, json.Unmarshal(w.Body.Bytes(), &cfg), "%v %v", w.Code, w.Body.String())
	require.EqualValues(t, 2, cfg.Version, "%v %v", w.Code, w.Body.String())
	require.EqualValues(t, "stable_first", cfg.Strategy, "%v %v", w.Code, w.Body.String())
	cfg.Strategy = "fair_share"
	raw, _ := json.Marshal(cfg)
	w = request(h, "PUT", endpoint+"/gateway", string(raw), true)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	w = request(h, "PUT", endpoint+"/gateway", string(raw), true)
	require.EqualValues(t, 409, w.Code, "%v %v", w.Code, w.Body.String())
	w = request(h, "PATCH", endpoint, `{"version":2,"enabled":false}`, true)
	require.EqualValues(t, 409, w.Code, w.Code)
	w = request(h, "PATCH", endpoint, `{"version":3,"enabled":false}`, true)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	w = request(h, "DELETE", endpoint, `{"version":4}`, true)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	w = request(h, "GET", endpoint+"/gateway", "", true)
	require.EqualValues(t, 404, w.Code, w.Code)
	w = request(h, "DELETE", endpoint, `{"version":5}`, true)
	require.EqualValues(t, 404, w.Code, w.Code)
}
