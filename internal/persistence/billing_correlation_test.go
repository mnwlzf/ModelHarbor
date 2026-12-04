package persistence

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	"path/filepath"
	"testing"
	"time"
)

func TestSchema5BillingCorrelationMigration(t *testing.T) {
	for _, tc := range []struct {
		name, client, status, want string
		task                       bool
	}{
		{"wrong_pending", "", "pending", "unmatchable", true},
		{"wrong_matched", "", "matched", "unmatchable", true},
		{"correct_header_requeues", "saved-client-id", "matched", "pending", true},
		{"missing_task_recreated", "saved-client-id", "pending", "pending", false},
		{"correct_matched_preserved", "saved-client-id", "matched", "matched", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "v5.db")
			vault, err := secure.New(make([]byte, 32))
			if err != nil {
				t.Fatal(err)
			}
			s, err := Open(file, vault)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			now := time.Now().UTC()
			site, err := s.CreateSite(ctx, domain.Site{Name: "s", Platform: "sub2api", BaseURL: "https://example.test", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			account, err := s.CreateAccount(ctx, domain.Account{Name: "a", SiteID: site, Enabled: true}, "manage")
			if err != nil {
				t.Fatal(err)
			}
			token, err := s.CreateAccountToken(ctx, account, "t", "key", true)
			if err != nil {
				t.Fatal(err)
			}
			p, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "p", MaxRpm: 1, MaxInflight: 1})
			if err != nil {
				t.Fatal(err)
			}
			req := domain.ProxyRequest{ID: "r", KeyID: p.ID, RouteID: 1, StartedAt: now.Format(time.RFC3339Nano), Status: "running"}
			if err = s.BeginProxyRequest(ctx, req); err != nil {
				t.Fatal(err)
			}
			attempt := domain.ProxyAttempt{RequestID: "r", Sequence: 1, TokenID: token, Status: "succeeded", StartedAt: req.StartedAt, FinishedAt: now.Add(time.Second).Format(time.RFC3339Nano), UpstreamRequestID: "wrong-diagnostic-id", UpstreamClientRequestID: tc.client}
			if err = s.SaveAttempt(ctx, attempt); err != nil {
				t.Fatal(err)
			}
			req.Status = "succeeded"
			req.AttemptCount = 1
			if err = s.FinishProxyRequest(ctx, req, 123, 0); err != nil {
				t.Fatal(err)
			}
			oldID := "wrong-diagnostic-id"
			if tc.want == "matched" {
				oldID = domain.Sub2APIBillingRequestID(tc.client)
			}
			old := domain.UpstreamBilling{Status: tc.status, Source: "sub2api_usage_log", RequestID: oldID}
			raw, err := json.Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, e := s.DB.Exec(q, args...); e != nil {
					t.Fatal(e)
				}
			}
			day := now.Format("2006-01-02")
			exec("INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing) VALUES('r',1,?,?,?,'wrong-diagnostic-id','m',?,?,?,?)", account, site, "https://example.test", day, now.Unix(), tc.status, string(raw))
			if tc.task {
				exec("INSERT INTO billing_tasks(account_id,model,day,next_at,page,highest_id) VALUES(?,'m',?,?,4,900)", account, day, now.Unix())
			}
			exec("INSERT INTO billing_ledger(account_id,external_id,request_id,model,record) VALUES(?,1,'wrong-diagnostic-id','m','{}')", account)
			exec("INSERT INTO billing_matches(account_id,external_id,request_id,sequence) VALUES(?,1,'r',1)", account)
			exec("INSERT INTO billing_gates(scope,next_at,cooldown,paused,failures) VALUES('origin:https://example.test',111,222,1,3)")
			exec("INSERT INTO billing_reads(origin,account_id,at) VALUES('https://example.test',?,?)", account, now.Unix())
			if tc.want == "matched" {
				exec("UPDATE billing_pending SET upstream_id=?", oldID)
			}
			exec("DELETE FROM schema_migrations WHERE name='sub2api_client_correlation_v1'")
			exec("PRAGMA user_version=5")
			if err = s.DB.Close(); err != nil {
				t.Fatal(err)
			}
			// Reopening twice proves migration is idempotent and does not reset protection.
			for restart := 0; restart < 2; restart++ {
				s, err = Open(file, vault)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.DB.Close() })
				var status, upstream string
				if err = s.DB.QueryRow("SELECT status,upstream_id FROM billing_pending WHERE request_id='r'").Scan(&status, &upstream); err != nil {
					t.Fatal(err)
				}
				if status != tc.want || upstream != domain.Sub2APIBillingRequestID(tc.client) {
					t.Fatal(status, upstream)
				}
				matchCount := 0
				if tc.want == "matched" {
					matchCount = 1
				}
				for q, want := range map[string]int{
					"PRAGMA user_version":                                    13,
					"SELECT COUNT(*) FROM billing_matches":                   matchCount,
					"SELECT COUNT(*) FROM billing_ledger":                    1,
					"SELECT COUNT(*) FROM billing_reads":                     1,
					"SELECT reserved_micro FROM proxy_requests WHERE id='r'": 123,
					"SELECT COUNT(*) FROM billing_gates WHERE next_at=111 AND cooldown=222 AND paused=1 AND failures=3": 1,
				} {
					var n int
					if err = s.DB.QueryRow(q).Scan(&n); err != nil || n != want {
						t.Fatal(q, n, err)
					}
				}
				tasks, err := s.DueBillingTasks(ctx, now.Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				if tc.want == "matched" {
					if len(tasks) != 0 {
						t.Fatal("matched task must not be due", tasks)
					}
				} else if tc.want == "pending" {
					if len(tasks) != 1 || tasks[0].Page != 1 || tasks[0].HighestID != 0 {
						t.Fatal("corrected scope must restart scanning", tasks)
					}
				} else if len(tasks) != 0 {
					t.Fatal("unsafe legacy ID remained pollable", tasks)
				}
				if err = s.DB.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
