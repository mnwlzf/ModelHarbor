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
	cfg.Protocols = []string{"chat", "messages", "responses"}
	raw, _ := json.Marshal(cfg)
	w = request(h, "PUT", path, string(raw), true)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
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
	if !created.Key.FollowModelPool || created.Secret == "" {
		t.Fatal("dynamic grant lost")
	}
	if w = request(h, "POST", "/api/v1/admin/downstream-keys", `{"name":"no grant","routeIds":[],"maxRpm":30,"maxInflight":2}`, true); w.Code != 400 {
		t.Fatal("fixed empty grant", w.Code)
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
