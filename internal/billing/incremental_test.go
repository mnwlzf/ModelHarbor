package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"bytes"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func billingExec(t *testing.T, s *persistence.Store, q string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}
func billingCount(t *testing.T, s *persistence.Store, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := s.DB.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func billingTask(t *testing.T, s *persistence.Store, now time.Time) persistence.BillingTask {
	t.Helper()
	tasks, err := s.DueBillingTasks(context.Background(), now)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v error=%v", tasks, err)
	}
	return tasks[0]
}
func usageRecord(id int64, request string) domain.Sub2APIUsageRecord {
	cost := "0.000000012345"
	return domain.Sub2APIUsageRecord{ID: id, RequestID: request, Model: "actual-model", CreatedAt: "2026-12-03T09:30:01Z", Input: ptr(16), Output: ptr(2), CacheRead: ptr(12), CacheCreation: ptr(0), ActualCostUSD: &cost}
}
func TestIncrementalCheckpointStopsAtBoundaryAndPreservesHeadAcrossRestart(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	billingExec(t, s, `UPDATE billing_tasks SET page_size=2`)
	apply := func(ids []int64, total int) persistence.BillingTask {
		t.Helper()
		task := billingTask(t, s, now.Add(2*time.Minute))
		records := []domain.Sub2APIUsageRecord{}
		for _, id := range ids {
			records = append(records, usageRecord(id, fmt.Sprintf("client:other-%d", id)))
		}
		if err := s.ApplyBillingPage(ctx, task, records, total, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(6 * time.Minute)
		return task
	}
	stale := apply([]int64{4, 3}, 4)
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 0 {
		t.Fatal("unfinished sweep advanced checkpoint", n)
	}
	if err := s.ApplyBillingPage(ctx, stale, []domain.Sub2APIUsageRecord{usageRecord(999, "client:stale"), usageRecord(998, "client:stale2")}, 4, now); err == nil {
		t.Fatal("accepted stale cursor")
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_ledger WHERE external_id>=998`); n != 0 {
		t.Fatal("stale page partially committed")
	}
	// A real database reopen, not just a new worker, preserves the in-flight head.
	var seq int
	var name, file string
	if err := s.DB.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	v, _ := secure.New(bytes.Repeat([]byte{4}, 32))
	reopened, err := persistence.Open(file, v)
	if err != nil {
		t.Fatal(err)
	}
	s.DB = reopened.DB
	apply([]int64{2, 1}, 4)
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 4 {
		t.Fatal("saved oldest row instead of first-page head", n)
	}
	apply([]int64{7, 6}, 7)
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 4 {
		t.Fatal("advanced before reaching old boundary", n)
	}
	apply([]int64{5, 4}, 7)
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 7 {
		t.Fatal(n)
	}
	if n := billingCount(t, s, `SELECT page FROM billing_tasks`); n != 1 {
		t.Fatal("did not stop at old boundary", n)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_ledger`); n != 7 {
		t.Fatal("dedup failed", n)
	}
	// The checkpoint does not depend on the cache surviving.
	billingExec(t, s, `DELETE FROM billing_ledger`)
	apply([]int64{8, 7}, 8)
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 8 {
		t.Fatal(n)
	}
}

func TestTimeOrderingUsesTimeBeforeIDAndDeletedBoundaryIsApproximate(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	billingExec(t, s, `UPDATE billing_tasks SET page_size=2`)
	r1, r2 := usageRecord(10, "client:ten"), usageRecord(100, "client:hundred")
	r1.CreatedAt = "2026-12-03T09:30:02Z"
	task := billingTask(t, s, now.Add(2*time.Minute))
	if err := s.ApplyBillingPage(ctx, task, []domain.Sub2APIUsageRecord{r1, r2}, 2, now); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 10 {
		t.Fatal("used max ID instead of latest time", n)
	}
	newer := usageRecord(11, "client:eleven")
	newer.CreatedAt = "2026-12-03T09:30:03Z"
	now = now.Add(6 * time.Minute)
	task = billingTask(t, s, now)
	if err := s.ApplyBillingPage(ctx, task, []domain.Sub2APIUsageRecord{newer, r2}, 2, now); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 10 {
		t.Fatal("missing boundary advanced committed checkpoint", n)
	}
	if n := billingCount(t, s, `SELECT approximate FROM billing_tasks`); n != 1 {
		t.Fatal("deleted boundary not marked approximate")
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_tasks WHERE last_error='checkpoint_missing' AND scan_count=1 AND next_at=?`, now.Add(30*time.Minute).Unix()); n != 1 {
		t.Fatal("missing boundary was certified or not backed off")
	}
}

func TestCachedBillMatchesLaterPendingWithoutNetworkAndDeletesOnMatch(t *testing.T) {
	s, w, account, origin := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("cache match made network request") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	// Queue a different request ID first. Target is returned before the local
	// response metadata is made eligible for the queue.
	billingExec(t, s, `UPDATE proxy_attempts SET data=json_set(data,'$.upstreamClientRequestId','not-yet')`)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	task := billingTask(t, s, now.Add(2*time.Minute))
	r := usageRecord(10, "client:target-id")
	if err := s.ApplyBillingPage(ctx, task, []domain.Sub2APIUsageRecord{r}, 1, now); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := s.DB.QueryRow(`SELECT record FROM billing_ledger`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"CreatedAt", "RequestID", "Model", "RequestTimeMs"} {
		if strings.Contains(raw, field) {
			t.Fatal("unnecessary cache field", field)
		}
	}
	// No match was lost. Add the now-known exact ID and block all networking.
	billingExec(t, s, `UPDATE billing_pending SET upstream_id='client:target-id'`)
	if _, err := s.ReserveBillingRead(ctx, persistence.BillingTask{AccountID: account, Origin: origin}, now, 0); err != nil {
		t.Fatal(err)
	}
	before := billingCount(t, s, `SELECT COUNT(*) FROM billing_reads`)
	if err := w.Tick(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	b, err := s.AttemptBilling(ctx, "local-request", 1)
	if err != nil || b.Status != "matched" || b.ActualCostUSD == nil || *b.ActualCostUSD != "0.000000012345" || b.CacheRead == nil || *b.CacheRead != 12 {
		t.Fatal(b, err)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_ledger`); n != 0 {
		t.Fatal("matched cache not deleted")
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_reads`); n != before {
		t.Fatal("cache used read budget")
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 10 {
		t.Fatal("cache deletion lost checkpoint")
	}
}

func TestCacheExpirationDoesNotExtendOnDuplicateAndKeepsCheckpoint(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	r := usageRecord(10, "client:other")
	if err := s.ApplyBillingPage(ctx, billingTask(t, s, now.Add(2*time.Minute)), []domain.Sub2APIUsageRecord{r}, 1, now); err != nil {
		t.Fatal(err)
	}
	expires := billingCount(t, s, `SELECT expires_at FROM billing_ledger`)
	if expires != now.Add(24*time.Hour).Unix() {
		t.Fatal(expires)
	}
	later := now.Add(6 * time.Minute)
	if err := s.ApplyBillingPage(ctx, billingTask(t, s, later), []domain.Sub2APIUsageRecord{r}, 1, later); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT expires_at FROM billing_ledger`); n != expires {
		t.Fatal("duplicate extended expiration")
	}
	if err := s.MatchCachedBilling(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_ledger`); n != 0 {
		t.Fatal("expired record survived")
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 10 {
		t.Fatal("expiration removed checkpoint")
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_pending WHERE status='pending'`); n != 1 {
		t.Fatal("expiration removed pending")
	}
}

func TestDuplicateProviderRequestIDsCannotChooseFirstRow(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyBillingPage(ctx, billingTask(t, s, now.Add(2*time.Minute)), []domain.Sub2APIUsageRecord{usageRecord(2, "client:target-id"), usageRecord(1, "client:target-id")}, 2, now); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_matches`); n != 0 {
		t.Fatal("ambiguous bill matched")
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_ledger`); n != 2 {
		t.Fatal("ambiguity evidence removed")
	}
}

