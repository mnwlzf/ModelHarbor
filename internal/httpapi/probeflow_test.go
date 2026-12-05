package httpapi

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
)

// The probe history tables are owned by the scheduling group and may not exist
// in this build, so the contract DDL is provisioned here verbatim (§3). The
// endpoints must behave identically before and after that group lands, and these
// tests are the proof: they run against whatever shape the database has.
func ensureProbeFlowSchema(t *testing.T, store *persistence.Store) {
	t.Helper()
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS model_pool_probe_events(
			id INTEGER PRIMARY KEY,site_id INTEGER NOT NULL DEFAULT 0,account_id INTEGER NOT NULL DEFAULT 0,
			token_id INTEGER NOT NULL,model TEXT NOT NULL DEFAULT '',upstream_protocol TEXT NOT NULL DEFAULT '',
			client_protocol TEXT NOT NULL DEFAULT '',feature TEXT NOT NULL DEFAULT '',tier TEXT NOT NULL DEFAULT '',
			started_at INTEGER NOT NULL DEFAULT 0,finished_at INTEGER NOT NULL DEFAULT 0,status TEXT NOT NULL DEFAULT '',
			http_status INTEGER NOT NULL DEFAULT 0,error_code TEXT NOT NULL DEFAULT '',failure_class TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,request_bytes INTEGER NOT NULL DEFAULT 0,
			response_bytes INTEGER NOT NULL DEFAULT 0,state_before TEXT NOT NULL DEFAULT '',
			state_after TEXT NOT NULL DEFAULT '',detail TEXT NOT NULL DEFAULT '',visit_id INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS model_pool_probe_decisions(
			id INTEGER PRIMARY KEY,site_id INTEGER NOT NULL DEFAULT 0,account_id INTEGER NOT NULL DEFAULT 0,
			token_id INTEGER NOT NULL,at INTEGER NOT NULL DEFAULT 0,decision TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',tier TEXT NOT NULL DEFAULT '',queue_len INTEGER NOT NULL DEFAULT 0,
			discovery_used INTEGER NOT NULL DEFAULT 0,revalidation_used INTEGER NOT NULL DEFAULT 0,
			next_action_at INTEGER NOT NULL DEFAULT 0)`,
	} {
		_, err := store.DB.Exec(statement)
		require.NoError(t, err)
	}
}

type probeFlowSeed struct {
	site    int64
	account int64
	token   int64
}

func seedProbeFlowKey(t *testing.T, store *persistence.Store, name string) probeFlowSeed {
	t.Helper()
	ctx := t.Context()
	site, err := store.CreateSite(ctx, domain.Site{Name: name + "-site", Platform: "sub2api", BaseURL: "http://localhost:1", Enabled: true})
	require.NoError(t, err)
	account, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: name + "-account", Enabled: true}, "")
	require.NoError(t, err)
	token, err := store.CreateAccountToken(ctx, account, name+"-key", "never-contact", true)
	require.NoError(t, err)
	return probeFlowSeed{site: site, account: account, token: token}
}

func insertProbeFlowDecision(t *testing.T, store *persistence.Store, seed probeFlowSeed, at int64, decision, reason, tier string, queue int) {
	t.Helper()
	_, err := store.DB.Exec(`INSERT INTO model_pool_probe_decisions(site_id,account_id,token_id,at,decision,reason,tier,queue_len,discovery_used,revalidation_used,next_action_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, seed.site, seed.account, seed.token, at, decision, reason, tier, queue, 0, 0, at+60)
	require.NoError(t, err)
}

func insertProbeFlowEvent(t *testing.T, store *persistence.Store, seed probeFlowSeed, at int64, model, status, failureClass, errorCode string, httpStatus int, detail string) int64 {
	t.Helper()
	res, err := store.DB.Exec(`INSERT INTO model_pool_probe_events(site_id,account_id,token_id,model,upstream_protocol,client_protocol,feature,tier,
		started_at,finished_at,status,http_status,error_code,failure_class,duration_ms,request_bytes,response_bytes,state_before,state_after,detail,visit_id)
		VALUES(?,?,?,?,'chat','chat','basic','revalidation',?,?,?,?,?,?,820,10,20,'pending','passed',?,0)`,
		seed.site, seed.account, seed.token, model, at, at+1, status, httpStatus, errorCode, failureClass, detail)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// rawJSONKeys asserts the field names the frontend reads exist, without caring
// about their values: a missing field breaks the page the same way a wrong type
// does, and the contract fixes both.
func rawJSONKeys(t *testing.T, raw []byte, keys ...string) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields), string(raw))
	for _, key := range keys {
		_, ok := fields[key]
		require.True(t, ok, "missing field %q in %s", key, string(raw))
	}
	return fields
}

