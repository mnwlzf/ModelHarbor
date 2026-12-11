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

// The summary above the log table must describe the same rows the table shows.
// These fixtures pin the counting rules: a running row is in the totals but not
// in the latency shape, an unreported usage is counted but not summed, and an
// empty reason code is not a failure reason.
func TestProxyRequestSummaryCountsShapesAndFilters(t *testing.T) {
	ctx := context.Background()
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "request-summary.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()

	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: "https://a.test", Enabled: true})
	require.NoError(t, err)
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "manage")
	require.NoError(t, err)
	token, err := s.CreateAccountToken(ctx, account, "upstream", "secret", true)
	require.NoError(t, err)
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "summary", MaxRpm: 1000, MaxInflight: 10})
	require.NoError(t, err)

	usage := func(input, output int64) domain.Usage {
		return domain.Usage{Input: &input, Output: &output, Source: "upstream_reported"}
	}
	seed := func(v domain.ProxyRequest) {
		v.KeyID = key.ID
		v.KeyName = "summary"
		v.RouteID = 1
		v.StartedAt = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
		require.NoError(t, s.BeginProxyRequest(ctx, v))
	}
	finish := func(v domain.ProxyRequest, attempts int) {
		v.KeyID = key.ID
		v.KeyName = "summary"
		v.RouteID = 1
		v.StartedAt = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
		// The row is inserted as running and finalized with the intended status;
		// overwriting the caller's status would make every fixture look running.
		final := v
		begin := v
		begin.Status = "running"
		require.NoError(t, s.BeginProxyRequest(ctx, begin))
		final.AttemptCount = attempts
		require.NoError(t, s.FinishProxyRequest(ctx, final, 0, 0))
	}
	attempt := func(requestID string, sequence int) domain.ProxyAttempt {
		return domain.ProxyAttempt{RequestID: requestID, Sequence: sequence, SiteID: site, AccountID: account, TokenID: token, ChannelID: 1, UpstreamModel: "upstream", UpstreamProtocol: "chat", Protocol: "chat", Status: "succeeded", StartedAt: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano), DurationMs: 100}
	}

	// req-a: one attempt, reported usage, 100 ms.
	finish(domain.ProxyRequest{ID: "req-a", Model: "model-1", Status: "succeeded", DurationMs: 100, Usage: usage(10, 5)}, 1)
	require.NoError(t, s.SaveAttempt(ctx, attempt("req-a", 1)))
	// req-b: switched candidates, unreported usage, 300 ms.
	finish(domain.ProxyRequest{ID: "req-b", Model: "model-2", Status: "upstream_error", ErrorCode: "upstream_timeout", DurationMs: 300}, 2)
	require.NoError(t, s.SaveAttempt(ctx, attempt("req-b", 1)))
	require.NoError(t, s.SaveAttempt(ctx, attempt("req-b", 2)))
	// req-c: same reason, reported usage, 900 ms.
	finish(domain.ProxyRequest{ID: "req-c", Model: "model-2", Status: "upstream_error", ErrorCode: "upstream_timeout", DurationMs: 900, Usage: usage(20, 0)}, 1)
	// req-d: still running, so it must not drag the percentiles down.
	seed(domain.ProxyRequest{ID: "req-d", Model: "model-1", Status: "running", DurationMs: 50})

	all, err := s.ProxyRequestSummary(ctx, 0, "", RequestFilter{})
	require.NoError(t, err)
	require.EqualValues(t, 4, all.Total, "every status counts toward the total")
	require.EqualValues(t, 1, all.Switched, "only the request that switched candidates is counted")
	require.Equal(t, []domain.RequestSummaryBucket{
		{Name: "upstream_error", Count: 2},
		{Name: "running", Count: 1},
		{Name: "succeeded", Count: 1},
	}, all.ByStatus)
	require.Equal(t, []domain.RequestSummaryBucket{{Name: "upstream_timeout", Count: 2}}, all.Reasons, "an empty reason code is not a failure reason")
	require.Equal(t, []domain.RequestSummaryBucket{{Name: "model-1", Count: 2}, {Name: "model-2", Count: 2}}, all.Models)
	require.EqualValues(t, 3, all.DurationMs.Sampled, "a running request has no final duration to sample")
	require.EqualValues(t, 300, all.DurationMs.P50)
	require.EqualValues(t, 900, all.DurationMs.P95)
	require.EqualValues(t, 900, all.DurationMs.Max)
	require.EqualValues(t, 30, all.Usage.Input, "only reported usage is summed")
	require.EqualValues(t, 5, all.Usage.Output)
	require.EqualValues(t, 2, all.Usage.Reported, "unreported usage stays unknown instead of becoming zero")

	// A model filter narrows the summary exactly like it narrows the table.
	narrowed, err := s.ProxyRequestSummary(ctx, 0, "", RequestFilter{Model: "model-2"})
	require.NoError(t, err)
	require.EqualValues(t, 2, narrowed.Total)
	require.EqualValues(t, 2, narrowed.DurationMs.Sampled)
	require.EqualValues(t, 300, narrowed.DurationMs.P50)
	require.EqualValues(t, 900, narrowed.DurationMs.P95)
	require.Empty(t, narrowed.Models[1:], "a filtered summary lists the models it actually contains")

	// A status filter composes with the model filter.
	byStatus, err := s.ProxyRequestSummary(ctx, 0, "running", RequestFilter{})
	require.NoError(t, err)
	require.EqualValues(t, 1, byStatus.Total)
	require.EqualValues(t, 0, byStatus.DurationMs.Sampled)
	require.EqualValues(t, 0, byStatus.DurationMs.P50, "no finished request means no latency claim")

	// An empty window is an answer, not an error: zeros and empty lists.
	empty, err := s.ProxyRequestSummary(ctx, 0, "", RequestFilter{Model: "missing-model"})
	require.NoError(t, err)
	require.EqualValues(t, 0, empty.Total)
	require.EqualValues(t, 0, empty.DurationMs.Sampled)
	require.Empty(t, empty.ByStatus)
	require.Empty(t, empty.Reasons)
	require.Empty(t, empty.Models)
	require.EqualValues(t, 0, empty.Usage.Reported)
}
