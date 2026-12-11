package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// The overview strip above the request table is only trustworthy if it counts
// exactly what the table lists. This pins that contract at the HTTP layer and
// checks that the summary rejects the same malformed filters as the list.
func TestRequestSummaryAgreesWithTheListOnEveryFilter(t *testing.T) {
	h, store := handler(t)
	ctx := context.Background()
	key, _, err := store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "summary", MaxRpm: 1000, MaxInflight: 10})
	require.NoError(t, err)
	start := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	seed := func(id, model, status string, duration int64, errorCode string, attempts int) {
		t.Helper()
		v := domain.ProxyRequest{ID: id, KeyID: key.ID, KeyName: "summary", RouteID: 1, Model: model, Protocol: "chat", StartedAt: start.Format(time.RFC3339Nano), Status: "running"}
		require.NoError(t, store.BeginProxyRequest(ctx, v))
		v.Status = status
		v.DurationMs = duration
		v.ErrorCode = errorCode
		v.AttemptCount = attempts
		require.NoError(t, store.FinishProxyRequest(ctx, v, 0, 0))
	}
	seed("req-ok", "model-a", "succeeded", 200, "", 1)
	seed("req-bad", "model-a", "upstream_error", 800, "upstream_timeout", 2)
	seed("req-bad-2", "model-b", "upstream_error", 400, "upstream_timeout", 1)

	summary := func(query string) map[string]any {
		t.Helper()
		w := call(h, "GET", "/api/v1/admin/requests/summary?"+query, "", "test-admin-token")
		require.EqualValues(t, http.StatusOK, w.Code, "%v %v", w.Code, w.Body.String())
		var doc map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
		return doc
	}
	listTotal := func(query string) int {
		t.Helper()
		w := call(h, "GET", "/api/v1/admin/requests?"+query, "", "test-admin-token")
		require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
		var doc struct{ Total int }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
		return doc.Total
	}

	for _, query := range []string{
		"",
		"model=model-a",
		"status=upstream_error",
		"switched=true",
		"errorCode=upstream_timeout",
		"model=model-b&status=upstream_error",
	} {
		got := summary(query)
		require.EqualValues(t, listTotal(query), got["total"], fmt.Sprintf("summary and list disagree for %q", query))
	}

	all := summary("")
	require.EqualValues(t, 3, all["total"])
	require.EqualValues(t, 1, all["switched"])
	require.EqualValues(t, 3, all["durationMs"].(map[string]any)["sampled"], "every finished request is a latency sample")
	require.EqualValues(t, 400, all["durationMs"].(map[string]any)["p50"])

	failed := summary("status=upstream_error")
	require.EqualValues(t, 2, failed["total"])
	require.EqualValues(t, 1, failed["switched"], "the failed request that retried another candidate still counts as switched")
	reasons := failed["reasons"].([]any)
	require.Len(t, reasons, 1)
	require.EqualValues(t, "upstream_timeout", reasons[0].(map[string]any)["name"])
	require.EqualValues(t, 2, reasons[0].(map[string]any)["count"])

	// A filter that matches nothing answers with zeros, not an error.
	none := summary("model=missing-model")
	require.EqualValues(t, 0, none["total"])
	require.Empty(t, none["byStatus"])
	require.Empty(t, none["reasons"])
	require.Empty(t, none["models"])

	// Malformed filters are rejected before any counting happens.
	for _, bad := range []string{"status=bogus", "bogus=1&model=%20bad%20", "from=not-a-time", "siteId=0", "stream=maybe"} {
		w := call(h, "GET", "/api/v1/admin/requests/summary?"+bad, "", "test-admin-token")
		require.EqualValues(t, http.StatusBadRequest, w.Code, fmt.Sprintf("%q must be rejected", bad))
	}
	// The literal route must never be mistaken for a request ID.
	w := call(h, "GET", "/api/v1/admin/requests/summary", "", "")
	require.EqualValues(t, http.StatusUnauthorized, w.Code)
}
