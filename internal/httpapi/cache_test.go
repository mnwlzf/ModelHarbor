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

func TestCacheAdminReportReadsOnlyLocalRows(t *testing.T) {
	h, s := handler(t)
	ctx := context.Background()
	base := "/api/v1/admin"
	if w := call(h, "GET", base+"/cache", "", ""); w.Code != 401 {
		require.EqualValues(t, 401, w.Code, w.Code)
	}
	for _, path := range []string{
		"/cache?start=2026-02-30&end=2026-12-04",
		"/cache?start=2026-12-04&end=2026-12-01",
		"/cache?start=2020-01-01&end=2026-12-04",
		"/cache?siteId=abc",
		"/cache?keyId=0",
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
		`{"status":"matched","costSource":"actual_cost","actualCostUsd":"0.0192","listedCostUsd":"0.0192","input":1000,"output":500,"cacheRead":4000,"cacheCreation":2000,"inputCostUsd":"0.003","outputCostUsd":"0.0075","cacheReadCostUsd":"0.0012","cacheCreationCostUsd":"0.0075"}`, now.Unix())
	require.NoError(t, err)

	w := call(h, "GET", base+"/cache", "", "test-admin-token")
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	var report domain.CacheReport
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &report))
	require.EqualValues(t, day, report.Window.Start, "window=%+v", report.Window)
	require.EqualValues(t, bizclock.Name(), report.Window.TimeZone)
	require.EqualValues(t, 1, report.Totals.Matched, "totals=%+v", report.Totals)
	require.EqualValues(t, 1000, report.Totals.Input, "totals=%+v", report.Totals)
	require.EqualValues(t, 4000, report.Totals.CacheRead, "totals=%+v", report.Totals)
	require.EqualValues(t, 2000, report.Totals.CacheCreation, "totals=%+v", report.Totals)
	require.EqualValues(t, 500, report.Totals.Output, "totals=%+v", report.Totals)
	require.EqualValues(t, 7000, report.Totals.Prompt, "the cache denominator excludes output")
	require.NotNil(t, report.Totals.NetSavedUSD, "totals=%+v", report.Totals)
	require.EqualValues(t, "0.0093", *report.Totals.NetSavedUSD, "totals=%+v", report.Totals)
	require.EqualValues(t, 1, len(report.Sites), "groups=%+v", report.Sites)
	require.EqualValues(t, "sub", report.Sites[0].Name)
	require.EqualValues(t, "client key", report.Keys[0].Name, "groups=%+v", report.Keys)
	require.EqualValues(t, "gpt", report.Models[0].Name, "groups=%+v", report.Models)
	require.EqualValues(t, 1, len(report.Days), "days=%+v", report.Days)
	require.False(t, strings.Contains(w.Body.String(), "sk-upstream"), "credential leaked into cache report")
	require.False(t, strings.Contains(w.Body.String(), "management"), "credential leaked into cache report")

	var reads int
	require.NoError(t, s.DB.QueryRow("SELECT COUNT(*) FROM billing_reads").Scan(&reads))
	require.EqualValues(t, 0, reads, "opening the cache page must not call the provider")
}
