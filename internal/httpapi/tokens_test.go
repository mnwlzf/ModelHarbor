package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

func keyTableFixture(t *testing.T) (http.Handler, *persistence.Store, int64) {
	t.Helper()
	h, store := handler(t)
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateAccountToken(ctx, account, "workbuddy-deepseek", "sk-7efabc123456789a5b1", false)
	if err != nil {
		t.Fatal(err)
	}
	groupID := int64(3)
	rate := 0.05
	snapshot := domain.ManagementSnapshot{
		Source:  "sub2api-management",
		Profile: domain.ManagementProfile{ID: 5},
		Groups:  []domain.ManagementGroup{{ID: groupID, Name: "deepseek", Platform: "deepseek", Status: "active", Rate: &rate}},
		Keys:    []domain.ManagementKey{{ID: 9, Name: "upstream", GroupID: &groupID, Status: "active", Secret: "sk-7efabc123456789a5b1"}},
	}
	if err = store.SaveManagementSnapshot(ctx, account, snapshot, "management-secret"); err != nil {
		t.Fatal(err)
	}
	// Keep these assertions local-only: without a management credential the
	// toggle must not attempt an upstream write.
	if _, err = store.DB.Exec(`UPDATE accounts SET credential='' WHERE id=?`, account); err != nil {
		t.Fatal(err)
	}
	return h, store, token
}

func TestTokenListShowsMaskedSecretAndUpstreamGroup(t *testing.T) {
	h, _, tokenID := keyTableFixture(t)
	w := request(h, "GET", "/api/v1/admin/accounts/1/tokens", "", true)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "sk-7efabc123456789a5b1") {
		t.Fatal("list leaked the full credential")
	}
	var items []domain.AccountToken
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil || len(items) != 1 {
		t.Fatal(err, body)
	}
	item := items[0]
	if item.SecretHint != "sk-7ef****a5b1" {
		t.Fatalf("hint=%q", item.SecretHint)
	}
	if item.SiteName != "site" || item.GroupName != "deepseek" || item.GroupPlatform != "deepseek" {
		t.Fatalf("metadata missing: %+v", item)
	}
	if item.GroupRate == nil || *item.GroupRate != 0.05 || item.GroupID == nil || *item.GroupID != 3 {
		t.Fatalf("group rate missing: %+v", item)
	}
	if item.UpdatedAt == "" {
		t.Fatal("updatedAt missing")
	}
	if w = request(h, "GET", "/api/v1/admin/accounts/1/tokens", "", false); w.Code != 401 {
		t.Fatalf("unauthorized list=%d", w.Code)
	}
	// Toggling the key must move its update time forward.
	before := item.UpdatedAt
	if w = request(h, "PATCH", "/api/v1/admin/tokens/"+itoa(tokenID), `{"enabled":false}`, true); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	w = request(h, "GET", "/api/v1/admin/accounts/1/tokens", "", true)
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil || items[0].UpdatedAt < before {
		t.Fatalf("updatedAt not advanced: %s -> %s", before, items[0].UpdatedAt)
	}
}

func TestTokenSecretRequiresAdminAndReturnsExplicitRequest(t *testing.T) {
	h, store, tokenID := keyTableFixture(t)
	path := "/api/v1/admin/tokens/" + itoa(tokenID) + "/secret"
	if w := request(h, "GET", path, "", false); w.Code != 401 {
		t.Fatalf("unauthorized=%d", w.Code)
	}
	w := request(h, "GET", path, "", true)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	var body struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Secret != "sk-7efabc123456789a5b1" {
		t.Fatalf("secret=%q err=%v", body.Secret, err)
	}
	// An empty credential must be reported instead of returning an empty string.
	if _, err := store.DB.Exec(`UPDATE account_tokens SET credential='' WHERE id=?`, tokenID); err != nil {
		t.Fatal(err)
	}
	if w = request(h, "GET", path, "", true); w.Code != 409 {
		t.Fatalf("missing secret=%d %s", w.Code, w.Body.String())
	}
	if w = request(h, "GET", "/api/v1/admin/tokens/999/secret", "", true); w.Code != 404 {
		t.Fatalf("missing token=%d", w.Code)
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
