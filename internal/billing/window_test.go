package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"modelharbor/internal/domain"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestCheckpointRequiresBothTimestampAndIDAndCannotStopOnOlderRow(t *testing.T) {
	for _, kind := range []string{"same-time-only", "same-id-only"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _, _ := fixture(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected network") })
			ctx := context.Background()
			now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
			if err := s.SeedBillingPending(ctx, now); err != nil {
				t.Fatal(err)
			}
			point, _ := time.Parse(time.RFC3339, "2026-12-03T09:30:01Z")
			billingExec(t, s, `UPDATE billing_tasks SET page_size=2,checkpoint_time=?,checkpoint_id=3`, point.UnixNano())
			first := []domain.Sub2APIUsageRecord{usageRecord(5, "client:five"), usageRecord(2, "client:two")}
			if kind == "same-id-only" {
				first[0].CreatedAt = "2026-12-03T09:30:02Z"
				first[1] = usageRecord(3, "client:three")
				first[1].CreatedAt = "2026-12-03T09:30:00Z"
			}
			if err := s.ApplyBillingPage(ctx, billingTask(t, s, now.Add(2*time.Minute)), first, 4, now); err != nil {
				t.Fatal(err)
			}
			if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_tasks WHERE page=2 AND checkpoint_id=3 AND scan_count=0 AND next_at=?`, now.Add(time.Minute).Unix()); n != 1 {
				t.Fatal("stopped on partial boundary match or older row")
			}
			older := []domain.Sub2APIUsageRecord{usageRecord(1, "client:one"), usageRecord(0, "client:zero")}
			// Use legal, descending IDs at an earlier time; a date-end fallback must
			// report the absent anchor instead of advancing the committed checkpoint.
			older[0].ID = 101
			older[1].ID = 100
			older[0].CreatedAt = "2026-12-03T09:29:59Z"
			older[1].CreatedAt = older[0].CreatedAt
			if err := s.ApplyBillingPage(ctx, billingTask(t, s, now.Add(2*time.Minute)), older, 4, now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_tasks WHERE page=1 AND checkpoint_id=3 AND scan_count=0 AND last_error='checkpoint_missing'`); n != 1 {
				t.Fatal("missing anchor falsely marked complete")
			}
		})
	}
}

func TestMatchedBillsAndExpiredActivityDoNotStopAnUnfinishedWindow(t *testing.T) {
	calls := []int{}
	s, w, _, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
		calls = append(calls, page)
		items := []any{}
		for id := 25 - (page-1)*size; id > max(25-page*size, 0); id-- {
			request := fmt.Sprintf("client:other-%d", id)
			if id == 25 {
				request = "client:target-id"
			}
			items = append(items, record(id, request))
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
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_pending WHERE status='pending'`); n != 0 {
		t.Fatal("fixture should match first page")
	}
	billingExec(t, s, `UPDATE billing_tasks SET active_until=0`)
	if err := w.Tick(ctx, now.Add(2*time.Minute+30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatal("minimum page gap bypassed", calls)
	}
	if err := w.Tick(ctx, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[1] != 2 {
		t.Fatal("pending zero or expired activity ended pagination", calls)
	}
	if n := billingCount(t, s, `SELECT COUNT(*) FROM billing_tasks WHERE checkpoint_id=25 AND page=1 AND scan_count=1`); n != 1 {
		t.Fatal("full bootstrap window did not complete")
	}
}
