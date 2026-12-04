package httpapi

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"modelharbor/internal/domain"
)

func TestModelPoolAdminConfigAndDynamicKey(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "pool", Platform: "sub2api", BaseURL: "http://localhost:1", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "one", "never-contact", true)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/admin/tokens/" + strconv.FormatInt(token, 10) + "/model-pool"
	if w := request(h, "GET", path, "", false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := request(h, "GET", path, "", true)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var status domain.ModelPoolStatus
	if err = json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Config.Enabled || status.Config.AutoProbe || status.Config.Version != 1 {
		t.Fatal(status)
	}
	cfg := status.Config
	cfg.Enabled = true
	cfg.ProbeProfile = "coding"
	cfg.ProbeClientProtocols = []string{"messages", "responses"}
	cfg.Protocols = []string{"chat", "messages", "responses"}
	raw, _ := json.Marshal(cfg)
	w = request(h, "PUT", path, string(raw), true)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var configured domain.ModelPoolStatus
	if err = json.Unmarshal(w.Body.Bytes(), &configured); err != nil || configured.Config.ProbeProfile != "coding" || len(configured.Config.ProbeClientProtocols) != 2 {
		t.Fatal("capability config lost", err, w.Body.String())
	}
	if w = request(h, "PUT", path, string(raw), true); w.Code != 409 {
		t.Fatal("stale config", w.Code)
	}
	cfg.Version++
	cfg.Protocols = []string{"chat", "chat"}
	raw, _ = json.Marshal(cfg)
	if w = request(h, "PUT", path, string(raw), true); w.Code != 400 {
		t.Fatal("duplicate protocol", w.Code)
	}
	for _, bad := range []string{`{"enabled":true}`, `{"version":2,"enabled":true,"unknown":true}`, `null`} {
		if w = request(h, "PUT", path, bad, true); w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if w = request(h, "GET", "/api/v1/admin/tokens/9999/model-pool", "", true); w.Code != 404 {
		t.Fatal(w.Code)
	}
	w = request(h, "POST", "/api/v1/admin/downstream-keys", `{"name":"pool client","followModelPool":true,"routeIds":[],"maxRpm":30,"maxInflight":2}`, true)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var created struct {
		Key    domain.KeyPolicy `json:"key"`
		Secret string           `json:"secret"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Key.FollowModelPool || len(created.Key.RouteIDs) != 0 || created.Secret == "" {
		t.Fatal("legacy followModelPool should be ignored; empty route grants follow all available routes")
	}
	if w = request(h, "POST", "/api/v1/admin/downstream-keys", `{"name":"no grant","routeIds":[],"maxRpm":30,"maxInflight":2}`, true); w.Code != 201 {
		t.Fatal("default all-route grant rejected", w.Code)
	}
	// Model-pool config APIs only update local state, even when explicitly enabled.
	if w = request(h, "GET", path, "", true); w.Code != 200 || strings.Contains(w.Body.String(), "never-contact") {
		t.Fatal(w.Code, w.Body.String())
	}
	before, err := s.PoolConfig(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if before.LastRefresh != "" || before.TodayProbeRequests != 0 {
		t.Fatal("admin API issued upstream calls")
	}
}

func TestModelPoolOverviewAPIUsesLocalCatalogAndValidatesPagination(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "source", Platform: "sub2api", BaseURL: "http://localhost:1", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "private-management-secret")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "catalog-key", "private-invocation-secret", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.RefreshTokenModels(ctx, token, []string{"alpha", "beta", "gamma"}, true); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/admin/model-pools"
	if w := request(h, "GET", path, "", false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	for _, query := range []string{"?page=0", "?page=bad", "?page=1000001", "?pageSize=51", "?pageSize=-1", "?search=" + strings.Repeat("x", 201)} {
		if w := request(h, "GET", path+query, "", true); w.Code != 400 {
			t.Fatal(query, w.Code, w.Body.String())
		}
	}
	for _, test := range []struct {
		query, name string
		total       int
	}{{"?page=1&pageSize=1", "alpha", 3}, {"?page=2&pageSize=1", "beta", 3}, {"?search=GAM", "gamma", 1}} {
		w := request(h, "GET", path+test.query, "", true)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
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
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Total != test.total || len(result.Models) != 1 || result.Models[0].Name != test.name || len(result.Sources) != 1 || result.Sources[0].TokenName != "catalog-key" {
			t.Fatal(w.Body.String())
		}
		if result.Models[0].Sources[0].Protocols[0].RouteState != "pool_disabled" {
			t.Fatal("missing setup reason", w.Body.String())
		}
		for _, secret := range []string{"private-management-secret", "private-invocation-secret", "key_hash", "credential"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("overview leaked sensitive fields")
			}
		}
	}
	if w := request(h, "GET", path+"?page=99", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"models":[]`) {
		t.Fatal("empty page not handled", w.Code, w.Body.String())
	}
}
