package httpapi

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBillingAdminReadsAreLocalAndCredentialDoesNotLeak(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "sub", Platform: "sub2api", BaseURL: "https://no-network.invalid", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{Name: "one", SiteID: site, Enabled: true}, "")
	require.NoError(t, err)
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
			require.EqualValues(t, 401, w.Code, "%v %v", path, w.Code)
		}
	}
	if w := call(h, "PUT", base+"/accounts/1/credential", `{"accessToken":"account-management-private"}`, "test-admin-token"); w.Code != 200 || strings.Contains(w.Body.String(), "account-management-private") {
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
		require.False(t, strings.Contains(w.Body.String(), "account-management-private"), "%v %v", w.Code, w.Body.String())
	}
	credential, err := s.AccountManagementCredential(ctx, account)
	require.NoError(t, err)
	require.EqualValues(t, "account-management-private", credential, err)
	if w := call(h, "PUT", base+"/accounts/1/billing-options", `{"pageSize":50}`, "test-admin-token"); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	}
	if w := call(h, "PUT", base+"/accounts/1/billing-options", `{"pageSize":5000}`, "test-admin-token"); w.Code != 400 {
		require.EqualValues(t, 400, w.Code, w.Code)
	}
	if w := call(h, "POST", base+"/accounts/1/billing-resume", "{}", "test-admin-token"); w.Code != 200 {
		require.EqualValues(t, 200, w.Code, w.Code)
	}
	for i := 0; i < 3; i++ {
		w := call(h, "GET", base+"/billing-sync", "", "test-admin-token")
		var items []domain.BillingSyncAccount
		require.Nil(t, json.Unmarshal(w.Body.Bytes(), &items), "%v %v", w.Code, w.Body.String())
		require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
		require.EqualValues(t, 1, len(items), "%v %v", w.Code, w.Body.String())
		require.EqualValues(t, 50, items[0].PageSize, "%v %v", w.Code, w.Body.String())
		require.False(t, strings.Contains(w.Body.String(), "account-management-private"), "%v %v", w.Code, w.Body.String())
	}
	var reads int
	err = s.DB.QueryRow("SELECT COUNT(*) FROM billing_reads").Scan(&reads)
	require.NoError(t, err, "admin local read triggered upstream")
	require.EqualValues(t, 0, reads, "admin local read triggered upstream")

}
