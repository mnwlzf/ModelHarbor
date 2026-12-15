package billingapi

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// 三类报表与采集状态 HTTP 端点测试（docs/plan-m2.md §4）。
//
// 通过真实持久层（临时 SQLite）+ 真实 mux 路由验证：响应形状、400/404 错误码、
// 401 由外层 AdminAuth 负责、只读不写 billing_reads、resume/options 行为。

type apiFixture struct {
	t         *testing.T
	store     *persistence.Store
	raw       *sql.DB
	clock     *bizclock.Clock
	loc       *time.Location
	now       time.Time
	today     string
	yesterday string
	// 种子实体
	siteID, accountID, tokenID, keyID int64
	// 种子请求
	matchedReqID int64
	pendingReqID int64
	// 种子时间（用于断言）
	matchedMatchedAt time.Time
	matchedQueuedAt  time.Time
}

func newAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	path := filepath.Join(t.TempDir(), "api.db")
	store, err := persistence.Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		_ = store.Close()
		t.Fatalf("open raw db: %v", err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() {
		_ = raw.Close()
		_ = store.Close()
	})
	clock := bizclock.New(loc)
	f := &apiFixture{t: t, store: store, raw: raw, clock: clock, loc: loc}
	f.now = clock.Now()
	f.today = clock.Day(f.now)
	f.yesterday = clock.Day(f.now.AddDate(0, 0, -1))
	f.seed()
	return f
}

