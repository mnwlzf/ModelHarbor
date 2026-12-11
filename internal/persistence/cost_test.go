package persistence

import (
	"context"
	"path/filepath"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

func TestSiteAndAccountCostAggregation(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	store, err := Open(filepath.Join(t.TempDir(), "cost.db"), vault)
	require.NoError(t, err)
	defer store.DB.Close()
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	require.NoError(t, err)
	first, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "first", Enabled: true}, "m1")
	require.NoError(t, err)
	second, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "second", Enabled: true}, "m2")
	require.NoError(t, err)
	third, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "unsynced", Enabled: true}, "m3")
	require.NoError(t, err)
	insert := func(accountID int64, snapshot string) {
		t.Helper()
		_, e := store.DB.Exec(`INSERT INTO account_management(account_id,snapshot) VALUES(?,?)`, accountID, snapshot)
		require.NoError(t, e)
	}
	insert(first, `{"profile":{"balance":10.5},"usage":{"todayActualCost":1.25,"timezone":"upstream-server"},"syncedAt":"2026-12-10T10:00:00Z"}`)
	insert(second, `{"profile":{"balance":4.5},"usage":{"todayActualCost":2.75,"timezone":"upstream-server"},"syncedAt":"2026-12-10T09:30:00Z"}`)

	sites, err := store.Sites(ctx)
	if err != nil || len(sites) != 1 {
		t.Fatalf("%v %v", sites, err)
	}
	if sites[0].TodayCost == nil || *sites[0].TodayCost != 4.0 {
		t.Fatalf("site today cost=%v", sites[0].TodayCost)
	}
	if sites[0].Balance == nil || *sites[0].Balance != 15.0 {
		t.Fatalf("site balance=%v", sites[0].Balance)
	}
	// 「总余额」要能说清是什么时候、由多少个账号得来的；时间取最旧的一份，
	// 因为一个停滞的账号就足以让合计失去时效。
	require.EqualValues(t, 2, sites[0].BalanceAccounts, "余额来源账号数")
	require.Equal(t, "2026-12-10T09:30:00Z", sites[0].BalanceSyncedAt, "余额获取时间必须取最早的一份快照")
	require.True(t, sites[0].TodayCostPartly, "unsynced account must mark the total as partial")
	accounts, err := store.Accounts(ctx, site)
	if err != nil || len(accounts) != 3 {
		t.Fatalf("%v %v", accounts, err)
	}
	byID := map[int64]domain.Account{}
	for _, account := range accounts {
		byID[account.ID] = account
	}
	if byID[first].TodayCost == nil || *byID[first].TodayCost != 1.25 || byID[first].Balance == nil || *byID[first].Balance != 10.5 {
		t.Fatalf("first=%+v", byID[first])
	}
	// 账号行也要带上「这份余额是什么时候的」。
	require.Equal(t, "2026-12-10T10:00:00Z", byID[first].CostSyncedAt)
	require.Equal(t, "2026-12-10T09:30:00Z", byID[second].CostSyncedAt)
	if byID[third].TodayCost != nil || byID[third].Balance != nil {
		t.Fatalf("unknown cost must stay nil, not zero: %+v", byID[third])
	}
	require.Empty(t, byID[third].CostSyncedAt, "从未同步的账号不能有获取时间")
}
