package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
)

func TestConsumptionAdminReadsAreLocalAndValidated(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	base := "/api/v1/admin"
	if w := call(h, "GET", base+"/consumption", "", ""); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, w.Code)
	}
	if w := call(h, "GET", base+"/consumption/records", "", ""); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, w.Code)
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
			require.EqualValues(t, 400, w.Code, "%s => %d %s", path, w.Code, w.Body.String())
		}
	}

	site, err := s.CreateSite(ctx, domain.Site{Name: "sub", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "acct", Enabled: true}, "management")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "upstream key", "sk-upstream", true)
	require.NoError(t, err)
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "client key"})
	require.NoError(t, err)
	now := time.Now()
	day := bizclock.DayKey(now)
	_, err = s.DB.Exec(`INSERT INTO proxy_requests(id,key_id,route_id,started_at,status,data) VALUES('r1',?,0,?,'succeeded','{}')`, key.ID, day+"T00:00:00Z")
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO proxy_attempts(request_id,sequence,token_id,channel_id,status,data) VALUES('r1',1,?,0,'succeeded','{}')`, token)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing,matched_at)
 VALUES('r1',1,?,?,'https://example.test','client:r1','gpt',?,?,'matched',?,?)`, account, site, day, now.Unix(), `{"status":"matched","actualCostUsd":"1.25","listedCostUsd":"2.5","input":3,"costSource":"actual_cost"}`, now.Unix())
	require.NoError(t, err)

	w := call(h, "GET", base+"/consumption", "", "test-admin-token")
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	var report domain.ConsumptionReport
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &report))
	require.NotNil(t, report.Totals.ActualUSD, "totals=%+v", report.Totals)
	require.EqualValues(t, "1.25", *report.Totals.ActualUSD, "totals=%+v", report.Totals)
	require.EqualValues(t, 1, report.Totals.Matched, "totals=%+v", report.Totals)
	require.EqualValues(t, day, report.Window.Start, "window=%+v", report.Window)
	require.EqualValues(t, day, report.Window.End, "window=%+v", report.Window)
	require.EqualValues(t, bizclock.Name(), report.Window.TimeZone, "window=%+v", report.Window)
	require.EqualValues(t, 1, len(report.Models), "groups=%+v %+v", report.Models, report.Keys)
	require.EqualValues(t, "gpt", report.Models[0].Name, "groups=%+v %+v", report.Models, report.Keys)
	require.EqualValues(t, 1, len(report.Keys), "groups=%+v %+v", report.Models, report.Keys)
	require.EqualValues(t, "client key", report.Keys[0].Name, "groups=%+v %+v", report.Models, report.Keys)
	require.False(t, strings.Contains(w.Body.String(), "sk-upstream"), "credential leaked into consumption report")
	require.False(t, strings.Contains(w.Body.String(), "management"), "credential leaked into consumption report")

	w = call(h, "GET", base+"/consumption/records?pageSize=20", "", "test-admin-token")
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	var page domain.ConsumptionRecordPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.EqualValues(t, 1, page.Total, "page=%+v", page)
	require.EqualValues(t, 1, len(page.Items), "page=%+v", page)
	require.NotNil(t, page.Items[0].ActualUSD, "page=%+v", page)
	require.EqualValues(t, "1.25", *page.Items[0].ActualUSD, "page=%+v", page)
	require.EqualValues(t, "sub", page.Items[0].SiteName, "item=%+v", page.Items[0])
	require.EqualValues(t, "acct", page.Items[0].AccountName, "item=%+v", page.Items[0])
	require.EqualValues(t, "upstream key", page.Items[0].TokenName, "item=%+v", page.Items[0])
	var reads int
	err = s.DB.QueryRow("SELECT COUNT(*) FROM billing_reads").Scan(&reads)
	require.NoError(t, err, "consumption read triggered an upstream call")
	require.EqualValues(t, 0, reads, "consumption read triggered an upstream call")
}
