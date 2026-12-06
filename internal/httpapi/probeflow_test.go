package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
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

// enableProbeFlowPool gives a key the pool row the scheduler needs. The overview
// now names the switch that stops a key, so a test that expects "no blocker" has
// to create the configuration the scheduler would really read.
func enableProbeFlowPool(t *testing.T, store *persistence.Store, seed probeFlowSeed, mutate func(*domain.ModelPoolConfig)) {
	t.Helper()
	cfg := domain.ModelPoolConfig{Version: 1, Enabled: true, AutoProbe: true, Protocols: []string{"chat"}, Strategy: "balanced"}
	if mutate != nil {
		mutate(&cfg)
	}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO model_pool_config(token_id,version,config) VALUES(?,?,?)
		ON CONFLICT(token_id) DO UPDATE SET version=excluded.version,config=excluded.config`, seed.token, cfg.Version, string(raw))
	require.NoError(t, err)
}

// readyProbeFlowCell builds the only combination the matrix may paint green: an
// active catalog row, a pool configuration that selects the protocol, verified
// balance billing, and a passing probe bound to the key's current credential and
// endpoint. Every regression test below starts from this state and breaks exactly
// one of those facts.
func readyProbeFlowCell(t *testing.T, store *persistence.Store, seed probeFlowSeed, model string, now time.Time) {
	t.Helper()
	ctx := t.Context()
	var credential string
	require.NoError(t, store.DB.QueryRowContext(ctx, `SELECT credential FROM account_tokens WHERE id=?`, seed.token).Scan(&credential))
	snapshot, err := store.ProtocolSnapshot(ctx, seed.token)
	require.NoError(t, err)
	_, err = store.DB.ExecContext(ctx, `INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,?,1,1,0)
		ON CONFLICT(token_id,name) DO UPDATE SET enabled=1,available=1,manual_disabled=0`, seed.token, model)
	require.NoError(t, err)
	enableProbeFlowPool(t, store, seed, nil)
	settings, err := json.Marshal(domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "manual", ValidUntil: now.Add(24 * time.Hour).UTC().Format(time.RFC3339)})
	require.NoError(t, err)
	_, err = store.DB.ExecContext(ctx, `INSERT INTO token_gateway_settings(token_id,settings) VALUES(?,?)
		ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`, seed.token, string(settings))
	require.NoError(t, err)
	_, err = store.DB.ExecContext(ctx, `INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
		VALUES(?,?,'chat','passed',?,?,?,'',?,?)
		ON CONFLICT(token_id,model,protocol) DO UPDATE SET status='passed',tested_at=excluded.tested_at,valid_until=excluded.valid_until,
			next_at=excluded.next_at,error_code='',credential=excluded.credential,endpoint=excluded.endpoint`,
		seed.token, model, now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(40*time.Minute).Unix(), credential, snapshot.Endpoint)
	require.NoError(t, err)
}

// expireBilling leaves a passing probe with a stale billing snapshot, so the
// upstream-vs-billing precedence can be tested in isolation.
func expireBilling(t *testing.T, store *persistence.Store, seed probeFlowSeed, now time.Time) {
	t.Helper()
	settings, err := json.Marshal(domain.TokenGatewaySettings{BillingMode: "balance", BillingSource: "manual", ValidUntil: now.Add(-time.Hour).UTC().Format(time.RFC3339)})
	require.NoError(t, err)
	_, err = store.DB.Exec(`UPDATE token_gateway_settings SET settings=? WHERE token_id=?`, string(settings), seed.token)
	require.NoError(t, err)
}

type probeFlowMatrixCellView struct {
	Model        string `json:"model"`
	AccountID    int64  `json:"accountId"`
	TokenID      int64  `json:"tokenId"`
	State        string `json:"state"`
	FailureClass string `json:"failureClass"`
	LastError    string `json:"lastError"`
	ErrorText    string `json:"errorText"`
	VerifiedAt   string `json:"verifiedAt"`
	DueAt        string `json:"dueAt"`
}

type probeFlowMatrixResponse struct {
	Models   []string                  `json:"models"`
	Accounts []probeFlowAccountView    `json:"accounts"`
	Cells    []probeFlowMatrixCellView `json:"cells"`
}

func fetchProbeFlowMatrix(t *testing.T, h http.Handler, siteID int64) probeFlowMatrixResponse {
	t.Helper()
	path := "/api/v1/admin/probe-flow/matrix"
	if siteID > 0 {
		path += "?siteId=" + strconv.FormatInt(siteID, 10)
	}
	w := request(h, "GET", path, "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var view probeFlowMatrixResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view), w.Body.String())
	return view
}

func insertProbeFlowDecision(t *testing.T, store *persistence.Store, seed probeFlowSeed, at int64, decision, reason, tier string, queue int) {
	t.Helper()
	_, err := store.DB.Exec(`INSERT INTO model_pool_probe_decisions(site_id,account_id,token_id,at,decision,reason,tier,queue_len,discovery_used,revalidation_used,next_action_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, seed.site, seed.account, seed.token, at, decision, reason, tier, queue, 0, 0, at+60)
	require.NoError(t, err)
}

func insertProbeFlowEvent(t *testing.T, store *persistence.Store, seed probeFlowSeed, at int64, model, status, failureClass, errorCode string, httpStatus int, detail string) int64 {
	t.Helper()
	return insertProbeFlowAttempt(t, store, seed, at, model, "chat", "chat", "basic", status, failureClass, errorCode, httpStatus, detail)
}

