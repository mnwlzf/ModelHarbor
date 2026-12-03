package persistence

import (
	"context"
	"path/filepath"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
)

func TestSiteAndAccountCostAggregation(t *testing.T) {
	vault, _ := secure.New(make([]byte, 32))
	store, err := Open(filepath.Join(t.TempDir(), "cost.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	ctx := context.Background()
	site, err := store.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "first", Enabled: true}, "m1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "second", Enabled: true}, "m2")
	if err != nil {
		t.Fatal(err)
	}
	third, err := store.CreateAccount(ctx, domain.Account{SiteID: site, Name: "unsynced", Enabled: true}, "m3")
	if err != nil {
		t.Fatal(err)
	}
	insert := func(accountID int64, snapshot string) {
		t.Helper()
		if _, e := store.DB.Exec(`INSERT INTO account_management(account_id,snapshot) VALUES(?,?)`, accountID, snapshot); e != nil {
			t.Fatal(e)
		}
	}
	insert(first, `{"profile":{"balance":10.5},"usage":{"todayActualCost":1.25,"timezone":"upstream-server"}}`)
	insert(second, `{"profile":{"balance":4.5},"usage":{"todayActualCost":2.75,"timezone":"upstream-server"}}`)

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
	if !sites[0].TodayCostPartly {
		t.Fatal("unsynced account must mark the total as partial")
	}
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
	if byID[third].TodayCost != nil || byID[third].Balance != nil {
		t.Fatalf("unknown cost must stay nil, not zero: %+v", byID[third])
	}
}
