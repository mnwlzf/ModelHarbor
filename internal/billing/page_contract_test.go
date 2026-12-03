package billing

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestMalformedPageDoesNotAdvanceOrResetProtection(t *testing.T) {
	var reads atomic.Int32
	s, w, _, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		rw.Header().Set("Content-Type", "application/json")
		io.WriteString(rw, `{"code":0,"data":{"items":[],"page":1,"page_size":20}}`)
	})
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	var page, ledger, used int
	var state string
	for q, dst := range map[string]*int{"SELECT page FROM billing_tasks": &page, "SELECT COUNT(*) FROM billing_ledger": &ledger, "SELECT COUNT(*) FROM billing_reads": &used} {
		if err := s.DB.QueryRow(q).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB.QueryRow("SELECT status FROM billing_pending").Scan(&state); err != nil {
		t.Fatal(err)
	}
	if page != 1 || ledger != 0 || used != 1 || state != "pending" {
		t.Fatal(page, ledger, used, state)
	}
	w = New(s)
	if err := w.Tick(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if reads.Load() != 1 {
		t.Fatal("restart bypassed failure cooldown", reads.Load())
	}
}