// insertProbeFlowAttempt records one event for an explicit protocol and
// capability. The matrix must never let one protocol's or one capability's
// verdict describe another cell, so the regression tests need to place events
// on a specific (upstream protocol, feature) pair.
func insertProbeFlowAttempt(t *testing.T, store *persistence.Store, seed probeFlowSeed, at int64, model, upstream, client, feature, status, failureClass, errorCode string, httpStatus int, detail string) int64 {
	t.Helper()
	res, err := store.DB.Exec(`INSERT INTO model_pool_probe_events(site_id,account_id,token_id,model,upstream_protocol,client_protocol,feature,tier,
		started_at,finished_at,status,http_status,error_code,failure_class,duration_ms,request_bytes,response_bytes,state_before,state_after,detail,visit_id)
		VALUES(?,?,?,?,?,?,?,'revalidation',?,?,?,?,?,?,820,10,20,'pending','passed',?,0)`,
		seed.site, seed.account, seed.token, model, upstream, client, feature, at, at+1, status, httpStatus, errorCode, failureClass, detail)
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
	// The queue counts only probes the scheduler would pick, and the scheduler
	// joins the catalog row: a probe row without one is not work.
	enableProbeFlowPool(t, store, seed, nil)
	_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,'gpt-5.6',1,1)`, seed.token)
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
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

type probeFlowOverviewKey struct {
	TokenID            int64  `json:"tokenId"`
	SiteID             int64  `json:"siteId"`
	QueueLen           int    `json:"queueLen"`
	OverdueCount       int    `json:"overdueCount"`
	DiscoveryUsed      int    `json:"discoveryUsed"`
	RevalidationToday  int    `json:"revalidationToday"`
	RateUsedLastMinute int    `json:"rateUsedLastMinute"`
	BlockedBy          string `json:"blockedBy"`
	BlockedByText      string `json:"blockedByText"`
}

func fetchProbeFlowOverview(t *testing.T, h http.Handler) map[int64]probeFlowOverviewKey {
	t.Helper()
	w := request(h, "GET", "/api/v1/admin/probe-flow/overview", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	var view struct {
		Keys []probeFlowOverviewKey `json:"keys"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view), w.Body.String())
	out := make(map[int64]probeFlowOverviewKey, len(view.Keys))
	for _, key := range view.Keys {
		out[key.TokenID] = key
	}
	return out
}

// TestProbeFlowOverviewQueueCountsOnlyActionableProbes: the card used to count
// every probe row as "待办", so a key whose 20 models were all verified and not
// yet due reported "待办队列: 20" while its own decision said "暂无待办". Only an
// unverified row, a due row or an expired row is real work, and an excluded model
// is never work.
func TestProbeFlowOverviewQueueCountsOnlyActionableProbes(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "queue")
	now := time.Now()
	enableProbeFlowPool(t, store, seed, nil)
	insert := func(model, status string, tested, valid, next int64) {
		_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,?,1,1,0)`, seed.token, model)
		require.NoError(t, err)
		_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
			VALUES(?,?,'chat',?,?,?,?,'','','')`, seed.token, model, status, tested, valid, next)
		require.NoError(t, err)
	}
	for i := 0; i < 20; i++ {
		insert(fmt.Sprintf("healthy-%02d", i), "passed", now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(40*time.Minute).Unix())
	}
	insert("due-model", "passed", now.Add(-2*time.Hour).Unix(), now.Add(-time.Minute).Unix(), now.Add(-time.Minute).Unix())
	insert("fresh-model", "pending", 0, 0, 0)
	// An excluded model with a due probe must not inflate the queue.
	_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,'excluded-model',0,0,1)`, seed.token)
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
		VALUES(?,'excluded-model','chat','pending',0,0,0,'','','')`, seed.token)
	require.NoError(t, err)
	keys := fetchProbeFlowOverview(t, h)
	key, ok := keys[seed.token]
	require.True(t, ok)
	require.EqualValues(t, 2, key.QueueLen, "only the due row and the never-tested row are work: %+v", key)
	require.EqualValues(t, 1, key.OverdueCount)
}

// TestProbeFlowOverviewQueueIgnoresUnselectedProtocolsAndParkedRows: a row the
// scheduler skips (protocol not selected, non-text model) or that is parked in
// backoff (failed/retry with a future next_at) must not inflate the queue forever.
func TestProbeFlowOverviewQueueIgnoresUnselectedProtocolsAndParkedRows(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "queue-filters")
	now := time.Now()
	enableProbeFlowPool(t, store, seed, nil)
	insert := func(model, protocol, status string, tested, valid, next int64) {
		_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,?,1,1,0)`, seed.token, model)
		require.NoError(t, err)
		_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
			VALUES(?,?,?,?,?,?,?,'','','')`, seed.token, model, protocol, status, tested, valid, next)
		require.NoError(t, err)
	}
	// Not work: unselected protocol, non-text model, parked failure/retry.
	insert("unselected", "messages", "pending", 0, 0, 0)
	insert("gpt-image-1", "chat", "pending", 0, 0, 0)
	insert("parked-failed", "chat", "failed", now.Add(-time.Hour).Unix(), 0, now.Add(time.Hour).Unix())
	insert("backoff-retry", "chat", "retry", now.Add(-time.Hour).Unix(), 0, now.Add(time.Hour).Unix())
	insert("healthy", "chat", "passed", now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(40*time.Minute).Unix())
	// Work: a first probe, a due failure, a due retry and an expired pass.
	insert("fresh", "chat", "pending", 0, 0, 0)
	insert("due-failed", "chat", "failed", now.Add(-time.Hour).Unix(), 0, now.Add(-time.Minute).Unix())
	insert("due-retry", "chat", "retry", now.Add(-time.Hour).Unix(), 0, now.Add(-time.Minute).Unix())
	insert("expired-passed", "chat", "passed", now.Add(-2*time.Hour).Unix(), now.Add(-time.Minute).Unix(), now.Add(time.Hour).Unix())
	key := fetchProbeFlowOverview(t, h)[seed.token]
	require.EqualValues(t, 4, key.QueueLen, "only fresh, due-failed, due-retry and expired-passed are actionable: %+v", key)
	require.EqualValues(t, 2, key.OverdueCount, "only rows whose schedule already passed are overdue: %+v", key)
}

// TestProbeFlowOverviewRateCountsTheWholeOrigin: the probe rate is shared by every
// key on one origin (scheme://host), so a per-key count showed "0/2" while the
// origin was saturated and the scheduler queued the key behind its siblings.
func TestProbeFlowOverviewRateCountsTheWholeOrigin(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	first := seedProbeFlowKey(t, store, "origin-a")
	second, err := store.CreateAccountToken(t.Context(), first.account, "origin-a-key-2", "never-contact-2", false)
	require.NoError(t, err)
	otherSite, err := store.CreateSite(t.Context(), domain.Site{Name: "other-site", Platform: "sub2api", BaseURL: "http://localhost:2", Enabled: true})
	require.NoError(t, err)
	otherAccount, err := store.CreateAccount(t.Context(), domain.Account{SiteID: otherSite, Name: "other-account", Enabled: true}, "")
	require.NoError(t, err)
	otherToken, err := store.CreateAccountToken(t.Context(), otherAccount, "other-key", "never-contact-3", true)
	require.NoError(t, err)
	now := time.Now()
	for _, item := range []struct {
		token   int64
		origin  string
		count   int
		seconds int64
	}{
		{first.token, "http://localhost:1", 3, 30},
		{second, "http://localhost:1", 2, 20},
		{otherToken, "http://localhost:2", 5, 10},
	} {
		_, err = store.DB.Exec(`INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,?,?)`,
			item.token, item.origin, now.Unix()-item.seconds, "probe", item.count)
		require.NoError(t, err)
	}
	keys := fetchProbeFlowOverview(t, h)
	require.EqualValues(t, 5, keys[first.token].RateUsedLastMinute, "both keys of the origin share its budget")
	require.EqualValues(t, 5, keys[second].RateUsedLastMinute)
	require.EqualValues(t, 5, keys[otherToken].RateUsedLastMinute, "a different origin keeps its own budget")
}