func TestProbeFlowEmptyDatabaseReturnsEmptyArrays(t *testing.T) {
	h, _ := handler(t)
	for _, path := range []string{
		"/api/v1/admin/probe-flow/overview",
		"/api/v1/admin/probe-flow/matrix",
		"/api/v1/admin/probe-flow/timeline",
	} {
		w := request(h, "GET", path, "", true)
		require.EqualValues(t, 200, w.Code, "%s %v %v", path, w.Code, w.Body.String())
		// An empty page must be a list, never null: the frontend maps over these
		// arrays directly.
		require.NotContains(t, w.Body.String(), "null", "%s %v", path, w.Body.String())
	}
	w := request(h, "GET", "/api/v1/admin/probe-flow/overview", "", true)
	require.Contains(t, w.Body.String(), `"keys":[]`)
	w = request(h, "GET", "/api/v1/admin/probe-flow/matrix", "", true)
	require.Contains(t, w.Body.String(), `"models":[]`)
	require.Contains(t, w.Body.String(), `"accounts":[]`)
	require.Contains(t, w.Body.String(), `"cells":[]`)
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline", "", true)
	require.Contains(t, w.Body.String(), `"items":[]`)
	// Export still answers with a header-only CSV, not an error.
	w = request(h, "GET", "/api/v1/admin/probe-flow/export", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "text/csv"), w.Header().Get("Content-Type"))
	// An unknown event is a 404 rather than an empty object.
	w = request(h, "GET", "/api/v1/admin/probe-flow/events/1", "", true)
	require.EqualValues(t, 404, w.Code, w.Body.String())
}

func TestProbeFlowOverviewCarriesContractFieldsAndChineseTier(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "overview")
	now := time.Now()
	_, err := store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
		VALUES(?,'gpt-5.6','chat','pending',0,0,0,'','','')`, seed.token)
	require.NoError(t, err)
	w := request(h, "GET", "/api/v1/admin/probe-flow/overview", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	fields := rawJSONKeys(t, w.Body.Bytes(), "generatedAt", "keys")
	require.NotEqualValues(t, "null", string(fields["keys"]))
	var view struct {
		Keys []map[string]json.RawMessage `json:"keys"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
	require.Len(t, view.Keys, 1)
	key := view.Keys[0]
	for _, name := range []string{"siteId", "siteName", "accountId", "accountName", "tokenId", "tokenName",
		"tier", "tierText", "queueLen", "overdueCount", "discoveryUsed", "discoveryLimit", "revalidationToday",
		"ratePerMinute", "rateUsedLastMinute", "blockedBy", "blockedByText", "nextActionAt", "lastEventAt",
		"okLastHour", "accountFailedLastHour", "modelFailedLastHour"} {
		require.Contains(t, key, name, "overview key lost %q: %v", name, key)
	}
	var tier, tierText, blockedByText string
	var queueLen int
	require.NoError(t, json.Unmarshal(key["tier"], &tier))
	require.NoError(t, json.Unmarshal(key["tierText"], &tierText))
	require.NoError(t, json.Unmarshal(key["blockedByText"], &blockedByText))
	require.NoError(t, json.Unmarshal(key["queueLen"], &queueLen))
	require.EqualValues(t, "bootstrap", tier, "%v", view.Keys)
	require.EqualValues(t, "首屏预热", tierText, "%v", view.Keys)
	require.EqualValues(t, 1, queueLen, "an unscheduled probe row is queued for its first probe")
	require.EqualValues(t, "", blockedByText)

	// The latest skipped decision is the only thing allowed to explain a block.
	insertProbeFlowDecision(t, store, seed, now.Unix()-30, "skipped", "budget_rate", "revalidation", 3)
	w = request(h, "GET", "/api/v1/admin/probe-flow/overview", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var blocked struct {
		Keys []struct {
			Tier          string `json:"tier"`
			TierText      string `json:"tierText"`
			BlockedBy     string `json:"blockedBy"`
			BlockedByText string `json:"blockedByText"`
			NextActionAt  string `json:"nextActionAt"`
		} `json:"keys"`
	}
	// Numbers arrive as json.Number above only when a decoder is configured for
	// it; re-decode with the typed struct for the rest of the assertions.
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &blocked))
	require.Len(t, blocked.Keys, 1)
	require.EqualValues(t, "revalidation", blocked.Keys[0].Tier)
	require.EqualValues(t, "定期复审", blocked.Keys[0].TierText)
	require.EqualValues(t, "budget_rate", blocked.Keys[0].BlockedBy)
	require.EqualValues(t, "同站点速率上限，已排队", blocked.Keys[0].BlockedByText)
	require.NotEqualValues(t, "", blocked.Keys[0].NextActionAt)
	_, err = time.Parse(time.RFC3339, blocked.Keys[0].NextActionAt)
	require.NoError(t, err, "nextActionAt must be RFC3339: %q", blocked.Keys[0].NextActionAt)

	// A reservation means the key is working: no reason may leak as a blocker.
	insertProbeFlowDecision(t, store, seed, now.Unix(), "reserved_probe", "", "revalidation", 2)
	w = request(h, "GET", "/api/v1/admin/probe-flow/overview", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &blocked))
	require.EqualValues(t, "", blocked.Keys[0].BlockedBy)
	require.EqualValues(t, "", blocked.Keys[0].BlockedByText)
}

