package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func TestFirstPoolImportAtomicSkipAndReimport(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(map[bool]string{false: "queued", true: "skipped"}[skip], func(t *testing.T) {
			s, _, _, token := managementStore(t)
			ctx := context.Background()
			if skip {
				ctx = WithSkipFirstPool(ctx)
			}
			now := time.Now().Truncate(time.Second)
			init := func(commit bool) {
				t.Helper()
				tx, err := s.DB.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if err = initializeImportedKeyDefaults(ctx, tx, token, domain.ManagementKey{}, domain.ManagementSnapshot{}, now); err != nil {
					t.Fatal(err)
				}
				if commit {
					if err = tx.Commit(); err != nil {
						t.Fatal(err)
					}
				}
			}
			init(false)
			var count int
			if err := s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&count); err != nil || count != 0 {
				t.Fatal("queue escaped import rollback", count, err)
			}
			init(true)
			var status string
			var expires int64
			if err := s.DB.QueryRow(`SELECT status,expires_at FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&status, &expires); err != nil {
				t.Fatal(err)
			}
			want := "pending"
			if skip {
				want = "skipped"
			}
			if status != want || expires != now.Add(24*time.Hour).Unix() {
				t.Fatal(status, expires)
			}
			if _, err := s.DB.Exec(`UPDATE model_pool_first_queue SET status='done' WHERE token_id=?`, token); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Hour)
			init(true)
			if err := s.DB.QueryRow(`SELECT status,expires_at FROM model_pool_first_queue WHERE token_id=?`, token).Scan(&status, &expires); err != nil || status != "done" || expires != now.Add(23*time.Hour).Unix() {
				t.Fatal("reimport restarted first queue", status, expires, err)
			}
		})
	}
}

func TestFirstPoolMigrationPreservesQueueWithoutBackfill(t *testing.T) {
	s, _, _, one, two := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, one, "chat")
	poolSetup(t, s, two, "chat")
	firstBilling(t, s, one, now)
	firstQueueSetup(t, s, one, now)
	catalog := firstReserve(t, s, one, now)
	if err := s.CommitPoolCatalog(ctx, catalog, []string{"a", "b"}, now); err != nil {
		t.Fatal(err)
	}
	first := firstReserve(t, s, one, now.Add(time.Second))
	// Startup migration is idempotent: durable queue, leases and pair claims survive.
	if err := s.migrateModelPool(); err != nil {
		t.Fatal(err)
	}
	ids, err := s.FirstPoolTokens(ctx, now.Add(time.Second))
	if err != nil || len(ids) != 1 || ids[0] != one {
		t.Fatal(ids, err)
	}
	if _, ok, e := s.ReserveFirstPoolWork(ctx, one, "https://first.example", now.Add(2*time.Second)); e != nil || ok {
		t.Fatal("startup reset lease", ok, e)
	}
	next := firstReserve(t, s, one, now.Add(6*time.Minute))
	if next.Model == first.Model {
		t.Fatal("startup forgot pair claim", first, next)
	}
	var count int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_first_queue WHERE token_id=?`, two).Scan(&count); err != nil || count != 0 {
		t.Fatal("startup activated historical key", count, err)
	}
}
