package billingapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/profit"
	"modelharbor/internal/secure"
)

func TestProfitExclusionsAndExactArithmetic(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	day := start.Format(time.DateOnly)
	text := func(s string) *string { return &s }
	rules := domain.ProfitRules{
		GroupIDs: []string{"1", "2"}, ExcludedGroupIDs: []string{"1"},
		ExcludedUsers: []domain.ProfitGroupUser{{GroupID: "1", UserID: "7"}, {GroupID: "2", UserID: "8"}},
	}
	rows := []profit.RevenueRow{
		{Day: day, GroupID: "1", UserID: "7", Amount: text("4.10")},
		{Day: day, GroupID: "2", UserID: "7", Amount: text("0.30000000000000000001")},
		{Day: day, GroupID: "2", UserID: "8", Amount: text("1.25")},
		{Day: day, GroupID: "3", UserID: "7", Amount: nil},
	}
	costs := map[string]*string{day: text("0.1")}
	got := buildProfitReport(rules, "ok", start, start.AddDate(0, 0, 1), costs, rows)
	assertMoney(t, got.RevenueUSD, "0.30000000000000000001")
	assertMoney(t, got.ExcludedByGroupUSD, "4.1")
	assertMoney(t, got.ExcludedByUserUSD, "1.25")
	assertMoney(t, got.ProfitUSD, "0.20000000000000000001")
	if len(got.Groups) != 2 || !got.Groups[0].Excluded || got.Groups[1].Excluded {
		t.Fatalf("groups: %+v", got.Groups)
	}
	rows[1].Amount = nil
	got = buildProfitReport(rules, "ok", start, start.AddDate(0, 0, 1), costs, rows)
	if got.RevenueUSD != nil || got.ProfitUSD != nil || got.Groups[1].RevenueUSD != nil {
		t.Fatal("unknown revenue was replaced by zero")
	}
	assertMoney(t, got.CostUSD, "0.1")
}

func TestProfitUnconfiguredCostAndSettings(t *testing.T) {
	f := newAPIFixture(t)
	vault, err := secure.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.store.SetVault(vault)
	for _, id := range []int64{f.matchedReqID, f.pendingReqID} {
		f.exec(`INSERT INTO proxy_attempts(request_id,sequence,status,data) VALUES(?,1,'succeeded','{"upstreamSent":true}')`, id)
	}
	mux := f.mount(true)
	decode := func(rec *httptest.ResponseRecorder, dst any) {
		t.Helper()
		if rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/v1/admin/profit"
	var report domain.ProfitReport
	decode(f.do(mux, "GET", path+"?start="+f.yesterday+"&end="+f.today, ""), &report)
	if report.Status != "unconfigured" || report.RevenueUSD != nil || report.ProfitUSD != nil || report.CostUSD != nil || len(report.Days) != 2 || report.Days[1].CostUSD != nil {
		t.Fatalf("unconfigured/unknown contract: %+v", report)
	}
	assertMoney(t, report.Days[0].CostUSD, "0.0102")
	// A sent attempt waiting for seeding makes an otherwise known day incomplete.
	id := f.exec(`INSERT INTO proxy_requests(started_at,status,data) VALUES(?,'succeeded','{}')`, f.matchedQueuedAt.UTC().Format(time.RFC3339Nano))
	f.exec(`INSERT INTO proxy_attempts(request_id,sequence,status,data) VALUES(?,1,'succeeded','{"upstreamSent":true}')`, id)
	decode(f.do(mux, "GET", path+"?start="+f.yesterday+"&end="+f.yesterday, ""), &report)
	if report.CostUSD != nil {
		t.Fatal("unseeded attempt omitted from completeness check")
	}

	var settings domain.ProfitSettings
	decode(f.do(mux, "GET", path+"/settings", ""), &settings)
	if settings.Configured || settings.GroupIDs == nil {
		t.Fatalf("empty settings: %+v", settings)
	}
	const dsn = "postgres://read:example-secret@127.0.0.1/sub2api"
	put := f.do(mux, "PUT", path+"/settings", `{"dsn":"`+dsn+`","excludedGroupIds":["02","2"]}`)
	if strings.Contains(put.Body.String(), "example-secret") {
		t.Fatal("DSN exposed in response")
	}
	decode(put, &settings)
	if !settings.Configured || len(settings.ExcludedGroupIDs) != 1 || settings.ExcludedGroupIDs[0] != "2" {
		t.Fatalf("saved: %+v", settings)
	}
	var stored string
	if err := f.raw.QueryRow(`SELECT value FROM gateway_settings WHERE name='profit.dsn'`).Scan(&stored); err != nil || stored == "" || strings.Contains(stored, "example-secret") {
		t.Fatal("DSN not encrypted")
	}
	decode(f.do(mux, "GET", path, ""), &report)
	if report.Status != "scope_required" {
		t.Fatalf("status = %q", report.Status)
	}
	decode(f.do(mux, "PUT", path+"/settings", `{"excludedUsers":[{"groupId":"2","userId":"9007199254740993"}]}`), &settings)
	if !settings.Configured || len(settings.ExcludedUsers) != 1 || settings.ExcludedUsers[0].UserID != "9007199254740993" {
		t.Fatalf("updated: %+v", settings)
	}
	decode(f.do(mux, "PUT", path+"/settings", `{"dsn":""}`), &settings)
	if settings.Configured {
		t.Fatal("clear did not remove configuration")
	}
}

func assertMoney(t *testing.T, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("got null, want %s", want)
	}
	if *got != want {
		t.Fatalf("got %s, want %s", *got, want)
	}
}