func TestProbeFlowTimelineMergesEventsAndDecisions(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "timeline")
	now := time.Now()
	insertProbeFlowEvent(t, store, seed, now.Unix()-120, "gpt-5.6", "passed", "none", "", 200, `{"request":{"stream":true}}`)
	insertProbeFlowDecision(t, store, seed, now.Unix()-60, "skipped", "budget_rate", "revalidation", 3)
	w := request(h, "GET", "/api/v1/admin/probe-flow/timeline", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 2, w.Body.String())
	for _, item := range page.Items {
		for _, name := range []string{"kind", "at", "tokenId", "tokenName", "model", "tier", "tierText", "status",
			"statusText", "httpStatus", "failureClass", "failureClassText", "errorCode", "durationMs",
			"decision", "reason", "reasonText", "queueLen", "id"} {
			require.Contains(t, item, name, "timeline item lost %q: %v", name, item)
		}
		var kind string
		require.NoError(t, json.Unmarshal(item["kind"], &kind))
		require.Contains(t, []string{"event", "decision"}, kind, "%v", item)
	}
	// Newest first, and the decision is newer than the event here.
	var first, second string
	require.NoError(t, json.Unmarshal(page.Items[0]["kind"], &first))
	require.NoError(t, json.Unmarshal(page.Items[1]["kind"], &second))
	require.EqualValues(t, "decision", first)
	require.EqualValues(t, "event", second)
	decision := page.Items[0]
	require.EqualValues(t, "同站点速率上限，已排队", rawString(t, decision["reasonText"]))
	require.EqualValues(t, "budget_rate", rawString(t, decision["reason"]))
	require.EqualValues(t, "定期复审", rawString(t, decision["tierText"]))
	event := page.Items[1]
	require.EqualValues(t, "通过", rawString(t, event["statusText"]))
	require.EqualValues(t, "无异常", rawString(t, event["failureClassText"]))
	// Filters that carrry the model/status/class cannot match a decision row.
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline?model=gpt-5.6", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 1, w.Body.String())
	require.EqualValues(t, "event", rawString(t, page.Items[0]["kind"]))
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline?tokenId="+strconv.FormatInt(seed.token, 10)+"&status=passed", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 1, w.Body.String())
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline?tokenId=9999", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 0, w.Body.String())
}

func rawString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var value string
	require.NoError(t, json.Unmarshal(raw, &value), string(raw))
	return value
}

