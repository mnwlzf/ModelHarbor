package logsync_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"modelharbor/internal/logsync"
	"modelharbor/internal/persistence"
)

type sourceFunc func(context.Context, string) (logsync.Page, error)

func (f sourceFunc) Fetch(c context.Context, s string) (logsync.Page, error) { return f(c, s) }

func store(t *testing.T) *persistence.Store {
	t.Helper()
	s, e := persistence.Open(filepath.Join(t.TempDir(), "test.db"), nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.DB.Close() })
	return s
}
func record(id string) logsync.Record {
	return logsync.Record{ID: id, OccurredAt: "2026-12-03T00:00:00Z", Model: "model", InputTokens: 10, OutputTokens: 5}
}

func TestMoreThanTenPagesAndIdempotentRecollection(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	source := sourceFunc(func(_ context.Context, c string) (logsync.Page, error) {
		n := 0
		if c != "" {
			fmt.Sscanf(c, "%d", &n)
		}
		n++
		p := logsync.Page{Records: []logsync.Record{record(fmt.Sprint(n))}, Complete: n == 15}
		if !p.Complete {
			p.NextCursor = fmt.Sprint(n)
		}
		return p, nil
	})
	for _, id := range []string{"first", "replay"} {
		if e := s.CreateSyncJob(ctx, id, "account:1"); e != nil {
			t.Fatal(e)
		}
		j, e := (logsync.Collector{Repository: s}).Run(ctx, id, source)
		if e != nil || j.Status != "complete" || j.Pages != 15 {
			t.Fatalf("job %+v: %v", j, e)
		}
		if id == "replay" && j.Inserted != 0 {
			t.Fatal("replay inserted duplicates")
		}
	}
	var count, total int
	if e := s.DB.QueryRow(`SELECT COUNT(*),SUM(input_tokens) FROM upstream_call_logs`).Scan(&count, &total); e != nil || count != 15 || total != 150 {
		t.Fatalf("bad totals: %d %d %v", count, total, e)
	}
}

func TestSameUpstreamRecordIDIsIsolatedBetweenAccounts(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	source := sourceFunc(func(context.Context, string) (logsync.Page, error) {
		return logsync.Page{Records: []logsync.Record{record("shared-id")}, Complete: true}, nil
	})
	for _, job := range []struct{ id, scope string }{{"alice", "site:1/account:1"}, {"bob", "site:1/account:2"}, {"alice-replay", "site:1/account:1"}} {
		if err := s.CreateSyncJob(ctx, job.id, job.scope); err != nil {
			t.Fatal(err)
		}
		if _, err := (logsync.Collector{Repository: s}).Run(ctx, job.id, source); err != nil {
			t.Fatal(err)
		}
	}
	var count, total int
	if err := s.DB.QueryRow(`SELECT COUNT(*),SUM(input_tokens) FROM upstream_call_logs`).Scan(&count, &total); err != nil || count != 2 || total != 20 {
		t.Fatalf("account scopes collided or replay double counted: %d %d %v", count, total, err)
	}
}

func TestResumeAfterFailureAndDatabaseReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s, e := persistence.Open(path, nil)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if e = s.CreateSyncJob(ctx, "job", "account:1"); e != nil {
		t.Fatal(e)
	}
	broken := sourceFunc(func(_ context.Context, c string) (logsync.Page, error) {
		if c == "page2" {
			return logsync.Page{}, errors.New("429 secret must not persist")
		}
		return logsync.Page{Records: []logsync.Record{record("1")}, NextCursor: "page2"}, nil
	})
	j, e := (logsync.Collector{Repository: s}).Run(ctx, "job", broken)
	if e == nil || j.Pages != 1 || j.Status != "partial" || j.Cursor != "page2" {
		t.Fatalf("bad failure checkpoint: %+v %v", j, e)
	}
	s.DB.Close()
	s, e = persistence.Open(path, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer s.DB.Close()
	fixed := sourceFunc(func(_ context.Context, c string) (logsync.Page, error) {
		if c != "page2" {
			t.Fatalf("wrong resumed cursor: %s", c)
		}
		return logsync.Page{Records: []logsync.Record{record("1"), record("2")}, Complete: true}, nil
	})
	j, e = (logsync.Collector{Repository: s}).Run(ctx, "job", fixed)
	if e != nil || j.Status != "complete" || j.Inserted != 2 || j.Read != 3 {
		t.Fatalf("resume failed: %+v %v", j, e)
	}
}

func TestCycleAndPageLimitRemainPartial(t *testing.T) {
	for _, kind := range []string{"cycle", "limit", "invalid"} {
		t.Run(kind, func(t *testing.T) {
			s := store(t)
			ctx := context.Background()
			s.CreateSyncJob(ctx, "job", "scope")
			f := sourceFunc(func(_ context.Context, c string) (logsync.Page, error) {
				switch kind {
				case "cycle":
					return logsync.Page{Records: []logsync.Record{record("1")}, NextCursor: "same"}, nil
				case "invalid":
					return logsync.Page{}, nil
				default:
					return logsync.Page{Records: []logsync.Record{record(c + "x")}, NextCursor: c + "x"}, nil
				}
			})
			j, e := (logsync.Collector{Repository: s, MaxPages: 3}).Run(ctx, "job", f)
			if e == nil || j.Status != "partial" {
				t.Fatalf("false success: %+v %v", j, e)
			}
		})
	}
}

func TestCheckpointRollsBackWithFailedRecordWrite(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	s.CreateSyncJob(ctx, "job", "scope")
	if _, e := s.DB.Exec(`CREATE TRIGGER fail_insert BEFORE INSERT ON upstream_call_logs WHEN NEW.external_id='bad' BEGIN SELECT RAISE(ABORT,'injected failure'); END`); e != nil {
		t.Fatal(e)
	}
	f := sourceFunc(func(context.Context, string) (logsync.Page, error) {
		return logsync.Page{Records: []logsync.Record{record("good"), record("bad")}, Complete: true}, nil
	})
	j, e := (logsync.Collector{Repository: s}).Run(ctx, "job", f)
	if e == nil || j.Pages != 0 || j.Cursor != "" || j.Status != "partial" {
		t.Fatalf("checkpoint advanced after rollback: %+v %v", j, e)
	}
	var count int
	s.DB.QueryRow(`SELECT COUNT(*) FROM upstream_call_logs`).Scan(&count)
	if count != 0 {
		t.Fatal("partial page persisted")
	}
}
