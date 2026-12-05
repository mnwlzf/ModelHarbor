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

// Upstream invocation keys are write-only: the list exposes a masked hint and
// there is no endpoint that returns the plaintext credential.
func TestTokenSecretIsNotRetrievable(t *testing.T) {
	h, store, tokenID := keyTableFixture(t)
	path := "/api/v1/admin/tokens/" + itoa(tokenID) + "/secret"
	if w := request(h, "GET", path, "", true); w.Code != 404 {
		t.Fatalf("secret endpoint still served: %d %s", w.Code, w.Body.String())
	}
	if w := request(h, "GET", "/api/v1/admin/accounts/1/tokens", "", true); w.Code != 200 || strings.Contains(w.Body.String(), "sk-7efabc123456789a5b1") {
		t.Fatalf("list leaked the credential: %s", w.Body.String())
	}
	var hints int
	if err := store.DB.QueryRow(`SELECT COUNT(*) FROM account_tokens WHERE credential<>''`).Scan(&hints); err != nil || hints == 0 {
		t.Fatalf("credential storage missing: %d %v", hints, err)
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