func TestProbeFlowRejectsInvalidParameters(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	for _, item := range []struct {
		query string
		code  string
	}{
		{"?from=abc", "invalid_time"},
		{"?to=2026-12-06", "invalid_time"},
		{"?limit=abc", "invalid_limit"},
		{"?limit=0", "invalid_limit"},
		{"?limit=-3", "invalid_limit"},
		{"?status=pending", "invalid_status"},
		{"?failureClass=gateway", "invalid_failure_class"},
		{"?siteId=abc", "invalid_id"},
		{"?accountId=0", "invalid_id"},
		{"/matrix?siteId=abc", "invalid_id"},
		{"/matrix?limit=0", "invalid_limit"},
	} {
		path := "/api/v1/admin/probe-flow/timeline"
		if strings.HasPrefix(item.query, "/matrix") {
			path = "/api/v1/admin/probe-flow" + item.query
			item.query = ""
		}
		w := request(h, "GET", path+item.query, "", true)
		require.EqualValues(t, 400, w.Code, "%s %v %v", path+item.query, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), item.code, "%s %v", path+item.query, w.Body.String())
	}
	// A well-formed window is accepted, including an upper bound only.
	for _, query := range []string{"?from=2026-12-06T00:00:00%2B08:00", "?to=2026-12-06T00:00:00Z", "?limit=1000"} {
		w := request(h, "GET", "/api/v1/admin/probe-flow/timeline"+query, "", true)
		require.EqualValues(t, 200, w.Code, "%s %v %v", query, w.Code, w.Body.String())
	}
}

func TestProbeFlowLimitIsClampedInsteadOfRejected(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "clamp")
	base := time.Now().Add(-3 * time.Hour).Unix()
	tx, err := store.DB.Begin()
	require.NoError(t, err)
	for i := 0; i < probeFlowMaxLimit+5; i++ {
		_, err = tx.Exec(`INSERT INTO model_pool_probe_decisions(site_id,account_id,token_id,at,decision,reason,tier,queue_len,discovery_used,revalidation_used,next_action_at)
			VALUES(?,?,?,?,'skipped','not_due','revalidation',0,0,0,0)`, seed.site, seed.account, seed.token, base+int64(i))
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	w := request(h, "GET", "/api/v1/admin/probe-flow/timeline?limit=99999", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, probeFlowMaxLimit, "an oversized limit must clamp to %d, got %d", probeFlowMaxLimit, len(page.Items))
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline?limit=7", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 7)
	// The default window is the contract default, not every row.
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, probeFlowDefaultLimit)
}

func TestProbeFlowEventDetailReturnsEveryField(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "detail")
	detail := `{"request":{"stream":true,"tools":false},"upstreamError":"boom"}`
	id := insertProbeFlowEvent(t, store, seed, time.Now().Unix(), "gpt-5.6", "failed", "model", "upstream_request_rejected", 400, detail)
	w := request(h, "GET", "/api/v1/admin/probe-flow/events/"+strconv.FormatInt(id, 10), "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var view map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
	for _, name := range []string{"id", "siteId", "accountId", "tokenId", "tokenName", "model", "upstreamProtocol",
		"clientProtocol", "feature", "tier", "tierText", "startedAt", "finishedAt", "status", "statusText",
		"httpStatus", "errorCode", "failureClass", "failureClassText", "durationMs", "requestBytes",
		"responseBytes", "stateBefore", "stateAfter", "detail", "visitId"} {
		require.Contains(t, view, name, "event detail lost %q: %v", name, view)
	}
	require.EqualValues(t, detail, rawString(t, view["detail"]))
	require.EqualValues(t, "失败", rawString(t, view["statusText"]))
	require.EqualValues(t, "模型不可用", rawString(t, view["failureClassText"]))
	w = request(h, "GET", "/api/v1/admin/probe-flow/events/9999", "", true)
	require.EqualValues(t, 404, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "event_not_found")
	w = request(h, "GET", "/api/v1/admin/probe-flow/events/abc", "", true)
	require.EqualValues(t, 400, w.Code, w.Body.String())
}

