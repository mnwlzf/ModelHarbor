package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

// The list and the summary share one WHERE clause, so a multi-value status
// filter has to narrow both the same way — and a single value has to keep the
// comparison it always had.
func TestRequestWhereAcceptsSeveralStatuses(t *testing.T) {
	where, args := requestWhere(0, "succeeded", RequestFilter{})
	require.Contains(t, where, " AND status=?")
	require.NotContains(t, where, "status IN")
	require.Equal(t, []any{"succeeded"}, args)

	where, args = requestWhere(0, "succeeded,upstream_error", RequestFilter{})
	require.Contains(t, where, " AND status IN (?,?)")
	require.Equal(t, []any{"succeeded", "upstream_error"}, args)

	// Duplicates collapse to the single comparison and blank items are skipped.
	where, args = requestWhere(0, "succeeded,,succeeded, ,", RequestFilter{})
	require.Contains(t, where, " AND status=?")
	require.Equal(t, []any{"succeeded"}, args)

	where, args = requestWhere(0, ",", RequestFilter{})
	require.NotContains(t, where, "status")
	require.Empty(t, args)

	where, args = requestWhere(0, "", RequestFilter{})
	require.NotContains(t, where, "status")
	require.Empty(t, args)
}

// The same filter over real rows: several statuses at once, a single status
// unchanged, and the summary describing exactly what the list shows.
func TestProxyRequestsFilterBySeveralStatuses(t *testing.T) {
	ctx := context.Background()
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "request-status.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()

	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "status", MaxRpm: 1000, MaxInflight: 10})
	require.NoError(t, err)
	start := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	seed := func(id, status string) {
		t.Helper()
		v := domain.ProxyRequest{ID: id, KeyID: key.ID, KeyName: "status", RouteID: 1, Model: "model-a", Protocol: "chat", StartedAt: start.Format(time.RFC3339Nano), Status: "running"}
		require.NoError(t, s.BeginProxyRequest(ctx, v))
		v.Status = status
		require.NoError(t, s.FinishProxyRequest(ctx, v, 0, 0))
	}
	seed("req-ok", "succeeded")
	seed("req-upstream", "upstream_error")
	seed("req-stream", "stream_interrupted")
	seed("req-rejected", "rejected")
	every := []string{"req-ok", "req-upstream", "req-stream", "req-rejected"}
	failures := []string{"req-upstream", "req-stream"}

	ids := func(status string) []string {
		t.Helper()
		page, err := s.ProxyRequestPage(ctx, 1, 20, 0, status, RequestFilter{})
		require.NoError(t, err)
		out := []string{}
		for _, item := range page.Items {
			out = append(out, item.ID)
		}
		require.EqualValues(t, len(out), page.Total, status)
		return out
	}
	summaryTotal := func(status string) int {
		t.Helper()
		v, err := s.ProxyRequestSummary(ctx, 0, status, RequestFilter{})
		require.NoError(t, err)
		return v.Total
	}

	for _, test := range []struct {
		status string
		want   []string
	}{
		{"upstream_error", []string{"req-upstream"}},
		{"upstream_error,stream_interrupted", failures},
		{"stream_interrupted,upstream_error", failures},
		{"upstream_error,upstream_error", []string{"req-upstream"}},
		{",upstream_error,,stream_interrupted,", failures},
		{"", every},
		{",", every},
	} {
		got := ids(test.status)
		require.ElementsMatch(t, test.want, got, test.status)
		require.EqualValues(t, len(got), summaryTotal(test.status), "summary and list disagree for %q", test.status)
	}

	// The status filter still composes with the other dimensions.
	page, err := s.ProxyRequestPage(ctx, 1, 20, 0, "upstream_error,rejected", RequestFilter{Model: "model-a"})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"req-upstream", "req-rejected"}, idsOf(page))
}

func idsOf(page domain.RequestPage) []string {
	out := []string{}
	for _, item := range page.Items {
		out = append(out, item.ID)
	}
	return out
}