func (f *apiFixture) exec(query string, args ...any) int64 {
	f.t.Helper()
	res, err := f.raw.Exec(query, args...)
	if err != nil {
		f.t.Fatalf("exec %q: %v", query, err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (f *apiFixture) seed() {
	f.t.Helper()
	now := persistence.FormatTime(f.now)
	f.siteID = f.exec(`INSERT INTO sites(name,platform,base_url,enabled,options,created_at) VALUES(?,?,?,1,'{}',?)`,
		"Demo Site", domain.PlatformSub2API, "https://up.example.com", now)
	f.accountID = f.exec(`INSERT INTO accounts(site_id,name,credential,enabled,created_at) VALUES(?,?,?,1,?)`,
		f.siteID, "Main Account", "enc", now)
	f.tokenID = f.exec(`INSERT INTO account_tokens(account_id,name,credential,enabled,is_default,created_at) VALUES(?,?,?,1,1,?)`,
		f.accountID, "Primary Key", "enc", now)
	f.keyID = f.exec(`INSERT INTO downstream_keys(key_hash,policy,created_at) VALUES(?,?,?)`,
		"hash-demo", `{"name":"demo-key","prefix":"sk-demo"}`, now)

	// 昨日时间基准（业务日中午，避免跨日边界影响）。
	yDate := f.now.AddDate(0, 0, -1).In(f.loc)
	yNoon := time.Date(yDate.Year(), yDate.Month(), yDate.Day(), 12, 0, 0, 0, f.loc)
	f.matchedQueuedAt = yNoon.Add(-2 * time.Minute)
	f.matchedMatchedAt = yNoon

	f.matchedReqID = f.exec(`INSERT INTO proxy_requests(key_id,route_id,started_at,status,data) VALUES(?,NULL,?,'succeeded','{}')`,
		f.keyID, persistence.FormatTime(f.matchedQueuedAt))
	billing := map[string]any{
		"actualCostUsd": "0.0002", "listedCostUsd": "0.0002",
		"inputCostUsd": "0.0001", "outputCostUsd": "0.0001",
		"cacheReadCostUsd": "0", "cacheCreationCostUsd": "0",
		"rateMultiplier": "1", "inputTokens": 100, "outputTokens": 50,
		"cacheReadTokens": 0, "cacheCreationTokens": 0,
		"costSource": "actual", "costCheck": "ok",
	}
	rawBilling, _ := json.Marshal(billing)
	f.exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,token_id,origin,upstream_id,model,day,queued_at,started_at,status,billing,matched_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.matchedReqID, 1, f.accountID, f.siteID, f.tokenID, "https://up.example.com", "client:abc",
		"deepseek-v4-pro", f.yesterday, persistence.FormatTime(f.matchedQueuedAt), persistence.FormatTime(f.matchedQueuedAt),
		domain.BillingStatusMatched, string(rawBilling), persistence.FormatTime(f.matchedMatchedAt))

	// 今日待补账行：让今天的状态为 today，并提供一个 pending。
	f.pendingReqID = f.exec(`INSERT INTO proxy_requests(key_id,route_id,started_at,status,data) VALUES(?,NULL,?,'succeeded','{}')`,
		f.keyID, now)
	f.exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,token_id,origin,upstream_id,model,day,queued_at,started_at,status,billing,matched_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,NULL)`,
		f.pendingReqID, 1, f.accountID, f.siteID, f.tokenID, "https://up.example.com", "client:def",
		"deepseek-v4-pro", f.today, now, now, domain.BillingStatusPending, "{}")

	// 昨日探测：一笔有金额（0.01），验证探测并入 combined 与维度。
	f.exec(`INSERT INTO model_pool_probe_events(token_id,model,protocol,tier,status,http_status,duration_ms,at,account_id,external_id,cost_usd,rate_multiplier,cost_source,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens)
		VALUES(?,?,?,?,?,200,10,?,?,?,?,?,'actual',?,?,?,?)`,
		f.tokenID, "deepseek-v4-pro", domain.ProtocolChat, "basic", domain.ProbePassed,
		persistence.FormatTime(yNoon.Add(-30*time.Second)), f.accountID, "ext-1", "0.01", "1", 20, 5, 0, 0)

	// 采集任务、暂停门（保留 cooldown）、默认页大小（无行 → 20）。
	f.exec(`INSERT INTO billing_tasks(account_id,model,day,page,page_size,total,head_time,head_id,scan_count,next_at,last_at,last_error,approximate,active_until,cursor_version)
		VALUES(?,?,?,2,20,10,'',3,1,?,?,'',0,'',1)`,
		f.accountID, "deepseek-v4-pro", f.today,
		persistence.FormatTime(f.now.Add(10*time.Minute)), persistence.FormatTime(f.now.Add(-5*time.Minute)))
	f.exec(`INSERT INTO billing_gates(scope,next_at,cooldown,paused,last_error,failures) VALUES(?,?,?,1,?,1)`,
		"account:"+itoa64(f.accountID), "", persistence.FormatTime(f.now.Add(30*time.Minute)), "upstream_unauthorized")
}

// itoa64 是测试内的小工具。
func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func (f *apiFixture) mount(workersEnabled bool) *http.ServeMux {
	mux := http.NewServeMux()
	Mount(mux, Deps{Store: f.store, Clock: f.clock, WorkersEnabled: workersEnabled})
	return mux
}

func (f *apiFixture) do(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type apiErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeAPIError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body: %s", rec.Code, wantStatus, rec.Body.String())
	}
	var env apiErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error envelope: %v; body: %s", err, rec.Body.String())
	}
	if env.Error.Code != wantCode {
		t.Errorf("error code = %q, want %q; body: %s", env.Error.Code, wantCode, rec.Body.String())
	}
	if env.Error.Message == "" {
		t.Errorf("error message empty; body: %s", rec.Body.String())
	}
}

func (f *apiFixture) windowQuery() string {
	return "start=" + f.yesterday + "&end=" + f.today
}

// TestReadEndpointsShape 逐端点验证 200 与 JSON 形状/口径（docs/plan-m2.md §4）。
func TestReadEndpointsShape(t *testing.T) {
	f := newAPIFixture(t)
	mux := f.mount(true)
	window := f.windowQuery()

	// ----------------------------- /consumption -----------------------------
	rec := f.do(mux, http.MethodGet, "/api/v1/admin/consumption?"+window, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /consumption status = %d; body: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content-type = %q", ct)
	}
	var consumption domain.ConsumptionReport
	if err := json.Unmarshal(rec.Body.Bytes(), &consumption); err != nil {
		t.Fatalf("decode consumption: %v", err)
	}
	if consumption.Window.Start != f.yesterday || consumption.Window.End != f.today || consumption.Window.Days != 2 || consumption.Window.TimeZone != "Asia/Shanghai" {
		t.Errorf("consumption window = %+v", consumption.Window)
	}
	tot := consumption.Totals
	if tot.ActualUSD == nil || *tot.ActualUSD != "0.0002" {
		t.Errorf("consumption actualUsd = %v, want 0.0002", tot.ActualUSD)
	}
	if tot.ListedUSD == nil || *tot.ListedUSD != "0.0002" {
		t.Errorf("consumption listedUsd = %v, want 0.0002", tot.ListedUSD)
	}
	if tot.InputCostUSD == nil || *tot.InputCostUSD != "0.0001" || tot.OutputCostUSD == nil || *tot.OutputCostUSD != "0.0001" {
		t.Errorf("consumption segments = in %v out %v", tot.InputCostUSD, tot.OutputCostUSD)
	}
	if tot.CacheReadCostUSD == nil || *tot.CacheReadCostUSD != "0" || tot.CacheCreationCostUSD == nil || *tot.CacheCreationCostUSD != "0" {
		t.Errorf("consumption cache segments = %v/%v, want real zero", tot.CacheReadCostUSD, tot.CacheCreationCostUSD)
	}
	if tot.Matched != 1 || tot.Requests != 1 || tot.Pending != 1 || tot.NotApplicable != 0 || tot.Unknown != 0 {
		t.Errorf("consumption counters = %+v", tot)
	}
	if tot.Input != 100 || tot.Output != 50 {
		t.Errorf("consumption tokens = in %d out %d, want 100/50", tot.Input, tot.Output)
	}
	if tot.Probe.Calls != 1 || tot.Probe.Unpriced != 0 || tot.Probe.ActualUSD == nil || *tot.Probe.ActualUSD != "0.01" || tot.Probe.ListedUSD != nil {
		t.Errorf("consumption probe = %+v", tot.Probe)
	}
	if tot.CombinedActualUSD == nil || *tot.CombinedActualUSD != "0.0102" {
		t.Errorf("consumption combinedActualUsd = %v, want 0.0102", tot.CombinedActualUSD)
	}
	if tot.CombinedListedUSD == nil || *tot.CombinedListedUSD != "0.0002" {
		t.Errorf("consumption combinedListedUsd = %v, want 0.0002", tot.CombinedListedUSD)
	}
	if len(consumption.Days) != 2 {
		t.Fatalf("consumption days = %d, want 2", len(consumption.Days))
	}
	if consumption.Days[0].Day != f.yesterday || consumption.Days[0].State != domain.ReportDaySettled {
		t.Errorf("consumption day[0] = %s/%s, want yesterday/settled", consumption.Days[0].Day, consumption.Days[0].State)
	}
	if consumption.Days[1].Day != f.today || consumption.Days[1].State != domain.ReportDayToday {
		t.Errorf("consumption day[1] = %s/%s, want today/today", consumption.Days[1].Day, consumption.Days[1].State)
	}
	if len(consumption.Models) != 1 || consumption.Models[0].Name != "deepseek-v4-pro" ||
		consumption.Models[0].CombinedActualUSD == nil || *consumption.Models[0].CombinedActualUSD != "0.0102" {
		t.Errorf("consumption models = %+v", consumption.Models)
	}
	if len(consumption.Sites) != 1 || consumption.Sites[0].Name != "Demo Site" ||
		len(consumption.Accounts) != 1 || consumption.Accounts[0].Name != "Main Account" ||
		len(consumption.Tokens) != 1 || consumption.Tokens[0].Name != "Primary Key" ||
		len(consumption.Keys) != 1 || consumption.Keys[0].Name != "demo-key" {
		t.Errorf("consumption dimensions = sites %+v accounts %+v tokens %+v keys %+v", consumption.Sites, consumption.Accounts, consumption.Tokens, consumption.Keys)
	}
	// keys 维度探测恒为 0。
	if consumption.Keys[0].Probe.Calls != 0 || consumption.Keys[0].CombinedActualUSD == nil || *consumption.Keys[0].CombinedActualUSD != "0.0002" {
		t.Errorf("consumption key group = %+v, want probe 0 and combined == actual", consumption.Keys[0])
	}
	if consumption.GeneratedAt == "" {
		t.Errorf("generatedAt empty")
	}
	if !consumption.Freshness.Paused || len(consumption.Freshness.PauseReasons) != 1 || consumption.Freshness.PauseReasons[0] != "upstream_unauthorized" {
		t.Errorf("consumption freshness = %+v", consumption.Freshness)
	}
	if consumption.Freshness.TargetDelaySeconds != 300 || consumption.Freshness.PendingRows != 1 {
		t.Errorf("consumption freshness values = %+v", consumption.Freshness)
	}
	if consumption.Freshness.NextQueryAt == nil {
		t.Errorf("freshness nextQueryAt = nil, want non-nil (active task has future next_at)")
	}

	// 按 keyId 过滤到不存在的 Key：业务金额与覆盖度都为空（null 不是 0）。
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/consumption?"+window+"&keyId=999999", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /consumption?keyId status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var filtered domain.ConsumptionReport
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode filtered consumption: %v", err)
	}
	if filtered.Totals.ActualUSD != nil || filtered.Totals.CombinedActualUSD != nil || filtered.Totals.Probe.Calls != 0 {
		t.Errorf("filtered consumption totals = %+v, want nil amounts and probe zero", filtered.Totals)
	}
	if filtered.Totals.Matched != 0 || filtered.Totals.Pending != 0 || filtered.Totals.Requests != 0 {
		t.Errorf("filtered consumption counters = %+v, want zeros", filtered.Totals)
	}

	// ----------------------------- /consumption/records -----------------------------
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/consumption/records?"+window, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /consumption/records status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var records domain.ConsumptionRecordPage
	if err := json.Unmarshal(rec.Body.Bytes(), &records); err != nil {
		t.Fatalf("decode consumption records: %v", err)
	}
	if records.Page != 1 || records.PageSize != 20 || records.Total != 2 || len(records.Items) != 2 {
		t.Fatalf("records page = %+v", records)
	}
	// 排序：day DESC → 今日 pending 在前，昨日 matched 在后。
	if records.Items[0].RequestID != f.pendingReqID || records.Items[0].Status != domain.BillingStatusPending {
		t.Errorf("records[0] = %+v, want today's pending row", records.Items[0])
	}
	if records.Items[0].MatchedAt != nil {
		t.Errorf("pending record matchedAt = %v, want nil", records.Items[0].MatchedAt)
	}
	if records.Items[0].ActualCostUSD != nil {
		t.Errorf("pending record actualCostUsd = %v, want nil", records.Items[0].ActualCostUSD)
	}
	mrow := records.Items[1]
	if mrow.RequestID != f.matchedReqID || mrow.Sequence != 1 || mrow.Day != f.yesterday || mrow.Model != "deepseek-v4-pro" ||
		mrow.Status != domain.BillingStatusMatched {
		t.Errorf("records[1] identity = %+v", mrow)
	}
	if mrow.SiteID != f.siteID || mrow.SiteName != "Demo Site" || mrow.AccountID != f.accountID || mrow.AccountName != "Main Account" ||
		mrow.TokenID != f.tokenID || mrow.TokenName != "Primary Key" || mrow.KeyID != f.keyID || mrow.KeyName != "demo-key" {
		t.Errorf("records[1] names = %+v", mrow)
	}
	if mrow.QueuedAt == nil || mrow.MatchedAt == nil {
		t.Errorf("records[1] times = %v/%v, want non-nil", mrow.QueuedAt, mrow.MatchedAt)
	}
	if want := f.matchedMatchedAt.In(f.loc).Format(time.RFC3339); mrow.MatchedAt != nil && *mrow.MatchedAt != want {
		t.Errorf("records[1] matchedAt = %q, want %q", *mrow.MatchedAt, want)
	}
	if mrow.ActualCostUSD == nil || *mrow.ActualCostUSD != "0.0002" || mrow.ListedCostUSD == nil || *mrow.ListedCostUSD != "0.0002" {
		t.Errorf("records[1] costs = %v/%v", mrow.ActualCostUSD, mrow.ListedCostUSD)
	}
	if mrow.InputCostUSD == nil || *mrow.InputCostUSD != "0.0001" || mrow.OutputCostUSD == nil || *mrow.OutputCostUSD != "0.0001" {
		t.Errorf("records[1] segments = %v/%v", mrow.InputCostUSD, mrow.OutputCostUSD)
	}
	if mrow.InputTokens != 100 || mrow.OutputTokens != 50 {
		t.Errorf("records[1] tokens = %d/%d, want 100/50", mrow.InputTokens, mrow.OutputTokens)
	}
	if mrow.ImageInputTokens != nil || mrow.CacheReadTokens != 0 || mrow.CacheCreationTokens != 0 {
		t.Errorf("records[1] image/cache tokens = %v/%d/%d, want nil/0/0", mrow.ImageInputTokens, mrow.CacheReadTokens, mrow.CacheCreationTokens)
	}
	if mrow.RateMultiplier == nil || *mrow.RateMultiplier != "1" || mrow.CostSource != "actual" || mrow.CostCheck != "ok" || mrow.ReconcileError != "" {
		t.Errorf("records[1] source fields = %+v", mrow)
	}
	if mrow.RequestID != f.matchedReqID {
		t.Errorf("unexpected request id")
	}

	// ----------------------------- /pricing -----------------------------
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/pricing?"+window, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pricing status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var pricing domain.PricingReport
	if err := json.Unmarshal(rec.Body.Bytes(), &pricing); err != nil {
		t.Fatalf("decode pricing: %v", err)
	}
	if pricing.Totals.Rows != 2 || pricing.Totals.Matched != 1 || pricing.Totals.Priced != 1 || pricing.Totals.Unpriced != 0 ||
		pricing.Totals.Pending != 1 || pricing.Totals.NotApplicable != 0 || pricing.Totals.Unknown != 0 {
		t.Errorf("pricing totals = %+v", pricing.Totals)
	}
	if pricing.Totals.Models != 1 || pricing.Totals.Upstreams != 1 || pricing.Totals.Raises != 0 || pricing.Totals.Lowers != 0 {
		t.Errorf("pricing totals2 = %+v", pricing.Totals)
	}
	if len(pricing.Upstreams) != 1 {
		t.Fatalf("pricing upstreams = %d, want 1", len(pricing.Upstreams))
	}
	up := pricing.Upstreams[0]
	if up.Model != "deepseek-v4-pro" || up.SiteID != f.siteID || up.AccountID != f.accountID || up.TokenID != f.tokenID ||
		up.SiteName != "Demo Site" || up.AccountName != "Main Account" || up.TokenName != "Primary Key" {
		t.Errorf("pricing upstream identity = %+v", up)
	}
	if up.Rows != 1 || up.Priced != 1 || up.Unpriced != 0 {
		t.Errorf("pricing upstream counts = rows %d priced %d unpriced %d, want 1/1/0", up.Rows, up.Priced, up.Unpriced)
	}
	if up.Input.Weighted == nil || *up.Input.Weighted != "1" || up.Output.Weighted == nil || *up.Output.Weighted != "2" {
		t.Errorf("pricing weighted = in %v out %v, want 1/2", up.Input.Weighted, up.Output.Weighted)
	}
	if up.Input.Levels != 1 || up.Input.Direction != domain.PricingDirectionFlat || up.Input.Baseline == nil || *up.Input.Baseline != "1" ||
		up.Input.Current == nil || *up.Input.Current != "1" || up.Input.Change == nil || *up.Input.Change != "1" {
		t.Errorf("pricing input class = %+v", up.Input)
	}
	if up.Input.CurrentEffective == nil || *up.Input.CurrentEffective != "1" {
		t.Errorf("pricing input currentEffective = %v, want 1", up.Input.CurrentEffective)
	}
	if up.CacheRead.Levels != 0 || up.CacheCreation.Levels != 0 {
		t.Errorf("pricing cache levels = %d/%d, want 0/0", up.CacheRead.Levels, up.CacheCreation.Levels)
	}
	if up.Rate.Changed || up.Rate.Current == nil || *up.Rate.Current != "1" {
		t.Errorf("pricing rate = %+v, want unchanged 1", up.Rate)
	}
	if up.PeerInput != nil || up.PeerOutput != nil || up.Configured != nil {
		t.Errorf("pricing peer/configured = %v/%v/%v, want nil (single upstream, no config)", up.PeerInput, up.PeerOutput, up.Configured)
	}
	if up.Flags == nil || len(up.Flags) != 0 {
		t.Errorf("pricing flags = %#v, want empty non-nil", up.Flags)
	}
	if len(pricing.Models) != 1 || pricing.Models[0].Model != "deepseek-v4-pro" ||
		pricing.Models[0].InputMin == nil || *pricing.Models[0].InputMin != "1" ||
		pricing.Models[0].InputMax == nil || *pricing.Models[0].InputMax != "1" ||
		pricing.Models[0].OutputMin == nil || *pricing.Models[0].OutputMin != "2" {
		t.Errorf("pricing models = %+v", pricing.Models)
	}
	if pricing.Changes == nil || len(pricing.Changes) != 0 {
		t.Errorf("pricing changes = %#v, want empty non-nil", pricing.Changes)
	}

	// ----------------------------- /pricing/records -----------------------------
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/pricing/records?"+window, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pricing/records status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var pricingRecords domain.PricingRecordPage
	if err := json.Unmarshal(rec.Body.Bytes(), &pricingRecords); err != nil {
		t.Fatalf("decode pricing records: %v", err)
	}
	if pricingRecords.Total != 1 || len(pricingRecords.Items) != 1 || pricingRecords.Page != 1 || pricingRecords.PageSize != 20 {
		t.Fatalf("pricing records page = %+v", pricingRecords)
	}
	pr := pricingRecords.Items[0]
	if pr.RequestID != f.matchedReqID || pr.Sequence != 1 || pr.Day != f.yesterday || pr.Model != "deepseek-v4-pro" {
		t.Errorf("pricing record identity = %+v", pr)
	}
	if pr.StartedAt == nil || pr.SiteName != "Demo Site" || pr.AccountName != "Main Account" || pr.TokenName != "Primary Key" || pr.KeyID != f.keyID {
		t.Errorf("pricing record names/times = %+v", pr)
	}
	if pr.InputPrice == nil || *pr.InputPrice != "1" || pr.OutputPrice == nil || *pr.OutputPrice != "2" {
		t.Errorf("pricing record prices = %v/%v, want 1/2", pr.InputPrice, pr.OutputPrice)
	}
	if pr.CacheReadPrice != nil || pr.CacheCreationPrice != nil {
		t.Errorf("pricing record cache prices = %v/%v, want nil (0 tokens)", pr.CacheReadPrice, pr.CacheCreationPrice)
	}
	if pr.EffectiveInputPrice == nil || *pr.EffectiveInputPrice != "1" || pr.EffectiveOutputPrice == nil || *pr.EffectiveOutputPrice != "2" {
		t.Errorf("pricing record effective prices = %v/%v, want 1/2", pr.EffectiveInputPrice, pr.EffectiveOutputPrice)
	}
	if pr.ActualCostUSD == nil || *pr.ActualCostUSD != "0.0002" || pr.ListedCostUSD == nil || *pr.ListedCostUSD != "0.0002" ||
		pr.RateMultiplier == nil || *pr.RateMultiplier != "1" {
		t.Errorf("pricing record amounts = %v/%v/%v", pr.ActualCostUSD, pr.ListedCostUSD, pr.RateMultiplier)
	}
	if pr.CostSource != "actual" || pr.CostCheck != "ok" || pr.LongContext || pr.ServiceTier != "" || pr.BillingMode != "" {
		t.Errorf("pricing record flags = %+v", pr)
	}

	// ----------------------------- /pricing/series -----------------------------
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/pricing/series?model=deepseek-v4-pro&"+window, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pricing/series status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var series domain.PricingSeries
	if err := json.Unmarshal(rec.Body.Bytes(), &series); err != nil {
		t.Fatalf("decode pricing series: %v", err)
	}
	if series.Model != "deepseek-v4-pro" || series.Window.Start != f.yesterday || series.Window.Days != 2 {
		t.Errorf("pricing series header = %+v", series)
	}
	if len(series.Days) != 2 || series.Days[0].Day != f.yesterday || series.Days[1].Day != f.today {
		t.Fatalf("pricing series days = %+v", series.Days)
	}
	d0 := series.Days[0]
	if d0.Rows != 1 || d0.Input.Tokens != 100 || d0.Input.CostUSD == nil || *d0.Input.CostUSD != "0.0001" ||
		d0.Input.Weighted == nil || *d0.Input.Weighted != "1" || d0.Output.Weighted == nil || *d0.Output.Weighted != "2" {
		t.Errorf("pricing series day0 = %+v", d0)
	}
	// 今日无已对账行：tokens=0、金额/单价 null，不伪造 0 单价。
	d1 := series.Days[1]
	if d1.Rows != 0 || d1.Input.Tokens != 0 || d1.Input.CostUSD != nil || d1.Input.Weighted != nil ||
		d1.Output.CostUSD != nil || d1.Output.Weighted != nil || d1.RateMin != nil || d1.RateMax != nil {
		t.Errorf("pricing series day1 = %+v, want zero tokens and nil amounts", d1)
	}
	if len(series.Levels) != 2 {
		t.Fatalf("pricing series levels = %d, want 2: %+v", len(series.Levels), series.Levels)
	}
	if series.Levels[0].Class != domain.PricingClassInput || series.Levels[0].Price == nil || *series.Levels[0].Price != "1" ||
		series.Levels[0].Rows != 1 || series.Levels[0].Tokens != 100 {
		t.Errorf("pricing series level0 = %+v", series.Levels[0])
	}
	if series.Levels[1].Class != domain.PricingClassOutput || series.Levels[1].Price == nil || *series.Levels[1].Price != "2" {
		t.Errorf("pricing series level1 = %+v", series.Levels[1])
	}

	// ----------------------------- /cache -----------------------------
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/cache?"+window, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /cache status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var cache domain.CacheReport
	if err := json.Unmarshal(rec.Body.Bytes(), &cache); err != nil {
		t.Fatalf("decode cache: %v", err)
	}
	ct := cache.Totals
	if ct.Matched != 1 || ct.Unpriced != 0 || ct.Pending != 1 || ct.Unknown != 0 || ct.NotApplicable != 0 || ct.Unreported != 0 {
		t.Errorf("cache counters = %+v", ct)
	}
	if ct.Input != 100 || ct.CacheRead != 0 || ct.CacheCreation != 0 || ct.Output != 50 || ct.Prompt != 100 {
		t.Errorf("cache tokens = in %d cr %d cc %d out %d prompt %d, want 100/0/0/50/100", ct.Input, ct.CacheRead, ct.CacheCreation, ct.Output, ct.Prompt)
	}
	if ct.InputCostUSD == nil || *ct.InputCostUSD != "0.0001" || ct.OutputCostUSD == nil || *ct.OutputCostUSD != "0.0001" ||
		ct.CacheReadCostUSD == nil || *ct.CacheReadCostUSD != "0" || ct.CacheCreationCostUSD == nil || *ct.CacheCreationCostUSD != "0" {
		t.Errorf("cache costs = %v/%v/%v/%v", ct.InputCostUSD, ct.OutputCostUSD, ct.CacheReadCostUSD, ct.CacheCreationCostUSD)
	}
	if ct.CacheCostUSD == nil || *ct.CacheCostUSD != "0" || ct.ListedCostUSD == nil || *ct.ListedCostUSD != "0.0002" {
		t.Errorf("cache cost view = cacheCost %v listed %v, want 0/0.0002", ct.CacheCostUSD, ct.ListedCostUSD)
	}
	if ct.GrossSavedUSD == nil || *ct.GrossSavedUSD != "0" || ct.WritePremiumUSD == nil || *ct.WritePremiumUSD != "0" ||
		ct.NetSavedUSD == nil || *ct.NetSavedUSD != "0" || ct.SavingsRows != 1 {
		t.Errorf("cache savings = gross %v premium %v net %v rows %d, want real 0/0/0 rows 1", ct.GrossSavedUSD, ct.WritePremiumUSD, ct.NetSavedUSD, ct.SavingsRows)
	}
	if len(cache.Days) != 2 || cache.Days[0].State != domain.ReportDaySettled || cache.Days[1].State != domain.ReportDayToday {
		t.Errorf("cache days = %+v", cache.Days)
	}
	if len(cache.Models) != 1 || cache.Models[0].Name != "deepseek-v4-pro" || cache.Models[0].Prompt != 100 {
		t.Errorf("cache models = %+v", cache.Models)
	}
	if len(cache.Keys) != 1 || cache.Keys[0].Name != "demo-key" || cache.Keys[0].Prompt != 100 {
		t.Errorf("cache keys = %+v", cache.Keys)
	}
	if !cache.Freshness.Paused || cache.Freshness.TargetDelaySeconds != 300 {
		t.Errorf("cache freshness = %+v", cache.Freshness)
	}

	// ----------------------------- /cache/trend -----------------------------
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/cache/trend?"+window+"&limit=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /cache/trend status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var trend domain.CacheTrend
	if err := json.Unmarshal(rec.Body.Bytes(), &trend); err != nil {
		t.Fatalf("decode cache trend: %v", err)
	}
	if len(trend.Days) != 1 || trend.Days[0].Day != f.today {
		t.Errorf("cache trend days = %+v, want only today", trend.Days)
	}
	if trend.Window.Start != f.yesterday || trend.Window.End != f.today || trend.Window.Days != 2 {
		t.Errorf("cache trend window = %+v, want full requested window", trend.Window)
	}
	if trend.GeneratedAt == "" {
		t.Errorf("cache trend generatedAt empty")
	}

	// ----------------------------- /billing-sync -----------------------------
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/billing-sync", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /billing-sync status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var sync domain.BillingSync
	if err := json.Unmarshal(rec.Body.Bytes(), &sync); err != nil {
		t.Fatalf("decode billing-sync: %v", err)
	}
	if !sync.Enabled {
		t.Errorf("billing-sync enabled = false, want true")
	}
	if sync.Freshness.TargetDelaySeconds != 300 || !sync.Freshness.Paused || sync.Freshness.PendingRows != 1 {
		t.Errorf("billing-sync freshness = %+v", sync.Freshness)
	}
	if len(sync.Scopes) != 1 {
		t.Fatalf("billing-sync scopes = %d, want 1", len(sync.Scopes))
	}
	sc := sync.Scopes[0]
	if sc.AccountID != f.accountID || sc.AccountName != "Main Account" || sc.SiteID != f.siteID || sc.SiteName != "Demo Site" ||
		sc.Model != "deepseek-v4-pro" || sc.Day != f.today || sc.Page != 2 || sc.PageSize != 20 || sc.Total != 10 || sc.ScanCount != 1 {
		t.Errorf("billing-sync scope = %+v", sc)
	}
	if !sc.Paused || sc.PausedReason != "upstream_unauthorized" || sc.CooldownUntil == nil || sc.NextAt == nil || sc.LastAt == nil {
		t.Errorf("billing-sync scope pause/times = %+v", sc)
	}

	// ----------------------------- /accounts/{id}/billing-scopes -----------------------------
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/accounts/"+itoa64(f.accountID)+"/billing-scopes", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /billing-scopes status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var scopes domain.BillingAccountScopes
	if err := json.Unmarshal(rec.Body.Bytes(), &scopes); err != nil {
		t.Fatalf("decode billing-scopes: %v", err)
	}
	if scopes.AccountID != f.accountID || scopes.AccountName != "Main Account" || scopes.Options.PageSize != 20 {
		t.Errorf("billing-scopes identity/options = %+v", scopes)
	}
	if !scopes.Paused || scopes.PausedReason != "upstream_unauthorized" || scopes.CooldownUntil == nil {
		t.Errorf("billing-scopes pause = %+v", scopes)
	}
	if len(scopes.Scopes) != 1 || scopes.Scopes[0].Model != "deepseek-v4-pro" {
		t.Errorf("billing-scopes scopes = %+v", scopes.Scopes)
	}
}

func TestErrorCodes(t *testing.T) {
	f := newAPIFixture(t)
	mux := f.mount(true)
	window := f.windowQuery()

	// 日期窗口非法 → 400 invalid_range（格式、倒序、未来、过早）。
	badRanges := []string{
		"start=not-a-day&end=" + f.today,
		"start=" + f.today + "&end=" + f.yesterday,
		"start=" + f.today + "&end=" + f.clock.Day(f.now.AddDate(0, 0, 1)),
		"start=" + f.clock.Day(f.now.AddDate(0, 0, -31)) + "&end=" + f.today,
	}
	for _, q := range badRanges {
		rec := f.do(mux, http.MethodGet, "/api/v1/admin/consumption?"+q, "")
		decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidRange)
	}
	// 其它报表接口共用同一错误码。
	for _, path := range []string{"/api/v1/admin/pricing", "/api/v1/admin/cache", "/api/v1/admin/consumption/records", "/api/v1/admin/cache/trend"} {
		rec := f.do(mux, http.MethodGet, path+"?start=bad&end="+f.today, "")
		decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidRange)
	}

	// ID 非正整数 → 400 invalid_filter。
	badFilters := []string{
		window + "&siteId=0",
		window + "&accountId=-1",
		window + "&tokenId=abc",
		window + "&keyId=1.5",
		window + "&model=" + strings.Repeat("m", 201),
	}
	for _, q := range badFilters {
		rec := f.do(mux, http.MethodGet, "/api/v1/admin/consumption?"+q, "")
		decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidFilter)
	}
	// pricing/series 缺 model → 400 invalid_filter。
	rec := f.do(mux, http.MethodGet, "/api/v1/admin/pricing/series?"+window, "")
	decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidFilter)
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/pricing/series?model=&"+window, "")
	decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidFilter)

	// 分页非法 → 400 invalid_pagination。
	for _, q := range []string{window + "&page=0", window + "&page=abc", window + "&pageSize=0", window + "&pageSize=101", window + "&pageSize=x"} {
		rec := f.do(mux, http.MethodGet, "/api/v1/admin/consumption/records?"+q, "")
		decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidPagination)
	}
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/pricing/records?"+window+"&pageSize=101", "")
	decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidPagination)

	// limit 非法 → 400 invalid_limit。
	for _, q := range []string{window + "&limit=0", window + "&limit=101", window + "&limit=abc", window + "&limit=-3"} {
		rec := f.do(mux, http.MethodGet, "/api/v1/admin/cache/trend?"+q, "")
		decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidLimit)
	}

	// 路径账号 ID 非法 → 400 invalid_filter。
	for _, path := range []string{
		"/api/v1/admin/accounts/abc/billing-scopes",
		"/api/v1/admin/accounts/0/billing-scopes",
		"/api/v1/admin/accounts/-2/billing-scopes",
	} {
		rec := f.do(mux, http.MethodGet, path, "")
		decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidFilter)
	}
	rec = f.do(mux, http.MethodPost, "/api/v1/admin/accounts/abc/billing-resume", "")
	decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidFilter)
	rec = f.do(mux, http.MethodPut, "/api/v1/admin/accounts/abc/billing-options", `{"pageSize":20}`)
	decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidFilter)

	// 账号不存在 → 404 account_not_found（三个账号端点）。
	rec = f.do(mux, http.MethodGet, "/api/v1/admin/accounts/987654/billing-scopes", "")
	decodeAPIError(t, rec, http.StatusNotFound, domain.CodeAccountNotFound)
	rec = f.do(mux, http.MethodPost, "/api/v1/admin/accounts/987654/billing-resume", "")
	decodeAPIError(t, rec, http.StatusNotFound, domain.CodeAccountNotFound)
	rec = f.do(mux, http.MethodPut, "/api/v1/admin/accounts/987654/billing-options", `{"pageSize":20}`)
	decodeAPIError(t, rec, http.StatusNotFound, domain.CodeAccountNotFound)

	// 页大小非法 → 400 invalid_page_size。
	for _, body := range []string{`{"pageSize":30}`, `{"pageSize":0}`, `{"pageSize":-1}`, `{}`, `{"pageSize":25}`} {
		rec := f.do(mux, http.MethodPut, "/api/v1/admin/accounts/"+itoa64(f.accountID)+"/billing-options", body)
		decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidPageSize)
	}
	// 严格 JSON：非法 JSON / 未知字段 / 空体 / 类型不符 → 400 invalid_json。
	for _, body := range []string{`not-json`, `{"pageSize":20,"extra":1}`, ``, `{"pageSize":20}{"pageSize":50}`, `{"pageSize":"20"}`} {
		rec := f.do(mux, http.MethodPut, "/api/v1/admin/accounts/"+itoa64(f.accountID)+"/billing-options", body)
		decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidJSON)
	}
	// 出错时页大小未被改动。
	var stored int
	if err := f.raw.QueryRow(`SELECT COUNT(*) FROM billing_options WHERE account_id=?`, f.accountID).Scan(&stored); err != nil {
		t.Fatalf("count options: %v", err)
	}
	if stored != 0 {
		t.Errorf("billing_options rows after invalid PUTs = %d, want 0 (no write on error)", stored)
	}
}

// TestAuthDelegatedToOuterLayer：本包不实现管理鉴权，401 由 app.go 装配的
// 外层 AdminAuth 负责（MH-SPEC-10 §1.1）。这里验证：未带 Authorization 的请求
// 也能直接打到 handler 并正常返回 200 —— 即鉴权确实是外层职责，而不是本包漏做。
// 外层 AdminAuth 的 401 行为由 internal/httpapi 自身测试与 e2e 覆盖；
// 集成时由 Lead 按 `httpapi.AdminAuth(adminToken, adminMux)` 包裹后生效。
func TestAuthDelegatedToOuterLayer(t *testing.T) {
	f := newAPIFixture(t)
	mux := f.mount(true)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/consumption?"+f.windowQuery(), nil)
	req.Header.Del("Authorization")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct GET without Authorization status = %d, want 200 (auth is outer middleware); body: %s", rec.Code, rec.Body.String())
	}
	// 写端点同样不自行鉴权（由外层统一保护）。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/"+itoa64(f.accountID)+"/billing-resume", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct POST without Authorization status = %d, want 200 (auth is outer middleware); body: %s", rec.Code, rec.Body.String())
	}
}

func TestWorkersDisabledEnabledFlag(t *testing.T) {
	f := newAPIFixture(t)
	mux := f.mount(false)
	rec := f.do(mux, http.MethodGet, "/api/v1/admin/billing-sync", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /billing-sync status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var sync domain.BillingSync
	if err := json.Unmarshal(rec.Body.Bytes(), &sync); err != nil {
		t.Fatalf("decode billing-sync: %v", err)
	}
	if sync.Enabled {
		t.Errorf("enabled = true, want false when workers disabled")
	}
	if len(sync.Scopes) != 1 {
		t.Errorf("scopes = %d, want 1 (data still readable)", len(sync.Scopes))
	}
}

// TestResumeEndpoint：只清 paused，保留 cooldown；返回 {accountId, resumed:true, paused:false}。
func TestResumeEndpoint(t *testing.T) {
	f := newAPIFixture(t)
	mux := f.mount(true)

	rec := f.do(mux, http.MethodPost, "/api/v1/admin/accounts/"+itoa64(f.accountID)+"/billing-resume", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST billing-resume status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var result domain.BillingResumeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode resume result: %v", err)
	}
	if result.AccountID != f.accountID || !result.Resumed || result.Paused {
		t.Errorf("resume result = %+v, want {accountId, resumed:true, paused:false}", result)
	}
	// paused 已清，cooldown 保留。
	var paused int
	var cooldown string
	if err := f.raw.QueryRow(`SELECT paused, cooldown FROM billing_gates WHERE scope=?`, "account:"+itoa64(f.accountID)).Scan(&paused, &cooldown); err != nil {
		t.Fatalf("read gate: %v", err)
	}
	if paused != 0 {
		t.Errorf("gate paused = %d, want 0", paused)
	}
	if cooldown == "" {
		t.Errorf("gate cooldown cleared, want preserved")
	}
	// 再查 scopes：paused=false，cooldownUntil 仍在。
	scopesRec := f.do(mux, http.MethodGet, "/api/v1/admin/accounts/"+itoa64(f.accountID)+"/billing-scopes", "")
	var scopes domain.BillingAccountScopes
	if err := json.Unmarshal(scopesRec.Body.Bytes(), &scopes); err != nil {
		t.Fatalf("decode scopes: %v", err)
	}
	if scopes.Paused || scopes.PausedReason != "" {
		t.Errorf("after resume paused/reason = %v/%q, want false/''", scopes.Paused, scopes.PausedReason)
	}
	if scopes.CooldownUntil == nil {
		t.Errorf("after resume cooldownUntil = nil, want preserved")
	}
	if len(scopes.Scopes) != 1 || scopes.Scopes[0].Paused {
		t.Errorf("after resume scopes = %+v, want one unpaused scope", scopes.Scopes)
	}
	// 幂等：再次恢复仍 200。
	rec = f.do(mux, http.MethodPost, "/api/v1/admin/accounts/"+itoa64(f.accountID)+"/billing-resume", "")
	if rec.Code != http.StatusOK {
		t.Errorf("second POST billing-resume status = %d, want 200", rec.Code)
	}
}

// TestBillingOptionsEndpoint：页大小校验、值变化时重置任务、幂等不重复重置。
func TestBillingOptionsEndpoint(t *testing.T) {
	f := newAPIFixture(t)
	mux := f.mount(true)
	accountPath := "/api/v1/admin/accounts/" + itoa64(f.accountID) + "/billing-options"

	type taskState struct {
		page, pageSize, total, cursorVersion int
		headID                               int64
	}
	readTask := func() taskState {
		var s taskState
		if err := f.raw.QueryRow(`SELECT page, page_size, total, cursor_version, head_id FROM billing_tasks WHERE account_id=? AND model=? AND day=?`,
			f.accountID, "deepseek-v4-pro", f.today).Scan(&s.page, &s.pageSize, &s.total, &s.cursorVersion, &s.headID); err != nil {
			t.Fatalf("read task: %v", err)
		}
		return s
	}
	before := readTask()
	if before.page != 2 || before.pageSize != 20 || before.total != 10 || before.cursorVersion != 1 || before.headID != 3 {
		t.Fatalf("task before = %+v, want page 2 size 20 total 10 cursor 1 head 3", before)
	}

	// 20 → 50：值变化 → 任务重置并更新 page_size。
	rec := f.do(mux, http.MethodPut, accountPath, `{"pageSize":50}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT billing-options status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var result domain.BillingOptionsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode options result: %v", err)
	}
	if result.AccountID != f.accountID || result.PageSize != 50 {
		t.Errorf("options result = %+v, want accountId + pageSize 50", result)
	}
	after := readTask()
	if after.page != 1 || after.total != -1 || after.headID != 0 || after.pageSize != 50 || after.cursorVersion != 2 {
		t.Errorf("task after change = %+v, want page 1 total -1 head 0 size 50 cursor 2", after)
	}
	// GET billing-scopes 反映 options.pageSize=50。
	scopesRec := f.do(mux, http.MethodGet, "/api/v1/admin/accounts/"+itoa64(f.accountID)+"/billing-scopes", "")
	var scopes domain.BillingAccountScopes
	if err := json.Unmarshal(scopesRec.Body.Bytes(), &scopes); err != nil {
		t.Fatalf("decode scopes: %v", err)
	}
	if scopes.Options.PageSize != 50 {
		t.Errorf("options.pageSize = %d, want 50", scopes.Options.PageSize)
	}
	if len(scopes.Scopes) != 1 || scopes.Scopes[0].PageSize != 50 {
		t.Errorf("scope pageSize = %+v, want 50", scopes.Scopes)
	}

	// 50 → 50：值未变 → 幂等，不再重置游标。
	rec = f.do(mux, http.MethodPut, accountPath, `{"pageSize":50}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT same pageSize status = %d; body: %s", rec.Code, rec.Body.String())
	}
	same := readTask()
	if same.cursorVersion != 2 || same.page != 1 || same.pageSize != 50 {
		t.Errorf("task after same-value PUT = %+v, want unchanged (cursor 2)", same)
	}

	// 50 → 100：再变一次 → 重置并更新。
	rec = f.do(mux, http.MethodPut, accountPath, `{"pageSize":100}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT pageSize 100 status = %d; body: %s", rec.Code, rec.Body.String())
	}
	next := readTask()
	if next.page != 1 || next.total != -1 || next.headID != 0 || next.pageSize != 100 || next.cursorVersion != 3 {
		t.Errorf("task after 100 = %+v, want page 1 total -1 head 0 size 100 cursor 3", next)
	}

	// 非法值不写库、不重置任务。
	rec = f.do(mux, http.MethodPut, accountPath, `{"pageSize":30}`)
	decodeAPIError(t, rec, http.StatusBadRequest, domain.CodeInvalidPageSize)
	unchanged := readTask()
	if unchanged.cursorVersion != 3 || unchanged.pageSize != 100 {
		t.Errorf("task changed by invalid PUT = %+v, want unchanged", unchanged)
	}
}

