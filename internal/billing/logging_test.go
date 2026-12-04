package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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
