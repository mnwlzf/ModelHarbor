package persistence

import (
	"context"
	"fmt"
	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	"path/filepath"
	"testing"
)

// Simulate the actual overlapping branch versions, not only empty schema numbers.
func TestOverlappingBranchSchemaCombinations(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		version                                int
		billing, management, options, sessions bool
	}{
		{"remote4", 4, false, false, false, false}, {"remote5", 5, true, false, false, false}, {"remote6", 6, true, false, false, false},
		{"local5", 5, false, true, false, false}, {"local6", 6, false, true, true, false}, {"local7", 7, false, true, true, true},
		{"mixed6", 6, true, true, true, false}, {"mixed7", 7, true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "combination.db")
			vault, _ := secure.New(make([]byte, 32))
			s, err := Open(path, vault)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			site, err := s.CreateSite(ctx, domain.Site{Name: "kept", Platform: "sub2api", BaseURL: "https://kept.test", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "kept-user", Enabled: true}, "management")
			if err != nil {
				t.Fatal(err)
			}
			exec := func(q string) {
				t.Helper()
				if _, e := s.DB.Exec(q); e != nil {
					t.Fatal(q, e)
				}
			}
			exec("DROP TABLE schema_migrations")
			if !tc.billing {
				for _, table := range []string{"billing_matches", "billing_ledger", "billing_pending", "billing_options", "billing_tasks", "billing_gates", "billing_reads"} {
					exec("DROP TABLE " + table)
				}
			}
			if !tc.management {
				exec("DROP TABLE account_management")
			}
			if !tc.options {
				exec("ALTER TABLE sites DROP COLUMN options")
			}
			if !tc.sessions {
				exec("DROP TABLE account_sessions")
			}
			exec(fmt.Sprintf("PRAGMA user_version=%d", tc.version))
			s.DB.Close()
			for restart := 0; restart < 2; restart++ {
				s, err = Open(path, vault)
				if err != nil {
					t.Fatal(err)
				}
				var v int
				if err = s.DB.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 16 {
					t.Fatal(v, err)
				}
				for _, table := range []string{"billing_pending", "billing_matches", "account_management", "account_sessions", "schema_migrations"} {
					ok, e := s.tableExists(table)
					if e != nil || !ok {
						t.Fatal(table, e)
					}
				}
				ok, e := s.columnExists("sites", "options")
				if e != nil || !ok {
					t.Fatal(e)
				}
				_, a, secret, e := s.AccountConnection(ctx, account)
				if e != nil || secret != "management" || a.Name != "kept-user" {
					t.Fatal(a, e)
				}
				s.DB.Close()
			}
		})
	}
}

func TestBillingCredentialRotationClearsSession(t *testing.T) {
	s, id, _, _ := managementStore(t)
	ctx := context.Background()
	if _, err := s.DB.Exec(`INSERT INTO account_sessions(account_id,refresh,upstream_user_id) VALUES(?,'',7)`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAccountManagementCredential(ctx, id, "rotated"); err != nil {
		t.Fatal(err)
	}
	session, err := s.AccountSession(ctx, id)
	if err != nil || session.HasRefreshToken || session.UpstreamUserID != nil {
		t.Fatal(session, err)
	}
}
