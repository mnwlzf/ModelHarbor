package httpapi

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

func TestModelPoolAdminConfigAndDynamicKey(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "pool", Platform: "sub2api", BaseURL: "http://localhost:1", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "one", "never-contact", true)
	require.NoError(t, err)
	path := "/api/v1/admin/tokens/" + strconv.FormatInt(token, 10) + "/model-pool"
	if w := request(h, "GET", path, "", false); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, w.Code)
	}
	w := request(h, "GET", path, "", true)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	var status domain.ModelPoolStatus
	err = json.Unmarshal(w.Body.Bytes(), &status)
	require.NoError(t, err)
	require.False(t, status.Config.Enabled, status)
	require.False(t, status.Config.AutoProbe, status)
	require.EqualValues(t, 1, status.Config.Version, status)
	cfg := status.Config
	cfg.Enabled = true
	cfg.ProbeProfile = "coding"
	cfg.ProbeClientProtocols = []string{"messages", "responses"}
	cfg.Protocols = []string{"chat", "messages", "responses"}
	raw, _ := json.Marshal(cfg)
	w = request(h, "PUT", path, string(raw), true)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	var configured domain.ModelPoolStatus
	err = json.Unmarshal(w.Body.Bytes(), &configured)
	require.NoError(t, err, "capability config lost %v %v", err, w.Body.String())
	require.EqualValues(t, "coding", configured.Config.ProbeProfile, "capability config lost %v %v", err, w.Body.String())
	require.EqualValues(t, 2, len(configured.Config.ProbeClientProtocols), "capability config lost %v %v", err, w.Body.String())
	w = request(h, "PUT", path, string(raw), true)
	require.EqualValues(t, 409, w.Code, "stale config %v", w.Code)
	cfg.Version++
	cfg.Protocols = []string{"chat", "chat"}
	raw, _ = json.Marshal(cfg)
	w = request(h, "PUT", path, string(raw), true)
	require.EqualValues(t, 400, w.Code, "duplicate protocol %v", w.Code)
	for _, bad := range []string{`{"enabled":true}`, `{"version":2,"enabled":true,"unknown":true}`, `null`} {
		w = request(h, "PUT", path, bad, true)
		require.EqualValues(t, 400, w.Code, "%v %v", w.Code, w.Body.String())
	}
	w = request(h, "GET", "/api/v1/admin/tokens/9999/model-pool", "", true)
	require.EqualValues(t, 404, w.Code, w.Code)
	w = request(h, "POST", "/api/v1/admin/downstream-keys", `{"name":"pool client","followModelPool":true,"routeIds":[],"maxRpm":30,"maxInflight":2}`, true)
	require.EqualValues(t, 201, w.Code, "%v %v", w.Code, w.Body.String())
	var created struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	err = json.Unmarshal(w.Body.Bytes(), &created)
	require.NoError(t, err)
	require.False(t, created.Key.FollowModelPool, "legacy followModelPool should be ignored; empty route grants follow all available routes")
	require.EqualValues(t, 0, len(created.Key.RouteIDs), "legacy followModelPool should be ignored; empty route grants follow all available routes")
	require.NotEqualValues(t, "", created.Secret, "legacy followModelPool should be ignored; empty route grants follow all available routes")
	w = request(h, "POST", "/api/v1/admin/downstream-keys", `{"name":"no grant","routeIds":[],"maxRpm":30,"maxInflight":2}`, true)
	require.EqualValues(t, 201, w.Code, "default all-route grant rejected %v", w.Code)
	// Model-pool config APIs only update local state, even when explicitly enabled.
	w = request(h, "GET", path, "", true)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	require.False(t, strings.Contains(w.Body.String(), "never-contact"), "%v %v", w.Code, w.Body.String())
	before, err := s.PoolConfig(ctx, token)
	require.NoError(t, err)
	require.EqualValues(t, "", before.LastRefresh, "admin API issued upstream calls")
	require.EqualValues(t, 0, before.TodayProbeRequests, "admin API issued upstream calls")
}

func TestModelPoolOverviewAPIUsesLocalCatalogAndValidatesPagination(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "source", Platform: "sub2api", BaseURL: "http://localhost:1", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "private-management-secret")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "catalog-key", "private-invocation-secret", true)
	require.NoError(t, err)
	_, err = s.RefreshTokenModels(ctx, token, []string{"alpha", "beta", "gamma"}, true)
	require.NoError(t, err)
	path := "/api/v1/admin/model-pools"
	if w := request(h, "GET", path, "", false); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, w.Code)
	}
	for _, query := range []string{"?page=0", "?page=bad", "?page=1000001", "?pageSize=51", "?pageSize=-1", "?search=" + strings.Repeat("x", 201)} {
		if w := request(h, "GET", path+query, "", true); w.Code != 400 {
			require.EqualValues(t, 400, w.Code, "%v %v %v", query, w.Code, w.Body.String())
		}
	}
	for _, test := range []struct {
		query, name string
		total       int
	}{{"?page=1&pageSize=1", "alpha", 3}, {"?page=2&pageSize=1", "beta", 3}, {"?search=GAM", "gamma", 1}} {
		w := request(h, "GET", path+test.query, "", true)
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
		var result struct {
			Total  int `json:"total"`
			Models []struct {
				Name    string `json:"name"`
				Sources []struct {
					Protocols []domain.ModelPoolProbe `json:"protocols"`
				} `json:"sources"`
			} `json:"models"`
			Sources []struct {
				TokenName string `json:"tokenName"`
			} `json:"sources"`
		}
		err = json.Unmarshal(w.Body.Bytes(), &result)
		require.NoError(t, err)
		require.EqualValues(t, test.total, result.Total, w.Body.String())
		require.EqualValues(t, 1, len(result.Models), w.Body.String())
		require.EqualValues(t, test.name, result.Models[0].Name, w.Body.String())
		require.EqualValues(t, 1, len(result.Sources), w.Body.String())
		require.EqualValues(t, "catalog-key", result.Sources[0].TokenName, w.Body.String())
		require.EqualValues(t, "pool_disabled", result.Models[0].Sources[0].Protocols[0].RouteState, "missing setup reason %v", w.Body.String())
		for _, secret := range []string{"private-management-secret", "private-invocation-secret", "key_hash", "credential"} {
			require.False(t, strings.Contains(w.Body.String(), secret), "overview leaked sensitive fields")
		}
	}
	if w := request(h, "GET", path+"?page=99", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"models":[]`) {
		require.EqualValues(t, 200, w.Code, "empty page not handled %v %v", w.Code, w.Body.String())
		require.True(t, strings.Contains(w.Body.String(), `"models":[]`), "empty page not handled %v %v", w.Code, w.Body.String())
	}
}
