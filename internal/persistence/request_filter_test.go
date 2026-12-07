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

// The log page locates a request by upstream source, protocol, stream mode,
// reason code, reconciliation state, time window and pasted identifiers. Each
// dimension must narrow the page on its own and compose with the others.
func TestProxyRequestPageFiltersByUpstreamProtocolBillingAndIdentifiers(t *testing.T) {
	ctx := context.Background()
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(filepath.Join(t.TempDir(), "request-filters.db"), vault)
	require.NoError(t, err)
	defer s.DB.Close()

	siteA, err := s.CreateSite(ctx, domain.Site{Name: "site-a", Platform: "sub2api", BaseURL: "https://a.test", Enabled: true})
	require.NoError(t, err)
	siteB, err := s.CreateSite(ctx, domain.Site{Name: "site-b", Platform: "sub2api", BaseURL: "https://b.test", Enabled: true})
	require.NoError(t, err)
	accountA, err := s.CreateAccount(ctx, domain.Account{SiteID: siteA, Name: "account-a", Enabled: true}, "manage")
	require.NoError(t, err)
	accountB, err := s.CreateAccount(ctx, domain.Account{SiteID: siteB, Name: "account-b", Enabled: true}, "manage")
	require.NoError(t, err)
	tokenA, err := s.CreateAccountToken(ctx, accountA, "key-a", "secret-a", true)
	require.NoError(t, err)
	tokenB, err := s.CreateAccountToken(ctx, accountB, "key-b", "secret-b", true)
	require.NoError(t, err)
	key, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "filters", MaxRpm: 1000, MaxInflight: 10})
	require.NoError(t, err)

	base := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	attempt := func(requestID string, sequence int, token, account, site int64, upstreamID, clientID, status, reason string, at time.Time) domain.ProxyAttempt {
		return domain.ProxyAttempt{RequestID: requestID, Sequence: sequence, SiteID: site, AccountID: account, TokenID: token, ChannelID: 1, UpstreamModel: "upstream-model", UpstreamProtocol: "chat", Protocol: "chat", Status: status, Reason: reason, StartedAt: at.Format(time.RFC3339Nano), FinishedAt: at.Add(time.Second).Format(time.RFC3339Nano), DurationMs: 1000, UpstreamRequestID: upstreamID, UpstreamClientRequestID: clientID}
	}
	finish := func(v domain.ProxyRequest, attempts ...domain.ProxyAttempt) {
		v.Status = "running"
		require.NoError(t, s.BeginProxyRequest(ctx, v))
		for _, a := range attempts {
			require.NoError(t, s.SaveAttempt(ctx, a))
		}
		v.AttemptCount = len(attempts)
		require.NoError(t, s.FinishProxyRequest(ctx, v, 0, 0))
	}

	// req-1: one attempt on site A, chat + stream, succeeded.
	finish(domain.ProxyRequest{ID: "req-1", KeyID: key.ID, KeyName: "filters", RouteID: 1, Model: "model-a", Protocol: "chat", Stream: true, StartedAt: base.Format(time.RFC3339Nano), FinishedAt: base.Add(time.Second).Format(time.RFC3339Nano), DurationMs: 1000, Status: "succeeded"},
		attempt("req-1", 1, tokenA, accountA, siteA, "up-111", "client-111", "succeeded", "", base))
	// req-2: switched from site A to site B, messages + buffered, upstream error.
	finish(domain.ProxyRequest{ID: "req-2", KeyID: key.ID, KeyName: "filters", RouteID: 1, Model: "model-b", Protocol: "messages", StartedAt: base.Add(time.Minute).Format(time.RFC3339Nano), FinishedAt: base.Add(time.Minute).Add(time.Second).Format(time.RFC3339Nano), DurationMs: 1000, Status: "upstream_error", ErrorCode: "upstream_http_error"},
		attempt("req-2", 1, tokenA, accountA, siteA, "up-211", "client-211", "upstream_error", "upstream_rate_limited", base.Add(time.Minute)),
		attempt("req-2", 2, tokenB, accountB, siteB, "up-222", "client-222", "upstream_error", "upstream_http_error", base.Add(time.Minute)))
	// req-3: never reached an upstream.
	finish(domain.ProxyRequest{ID: "req-3", KeyID: key.ID, KeyName: "filters", RouteID: 1, Model: "model-a", Protocol: "responses", Stream: true, StartedAt: base.Add(2 * time.Minute).Format(time.RFC3339Nano), FinishedAt: base.Add(2 * time.Minute).Format(time.RFC3339Nano), DurationMs: 5, Status: "no_candidate", ErrorCode: "no_eligible_upstream"})

	day := base.Format("2006-01-02")
	_, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing) VALUES('req-1',1,?,?,'https://a.test','client-111','upstream-model',?,?,'matched','{"status":"matched"}')`, accountA, siteA, day, base.Unix())
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO billing_pending(request_id,sequence,account_id,site_id,origin,upstream_id,model,day,queued_at,status,billing) VALUES('req-2',2,?,?,'https://b.test','client-222','upstream-model',?,?,'pending','{"status":"pending"}')`, accountB, siteB, day, base.Unix())
	require.NoError(t, err)

	ids := func(filter RequestFilter) []string {
		t.Helper()
		page, err := s.ProxyRequestPage(ctx, 1, 20, 0, "", filter)
		require.NoError(t, err)
		out := []string{}
		for _, item := range page.Items {
			out = append(out, item.ID)
		}
		require.EqualValues(t, len(out), page.Total, "total must match the returned rows")
		return out
	}
	yes, no := true, false

	require.ElementsMatch(t, []string{"req-1", "req-2"}, ids(RequestFilter{SiteID: siteA}), "site A served both requests")
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{SiteID: siteB}))
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{AccountID: accountB}))
	require.ElementsMatch(t, []string{"req-1", "req-2"}, ids(RequestFilter{TokenID: tokenA}))
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{Protocol: "messages"}))
	require.ElementsMatch(t, []string{"req-1", "req-3"}, ids(RequestFilter{Stream: &yes}))
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{Stream: &no}))
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{ErrorCode: "upstream_http_error"}))
	require.ElementsMatch(t, []string{"req-1"}, ids(RequestFilter{Billing: "matched"}))
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{Billing: "pending"}))
	require.ElementsMatch(t, []string{"req-3"}, ids(RequestFilter{Billing: "none"}), "a request without reconciliation rows")
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{Query: "up-222"}), "upstream response id")
	require.ElementsMatch(t, []string{"req-1"}, ids(RequestFilter{Query: "client-111"}), "client request id used for reconciliation")
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{Query: "req-2"}), "request id")
	require.ElementsMatch(t, []string{}, ids(RequestFilter{Query: "%"}), "a literal percent sign must not act as a wildcard")
	require.ElementsMatch(t, []string{"req-2", "req-3"}, ids(RequestFilter{From: base.Add(time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z")}))
	require.ElementsMatch(t, []string{"req-1"}, ids(RequestFilter{To: base.Add(time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z")}))
	require.ElementsMatch(t, []string{"req-2"}, ids(RequestFilter{SiteID: siteA, Protocol: "messages", Switched: true}), "dimensions compose")
	require.ElementsMatch(t, []string{"req-1", "req-2", "req-3"}, ids(RequestFilter{}), "an empty filter still lists everything")
}