// TestProbeFlowOverviewDiscoveryUsesUTCDayAndDiscoveryLane: the scheduler bounds
// the discovery quota by the UTC day and counts only the 'probe' lane. The page
// used the local day and mixed 'first_probe' in, so it reported a spend the
// scheduler never made.
func TestProbeFlowOverviewDiscoveryUsesUTCDayAndDiscoveryLane(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "quota")
	now := time.Now()
	enableProbeFlowPool(t, store, seed, nil)
	utcStart := now.UTC().Truncate(24 * time.Hour).Unix()
	visit := func(kind string, at int64, count int) {
		_, err := store.DB.Exec(`INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,?,?)`,
			seed.token, "http://localhost:1", at, kind, count)
		require.NoError(t, err)
	}
	visit("probe", utcStart+1, 2)
	visit("first_probe", utcStart+2, 5)
	visit("revalidation", utcStart+3, 3)
	visit("probe", utcStart-1, 7)
	keys := fetchProbeFlowOverview(t, h)
	key := keys[seed.token]
	require.EqualValues(t, 2, key.DiscoveryUsed, "only the discovery lane of the current UTC day counts")
	require.EqualValues(t, 3, key.RevalidationToday)
	localStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	if localStart != utcStart {
		// A local day that starts before the UTC day must not resurrect yesterday's
		// probes: the row at utcStart-1 sits inside the local day.
		require.EqualValues(t, 2, key.DiscoveryUsed)
	}
}

