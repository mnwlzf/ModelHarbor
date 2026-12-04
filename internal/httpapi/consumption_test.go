package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func TestConsumptionAdminReadsAreLocalAndValidated(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	base := "/api/v1/admin"
	if w := call(h, "GET", base+"/consumption", "", ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := call(h, "GET", base+"/consumption/records", "", ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
	for _, path := range []string{
		"/consumption?start=2026-02-30&end=2026-12-04",
		"/consumption?start=2026-12-04&end=2026-12-01",
		"/consumption?start=2020-01-01&end=2026-12-04",
		"/consumption?siteId=abc",
		"/consumption?accountId=0",
		"/consumption/records?pageSize=500",
	} {
		if w := call(h, "GET", base+path, "", "test-admin-token"); w.Code != 400 {
			t.Fatalf("%s => %d %s", path, w.Code, w.Body.String())
		}
	}

	site, err := s.CreateSite(ctx, domain.Site{Name: "sub", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "acct", Enabled: true}, "management")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "upstream key", "sk-upstream", true)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "client key"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	day := now.Format("2006-01-02")
	if _, err = s.DB.Exec(`INSERT INTO proxy_requests(id,key_id,route_id,started_at,status,data) VALUES('r1',?,0,?,'succeeded','{}')`, key.ID, day+"T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`INSERT INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES('r1',1,?,0,'succeeded','{}')`, token); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing,matched_at)
 VALUES('r1',1,?,?,'https://example.test','client:r1','gpt',?,?,'matched',?,?)`, account, site, day, now.Unix(), `{"status":"matched","actualCostUsd":"1.25","listedCostUsd":"2.5","input":3,"costSource":"actual_cost"}`, now.Unix()); err != nil {
		t.Fatal(err)
	}

	w := call(h, "GET", base+"/consumption", "", "test-admin-token")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var report domain.ConsumptionReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Totals.ActualUSD == nil || *report.Totals.ActualUSD != "1.25" || report.Totals.Matched != 1 {
		t.Fatalf("totals=%+v", report.Totals)
	}
	if report.Window.Start != day || report.Window.End != day || report.Window.TimeZone != "UTC" {
		t.Fatalf("window=%+v", report.Window)
	}
	if len(report.Models) != 1 || report.Models[0].Name != "gpt" || len(report.Keys) != 1 || report.Keys[0].Name != "client key" {
		t.Fatalf("groups=%+v %+v", report.Models, report.Keys)
	}
	if strings.Contains(w.Body.String(), "sk-upstream") || strings.Contains(w.Body.String(), "management") {
		t.Fatal("credential leaked into consumption report")
	}

	w = call(h, "GET", base+"/consumption/records?pageSize=20", "", "test-admin-token")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var page domain.ConsumptionRecordPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ActualUSD == nil || *page.Items[0].ActualUSD != "1.25" {
		t.Fatalf("page=%+v", page)
	}
	if page.Items[0].SiteName != "sub" || page.Items[0].AccountName != "acct" || page.Items[0].TokenName != "upstream key" {
		t.Fatalf("item=%+v", page.Items[0])
	}
	var reads int
	if err = s.DB.QueryRow("SELECT COUNT(*) FROM billing_reads").Scan(&reads); err != nil || reads != 0 {
		t.Fatal("consumption read triggered an upstream call")
	}
}
