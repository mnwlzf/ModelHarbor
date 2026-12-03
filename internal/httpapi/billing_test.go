package httpapi

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"strings"
	"testing"
)

func TestBillingAdminReadsAreLocalAndCredentialDoesNotLeak(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "sub", Platform: "sub2api", BaseURL: "https://no-network.invalid", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{Name: "one", SiteID: site, Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/admin"
	for _, path := range []string{"/billing-sync", "/accounts/1/credential", "/accounts/1/billing-resume", "/accounts/1/billing-options"} {
		method := "PUT"
		if strings.Contains(path, "resume") {
			method = "POST"
		}
		if path == "/billing-sync" {
			method = "GET"
		}
		if w := call(h, method, base+path, "{}", ""); w.Code != 401 {
			t.Fatal(path, w.Code)
		}
	}
	if w := call(h, "PUT", base+"/accounts/1/credential", `{"accessToken":"account-management-private"}`, "test-admin-token"); w.Code != 200 || strings.Contains(w.Body.String(), "account-management-private") {
		t.Fatal(w.Code, w.Body.String())
	}
	credential, err := s.AccountManagementCredential(ctx, account)
	if err != nil || credential != "account-management-private" {
		t.Fatal(err)
	}
	if w := call(h, "PUT", base+"/accounts/1/billing-options", `{"pageSize":500}`, "test-admin-token"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call(h, "PUT", base+"/accounts/1/billing-options", `{"pageSize":5000}`, "test-admin-token"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := call(h, "POST", base+"/accounts/1/billing-resume", "{}", "test-admin-token"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	for i := 0; i < 3; i++ {
		w := call(h, "GET", base+"/billing-sync", "", "test-admin-token")
		var items []domain.BillingSyncAccount
		if json.Unmarshal(w.Body.Bytes(), &items) != nil || w.Code != 200 || len(items) != 1 || items[0].PageSize != 500 || strings.Contains(w.Body.String(), "account-management-private") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	var reads int
	if err = s.DB.QueryRow("SELECT COUNT(*) FROM billing_reads").Scan(&reads); err != nil || reads != 0 {
		t.Fatal("admin local read triggered upstream")
	}

}