// TestProbeFlowOverviewKeepsTheRealBlocker: a stale decision row used to overwrite
// blockedBy="disabled" with "", so a switched-off key showed "当前阻塞: 无". The
// static switch must win, and the pool's own enabled/autoProbe flags count too.
func TestProbeFlowOverviewKeepsTheRealBlocker(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "blocker")
	now := time.Now()
	enableProbeFlowPool(t, store, seed, nil)
	insertProbeFlowDecision(t, store, seed, now.Unix(), "reserved_probe", "", "revalidation", 2)
	keys := fetchProbeFlowOverview(t, h)
	require.EqualValues(t, "", keys[seed.token].BlockedBy, "an active key keeps the reservation verdict")

	_, err := store.DB.Exec(`UPDATE account_tokens SET enabled=0 WHERE id=?`, seed.token)
	require.NoError(t, err)
	keys = fetchProbeFlowOverview(t, h)
	require.EqualValues(t, "disabled", keys[seed.token].BlockedBy)
	require.EqualValues(t, "站点/账号/Key 已停用", keys[seed.token].BlockedByText)

	_, err = store.DB.Exec(`UPDATE account_tokens SET enabled=1 WHERE id=?`, seed.token)
	require.NoError(t, err)
	enableProbeFlowPool(t, store, seed, func(cfg *domain.ModelPoolConfig) { cfg.Enabled = false })
	keys = fetchProbeFlowOverview(t, h)
	require.EqualValues(t, "pool_disabled", keys[seed.token].BlockedBy, "a disabled pool is a blocker even with a fresh reservation")
	require.EqualValues(t, "自动维护已关闭", keys[seed.token].BlockedByText)

	enableProbeFlowPool(t, store, seed, func(cfg *domain.ModelPoolConfig) { cfg.AutoProbe = false })
	keys = fetchProbeFlowOverview(t, h)
	require.EqualValues(t, "probe_disabled", keys[seed.token].BlockedBy)
	require.EqualValues(t, "真实探测未开启", keys[seed.token].BlockedByText)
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
	// The error code must travel inside detail as well: the page shows the code
	// next to the raw payload, and an operator copying one event would otherwise
	// lose the only machine-readable half.
	var stored map[string]any
	require.NoError(t, json.Unmarshal([]byte(rawString(t, view["detail"])), &stored))
	require.EqualValues(t, "upstream_request_rejected", stored["errorCode"])
	require.EqualValues(t, true, stored["request"].(map[string]any)["stream"], "existing detail fields must not change")
	require.EqualValues(t, "boom", stored["upstreamError"])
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
	readyProbeFlowCell(t, store, seed, "gpt-5.6", now)
	for _, name := range []string{"deepseek-v4-pro", "qwen-max"} {
		_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,?,1,1)`, seed.token, name)
		require.NoError(t, err)
	}
	// The failure must belong to the key's current credential and endpoint: a row
	// earned before a rotation is stale and now reads as probe_required instead of
	// a current red failure.
	var credential string
	require.NoError(t, store.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, seed.token).Scan(&credential))
	snapshot, err := store.ProtocolSnapshot(t.Context(), seed.token)
	require.NoError(t, err)
	_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
		VALUES(?,'deepseek-v4-pro','chat','failed',?,0,?, 'upstream_request_rejected',?,?)`, seed.token, now.Add(-time.Minute).Unix(), now.Add(30*time.Minute).Unix(), credential, snapshot.Endpoint)
	require.NoError(t, err)
	insertProbeFlowEvent(t, store, seed, now.Add(-time.Minute).Unix(), "deepseek-v4-pro", "failed", "model", "upstream_request_rejected", 400, "{}")
	view := fetchProbeFlowMatrix(t, h, seed.site)
	require.EqualValues(t, []string{"deepseek-v4-pro", "gpt-5.6", "qwen-max"}, view.Models)
	require.Len(t, view.Accounts, 1)
	require.EqualValues(t, seed.account, view.Accounts[0].AccountID)
	require.EqualValues(t, []int64{seed.token}, view.Accounts[0].TokenIDs)
	require.Len(t, view.Cells, 3, "%v", view.Cells)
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
	w := request(h, "GET", "/api/v1/admin/probe-flow/matrix?siteId=9999", "", true)
	require.EqualValues(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"models":[]`)
}

// TestProbeFlowMatrixKeepsEveryKeyOfOneAccount is the regression guard for the
// `break` that stopped after the first key of an account: the second key never
// appeared, so a working sibling was invisible and a broken first key made the
// whole account look broken.
func TestProbeFlowMatrixKeepsEveryKeyOfOneAccount(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "multikey")
	second, err := store.CreateAccountToken(t.Context(), seed.account, "multikey-key-2", "never-contact-2", false)
	require.NoError(t, err)
	now := time.Now()
	readyProbeFlowCell(t, store, seed, "gpt-5.6", now)
	readyProbeFlowCell(t, store, probeFlowSeed{site: seed.site, account: seed.account, token: second}, "gpt-5.6", now)
	view := fetchProbeFlowMatrix(t, h, seed.site)
	require.Len(t, view.Accounts, 1)
	require.EqualValues(t, []int64{seed.token, second}, view.Accounts[0].TokenIDs)
	require.EqualValues(t, []string{"gpt-5.6"}, view.Models)
	require.Len(t, view.Cells, 2, "%v", view.Cells)
	seen := map[int64]string{}
	for _, cell := range view.Cells {
		seen[cell.TokenID] = cell.State
	}
	require.EqualValues(t, "ready", seen[seed.token], "%v", view.Cells)
	require.EqualValues(t, "ready", seen[second], "%v", view.Cells)
}

// TestProbeFlowMatrixNeverMarksUnusableCombinationsReady covers the second half
// of the matrix contract: green means "this key can serve this model right now".
// A rotated credential, a changed endpoint, missing billing, an exhausted
// upstream balance, a subscription key, a cooldown or a switched-off pool all
// used to render as green because the cell only checked status+valid_until.
func TestProbeFlowMatrixNeverMarksUnusableCombinationsReady(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name      string
		mutate    func(t *testing.T, store *persistence.Store, seed probeFlowSeed)
		state     string
		errorCode string
		errorText string
	}{
		{
			name: "rotated credential",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				_, err := store.DB.Exec(`UPDATE account_tokens SET credential='rotated-key' WHERE id=?`, seed.token)
				require.NoError(t, err)
			},
			state: "probe_required",
		},
		{
			name: "changed endpoint",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				_, err := store.DB.Exec(`UPDATE sites SET base_url='http://moved.example:8443' WHERE id=?`, seed.site)
				require.NoError(t, err)
			},
			state: "probe_required",
		},
		{
			name: "expired billing",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				settings, err := json.Marshal(domain.TokenGatewaySettings{BillingMode: "balance", ValidUntil: now.Add(-time.Hour).UTC().Format(time.RFC3339)})
				require.NoError(t, err)
				_, err = store.DB.Exec(`UPDATE token_gateway_settings SET settings=? WHERE token_id=?`, string(settings), seed.token)
				require.NoError(t, err)
			},
			state:     "blocked",
			errorCode: "billing_required",
			errorText: "计费证据失效，请核验计费",
		},
		{
			name: "upstream balance exhausted",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				zero := 0.0
				snapshot, err := json.Marshal(domain.ManagementSnapshot{
					Profile:  domain.ManagementProfile{Status: "active", Balance: &zero},
					SyncedAt: now.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
				_, err = store.DB.Exec(`INSERT INTO account_management(account_id,settings,snapshot) VALUES(?,?,?)
					ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot`, seed.account, `{"autoSync":false,"intervalMinutes":30,"notes":""}`, string(snapshot))
				require.NoError(t, err)
			},
			state:     "blocked",
			errorCode: "upstream_balance_exhausted",
			errorText: "上游余额不足",
		},
		{
			name: "subscription key",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				group, upstream := int64(7), int64(4242)
				snapshot, err := json.Marshal(domain.ManagementSnapshot{
					Profile:  domain.ManagementProfile{Status: "active"},
					Groups:   []domain.ManagementGroup{{ID: group, Status: "active", SubscriptionType: "subscription"}},
					Keys:     []domain.ManagementKey{{ID: upstream, LocalTokenID: seed.token, Status: "active", GroupID: &group}},
					SyncedAt: now.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
				_, err = store.DB.Exec(`INSERT INTO account_management(account_id,settings,snapshot) VALUES(?,?,?)
					ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot`, seed.account, `{"autoSync":false,"intervalMinutes":30,"notes":""}`, string(snapshot))
				require.NoError(t, err)
				_, err = store.DB.Exec(`UPDATE account_tokens SET upstream_id=? WHERE id=?`, upstream, seed.token)
				require.NoError(t, err)
				// Expired billing must not mask the more specific subscription verdict:
				// the upstream snapshot is judged first.
				expireBilling(t, store, seed, now)
			},
			state:     "blocked",
			errorCode: "subscription_not_supported",
			errorText: "订阅 Key 暂不参与",
		},
		{
			name: "expired upstream key outranks expired billing",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				group, upstream := int64(7), int64(4242)
				snapshot, err := json.Marshal(domain.ManagementSnapshot{
					Profile: domain.ManagementProfile{Status: "active"},
					Groups:  []domain.ManagementGroup{{ID: group, Status: "active", SubscriptionType: "standard"}},
					Keys: []domain.ManagementKey{{ID: upstream, LocalTokenID: seed.token, Status: "active", GroupID: &group,
						ExpiresAt: now.Add(-time.Hour).UTC().Format(time.RFC3339)}},
					SyncedAt: now.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
				_, err = store.DB.Exec(`INSERT INTO account_management(account_id,settings,snapshot) VALUES(?,?,?)
					ON CONFLICT(account_id) DO UPDATE SET snapshot=excluded.snapshot`, seed.account, `{"autoSync":false,"intervalMinutes":30,"notes":""}`, string(snapshot))
				require.NoError(t, err)
				_, err = store.DB.Exec(`UPDATE account_tokens SET upstream_id=? WHERE id=?`, upstream, seed.token)
				require.NoError(t, err)
				expireBilling(t, store, seed, now)
			},
			state:     "blocked",
			errorCode: "upstream_key_expired",
			errorText: "上游 Key 已到期",
		},
		{
			name: "token cooldown",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				_, err := store.DB.Exec(`INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?)
					ON CONFLICT(scope) DO UPDATE SET until_at=excluded.until_at`, fmt.Sprintf("token:%d", seed.token), now.Add(time.Hour).UTC().Format(time.RFC3339Nano), "upstream_rate_limited")
				require.NoError(t, err)
			},
			state:     "blocked",
			errorCode: "upstream_cooldown",
			errorText: "上游冷却中",
		},
		{
			name: "expired cooldown waits for recovery",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				// The cooldown is over but the paid recovery probe has not passed yet;
				// the gateway still refuses the key, so the cell must not be green.
				_, err := store.DB.Exec(`INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?)
					ON CONFLICT(scope) DO UPDATE SET until_at=excluded.until_at`, fmt.Sprintf("token:%d", seed.token), now.Add(-time.Hour).UTC().Format(time.RFC3339Nano), "upstream_rate_limited")
				require.NoError(t, err)
			},
			state:     "blocked",
			errorCode: "upstream_recovery_pending",
			errorText: "冷却已结束，等待受限恢复探测",
		},
		{
			name: "backoff retry is distinguishable",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				// A transient failure parks the row as retry with valid_until=0; it is
				// scheduled work, not "never probed".
				_, err := store.DB.Exec(`UPDATE model_pool_probes SET status='retry',valid_until=0,next_at=?,error_code='upstream_rate_limited'
					WHERE token_id=? AND model='gpt-5.6'`, now.Add(10*time.Minute).Unix(), seed.token)
				require.NoError(t, err)
			},
			state:     "probe_retry",
			errorCode: "upstream_rate_limited",
			errorText: "上游限流",
		},
		{
			name: "pool switched off",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed) {
				enableProbeFlowPool(t, store, seed, func(cfg *domain.ModelPoolConfig) { cfg.Enabled = false })
			},
			state:     "blocked",
			errorCode: "pool_disabled",
			errorText: "自动维护已关闭",
		},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			h, store := handler(t)
			ensureProbeFlowSchema(t, store)
			seed := seedProbeFlowKey(t, store, "unsafe")
			readyProbeFlowCell(t, store, seed, "gpt-5.6", now)
			item.mutate(t, store, seed)
			view := fetchProbeFlowMatrix(t, h, seed.site)
			require.Len(t, view.Cells, 1, "%v", view.Cells)
			cell := view.Cells[0]
			require.EqualValues(t, item.state, cell.State, "%v", cell)
			if item.errorCode != "" {
				require.EqualValues(t, item.errorCode, cell.LastError, "%v", cell)
				require.EqualValues(t, item.errorText, cell.ErrorText, "%v", cell)
			}
		})
	}
}

// TestProbeFlowMatrixDropsDisabledKeysAndNonTextModels: a disabled key can never
// serve and a non-text model is never probed, so neither may occupy a cell that
// looks like missing evidence.
func TestProbeFlowMatrixDropsDisabledKeysAndNonTextModels(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "excluded")
	now := time.Now()
	readyProbeFlowCell(t, store, seed, "gpt-5.6", now)
	readyProbeFlowCell(t, store, seed, "gpt-image-1", now)
	view := fetchProbeFlowMatrix(t, h, seed.site)
	require.EqualValues(t, []string{"gpt-5.6"}, view.Models, "a non-text model must not be listed as probeable")
	require.Len(t, view.Cells, 1, "%v", view.Cells)
	require.EqualValues(t, "gpt-5.6", view.Cells[0].Model)

	_, err := store.DB.Exec(`UPDATE account_tokens SET enabled=0 WHERE id=?`, seed.token)
	require.NoError(t, err)
	view = fetchProbeFlowMatrix(t, h, seed.site)
	require.Empty(t, view.Models, "a disabled key holds nothing")
	require.Empty(t, view.Cells, "a disabled key must not produce cells")
}

// TestProbeFlowMatrixTreatsStaleFailuresAsProbeRequired: a failed row earned on
// an old credential, a removed endpoint or a protocol the operator no longer
// selected describes a target that no longer exists. PoolStatus reports that as
// probe_required; painting it red made a rotated key look permanently broken.
func TestProbeFlowMatrixTreatsStaleFailuresAsProbeRequired(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		mutate func(t *testing.T, store *persistence.Store, seed probeFlowSeed, credential string, snapshot persistence.ProtocolSnapshot)
		state  string
	}{
		{
			name: "rotated credential",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed, credential string, snapshot persistence.ProtocolSnapshot) {
				_, err := store.DB.Exec(`UPDATE model_pool_probes SET status='failed',valid_until=0,next_at=?,error_code='upstream_request_rejected',credential='old-credential'
					WHERE token_id=? AND model='gpt-5.6'`, now.Add(30*time.Minute).Unix(), seed.token)
				require.NoError(t, err)
			},
			state: "probe_required",
		},
		{
			name: "changed endpoint",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed, credential string, snapshot persistence.ProtocolSnapshot) {
				_, err := store.DB.Exec(`UPDATE model_pool_probes SET status='failed',valid_until=0,next_at=?,error_code='upstream_request_rejected',credential=?,endpoint='removed-endpoint'
					WHERE token_id=? AND model='gpt-5.6'`, now.Add(30*time.Minute).Unix(), credential, seed.token)
				require.NoError(t, err)
			},
			state: "probe_required",
		},
		{
			name: "protocol no longer selected",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed, credential string, snapshot persistence.ProtocolSnapshot) {
				_, err := store.DB.Exec(`UPDATE model_pool_probes SET status='failed',valid_until=0,next_at=?,error_code='upstream_request_rejected',credential=?,endpoint=?
					WHERE token_id=? AND model='gpt-5.6'`, now.Add(30*time.Minute).Unix(), credential, snapshot.Endpoint, seed.token)
				require.NoError(t, err)
				enableProbeFlowPool(t, store, seed, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{"messages"} })
			},
			state: "probe_required",
		},
		{
			name: "current failure stays red",
			mutate: func(t *testing.T, store *persistence.Store, seed probeFlowSeed, credential string, snapshot persistence.ProtocolSnapshot) {
				_, err := store.DB.Exec(`UPDATE model_pool_probes SET status='failed',valid_until=0,next_at=?,error_code='upstream_request_rejected',credential=?,endpoint=?
					WHERE token_id=? AND model='gpt-5.6'`, now.Add(30*time.Minute).Unix(), credential, snapshot.Endpoint, seed.token)
				require.NoError(t, err)
			},
			state: "blocked",
		},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			h, store := handler(t)
			ensureProbeFlowSchema(t, store)
			seed := seedProbeFlowKey(t, store, "stale")
			readyProbeFlowCell(t, store, seed, "gpt-5.6", now)
			var credential string
			require.NoError(t, store.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, seed.token).Scan(&credential))
			snapshot, err := store.ProtocolSnapshot(t.Context(), seed.token)
			require.NoError(t, err)
			item.mutate(t, store, seed, credential, snapshot)
			view := fetchProbeFlowMatrix(t, h, seed.site)
			require.Len(t, view.Cells, 1, "%v", view.Cells)
			require.EqualValues(t, item.state, view.Cells[0].State, "%v", view.Cells[0])
		})
	}
}

var queryCountingDriverSeq int64

// queryCountingDriver wraps the sqlite driver so the test can count statements.
// sqlmock is not in the offline module cache, and the single-connection store is
// exactly what made the per-cell queries pathological.
type queryCountingDriver struct {
	inner driver.Driver
	count *int64
}

func (d *queryCountingDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &queryCountingConn{Conn: conn, count: d.count}, nil
}

type queryCountingConn struct {
	driver.Conn
	count *int64
}

func (c *queryCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	atomic.AddInt64(c.count, 1)
	if q, ok := c.Conn.(driver.QueryerContext); ok {
		return q.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *queryCountingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	atomic.AddInt64(c.count, 1)
	if e, ok := c.Conn.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// countingHandler is handler() with a statement-counting database attached.
func countingHandler(t *testing.T) (http.Handler, *persistence.Store, *int64) {
	t.Helper()
	vault, _ := secure.New(bytes.Repeat([]byte{9}, 32))
	path := filepath.Join(t.TempDir(), "counted.db")
	store, err := persistence.Open(path, vault)
	require.NoError(t, err)
	base, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	var count int64
	name := fmt.Sprintf("counting-sqlite-%d", atomic.AddInt64(&queryCountingDriverSeq, 1))
	sql.Register(name, &queryCountingDriver{inner: base.Driver(), count: &count})
	counted, err := sql.Open(name, path)
	require.NoError(t, err)
	counted.SetMaxOpenConns(1)
	old := store.DB
	store.DB = counted
	require.NoError(t, old.Close())
	t.Cleanup(func() {
		counted.Close()
		base.Close()
	})
	return (&Server{Store: store, TokenHash: secure.Hash("test-admin-token"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler(), store, &count
}

// TestProbeFlowMatrixQueriesDoNotScaleWithCells is the regression guard for the
// N+1 storm: every cell used to call PoolProtocolReady (three statements) inside
// the model × token × protocol loop, on a MaxOpenConns(1) database.
func TestProbeFlowMatrixQueriesDoNotScaleWithCells(t *testing.T) {
	h, store, count := countingHandler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "batch")
	now := time.Now()
	readyProbeFlowCell(t, store, seed, "model-00", now)
	// Warm any lazily-initialised auth state before measuring.
	_ = fetchProbeFlowMatrix(t, h, seed.site)
	atomic.StoreInt64(count, 0)
	one := fetchProbeFlowMatrix(t, h, seed.site)
	small := atomic.LoadInt64(count)
	require.Len(t, one.Cells, 1)
	require.Greater(t, small, int64(3), "the counting driver must observe the matrix statements")
	for i := 1; i < 12; i++ {
		readyProbeFlowCell(t, store, seed, fmt.Sprintf("model-%02d", i), now)
	}
	atomic.StoreInt64(count, 0)
	many := fetchProbeFlowMatrix(t, h, seed.site)
	large := atomic.LoadInt64(count)
	require.Len(t, many.Cells, 12, "%v", many.Cells)
	for _, cell := range many.Cells {
		require.EqualValues(t, "ready", cell.State, "%v", cell)
	}
	require.EqualValues(t, small, large, "matrix statements must follow keys, not cells: 1 model=%d, 12 models=%d", small, large)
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
	// A failed row only paints the cell red while it is bound to the current
	// credential and a selected protocol; otherwise it is a stale row.
	enableProbeFlowPool(t, store, seed, nil)
	var credential string
	require.NoError(t, store.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, seed.token).Scan(&credential))
	_, err := store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
		VALUES(?,'gpt-5.6','chat','failed',?,0,?, 'upstream_auth_rejected',?,'')`, seed.token, now.Unix(), now.Add(30*time.Minute).Unix(), credential)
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