func TestWorkerContinuesWithinRoundAndWaitsFiveMinutesAfterCompletion(t *testing.T) {
	calls := []int{}
	s, w, _, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		size, _ := strconv.Atoi(q.Get("page_size"))
		calls = append(calls, page)
		if q.Get("sort_by") != "created_at" || q.Get("sort_order") != "desc" {
			t.Error(q)
		}
		items := []any{}
		for i := 25 - (page-1)*size; i > max(25-page*size, 0); i-- {
			items = append(items, record(i, fmt.Sprintf("client:other-%d", i)))
		}
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items, "total": 25, "page": page, "page_size": size}})
	})
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 0 {
		t.Fatal(n)
	}
	if err := w.Tick(ctx, now.Add(2*time.Minute+59*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatal("one-minute continuation gate bypass", calls)
	}
	if err := w.Tick(ctx, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[1] != 2 {
		t.Fatal(calls)
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 25 {
		t.Fatal(n)
	}
	if err := w.Tick(ctx, now.Add(7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatal("started next sweep before five-minute interval", calls)
	}
	if err := w.Tick(ctx, now.Add(8*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[2] != 1 {
		t.Fatal(calls)
	}
	if n := billingCount(t, s, `SELECT scan_count FROM billing_tasks`); n != 2 {
		t.Fatal("did not stop on old head", n)
	}
}

func TestTwentyNewRowsRepeatWholePageWithoutEndingUnfinishedSweep(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	apply := func(high, low int64, total int) {
		t.Helper()
		rows := []domain.Sub2APIUsageRecord{}
		for id := high; id >= low; id-- {
			rows = append(rows, usageRecord(id, fmt.Sprintf("client:row-%d", id)))
		}
		if err := s.ApplyBillingPage(ctx, billingTask(t, s, now.Add(2*time.Minute)), rows, total, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(6 * time.Minute)
	}
	apply(1, 1, 1)   // Previous completed checkpoint is ID 1.
	apply(21, 2, 21) // A reads page 1. This is only an in-flight head, NOT a boundary.
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 1 {
		t.Fatal(n)
	}
	apply(21, 2, 41) // 20 inserts push A's entire page into page 2 at B.
	if n := billingCount(t, s, `SELECT page FROM billing_tasks`); n != 3 {
		t.Fatal("repeated page stopped/restarted sweep", n)
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 1 {
		t.Fatal("mistook repeated page for completed boundary", n)
	}
	apply(1, 1, 41) // Finally reaches the committed checkpoint.
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 21 {
		t.Fatal("lost frozen A head", n)
	}
	apply(41, 22, 41) // Next sweep collects the 20 inserts that arrived during A.
	apply(21, 2, 41)
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 41 {
		t.Fatal(n)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_ledger`); n != 41 {
		t.Fatal("missed or duplicated rows", n)
	}
}

func TestExactCheckpointStopsWithoutPeriodicExtraPage(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	at, _ := time.Parse(time.RFC3339Nano, "2026-12-03T09:30:01Z")
	billingExec(t, s, `UPDATE billing_tasks SET page_size=2,checkpoint_time=?,checkpoint_id=3,scan_count=11`, at.UnixNano())
	if err := s.ApplyBillingPage(ctx, billingTask(t, s, now.Add(2*time.Minute)), []domain.Sub2APIUsageRecord{usageRecord(5, "client:five"), usageRecord(3, "client:three")}, 3, now); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 5 {
		t.Fatal("exact boundary not committed")
	}
	if n := billingCount(t, s, `SELECT lookback FROM billing_tasks`); n != 0 {
		t.Fatal("extra older read scheduled after exact hit")
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_tasks WHERE page=1 AND scan_count=12 AND next_at=?`, now.Add(5*time.Minute).Unix()); n != 1 {
		t.Fatal("next sweep not scheduled after completion")
	}
}

func TestStableSecondRunStopsAtPageOneCheckpoint(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyBillingPage(ctx, billingTask(t, s, now.Add(2*time.Minute)), []domain.Sub2APIUsageRecord{usageRecord(20, "client:new"), usageRecord(19, "client:old")}, 2, now); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 20 {
		t.Fatal(n)
	}
	now = now.Add(6 * time.Minute)
	if err := s.ApplyBillingPage(ctx, billingTask(t, s, now), []domain.Sub2APIUsageRecord{usageRecord(20, "client:new"), usageRecord(19, "client:old")}, 2, now); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT checkpoint_id FROM billing_tasks`); n != 20 {
		t.Fatal("stable poll changed cursor", n)
	}
	if n := billingCount(t, s, `SELECT page FROM billing_tasks`); n != 1 {
		t.Fatal("did not stop at current head", n)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_ledger`); n != 2 {
		t.Fatal("duplicate page accumulated cache rows", n)
	}
}

func TestMidnightAttemptSeedsBothDaysAndNewRequestsPreserveProgress(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 0, 1, 0, 0, time.UTC)
	// The boundary is the business-zone midnight: 23:59:30 on the 3rd and
	// 00:00:30 on the 4th local (+08:00) are the two days a task must be seeded for.
	billingExec(t, s, `UPDATE proxy_attempts SET data=json_set(data,'$.startedAt','2026-12-03T15:59:30Z','$.finishedAt','2026-12-03T16:00:30Z')`)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_tasks WHERE day IN ('2026-12-03','2026-12-04')`); n != 2 {
		t.Fatal(n)
	}
	billingExec(t, s, `UPDATE billing_tasks SET page=4,checkpoint_id=500,head_id=600,cursor_version=2`)
	// Repeated seeding after each tick cannot extend activity or reset a cursor.
	until := billingCount(t, s, `SELECT MAX(active_until) FROM billing_tasks`)
	if err := s.SeedBillingPending(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_tasks WHERE page=4 AND checkpoint_id=500 AND head_id=600 AND cursor_version=2`); n != 2 {
		t.Fatal(n)
	}
	if n := billingCount(t, s, `SELECT MAX(active_until) FROM billing_tasks`); n != until {
		t.Fatal("tick extended scope lifetime")
	}
}

func TestCachedBillNeverMatchesDifferentAccountOrModel(t *testing.T) {
	for _, scope := range []string{"account", "model"} {
		t.Run(scope, func(t *testing.T) {
			s, _, account, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
			ctx := context.Background()
			now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
			if err := s.SeedBillingPending(ctx, now); err != nil {
				t.Fatal(err)
			}
			task := billingTask(t, s, now.Add(2*time.Minute))
			// Temporarily make the local row ineligible while the page is saved.
			billingExec(t, s, `UPDATE billing_pending SET status='unmatchable'`)
			if err := s.ApplyBillingPage(ctx, task, []domain.Sub2APIUsageRecord{usageRecord(10, "client:target-id")}, 1, now); err != nil {
				t.Fatal(err)
			}
			billingExec(t, s, `UPDATE billing_pending SET status='pending'`)
			if scope == "account" {
				billingExec(t, s, `UPDATE billing_ledger SET account_id=?`, account+1)
			} else {
				billingExec(t, s, `UPDATE billing_ledger SET model='different-model'`)
			}
			if err := s.MatchCachedBilling(ctx, now); err != nil {
				t.Fatal(err)
			}
			if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_matches`); n != 0 {
				t.Fatal("cross-scope match")
			}
			if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_pending WHERE status='pending'`); n != 1 {
				t.Fatal("pending consumed")
			}
		})
	}
}

func TestBillingMatchAndCacheDeletionRollBackTogether(t *testing.T) {
	s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	task := billingTask(t, s, now.Add(2*time.Minute))
	billingExec(t, s, `CREATE TRIGGER fail_bill_delete BEFORE DELETE ON billing_ledger BEGIN SELECT RAISE(ABORT,'simulated storage failure'); END`)
	if err := s.ApplyBillingPage(ctx, task, []domain.Sub2APIUsageRecord{usageRecord(10, "client:target-id")}, 1, now); err == nil {
		t.Fatal("expected failure")
	}
	for q, want := range map[string]int64{`SELECT COUNT(*) FROM billing_matches`: 0, `SELECT COUNT(*) FROM billing_ledger`: 0, `SELECT checkpoint_id FROM billing_tasks`: 0, `SELECT COUNT(*) FROM billing_pending WHERE status='pending'`: 1} {
		if n := billingCount(t, s, q); n != want {
			t.Fatal("partially committed", q, n)
		}
	}
	billingExec(t, s, `DROP TRIGGER fail_bill_delete`)
	if err := s.ApplyBillingPage(ctx, task, []domain.Sub2APIUsageRecord{usageRecord(10, "client:target-id")}, 1, now); err != nil {
		t.Fatal(err)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_matches`); n != 1 {
		t.Fatal(n)
	}
}
