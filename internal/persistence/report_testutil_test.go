package persistence

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// 报表测试共用夹具（只在本包测试使用；命名统一 rpt 前缀避免与采集侧测试冲突）。

type reportFixture struct {
	t     *testing.T
	store *Store
	now   time.Time
	loc   *time.Location
	// channelSeq 让测试里的路由名唯一（routes.name UNIQUE）。
	channelSeq int
}

func newReportFixture(t *testing.T) *reportFixture {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	store, err := Open(filepath.Join(t.TempDir(), "report.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &reportFixture{
		t: t, store: store, loc: loc,
		now: time.Date(2026, 12, 15, 9, 0, 0, 0, loc), // 业务今日 2026-12-15 09:00 +08
	}
}

func (f *reportFixture) exec(query string, args ...any) int64 {
	f.t.Helper()
	res, err := f.store.db.ExecContext(context.Background(), query, args...)
	if err != nil {
		f.t.Fatalf("exec %q: %v", query, err)
	}
	id, _ := res.LastInsertId()
	return id
}

type reportSeed struct {
	siteID, accountID, tokenID, keyID         int64
	siteName, accountName, tokenName, keyName string
	siteBaseURL                               string
}

func (f *reportFixture) seedDefault() reportSeed {
	return f.seedNamed("Demo Site", "Main Account", "Primary Key", "demo-key")
}

func (f *reportFixture) seedNamed(siteName, accountName, tokenName, keyName string) reportSeed {
	f.t.Helper()
	return f.seedWithBase("https://up.example.com", siteName, accountName, tokenName, keyName)
}

func (f *reportFixture) seedWithBase(baseURL, siteName, accountName, tokenName, keyName string) reportSeed {
	f.t.Helper()
	siteID := f.exec(`INSERT INTO sites(name,platform,base_url,enabled,options,created_at) VALUES(?,?,?,1,'{}',?)`,
		siteName, domain.PlatformSub2API, baseURL, FormatTime(f.now))
	accountID := f.exec(`INSERT INTO accounts(site_id,name,credential,enabled,created_at) VALUES(?,?,?,1,?)`,
		siteID, accountName, "enc", FormatTime(f.now))
	tokenID := f.exec(`INSERT INTO account_tokens(account_id,name,credential,enabled,is_default,created_at) VALUES(?,?,?,1,1,?)`,
		accountID, tokenName, "enc", FormatTime(f.now))
	policy, _ := json.Marshal(map[string]any{"name": keyName, "prefix": "sk-" + keyName})
	keyID := f.exec(`INSERT INTO downstream_keys(key_hash,policy,created_at) VALUES(?,?,?)`,
		"hash-"+siteName+"-"+accountName+"-"+tokenName+"-"+keyName, string(policy), FormatTime(f.now))
	return reportSeed{
		siteID: siteID, accountID: accountID, tokenID: tokenID, keyID: keyID,
		siteName: siteName, accountName: accountName, tokenName: tokenName, keyName: keyName,
		siteBaseURL: baseURL,
	}
}

// newRequest 建一条下游请求（可关联分发 Key；keyID=0 表示无 Key）。返回 request_id。
func (f *reportFixture) newRequest(keyID int64) int64 {
	f.t.Helper()
	return f.exec(`INSERT INTO proxy_requests(key_id, route_id, started_at, status, data) VALUES(?,NULL,?, 'succeeded', '{}')`,
		nullableID(keyID), FormatTime(f.now))
}

type rptBillingRow struct {
	requestID int64
	sequence  int
	accountID int64
	siteID    int64
	tokenID   int64
	model     string
	day       string
	status    string
	queuedAt  string
	startedAt string
	matchedAt string
	billing   domain.UpstreamBilling
}

func (f *reportFixture) insertBilling(row rptBillingRow) {
	f.t.Helper()
	if row.sequence == 0 {
		row.sequence = 1
	}
	if row.queuedAt == "" {
		row.queuedAt = FormatTime(f.now)
	}
	if row.startedAt == "" {
		row.startedAt = row.queuedAt
	}
	var matched any
	if row.matchedAt != "" {
		matched = row.matchedAt
	}
	f.exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,token_id,origin,upstream_id,model,day,queued_at,started_at,status,billing,matched_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		row.requestID, row.sequence, row.accountID, row.siteID, row.tokenID,
		"https://up.example.com", "client:x", row.model, row.day,
		row.queuedAt, row.startedAt, row.status, jsonString(row.billing), matched)
}

type rptProbeRow struct {
	tokenID                              int64
	accountID                            int64
	model                                string
	at                                   string
	costUSD                              *string
	rateMultiplier                       *string
	costSource                           string
	input, output, cacheRead, cacheWrite *int64
}

