package upstreamapi

import (
	"math"
	"net/http"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

// GET /sites/{id}/accounts 的账号级金额（MH-SPEC-10 §3.2，AGENTS §3.1/§3.3）：
//   - 有快照的账号给出 balance / todayCost / costSyncedAt；
//   - 没有快照的账号三项**全部**为 null，而不是只把缺的那项置 null 或补 0。
func TestListAccountsReportsBalanceAndTodayCost(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions()
	cfg.Balance = 12.5
	cfg.BalanceSet = true
	cfg.TodayActualCost = 0.42
	env := newAPIEnv(t, opts)

	siteID := createMgmtSite(t, env)
	connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})
	status, body := env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "local-only", "credential": "sk-local-only",
	})
	if status != http.StatusCreated {
		t.Fatalf("create local account: %d %s", status, body)
	}

	status, body = env.do(http.MethodGet, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", nil)
	if status != http.StatusOK {
		t.Fatalf("list accounts: %d %s", status, body)
	}
	rows, ok := decodeMap(t, body)["accounts"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("accounts payload = %s", body)
	}
	byName := map[string]map[string]any{}
	for _, row := range rows {
		account, ok := row.(map[string]any)
		if !ok {
			t.Fatalf("account row = %#v", row)
		}
		byName[account["name"].(string)] = account
	}

	synced := byName["main"]
	if synced == nil {
		t.Fatalf("missing synced account: %s", body)
	}
	if synced["balance"] != "12.50" {
		t.Fatalf("balance = %#v, want \"12.50\"", synced["balance"])
	}
	if synced["todayCost"] != "0.42" {
		t.Fatalf("todayCost = %#v, want \"0.42\"", synced["todayCost"])
	}
	stamp, _ := synced["costSyncedAt"].(string)
	if stamp == "" {
		t.Fatalf("costSyncedAt = %#v, want RFC3339 timestamp", synced["costSyncedAt"])
	}
	if _, err := time.Parse(time.RFC3339, stamp); err != nil {
		t.Fatalf("costSyncedAt %q is not RFC3339: %v", stamp, err)
	}
	assertNoLeak(t, body, "list accounts", testMgmtAccess, testMgmtRefresh, testMgmtKey)

	unknown := byName["local-only"]
	if unknown == nil {
		t.Fatalf("missing local-only account: %s", body)
	}
	for _, field := range []string{"balance", "todayCost", "costSyncedAt"} {
		value, present := unknown[field]
		if !present || value != nil {
			t.Fatalf("local-only %s = %#v (present=%v), want null", field, value, present)
		}
	}
}

// New API 站点没有管理快照口径，三项恒为 null。
func TestListAccountsAmountsNullForNewAPI(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions()
	env := newAPIEnv(t, opts)
	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "new-api-site", "platform": "new-api", "baseUrl": env.siteURL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: %d %s", status, body)
	}
	siteID := nestedID(t, body, "site")
	status, body = env.do(http.MethodPost, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", map[string]any{
		"name": "acc", "credential": "sk-acc",
	})
	if status != http.StatusCreated {
		t.Fatalf("create account: %d %s", status, body)
	}
	status, body = env.do(http.MethodGet, "/api/v1/admin/sites/"+itoa(siteID)+"/accounts", nil)
	if status != http.StatusOK {
		t.Fatalf("list accounts: %d %s", status, body)
	}
	rows, _ := decodeMap(t, body)["accounts"].([]any)
	if len(rows) != 1 {
		t.Fatalf("accounts payload = %s", body)
	}
	account := rows[0].(map[string]any)
	for _, field := range []string{"balance", "todayCost", "costSyncedAt"} {
		if value, present := account[field]; !present || value != nil {
			t.Fatalf("new-api %s = %#v (present=%v), want null", field, value, present)
		}
	}
}

// accountAmounts 的口径：只要有一个来源未知，三项就全部未知（AGENTS §3.1）。
func TestAccountAmountsAllOrNothing(t *testing.T) {
	t.Parallel()
	snapshot := func(balance, cost *float64, syncedAt string) domain.ManagementState {
		return domain.ManagementState{Snapshot: &domain.ManagementSnapshot{
			Profile:  domain.ManagementProfile{Balance: balance},
			Usage:    domain.ManagementUsage{TodayActualCost: cost},
			SyncedAt: syncedAt,
		}}
	}
	cases := []struct {
		name  string
		state domain.ManagementState
	}{
		{name: "no snapshot", state: domain.ManagementState{}},
		{name: "missing balance", state: snapshot(nil, f64(1), "2026-12-18T08:00:00Z")},
		{name: "missing today cost", state: snapshot(f64(1), nil, "2026-12-18T08:00:00Z")},
		{name: "nan balance", state: snapshot(f64(math.NaN()), f64(1), "2026-12-18T08:00:00Z")},
		{name: "inf cost", state: snapshot(f64(1), f64(math.Inf(1)), "2026-12-18T08:00:00Z")},
		{name: "empty syncedAt", state: snapshot(f64(1), f64(1), "")},
		{name: "unparsable syncedAt", state: snapshot(f64(1), f64(1), "not-a-time")},
	}
	for _, tc := range cases {
		balance, cost, synced := accountAmounts(tc.state)
		if balance != nil || cost != nil || synced != nil {
			t.Fatalf("%s: got (%v, %v, %v), want all nil", tc.name, balance, cost, synced)
		}
	}

	// 已知值：真实 0 才是 0，四舍五入到最多 6 位、至少 2 位小数。
	balance, cost, synced := accountAmounts(snapshot(f64(0), f64(1.2345674), "2026-12-18T08:00:00Z"))
	if balance == nil || *balance != "0.00" {
		t.Fatalf("balance = %v, want \"0.00\"", balance)
	}
	if cost == nil || *cost != "1.234567" {
		t.Fatalf("todayCost = %v, want \"1.234567\"", cost)
	}
	if synced == nil || *synced != "2026-12-18T08:00:00Z" {
		t.Fatalf("costSyncedAt = %v, want 2026-12-18T08:00:00Z", synced)
	}
}
