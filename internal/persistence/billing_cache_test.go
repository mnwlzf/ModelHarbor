package persistence

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestBillingCacheCountAndByteLimits(t *testing.T) {
	for _, large := range []bool{false, true} {
		t.Run(fmt.Sprint(large), func(t *testing.T) {
			s, _, _, _ := managementStore(t)
			ctx := context.Background()
			now := time.Now()
			tx, err := s.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			raw := `{"ActualCostUSD":"0"}`
			if large {
				raw = `{"ActualCostUSD":"0","x":"` + strings.Repeat("x", 4096) + `"}`
			}
			for account := 1; account <= 7; account++ {
				if _, err = tx.ExecContext(ctx, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<2100)
 INSERT INTO billing_ledger(account_id,external_id,request_id,model,record,expires_at) SELECT ?,x,'client:'||x,'m',?,? FROM n`, account, raw, now.Add(time.Hour).Unix()); err != nil {
					t.Fatal(err)
				}
			}
			if err = pruneBillingCache(ctx, tx, now); err != nil {
				t.Fatal(err)
			}
			var count, bytes int
			if err = tx.QueryRow(`SELECT COUNT(*),COALESCE(SUM(length(CAST(record AS BLOB))+length(CAST(request_id AS BLOB))+length(CAST(model AS BLOB))+64),0) FROM billing_ledger`).Scan(&count, &bytes); err != nil {
				t.Fatal(err)
			}
			if count > billingCacheGlobalRows || bytes > billingCacheGlobalBytes || count == 0 {
				t.Fatal(count, bytes)
			}
			if !large && count != billingCacheGlobalRows {
				t.Fatal("count bound not exercised", count)
			}
			rows, err := tx.Query(`SELECT COUNT(*),SUM(length(CAST(record AS BLOB))+length(CAST(request_id AS BLOB))+length(CAST(model AS BLOB))+64) FROM billing_ledger GROUP BY account_id`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				if err = rows.Scan(&count, &bytes); err != nil {
					t.Fatal(err)
				}
				if count > billingCacheAccountRows || bytes > billingCacheAccountBytes {
					t.Fatal(count, bytes)
				}
			}
			if err = rows.Err(); err != nil {
				t.Fatal(err)
			}
			rows.Close()
		})
	}
}

func TestIncrementalMigrationProjectsOldRowsAndKeepsProtectionOnRepeat(t *testing.T) {
	s, account, _, _ := managementStore(t)
	now := time.Now()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM schema_migrations WHERE name='billing_time_checkpoint_v1'`)
	exec(`INSERT INTO billing_tasks(account_id,model,day,page,page_size,total,highest_id,next_at,last_at,last_error) VALUES(?,'m','2026-12-03',4,20,100,99,999,888,'rate')`, account)
	exec(`INSERT INTO billing_ledger(account_id,external_id,request_id,model,record) VALUES(?,1,'client:id','m',?)`, account, `{"ID":1,"Model":"m","CreatedAt":"2026-12-03T00:00:00.123456Z","Input":12,"CacheRead":0,"ActualCostUSD":"0.000000001","nestedSecret":"discard"}`)
	exec(`INSERT INTO billing_reads(origin,account_id,at) VALUES('https://example.test',?,?)`, account, now.Unix())
	exec(`INSERT INTO billing_gates(scope,next_at,cooldown,paused,failures) VALUES('account:1',111,222,1,3)`)
	if err := s.migrateIncrementalBilling(); err != nil {
		t.Fatal(err)
	}
	var raw string
	var expiry int64
	if err := s.DB.QueryRow(`SELECT record,expires_at FROM billing_ledger`).Scan(&raw, &expiry); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "nestedSecret") || strings.Contains(raw, "CreatedAt") || !strings.Contains(raw, `"CacheRead":0`) {
		t.Fatal(raw)
	}
	if expiry < now.Add(23*time.Hour).Unix() || expiry > now.Add(25*time.Hour).Unix() {
		t.Fatal(expiry)
	}
	exec(`UPDATE billing_tasks SET page=3,head_id=500,cursor_version=10`)
	if err := s.migrateIncrementalBilling(); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM billing_tasks WHERE page=3 AND head_id=500 AND cursor_version=10 AND next_at=999 AND last_at=888 AND last_error='rate'`: 1,
		`SELECT COUNT(*) FROM billing_gates WHERE next_at=111 AND cooldown=222 AND paused=1 AND failures=3`:                                           1,
		`SELECT COUNT(*) FROM billing_reads`: 1,
	} {
		var got int
		if err := s.DB.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Fatal(q, got, err)
		}
	}
	if got := func() int64 { var n int64; s.DB.QueryRow(`SELECT expires_at FROM billing_ledger`).Scan(&n); return n }(); got != expiry {
		t.Fatal("migration renewed cache")
	}
}