func (f *reportFixture) insertProbe(row rptProbeRow) {
	f.t.Helper()
	f.exec(`INSERT INTO model_pool_probe_events(token_id,model,protocol,tier,status,http_status,duration_ms,at,account_id,external_id,cost_usd,rate_multiplier,cost_source,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens)
		VALUES(?,?,?,?,?,200,10,?,?,?,?,?,?,?,?,?,?)`,
		row.tokenID, row.model, domain.ProtocolChat, "basic", domain.ProbePassed, row.at, row.accountID, "ext-1",
		rptNullStr(row.costUSD), rptNullStr(row.rateMultiplier), row.costSource,
		rptNullI64(row.input), rptNullI64(row.output), rptNullI64(row.cacheRead), rptNullI64(row.cacheWrite))
}

func (f *reportFixture) insertTask(accountID int64, model, day string, page, pageSize, total, scanCount int, headID int64, nextAt, lastAt, lastError string, approximate bool) {
	f.t.Helper()
	f.exec(`INSERT INTO billing_tasks(account_id,model,day,page,page_size,total,head_time,head_id,scan_count,next_at,last_at,last_error,approximate,active_until,cursor_version)
		VALUES(?,?,?,?,?,?,'',?,?,?,?,?,?,'',1)`,
		accountID, model, day, page, pageSize, total, headID, scanCount, nextAt, lastAt, lastError, boolInt(approximate))
}

func (f *reportFixture) insertGate(scope, nextAt, cooldown string, paused bool, lastError string, failures int) {
	f.t.Helper()
	f.exec(`INSERT INTO billing_gates(scope,next_at,cooldown,paused,last_error,failures) VALUES(?,?,?,?,?,?)
		ON CONFLICT(scope) DO UPDATE SET next_at=excluded.next_at, cooldown=excluded.cooldown, paused=excluded.paused, last_error=excluded.last_error, failures=excluded.failures`,
		scope, nextAt, cooldown, boolInt(paused), lastError, failures)
}

func (f *reportFixture) insertOptions(accountID int64, pageSize int) {
	f.t.Helper()
	f.exec(`INSERT INTO billing_options(account_id,page_size) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET page_size=excluded.page_size`, accountID, pageSize)
}

func (f *reportFixture) insertChannel(tokenID int64, upstreamModel string, settings domain.ChannelGatewaySettings) {
	f.t.Helper()
	f.channelSeq++
	routeID := f.exec(`INSERT INTO routes(name,strategy,enabled,created_at) VALUES(?,?,1,?)`,
		"route-"+upstreamModel+"-"+itoa(tokenID)+"-"+itoa(int64(f.channelSeq)), domain.StrategyPriority, FormatTime(f.now))
	f.exec(`INSERT INTO route_channels(route_id,token_id,upstream_model,priority,enabled,settings) VALUES(?,?,?,0,1,?)`,
		routeID, tokenID, upstreamModel, jsonString(settings))
}

func (f *reportFixture) billingReadsCount() int {
	f.t.Helper()
	var n int
	if err := f.store.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM billing_reads`).Scan(&n); err != nil {
		f.t.Fatalf("count billing_reads: %v", err)
	}
	return n
}

// ----------------------------- 指针小工具 -----------------------------

func rptStr(v string) *string { return &v }
func rptI64(v int64) *int64   { return &v }
func rptBool(v bool) *bool    { return &v }

func rptNullStr(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func rptNullI64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// rptMatchedBilling 构造一条完整的已对账金额（四段 + 总额 + 倍率 + token）。
// 空字符串表示该字段未知（nil）。
func rptMatchedBilling(actual, listed, in, out, cacheRead, cacheCreation, rate, inTok, outTok, cacheReadTok, cacheCreationTok string) domain.UpstreamBilling {
	return domain.UpstreamBilling{
		ActualCostUSD:        rptStrOrNil(actual),
		ListedCostUSD:        rptStrOrNil(listed),
		InputCostUSD:         rptStrOrNil(in),
		OutputCostUSD:        rptStrOrNil(out),
		CacheReadCostUSD:     rptStrOrNil(cacheRead),
		CacheCreationCostUSD: rptStrOrNil(cacheCreation),
		RateMultiplier:       rptStrOrNil(rate),
		InputTokens:          rptIntOrNil(inTok),
		OutputTokens:         rptIntOrNil(outTok),
		CacheReadTokens:      rptIntOrNil(cacheReadTok),
		CacheCreationTokens:  rptIntOrNil(cacheCreationTok),
		CostSource:           domain.CostSourceActual,
		CostCheck:            domain.CostCheckOK,
	}
}

func rptStrOrNil(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func rptIntOrNil(v string) *int64 {
	if v == "" {
		return nil
	}
	var n int64
	for _, c := range v {
		if c < '0' || c > '9' {
			return nil
		}
		n = n*10 + int64(c-'0')
	}
	return &n
}