// TestReadEndpointsDoNotWriteBillingReads：所有 GET 端点都不增加 billing_reads（FR-BILL-020）。
func TestReadEndpointsDoNotWriteBillingReads(t *testing.T) {
	f := newAPIFixture(t)
	mux := f.mount(true)
	// 预置 1 条历史读取记录。
	f.exec(`INSERT INTO billing_reads(origin,account_id,at) VALUES(?,?,?)`,
		"https://up.example.com", f.accountID, persistence.FormatTime(f.now.Add(-time.Hour)))

	countReads := func() int {
		var n int
		if err := f.raw.QueryRow(`SELECT COUNT(*) FROM billing_reads`).Scan(&n); err != nil {
			t.Fatalf("count billing_reads: %v", err)
		}
		return n
	}
	before := countReads()
	if before != 1 {
		t.Fatalf("billing_reads before = %d, want 1", before)
	}
	targets := []string{
		"/api/v1/admin/consumption?" + f.windowQuery(),
		"/api/v1/admin/consumption/records?" + f.windowQuery(),
		"/api/v1/admin/pricing?" + f.windowQuery(),
		"/api/v1/admin/pricing/records?" + f.windowQuery(),
		"/api/v1/admin/pricing/series?model=deepseek-v4-pro&" + f.windowQuery(),
		"/api/v1/admin/cache?" + f.windowQuery(),
		"/api/v1/admin/cache/trend?" + f.windowQuery(),
		"/api/v1/admin/billing-sync",
		"/api/v1/admin/accounts/" + itoa64(f.accountID) + "/billing-scopes",
	}
	for _, target := range targets {
		rec := f.do(mux, http.MethodGet, target, "")
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d; body: %s", target, rec.Code, rec.Body.String())
		}
	}
	if after := countReads(); after != before {
		t.Errorf("billing_reads changed by read endpoints: %d → %d", before, after)
	}
}