// TestProbeFlowMatrixFailureClassStaysWithItsOwnAttempt is the E1 regression
// guard: the matrix used to take the latest event of a (key, model) pair and
// apply its failure_class to every protocol row of that pair. A sibling protocol
// or capability succeeding afterwards therefore reported failureClass:"none" on
// a cell that was really red, and the code fallback never ran because "none" is
// not empty.
func TestProbeFlowMatrixFailureClassStaysWithItsOwnAttempt(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "class-scope")
	now := time.Now()
	enableProbeFlowPool(t, store, seed, func(cfg *domain.ModelPoolConfig) { cfg.Protocols = []string{"chat", "messages"} })
	var credential string
	require.NoError(t, store.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, seed.token).Scan(&credential))
	snapshot, err := store.ProtocolSnapshot(t.Context(), seed.token)
	require.NoError(t, err)
	// failedRow leaves a current (credential + endpoint + selected protocol)
	// failure with a backoff, so the cell reports that attempt.
	failedRow := func(model, protocol, code string) {
		t.Helper()
		_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,?,1,1,0)`, seed.token, model)
		require.NoError(t, err)
		_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
			VALUES(?,?,?,'failed',?,0,?,?,?,?)`, seed.token, model, protocol, now.Add(-time.Hour).Unix(), now.Add(30*time.Minute).Unix(), code, credential, snapshot.Endpoint)
		require.NoError(t, err)
	}
	// (1) Same model, different protocol: the chat row failed, then the messages
	// probe passed. The success must not repaint the chat failure as "none".
	failedRow("gpt-5.6", "chat", "upstream_request_rejected")
	insertProbeFlowAttempt(t, store, seed, now.Add(-2*time.Hour).Unix(), "gpt-5.6", "chat", "chat", "basic", "failed", "model", "upstream_request_rejected", 400, "{}")
	insertProbeFlowAttempt(t, store, seed, now.Add(-time.Minute).Unix(), "gpt-5.6", "messages", "messages", "basic", "passed", "none", "", 200, "{}")
	// (2) Same protocol, different capability: the tools probe failed, then a plain
	// basic probe passed on the same protocol.
	failedRow("qwen-max", "chat", "upstream_request_rejected")
	insertProbeFlowAttempt(t, store, seed, now.Add(-2*time.Hour).Unix(), "qwen-max", "chat", "chat", "tools", "failed", "model", "upstream_request_rejected", 400, "{}")
	insertProbeFlowAttempt(t, store, seed, now.Add(-time.Minute).Unix(), "qwen-max", "chat", "chat", "basic", "passed", "none", "", 200, "{}")
	// (3) The only recorded event is a success: the class has to come from the code
	// table, never from the "none" of that success.
	failedRow("deepseek-v4-pro", "chat", "upstream_rate_limited")
	insertProbeFlowAttempt(t, store, seed, now.Add(-time.Minute).Unix(), "deepseek-v4-pro", "chat", "chat", "basic", "passed", "none", "", 200, "{}")

	view := fetchProbeFlowMatrix(t, h, seed.site)
	require.Len(t, view.Cells, 3, "%v", view.Cells)
	cells := map[string]probeFlowMatrixCellView{}
	for _, cell := range view.Cells {
		cells[cell.Model] = cell
	}
	for model, want := range map[string]struct {
		code  string
		class string
		text  string
	}{
		"gpt-5.6":         {"upstream_request_rejected", "model", "上游拒绝该模型请求"},
		"qwen-max":        {"upstream_request_rejected", "model", "上游拒绝该模型请求"},
		"deepseek-v4-pro": {"upstream_rate_limited", "account", "上游限流"},
	} {
		cell, ok := cells[model]
		require.True(t, ok, "missing cell for %s: %v", model, view.Cells)
		require.EqualValues(t, "blocked", cell.State, "%s %v", model, cell)
		require.EqualValues(t, want.code, cell.LastError, "%s %v", model, cell)
		require.EqualValues(t, want.class, cell.FailureClass, "%s must not report the sibling attempt's class: %v", model, cell)
		require.EqualValues(t, want.text, cell.ErrorText, "%s %v", model, cell)
		require.NotEqualValues(t, "none", cell.FailureClass, "%s reported the success class on a failing cell: %v", model, cell)
	}
}

