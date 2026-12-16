package upstreamapi

import (
	"math/big"
	"net/http"
	"testing"
)

// 站点列表的余额与今日消耗（FR-UI-012，AGENTS §3.1/§3.3）：
//   - 金额来自各账号的上游管理快照，按站点精确求和后输出十进制字符串；
//   - 任一账号没有快照 → 整站未知（null），不按 0 计；
//   - 没有账号的站点同样未知。
func TestListSitesReportsBalanceAndTodayCost(t *testing.T) {
	t.Parallel()
	opts, cfg := mgmtMockOptions()
	cfg.Balance = 12.5
	cfg.BalanceSet = true
	cfg.TodayActualCost = 0.42
	env := newAPIEnv(t, opts)

	// 空站点：没有账号 → 金额未知。
	status, body := env.do(http.MethodPost, "/api/v1/admin/sites", map[string]any{
		"name": "empty-site", "platform": "sub2api", "baseUrl": env.siteURL(),
	})
	if status != http.StatusCreated {
		t.Fatalf("create empty site: %d %s", status, body)
	}

	// 有快照的站点：一个会话接入账号。
	siteID := createMgmtSite(t, env)
	connectViaAPI(t, env, siteID, map[string]any{
		"name": "main", "accessToken": testMgmtAccess, "refreshToken": testMgmtRefresh,
	})

	status, body = env.do(http.MethodGet, "/api/v1/admin/sites", nil)
	if status != http.StatusOK {
		t.Fatalf("list sites: %d %s", status, body)
	}
	rows, ok := decodeMap(t, body)["sites"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("sites payload = %s", body)
	}
	byName := map[string]map[string]any{}
	for _, row := range rows {
		site, ok := row.(map[string]any)
		if !ok {
			t.Fatalf("site row = %#v", row)
		}
		byName[site["name"].(string)] = site
	}

	empty := byName["empty-site"]
	if empty == nil {
		t.Fatalf("missing empty-site row: %s", body)
	}
	if value, present := empty["balance"]; !present || value != nil {
		t.Fatalf("empty site balance = %#v, want null", empty["balance"])
	}
	if value, present := empty["todayCost"]; !present || value != nil {
		t.Fatalf("empty site todayCost = %#v, want null", empty["todayCost"])
	}

	synced := byName["site-mgmt"]
	if synced == nil {
		t.Fatalf("missing site-mgmt row: %s", body)
	}
	if synced["balance"] != "12.50" {
		t.Fatalf("balance = %#v, want \"12.50\"", synced["balance"])
	}
	if synced["todayCost"] != "0.42" {
		t.Fatalf("todayCost = %#v, want \"0.42\"", synced["todayCost"])
	}
	if synced["snapshotSyncedAt"] == nil || synced["snapshotSyncedAt"] == "" {
		t.Fatalf("snapshotSyncedAt = %#v, want a timestamp", synced["snapshotSyncedAt"])
	}
	assertNoLeak(t, body, "list sites", testMgmtAccess, testMgmtRefresh, testMgmtKey)
}

// 同一站点下只要有一个账号没有快照，整站金额就是未知，而不是只加已同步的那部分。
func TestListSitesTotalsUnknownWhenOneAccountHasNoSnapshot(t *testing.T) {
	t.Parallel()
	opts, _ := mgmtMockOptions()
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

	status, body = env.do(http.MethodGet, "/api/v1/admin/sites", nil)
	if status != http.StatusOK {
		t.Fatalf("list sites: %d %s", status, body)
	}
	rows, _ := decodeMap(t, body)["sites"].([]any)
	if len(rows) != 1 {
		t.Fatalf("sites payload = %s", body)
	}
	site := rows[0].(map[string]any)
	if site["balance"] != nil || site["todayCost"] != nil {
		t.Fatalf("partial snapshot must stay unknown: %s", body)
	}
}

// 金额求和用有理数精确计算，不经过 float 累加。
func TestUsdDecimalString(t *testing.T) {
	t.Parallel()
	cases := []struct {
		values []float64
		want   string
	}{
		{values: []float64{12.5}, want: "12.50"},
		{values: []float64{0.1, 0.2}, want: "0.30"},
		{values: []float64{1.2345674}, want: "1.234567"},
		{values: []float64{-0.005}, want: "-0.005"},
		{values: []float64{0}, want: "0.00"},
		{values: []float64{1e9, 0.5}, want: "1000000000.50"},
	}
	for _, tc := range cases {
		sum := new(big.Rat)
		for _, value := range tc.values {
			sum.Add(sum, new(big.Rat).SetFloat64(value))
		}
		if got := usdDecimalString(sum); got != tc.want {
			t.Fatalf("usdDecimalString(%v) = %s, want %s", tc.values, got, tc.want)
		}
	}
}
