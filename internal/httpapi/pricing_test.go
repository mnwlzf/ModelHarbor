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

func TestPricingAdminReadsAreLocalAndValidated(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	base := "/api/v1/admin"
	for _, path := range []string{"/pricing", "/pricing/records", "/pricing/series"} {
		if w := call(h, "GET", base+path, "", ""); w.Code != 401 {
			require.EqualValues(t, 401, w.Code, "%s => %d", path, w.Code)
		}
	}
	for _, path := range []string{
		"/pricing?start=2026-02-30&end=2026-12-04",
		"/pricing?start=2026-12-04&end=2026-12-01",
		"/pricing?start=2020-01-01&end=2026-12-04",
		"/pricing?siteId=abc",
		"/pricing?accountId=0",
		"/pricing/records?pageSize=500",
		// A series without a model would put unrelated prices on one line.
		"/pricing/series",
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
	 VALUES('r1',1,?,?,'https://example.test','client:r1','gpt',?,?,'matched',?,?)`, account, site, day, now.Unix(),
		`{"status":"matched","actualCostUsd":"1.25","listedCostUsd":"2.5","input":1000000,"inputCostUsd":"3","output":1000000,"outputCostUsd":"15","rateMultiplier":"0.5","costSource":"actual_cost"}`, now.Unix())
	require.NoError(t, err)

	w := call(h, "GET", base+"/pricing", "", "test-admin-token")
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	var report domain.PricingReport
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &report))
	require.EqualValues(t, 1, report.Totals.Priced, "totals=%+v", report.Totals)
	require.EqualValues(t, day, report.Window.Start, "window=%+v", report.Window)
	require.EqualValues(t, bizclock.Name(), report.Window.TimeZone)
	require.EqualValues(t, 1, len(report.Upstreams), "upstreams=%+v", report.Upstreams)
	upstream := report.Upstreams[0]
	require.EqualValues(t, "gpt", upstream.Model)
	require.EqualValues(t, "sub", upstream.SiteName)
	require.EqualValues(t, "3", *upstream.Input.Current)
	require.EqualValues(t, "15", *upstream.Output.Current)
	require.EqualValues(t, "1.5", *upstream.Input.CurrentEffective)
	require.False(t, strings.Contains(w.Body.String(), "sk-upstream"), "credential leaked into pricing report")
	require.False(t, strings.Contains(w.Body.String(), "management"), "credential leaked into pricing report")

	w = call(h, "GET", base+"/pricing/records?pageSize=20", "", "test-admin-token")
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	var page domain.PricingRecordPage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.EqualValues(t, 1, page.Total, "page=%+v", page)
	require.EqualValues(t, 1, len(page.Items))
	require.EqualValues(t, "3", *page.Items[0].InputPrice)
	require.EqualValues(t, "1.5", *page.Items[0].InputEffective)

	w = call(h, "GET", base+"/pricing/series?model=gpt", "", "test-admin-token")
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	var series domain.PricingSeries
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &series))
	require.EqualValues(t, "gpt", series.Model)
	require.EqualValues(t, 1, len(series.Days))
	require.EqualValues(t, "3", *series.Days[0].Input.Price)
	require.EqualValues(t, 2, len(series.Levels))

	var reads int
	err = s.DB.QueryRow("SELECT COUNT(*) FROM billing_reads").Scan(&reads)
	require.NoError(t, err, "pricing read triggered an upstream call")
	require.EqualValues(t, 0, reads, "pricing read triggered an upstream call")
}