// TestProbeFlowOverviewOverdueIsNeverMoreThanTheQueue is the E2 regression guard:
// the queue parks a failed/retry row until its backoff (next_at) while the
// schedule (due_at) may already be behind us. Counting those rows as overdue
// produced the impossible "0 待办 · 1 逾期" card.
func TestProbeFlowOverviewOverdueIsNeverMoreThanTheQueue(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "overdue")
	now := time.Now()
	enableProbeFlowPool(t, store, seed, nil)
	insert := func(model, status string, tested, valid, next, due int64) {
		t.Helper()
		_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,?,1,1,0)`, seed.token, model)
		require.NoError(t, err)
		_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,due_at,error_code,credential,endpoint)
			VALUES(?,?,'chat',?,?,?,?,?,'','','')`, seed.token, model, status, tested, valid, next, due)
		require.NoError(t, err)
	}
	// Parked in backoff: not queued, so it must not be overdue either, even though
	// its schedule is already behind us.
	insert("parked-failed", "failed", now.Add(-2*time.Hour).Unix(), 0, now.Add(time.Hour).Unix(), now.Add(-time.Hour).Unix())
	insert("parked-retry", "retry", now.Add(-2*time.Hour).Unix(), 0, now.Add(time.Hour).Unix(), now.Add(-time.Hour).Unix())
	// Really due: queued and past its planned moment.
	insert("due-passed", "passed", now.Add(-2*time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(-time.Minute).Unix())
	key := fetchProbeFlowOverview(t, h)[seed.token]
	require.EqualValues(t, 1, key.QueueLen, "%+v", key)
	require.EqualValues(t, 1, key.OverdueCount, "a parked row is not overdue: %+v", key)
	require.LessOrEqual(t, key.OverdueCount, key.QueueLen, "overdue must never exceed the queue: %+v", key)
}

