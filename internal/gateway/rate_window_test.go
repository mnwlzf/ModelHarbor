package gateway

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

func rateValue(v float64) *float64 { return &v }

// setLedgerRate writes what billing reconciliation would have recorded for a
// matched provider usage row: the rate it charged, and when that call happened.
func setLedgerRate(t *testing.T, e *Engine, token int64, rate float64, occurredAt time.Time) {
	t.Helper()
	_, err := e.Store.DB.ExecContext(context.Background(), `INSERT INTO token_log_rates(token_id,rate,occurred_at,matched_at,request_id) VALUES(?,?,?,?,'')
	 ON CONFLICT(token_id) DO UPDATE SET rate=excluded.rate,occurred_at=excluded.occurred_at,matched_at=excluded.matched_at`,
		token, rate, occurredAt.Unix(), time.Now().Unix())
	require.NoError(t, err)
}

// The rate window follows the same order everywhere: a fresh provider ledger row
// first, the management snapshot second, a confirmed per-key rate last. An
// imported key that was never inspected must still be judged by its snapshot
// price, and a rate the provider applied weeks ago must not authorize today.
func TestPlanRateWindowFollowsLedgerThenSnapshot(t *testing.T) {
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected upstream") }, 1)
	ctx := context.Background()
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	require.NoError(t, err)
	cfg, _ := e.Store.RouteGatewaySettings(ctx, route)
	require.NoError(t, e.Store.SetTokenGatewaySettings(ctx, tokens[0], domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import", SnapshotRate: rateValue(0.5),
		ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}))
	max := 0.4
	p.MaxRate = &max

	d, err := e.Plan(ctx, p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	require.EqualValues(t, "effective_rate_above_maximum", d.Candidates[0].Reason, "%+v", d.Candidates[0])
	require.Equal(t, domain.RateSourceSnapshot, d.Candidates[0].WindowRateSource)
	require.Equal(t, 0.5, *d.Candidates[0].WindowRate)

	// A fresh ledger row reports what was actually charged and wins.
	setLedgerRate(t, e, tokens[0], 0.2, time.Now().Add(-time.Minute))
	d, err = e.Plan(ctx, p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	require.EqualValues(t, "eligible", d.Candidates[0].Reason, "%+v", d.Candidates[0])
	require.Equal(t, domain.RateSourceLog, d.Candidates[0].WindowRateSource)
	require.Equal(t, 0.2, *d.Candidates[0].WindowRate)

	// A rate the provider applied longer ago than the trust window is no longer
	// evidence about today: the snapshot decides again.
	setLedgerRate(t, e, tokens[0], 0.2, time.Now().Add(-domain.LogRateFreshWindow-time.Hour))
	d, err = e.Plan(ctx, p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	require.EqualValues(t, "effective_rate_above_maximum", d.Candidates[0].Reason, "%+v", d.Candidates[0])
	require.Equal(t, domain.RateSourceSnapshot, d.Candidates[0].WindowRateSource)
}

// A key nobody priced at all stays out of range: unknown is not "in range".
func TestPlanRateWindowKeepsUnpricedKeysOut(t *testing.T) {
	e, key, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected upstream") }, 1)
	ctx := context.Background()
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	require.NoError(t, err)
	cfg, _ := e.Store.RouteGatewaySettings(ctx, route)
	require.NoError(t, e.Store.SetTokenGatewaySettings(ctx, tokens[0], domain.TokenGatewaySettings{
		BillingMode: "balance", BillingSource: "sub2api_management_import",
		ValidUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}))
	max := 1.0
	p.MaxRate = &max
	d, err := e.Plan(ctx, p, route, cfg, "chat", 10, 10, nil)
	require.NoError(t, err)
	require.EqualValues(t, "effective_rate_unknown", d.Candidates[0].Reason, "%+v", d.Candidates[0])
	require.Nil(t, d.Candidates[0].WindowRate)
}
