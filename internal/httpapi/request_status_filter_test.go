package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

// The overview asks for "the recent failures" in one request, so status accepts
// a comma-separated list. Every value is validated exactly like a single status
// always was, blank items are skipped, duplicates collapse, and the list and
// the summary must narrow identically.
func TestRequestStatusFilterAcceptsSeveralValues(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	key, _, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "status-filter", MaxRpm: 1000, MaxInflight: 10})
	require.NoError(t, err)
	start := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	seed := func(id, status string) {
		t.Helper()
		v := domain.ProxyRequest{ID: id, KeyID: key.ID, KeyName: "status-filter", RouteID: 1, Model: "model-a", Protocol: "chat", StartedAt: start.Format(time.RFC3339Nano), Status: "running"}
		require.NoError(t, store.BeginProxyRequest(ctx, v))
		v.Status = status
		require.NoError(t, store.FinishProxyRequest(ctx, v, 0, 0))
	}
	seed("req-ok", "succeeded")
	seed("req-upstream", "upstream_error")
	seed("req-stream", "stream_interrupted")
	seed("req-cancelled", "cancelled")
	every := []string{"req-ok", "req-upstream", "req-stream", "req-cancelled"}
	failures := []string{"req-upstream", "req-stream"}

	ids := func(query string) []string {
		t.Helper()
		w := call(h, "GET", "/api/v1/admin/requests?"+query, "", "test-admin-token")
		require.EqualValues(t, http.StatusOK, w.Code, "%s %v", query, w.Body.String())
		var doc domain.RequestPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
		out := []string{}
		for _, item := range doc.Items {
			out = append(out, item.ID)
		}
		require.EqualValues(t, len(out), doc.Total, query)
		return out
	}
	summaryTotal := func(query string) int {
		t.Helper()
		w := call(h, "GET", "/api/v1/admin/requests/summary?"+query, "", "test-admin-token")
		require.EqualValues(t, http.StatusOK, w.Code, "%s %v", query, w.Body.String())
		var doc domain.RequestSummary
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
		return doc.Total
	}

	for _, test := range []struct {
		query string
		want  []string
	}{
		{"status=upstream_error", []string{"req-upstream"}},
		{"status=upstream_error,stream_interrupted", failures},
		{"status=stream_interrupted,upstream_error", failures},
		{"status=upstream_error,cancelled", []string{"req-upstream", "req-cancelled"}},
		{"status=upstream_error,upstream_error", []string{"req-upstream"}},
		{"status=,upstream_error,,stream_interrupted,", failures},
		{"status=upstream_error,%20,stream_interrupted", failures},
		{"status=", every},
		{"status=,", every},
		{"", every},
	} {
		got := ids(test.query)
		require.ElementsMatch(t, test.want, got, test.query)
		require.EqualValues(t, len(got), summaryTotal(test.query), "summary and list disagree for %q", test.query)
	}

	// An unknown value is rejected the same way a single unknown status always
	// was, wherever it sits in the list.
	for _, bad := range []string{"status=bogus", "status=upstream_error,bogus", "status=bogus,upstream_error", "status=upstream_error,%20rejected"} {
		for _, path := range []string{"/api/v1/admin/requests?", "/api/v1/admin/requests/summary?"} {
			w := call(h, "GET", path+bad, "", "test-admin-token")
			require.EqualValues(t, http.StatusBadRequest, w.Code, "%s%s must be rejected: %v", path, bad, w.Body.String())
			var doc struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
			require.Equal(t, "invalid_status", doc.Error.Code)
			require.Equal(t, "状态无效", doc.Error.Message)
		}
	}
}
