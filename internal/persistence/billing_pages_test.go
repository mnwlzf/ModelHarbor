package persistence

import (
	"context"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	"path/filepath"
	"testing"
)

func TestSmallPageMigrationKeepsBudgetsCooldownAndMatches(t *testing.T) {
	file := filepath.Join(t.TempDir(), "migrate.db")
	v, err := secure.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(file, v)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "a", Enabled: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("DELETE FROM schema_migrations WHERE name='billing_small_pages_v1'")
	run("INSERT INTO billing_options(account_id,page_size) VALUES(?,1000)", account)
	run("INSERT INTO billing_tasks(account_id,model,day,page,page_size,total,highest_id,next_at,last_at,last_error) VALUES(?,'m','2026-12-03',4,1000,7000,3000,999999,888888,'upstream_response_too_large')", account)
	run("INSERT INTO billing_gates(scope,next_at,cooldown,paused,failures) VALUES('origin:https://example.test',111,222,1,3)")
	run("INSERT INTO billing_reads(origin,account_id,at) VALUES('https://example.test',?,123)", account)
	run("INSERT INTO billing_ledger(account_id,external_id,request_id,model,record) VALUES(?,1,'client:id','m','{}')", account)
	if err = s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		s, err = Open(file, v)
		if err != nil {
			t.Fatal(err)
		}
		for q, want := range map[string]int{
			"SELECT page_size FROM billing_options": 20,
			"SELECT COUNT(*) FROM billing_tasks WHERE page=1 AND page_size=20 AND total=-1 AND highest_id=0 AND next_at=999999 AND last_at=888888 AND last_error='upstream_response_too_large'": 1,
			"SELECT COUNT(*) FROM billing_gates WHERE next_at=111 AND cooldown=222 AND paused=1 AND failures=3":                                                                                 1,
			"SELECT COUNT(*) FROM billing_reads": 1, "SELECT COUNT(*) FROM billing_ledger": 1,
		} {
			var n int
			if err = s.DB.QueryRow(q).Scan(&n); err != nil || n != want {
				t.Fatal(q, n, err)
			}
		}
		if attempt == 0 {
			run("UPDATE billing_tasks SET page=2,highest_id=42")
			if err = s.DB.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(file, v)
			if err != nil {
				t.Fatal(err)
			}
			var page int
			if err = s.DB.QueryRow("SELECT page FROM billing_tasks").Scan(&page); err != nil || page != 2 {
				t.Fatal("restart reset scan", page, err)
			}
			run("UPDATE billing_tasks SET page=1,highest_id=0")
		}
		if err = s.DB.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