func TestProbeFlowMatrixAggregatesCellState(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "matrix")
	now := time.Now()
	for _, name := range []string{"gpt-5.6", "deepseek-v4-pro", "qwen-max"} {
		_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,?,1,1)`, seed.token, name)
		require.NoError(t, err)
	}
	_, err := store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
		VALUES(?,'gpt-5.6','chat','passed',?,?,?, '', '', '')`, seed.token, now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(40*time.Minute).Unix())
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
		VALUES(?,'deepseek-v4-pro','chat','failed',?,0,?, 'upstream_request_rejected','','')`, seed.token, now.Add(-time.Minute).Unix(), now.Add(30*time.Minute).Unix())
	require.NoError(t, err)
	insertProbeFlowEvent(t, store, seed, now.Add(-time.Minute).Unix(), "deepseek-v4-pro", "failed", "model", "upstream_request_rejected", 400, "{}")
	w := request(h, "GET", "/api/v1/admin/probe-flow/matrix?siteId="+strconv.FormatInt(seed.site, 10), "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var view struct {
		Models   []string `json:"models"`
		Accounts []struct {
			AccountID int64   `json:"accountId"`
			Name      string  `json:"name"`
			TokenIDs  []int64 `json:"tokenIds"`
		} `json:"accounts"`
		Cells []struct {
			Model        string `json:"model"`
			AccountID    int64  `json:"accountId"`
			TokenID      int64  `json:"tokenId"`
			State        string `json:"state"`
			FailureClass string `json:"failureClass"`
			LastError    string `json:"lastError"`
			ErrorText    string `json:"errorText"`
			VerifiedAt   string `json:"verifiedAt"`
			DueAt        string `json:"dueAt"`
		} `json:"cells"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
	require.EqualValues(t, []string{"deepseek-v4-pro", "gpt-5.6", "qwen-max"}, view.Models)
	require.Len(t, view.Accounts, 1)
	require.EqualValues(t, seed.account, view.Accounts[0].AccountID)
	require.EqualValues(t, []int64{seed.token}, view.Accounts[0].TokenIDs)
	require.Len(t, view.Cells, 3, w.Body.String())
	states := map[string]string{}
	texts := map[string]string{}
	for _, cell := range view.Cells {
		states[cell.Model] = cell.State
		texts[cell.Model] = cell.ErrorText
		require.EqualValues(t, seed.account, cell.AccountID)
		require.EqualValues(t, seed.token, cell.TokenID)
	}
	require.EqualValues(t, "ready", states["gpt-5.6"])
	require.EqualValues(t, "blocked", states["deepseek-v4-pro"])
	require.EqualValues(t, "上游拒绝该模型请求", texts["deepseek-v4-pro"])
	// A catalog model that was never probed still needs a cell: the page shows
	// "待验证", not a hole in the grid.
	require.EqualValues(t, "probe_required", states["qwen-max"])
	// A site filter that matches nothing yields empty arrays, not null.
	w = request(h, "GET", "/api/v1/admin/probe-flow/matrix?siteId=9999", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"models":[]`)
}

func TestProbeFlowExportIsCSVWithBOMAndChineseLabels(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "export")
	insertProbeFlowDecision(t, store, seed, time.Now().Unix(), "skipped", "budget_rate", "revalidation", 3)
	w := request(h, "GET", "/api/v1/admin/probe-flow/export", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "text/csv"), w.Header().Get("Content-Type"))
	body := w.Body.Bytes()
	require.GreaterOrEqual(t, len(body), 3, "empty CSV body")
	require.EqualValues(t, []byte{0xEF, 0xBB, 0xBF}, body[:3], "CSV must start with the UTF-8 BOM so Excel opens it correctly")
	text := string(body[3:])
	require.True(t, strings.HasPrefix(text, "时间,"), text)
	require.Contains(t, text, "同站点速率上限，已排队", text)
	require.Contains(t, text, "定期复审", text)
	require.NotContains(t, text, "budget_rate", "the export leaked an English enum: %s", text)
	require.NotContains(t, text, "revalidation", "the export leaked an English enum: %s", text)
	// Export honours the same filters as the timeline.
	w = request(h, "GET", "/api/v1/admin/probe-flow/export?from=abc", "", true)
	require.EqualValues(t, 400, w.Code, w.Body.String())
	w = request(h, "GET", "/api/v1/admin/probe-flow/export?model=not-present", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	rows := strings.Split(strings.TrimRight(string(w.Body.Bytes()[3:]), "\r\n"), "\n")
	require.Len(t, rows, 1, "a filtered export is header-only: %v", rows)
}

func TestProbeFlowRequiresAdminAuthentication(t *testing.T) {
	h, _ := handler(t)
	for _, path := range []string{
		"/api/v1/admin/probe-flow/overview",
		"/api/v1/admin/probe-flow/matrix",
		"/api/v1/admin/probe-flow/timeline",
		"/api/v1/admin/probe-flow/export",
		"/api/v1/admin/probe-flow/events/1",
	} {
		w := request(h, "GET", path, "", false)
		require.EqualValues(t, 401, w.Code, "%s %v", path, w.Code)
	}
}

// TestProbeFlowToleratesMissingHistoryTables is the compatibility guard for the
// parallel group split: the two history tables are created by another change, so
// the endpoints must answer from model_pool_probes alone until it lands.
func TestProbeFlowToleratesMissingHistoryTables(t *testing.T) {
	h, store := handler(t)
	seed := seedProbeFlowKey(t, store, "missing")
	now := time.Now()
	_, err := store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
		VALUES(?,'gpt-5.6','chat','failed',?,0,?, 'upstream_auth_rejected','','')`, seed.token, now.Unix(), now.Add(30*time.Minute).Unix())
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,'gpt-5.6',1,1)`, seed.token)
	require.NoError(t, err)
	w := request(h, "GET", "/api/v1/admin/probe-flow/overview", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var overview struct {
		Keys []struct {
			TokenID     int64  `json:"tokenId"`
			QueueLen    int    `json:"queueLen"`
			LastEventAt string `json:"lastEventAt"`
			OKLastHour  int    `json:"okLastHour"`
		} `json:"keys"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &overview))
	require.Len(t, overview.Keys, 1)
	require.EqualValues(t, seed.token, overview.Keys[0].TokenID)
	require.EqualValues(t, "", overview.Keys[0].LastEventAt, "no history table means no recorded event")
	require.EqualValues(t, 0, overview.Keys[0].OKLastHour)
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"items":[]`)
	// Without the event table the failure class is derived from the error code.
	w = request(h, "GET", "/api/v1/admin/probe-flow/matrix", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var matrix struct {
		Cells []struct {
			State        string `json:"state"`
			FailureClass string `json:"failureClass"`
			ErrorText    string `json:"errorText"`
		} `json:"cells"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &matrix))
	require.Len(t, matrix.Cells, 1, w.Body.String())
	require.EqualValues(t, "blocked", matrix.Cells[0].State)
	require.EqualValues(t, "account", matrix.Cells[0].FailureClass)
	require.EqualValues(t, "上游拒绝该凭证", matrix.Cells[0].ErrorText)
}

