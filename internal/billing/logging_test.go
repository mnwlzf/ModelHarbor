package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"modelharbor/internal/diagnostics"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBillingPageLogsShowCursorProgressWithoutCredentialsOrPayload(t *testing.T) {
	var logs bytes.Buffer
	calls := 0
	s, w, account, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) {
		calls++
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
		items := []any{}
		for id := 25 - (page-1)*size; id > max(25-page*size, 0); id-- {
			items = append(items, record(id, fmt.Sprintf("client:other-%d", id)))
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items, "total": 25, "page": page, "page_size": size}})
	})
	w.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBillingPageSize(ctx, account, 20); err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(6 * time.Minute)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	output := logs.String()
	for _, event := range []string{"billing.page_started", "billing.page_committed"} {
		if !strings.Contains(output, event) {
			t.Fatalf("missing %s: %s", event, output)
		}
	}
	if !strings.Contains(output, `"page":1`) || !strings.Contains(output, `"next_page":2`) || !strings.Contains(output, `"completed_rounds":0`) {
		t.Fatalf("page progress not diagnostic: %s", output)
	}
	for _, secret := range []string{"management-secret", "invocation-secret", "Authorization", "Bearer", "client:target-id", "provider-response-id", "actual_cost", "0.000000012345", "private-user-content"} {
		if strings.Contains(output, secret) {
			t.Fatalf("secret/payload entered logs: %s", output)
		}
	}
	if calls != 2 {
		t.Fatal("unexpected reads", calls)
	}
}

func TestBillingMatchLogsOnlyAfterCommitAndLinkOriginalRequest(t *testing.T) {
	var logs bytes.Buffer
	s, w, _, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{record(1, "client:target-id")}, "total": 1, "page": 1, "page_size": 20}})
	})
	w.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, now := context.Background(), time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`CREATE TRIGGER fail_cursor BEFORE UPDATE ON billing_tasks BEGIN SELECT RAISE(ABORT,'private-trigger-error'); END`); err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(ctx, now.Add(2*time.Minute)); err == nil {
		t.Fatal("expected rollback")
	}
	if strings.Contains(logs.String(), "billing.request_matched") || strings.Contains(logs.String(), "private-trigger-error") {
		t.Fatal("rolled back match or raw SQL error logged", logs.String())
	}
	var count int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM billing_matches`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err := s.DB.Exec(`DROP TRIGGER fail_cursor`); err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(ctx, now.Add(8*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "billing.request_matched") || !strings.Contains(logs.String(), `"request_id":"local-request"`) || !strings.Contains(logs.String(), diagnostics.Ref("client:target-id")) {
		t.Fatal("match cannot be joined to request", logs.String())
	}
	for _, secret := range []string{"client:target-id", "management-secret", "invocation-secret", "provider-response-id"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("raw secret or external ID logged", secret)
		}
	}
}
