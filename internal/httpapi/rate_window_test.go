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

// seedLedgerRate writes what billing reconciliation records for a matched
// provider usage row.
func seedLedgerRate(t *testing.T, s *Server, tokenID int64, rate float64, occurredAt, matchedAt time.Time) {
	t.Helper()
	_, err := s.Store.DB.Exec(`INSERT INTO token_log_rates(token_id,rate,occurred_at,matched_at,request_id) VALUES(?,?,?,?,'')
	 ON CONFLICT(token_id) DO UPDATE SET rate=excluded.rate,occurred_at=excluded.occurred_at,matched_at=excluded.matched_at`,
		tokenID, rate, occurredAt.Unix(), matchedAt.Unix())
	require.NoError(t, err)
}

// The upstream key list must show the ledger rate, when it was obtained, and
// whether it still agrees with the snapshot — that is what an operator needs to
// understand why a rate window admits or refuses a key.
func TestAccountTokensExposeLedgerRateAndDrift(t *testing.T) {
	s, store := catalogServer(t)
	ctx := context.Background()
	siteID := seedSite(t, store, "自己")
	accountID := seedAccount(t, store, siteID, "zf")
	token := seedToken(t, store, accountID, "ds", "sk-ds")
	snapshot := 0.05
	require.NoError(t, store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: &snapshot,
		ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}))
	matchedAt := time.Now().UTC().Truncate(time.Second)
	seedLedgerRate(t, s, token, 0.12, matchedAt.Add(-time.Minute), matchedAt)

	h := s.Handler()
	read := func() []domain.AccountToken {
		t.Helper()
		w := request(h, http.MethodGet, "/api/v1/admin/accounts/"+itoa(accountID)+"/tokens", "", true)
		require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
		var items []domain.AccountToken
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &items), w.Body.String())
		return items
	}
	items := read()
	require.Len(t, items, 1)
	require.NotNil(t, items[0].LogRate)
	require.Equal(t, 0.12, *items[0].LogRate)
	require.Equal(t, matchedAt.Add(-time.Minute).Format(time.RFC3339Nano), items[0].LogRateAt)
	require.Equal(t, matchedAt.Format(time.RFC3339Nano), items[0].LogRateMatchedAt)
	require.NotNil(t, items[0].SnapshotRate)
	require.Equal(t, snapshot, *items[0].SnapshotRate)
	require.True(t, items[0].RateDrift)

	// Once the snapshot reports the same price, the marker is gone.
	agree := 0.12
	require.NoError(t, store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: &agree,
		ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}))
	items = read()
	require.False(t, items[0].RateDrift)
}

// The draft preview judges a source by the same window rate the gateway uses:
// a fresh ledger row first, the snapshot second.
func TestPreviewDownstreamKeyUsesWindowRate(t *testing.T) {
	s, store := catalogServer(t)
	ctx := context.Background()
	siteID := seedSite(t, store, "自己")
	accountID := seedAccount(t, store, siteID, "zf")
	token := seedToken(t, store, accountID, "ds", "sk-ds")
	seedModelSetting(t, store, token, "actual", true, true)
	snapshot := 0.5
	require.NoError(t, store.SetTokenGatewaySettings(ctx, token, domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: &snapshot,
		ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}))
	seedRoute(t, store, "deepseek-chat", true, domain.Channel{TokenID: token, UpstreamModel: "actual"})
	s.bumpCatalog()

	visible := func(draft string) previewResponse {
		t.Helper()
		w := post(s.Handler(), "/api/v1/admin/downstream-keys/preview", draft)
		require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
		var body previewResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
		return body
	}
	// The snapshot alone prices the key above the ceiling.
	body := visible(`{"name":"价","maxRate":0.4}`)
	require.Empty(t, body.Visible)
	require.Equal(t, "rate_out_of_range", body.Hidden[0].Reason)

	// A fresh ledger row reports what was charged and wins.
	seedLedgerRate(t, s, token, 0.2, time.Now().Add(-time.Minute), time.Now())
	s.bumpCatalog()
	body = visible(`{"name":"价","maxRate":0.4}`)
	require.Len(t, body.Visible, 1, "%+v", body)
	require.Equal(t, "deepseek-chat", body.Visible[0].Name)

	// A ledger row older than the trust window no longer decides anything.
	seedLedgerRate(t, s, token, 0.2, time.Now().Add(-domain.LogRateFreshWindow-time.Hour), time.Now())
	s.bumpCatalog()
	body = visible(`{"name":"价","maxRate":0.4}`)
	require.Empty(t, body.Visible)
	require.Equal(t, "rate_out_of_range", body.Hidden[0].Reason)

	// The catalog hands the client the same yardstick, so its local evaluation
	// and the preview cannot disagree about the rate.
	w := request(s.Handler(), http.MethodGet, "/api/v1/admin/model-catalog", "", true)
	require.EqualValues(t, http.StatusOK, w.Code, w.Body.String())
	var catalog modelCatalogResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &catalog), w.Body.String())
	require.Len(t, catalog.Models, 1)
	require.Len(t, catalog.Models[0].Sources, 1)
	source := catalog.Models[0].Sources[0]
	require.NotNil(t, source.WindowRate)
	require.Equal(t, 0.5, *source.WindowRate)
	require.Equal(t, domain.RateSourceSnapshot, source.WindowRateSource)
}