// TestProbeFlowMatrixBlocksUnprobedModelOfDisabledPool is the E4 regression guard:
// a catalog model without any probe row used to render as gray "待验证" even when
// the pool was switched off, which hid the switch that stops it.
func TestProbeFlowMatrixBlocksUnprobedModelOfDisabledPool(t *testing.T) {
	h, store := handler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "unprobed")
	enableProbeFlowPool(t, store, seed, func(cfg *domain.ModelPoolConfig) { cfg.Enabled = false })
	_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,'gpt-5.6',1,1,0)`, seed.token)
	require.NoError(t, err)
	view := fetchProbeFlowMatrix(t, h, seed.site)
	require.Len(t, view.Cells, 1, "%v", view.Cells)
	require.EqualValues(t, "blocked", view.Cells[0].State, "%v", view.Cells[0])
	require.EqualValues(t, "pool_disabled", view.Cells[0].LastError, "%v", view.Cells[0])
	require.EqualValues(t, "自动维护已关闭", view.Cells[0].ErrorText)
	require.EqualValues(t, "", view.Cells[0].VerifiedAt, "an unprobed cell carries no evidence timestamp")
	require.EqualValues(t, "", view.Cells[0].DueAt)
}

// TestProbeFlowMatrixStatementsAreConstantAcrossKeysAndSites is the E4
// performance guard. It used to assert one snapshot statement per *site* (the
// first round of the N+1 fix); the snapshot and endpoint fingerprints are now
// read by a single batch statement, so neither a second key nor a second site
// may add one. Only the counting driver can tell the two apart.
func TestProbeFlowMatrixStatementsAreConstantAcrossKeysAndSites(t *testing.T) {
	h, store, count := countingHandler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "site-cache")
	now := time.Now()
	readyProbeFlowCell(t, store, seed, "gpt-5.6", now)
	_ = fetchProbeFlowMatrix(t, h, seed.site) // warm lazily-initialised auth state
	atomic.StoreInt64(count, 0)
	one := fetchProbeFlowMatrix(t, h, seed.site)
	single := atomic.LoadInt64(count)
	require.Len(t, one.Cells, 1)
	require.Greater(t, single, int64(3), "the counting driver must observe the matrix statements")
	for i := 2; i <= 3; i++ {
		token, err := store.CreateAccountToken(t.Context(), seed.account, fmt.Sprintf("site-cache-key-%d", i), "never-contact", false)
		require.NoError(t, err)
		readyProbeFlowCell(t, store, probeFlowSeed{site: seed.site, account: seed.account, token: token}, "gpt-5.6", now)
	}
	atomic.StoreInt64(count, 0)
	three := fetchProbeFlowMatrix(t, h, seed.site)
	require.Len(t, three.Cells, 3, "%v", three.Cells)
	require.EqualValues(t, single, atomic.LoadInt64(count), "the matrix must read one snapshot batch, not one per key: 1 key=%d, 3 keys=%d", single, atomic.LoadInt64(count))
	// A different site really is a different endpoint set, but it rides the same
	// batch: the statement count must stay identical.
	other := seedProbeFlowKey(t, store, "site-cache-other")
	readyProbeFlowCell(t, store, other, "gpt-5.6", now)
	atomic.StoreInt64(count, 0)
	four := fetchProbeFlowMatrix(t, h, 0)
	require.Len(t, four.Cells, 4, "%v", four.Cells)
	require.EqualValues(t, single, atomic.LoadInt64(count), "the matrix must read one snapshot batch, not one per site: 1 site=%d, 2 sites=%d", single, atomic.LoadInt64(count))
}

// TestProbeFlowMatrixReadsSnapshotsInOneBatch is the E4 guard for the endpoint
// half of the old N+1: the loader used to issue one ProtocolSnapshot per key
// plus one ProtocolSnapshotForBase per enabled endpoint. A site with three
// endpoints and two keys must cost exactly the same statements as a site with
// one key and no extra endpoint, while still accepting evidence bound to a
// sibling endpoint (which is what those hashes are for).
func TestProbeFlowMatrixReadsSnapshotsInOneBatch(t *testing.T) {
	h, store, count := countingHandler(t)
	ensureProbeFlowSchema(t, store)
	seed := seedProbeFlowKey(t, store, "batch-endpoints")
	require.NoError(t, store.UpdateSiteConfiguration(t.Context(), seed.site, "batch-endpoints-site", "http://localhost:1", domain.SiteOptions{
		APIEndpoints: []domain.APIEndpoint{
			{URL: "http://mirror-a.localhost:2", Enabled: true},
			{URL: "http://mirror-b.localhost:3", Enabled: true},
			{URL: "http://disabled.localhost:4", Enabled: false},
		},
	}))
	now := time.Now()
	readyProbeFlowCell(t, store, seed, "gpt-5.6", now)
	second, err := store.CreateAccountToken(t.Context(), seed.account, "batch-endpoints-key-2", "never-contact", false)
	require.NoError(t, err)
	secondSeed := probeFlowSeed{site: seed.site, account: seed.account, token: second}
	readyProbeFlowCell(t, store, secondSeed, "gpt-5.6", now)
	// The second key's evidence is bound to the second mirror, not the site base:
	// only an allowed sibling endpoint may keep that cell green.
	sibling, err := store.ProtocolSnapshotForBase(t.Context(), second, "http://mirror-b.localhost:3")
	require.NoError(t, err)
	_, err = store.DB.Exec(`UPDATE model_pool_probes SET endpoint=? WHERE token_id=?`, sibling.Endpoint, second)
	require.NoError(t, err)
	_ = fetchProbeFlowMatrix(t, h, seed.site) // warm lazily-initialised auth state
	atomic.StoreInt64(count, 0)
	view := fetchProbeFlowMatrix(t, h, seed.site)
	batched := atomic.LoadInt64(count)
	require.Len(t, view.Cells, 2, "%v", view.Cells)
	for _, cell := range view.Cells {
		require.EqualValues(t, "ready", cell.State, "a sibling endpoint must stay allowed: %v", cell)
	}
	// Baseline: one key, no extra endpoint.
	plain := seedProbeFlowKey(t, store, "batch-endpoints-plain")
	readyProbeFlowCell(t, store, plain, "gpt-5.6", now)
	_ = fetchProbeFlowMatrix(t, h, plain.site)
	atomic.StoreInt64(count, 0)
	plainView := fetchProbeFlowMatrix(t, h, plain.site)
	require.Len(t, plainView.Cells, 1, "%v", plainView.Cells)
	require.EqualValues(t, batched, atomic.LoadInt64(count),
		"snapshot/endpoint reads must not scale with keys or endpoints: 2 keys/3 endpoints=%d, 1 key/1 endpoint=%d", batched, atomic.LoadInt64(count))
}

// TestProbeFlowMatrixClassifiesCodesWithoutEvents covers the E3 backend half: the
// event table is absent here, so the code table decides both the Chinese label and
// the failure class. A 402 is recorded as billing_required (account-scoped), and
// the relay codes the page used to echo in English must be classified too.
func TestProbeFlowMatrixClassifiesCodesWithoutEvents(t *testing.T) {
	h, store := handler(t)
	seed := seedProbeFlowKey(t, store, "code-class")
	now := time.Now()
	enableProbeFlowPool(t, store, seed, nil)
	var credential string
	require.NoError(t, store.DB.QueryRow(`SELECT credential FROM account_tokens WHERE id=?`, seed.token).Scan(&credential))
	insert := func(model, code string) {
		t.Helper()
		_, err := store.DB.Exec(`INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,?,1,1,0)`, seed.token, model)
		require.NoError(t, err)
		_, err = store.DB.Exec(`INSERT INTO model_pool_probes(token_id,model,protocol,status,tested_at,valid_until,next_at,error_code,credential,endpoint)
			VALUES(?,?,'chat','failed',?,0,?,?,?,'')`, seed.token, model, now.Add(-time.Hour).Unix(), now.Add(30*time.Minute).Unix(), code, credential)
		require.NoError(t, err)
	}
	insert("billing-model", "billing_required")
	insert("json-model", "upstream_invalid_json")
	view := fetchProbeFlowMatrix(t, h, seed.site)
	require.Len(t, view.Cells, 2, "%v", view.Cells)
	cells := map[string]probeFlowMatrixCellView{}
	for _, cell := range view.Cells {
		cells[cell.Model] = cell
	}
	require.EqualValues(t, "account", cells["billing-model"].FailureClass, "%v", cells["billing-model"])
	require.EqualValues(t, "计费证据失效，请核验计费", cells["billing-model"].ErrorText)
	require.EqualValues(t, "transport", cells["json-model"].FailureClass, "%v", cells["json-model"])
	require.EqualValues(t, "上游响应不是合法 JSON", cells["json-model"].ErrorText)
}