func TestProbeFlowTimelineWindowFiltersBothKinds(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "window")
	now := time.Now()
	insertProbeFlowEvent(t, store, seed, now.Add(-10*time.Hour).Unix(), "gpt-5.6", "passed", "none", "", 200, "{}")
	insertProbeFlowEvent(t, store, seed, now.Add(-time.Minute).Unix(), "gpt-5.6", "failed", "account", "upstream_rate_limited", 429, "{}")
	insertProbeFlowDecision(t, store, seed, now.Add(-time.Minute).Unix(), "skipped", "account_unavailable", "discovery", 1)
	from := url.QueryEscape(now.Add(-time.Hour).Format(time.RFC3339))
	w := request(h, "GET", "/api/v1/admin/probe-flow/timeline?from="+from, "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var page struct {
		Items []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 2, w.Body.String())
	// failureClass=account keeps events only: a decision cannot belong to a class.
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline?failureClass=account", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 1, w.Body.String())
	require.EqualValues(t, "event", page.Items[0].Kind)
	to := url.QueryEscape(now.Add(-5 * time.Hour).Format(time.RFC3339))
	w = request(h, "GET", "/api/v1/admin/probe-flow/timeline?to="+to, "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 1, w.Body.String())
	require.EqualValues(t, "event", page.Items[0].Kind)
}
