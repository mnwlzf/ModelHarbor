package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// An attempt that never received a response (timeout, connection reset, caller
// gone) has no headers to capture, which is a different cause from a provider
// that answered without a usable X-Client-Request-ID. Both stay unmatchable, but
// the panel has to name the real one or operators chase an upstream header
// problem that does not exist.
func TestUnmatchableBillingSeparatesMissingResponseFromMissingHeader(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	cases := []struct {
		id     string
		http   int
		status string
		want   string
	}{
		{"no-response", 0, "outcome_unknown", "upstream_response_missing"},
		{"header-absent", 200, "succeeded", "upstream_client_request_id_missing"},
	}
	for _, tc := range cases {
		site, _, err := s.TokenOwner(ctx, token)
		require.NoError(t, err)
		key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: tc.id, MaxRpm: 100, MaxInflight: 10})
		require.NoError(t, err)
		req := domain.ProxyRequest{ID: tc.id, KeyID: key.ID, RouteID: 1, Status: "running", StartedAt: now.Add(-time.Minute).Format(time.RFC3339Nano)}
		require.NoError(t, s.BeginProxyRequest(ctx, req))
		attempt := domain.ProxyAttempt{
			RequestID: tc.id, Sequence: 1, SiteID: site.ID, AccountID: account, TokenID: token,
			UpstreamModel: "m", Status: tc.status, HTTPStatus: tc.http,
			StartedAt: now.Add(-time.Minute).Format(time.RFC3339Nano), FinishedAt: now.Format(time.RFC3339Nano),
		}
		require.NoError(t, s.SaveAttempt(ctx, attempt))
		req.Status, req.AttemptCount = "succeeded", 1
		require.NoError(t, s.FinishProxyRequest(ctx, req, 0, 0))
	}
	require.NoError(t, s.SeedBillingPending(ctx, now))
	for _, tc := range cases {
		b, err := s.AttemptBilling(ctx, tc.id, 1)
		require.NoError(t, err)
		require.EqualValues(t, "unmatchable", b.Status, "%s", tc.id)
		require.EqualValues(t, tc.want, b.ReconcileError, "%s", tc.id)
		require.EqualValues(t, "", b.RequestID, "%s", tc.id)
	}
	// A record with no correlation ID must never create a bill task: there is
	// nothing to look up, and polling would only burn the origin budget.
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 0, len(tasks), "%+v", tasks)
}

// Rows written before the split all say "missing X-Client-Request-ID". Only the
// ones whose attempt never got a response are relabelled; an answered attempt
// keeps the original code because there the header really was absent.
func TestMigrationRelabelsOnlyUnansweredUnmatchableRows(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	site, _, err := s.TokenOwner(ctx, token)
	require.NoError(t, err)
	for _, tc := range []struct {
		id   string
		http int
	}{{"unanswered", 0}, {"answered", 200}} {
		key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: tc.id, MaxRpm: 100, MaxInflight: 10})
		require.NoError(t, err)
		req := domain.ProxyRequest{ID: tc.id, KeyID: key.ID, RouteID: 1, Status: "running", StartedAt: now.Add(-time.Minute).Format(time.RFC3339Nano)}
		require.NoError(t, s.BeginProxyRequest(ctx, req))
		attempt := domain.ProxyAttempt{
			RequestID: tc.id, Sequence: 1, SiteID: site.ID, AccountID: account, TokenID: token,
			UpstreamModel: "m", Status: "succeeded", HTTPStatus: tc.http,
			StartedAt: now.Add(-time.Minute).Format(time.RFC3339Nano), FinishedAt: now.Format(time.RFC3339Nano),
		}
		require.NoError(t, s.SaveAttempt(ctx, attempt))
	}
	// Write the historical label the way the old code did, then replay the migration.
	_, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing)
 VALUES('unanswered',1,?,?,'https://example.test','','m','2026-12-07',?,'unmatchable',?),('answered',1,?,?,'https://example.test','','m','2026-12-07',?,'unmatchable',?)`,
		account, site.ID, now.Add(-time.Hour).Unix(), `{"status":"unmatchable","reconcileError":"upstream_client_request_id_missing"}`,
		account, site.ID, now.Add(-time.Hour).Unix(), `{"status":"unmatchable","reconcileError":"upstream_client_request_id_missing"}`)
	require.NoError(t, err)
	_, err = s.DB.Exec(`DELETE FROM schema_migrations WHERE name='billing_response_missing_v1'`)
	require.NoError(t, err)
	require.NoError(t, s.migrateBillingMissingReason())
	var unanswered, answered string
	require.NoError(t, s.DB.QueryRow(`SELECT json_extract(billing,'$.reconcileError') FROM billing_pending WHERE request_id='unanswered'`).Scan(&unanswered))
	require.NoError(t, s.DB.QueryRow(`SELECT json_extract(billing,'$.reconcileError') FROM billing_pending WHERE request_id='answered'`).Scan(&answered))
	require.EqualValues(t, "upstream_response_missing", unanswered)
	require.EqualValues(t, "upstream_client_request_id_missing", answered)
	// Replaying the migration must not undo a corrected row.
	require.NoError(t, s.migrateBillingMissingReason())
	require.NoError(t, s.DB.QueryRow(`SELECT json_extract(billing,'$.reconcileError') FROM billing_pending WHERE request_id='unanswered'`).Scan(&unanswered))
	require.EqualValues(t, "upstream_response_missing", unanswered)
}
