package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/domain"
)

func liveRoute(t *testing.T, e *Engine, id int64) domain.Route {
	t.Helper()
	routes, err := e.Store.Routes(context.Background())
	require.NoError(t, err)
	for _, r := range routes {
		if r.ID == id {
			return r
		}
	}
	require.FailNow(t, "route missing")
	return domain.Route{}
}

func TestRouteAdmissionPinsMappingPriceStrategyAndVersionAcrossEdits(t *testing.T) {
	var e *Engine
	var calls atomic.Int32
	var routeID int64
	var originalVersion int64
	upstream := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer upstream-secret-1" {
			current := liveRoute(t, e, routeID)
			cfg := *current.Gateway
			cfg.Strategy = "cost_first"
			cfg.Channels[1].InputPriceMicro = ptr(999000000)
			if err := e.Store.SetRouteGatewaySettings(context.Background(), routeID, cfg); err != nil {
				t.Error(err)
			}
			current = liveRoute(t, e, routeID)
			current.Name = "renamed"
			current.Channels[1].Priority = 100
			current.Channels[2].Priority = 0
			if err := e.Store.UpdateRoute(context.Background(), current); err != nil {
				t.Error(err)
			}
			w.WriteHeader(401)
			return
		}
		if r.Header.Get("Authorization") != "Bearer upstream-secret-2" {
			t.Error("request mixed updated candidate priorities")
		}
		success(w)
	}
	var key string
	var route domain.Route
	e, key, route, _ = setup(t, upstream, 3)
	routeID = route.ID
	originalVersion = liveRoute(t, e, routeID).Version
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, 200, w.Code, "%d %d %s", w.Code, calls.Load(), w.Body.String())
	require.EqualValues(t, 2, calls.Load(), "%d %d %s", w.Code, calls.Load(), w.Body.String())
	require.True(t, strings.Contains(w.Body.String(), `"model":"public"`), "%d %d %s", w.Code, calls.Load(), w.Body.String())
	d := lastDetail(t, e)
	require.NotNil(t, d.Request.CostMicro, "mixed price or config snapshot: %+v", d.Request)
	require.EqualValues(t, 21, *d.Request.CostMicro, "mixed price or config snapshot: %+v", d.Request)
	require.EqualValues(t, originalVersion, d.Request.RouteSnapshot.Version, "mixed price or config snapshot: %+v", d.Request)
	require.EqualValues(t, "priority", d.Request.RouteSnapshot.Strategy, "mixed price or config snapshot: %+v", d.Request)
	for _, a := range d.Attempts {
		require.EqualValues(t, originalVersion, a.Decision.RouteVersion, "mixed decision snapshot %v", a.Decision)
		require.EqualValues(t, "priority", a.Decision.Strategy, "mixed decision snapshot %v", a.Decision)
		require.EqualValues(t, "public", a.Decision.Model, "mixed decision snapshot %v", a.Decision)
	}
	// Archival must retain the exact detail and permanently hide the model.
	current := liveRoute(t, e, routeID)
	require.NoError(t, e.Store.ChangeRouteState(context.Background(), routeID, current.Version, nil))
	after, err := e.Store.ProxyRequestDetail(context.Background(), d.Request.ID)
	require.NoError(t, err, "history lost on delete %v", err)
	require.EqualValues(t, 2, len(after.Attempts), "history lost on delete %v", err)
	require.EqualValues(t, originalVersion, after.Request.RouteSnapshot.Version, "history lost on delete %v", err)
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	models := httptest.NewRecorder()
	e.ServeHTTP(models, r)
	require.EqualValues(t, 200, models.Code, "deleted model advertised %v", models.Body.String())
	require.False(t, strings.Contains(models.Body.String(), "renamed"), "deleted model advertised %v", models.Body.String())
	require.False(t, strings.Contains(models.Body.String(), "public"), "deleted model advertised %v", models.Body.String())
}

func TestRouteSafetyChangesStopSubsequentFailoverAndNewCandidatesNeverJoin(t *testing.T) {
	for _, mode := range []string{"disable-route", "delete-route", "disable-channel", "replace-channel"} {
		t.Run(mode, func(t *testing.T) {
			var e *Engine
			var routeID int64
			var calls atomic.Int32
			upstream := func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 {
					t.Error("unsafe failover after candidate withdrawal")
					success(w)
					return
				}
				current := liveRoute(t, e, routeID)
				var err error
				switch mode {
				case "disable-route":
					// Routes are auto-managed now, so an operator cannot toggle a
					// hand-written route through the store API; simulate the
					// maintenance path that only flips the enabled bit.
					_, err = e.Store.DB.Exec(`UPDATE routes SET enabled=0,version=version+1 WHERE id=?`, routeID)
				case "delete-route":
					err = e.Store.ChangeRouteState(context.Background(), routeID, current.Version, nil)
				case "disable-channel":
					current.Channels[1].Disabled = true
					err = e.Store.UpdateRoute(context.Background(), current)
				case "replace-channel":
					_, err = e.Store.RefreshTokenModels(context.Background(), current.Channels[1].TokenID, []string{"actual", "new-model"}, true)
					if err == nil {
						current.Channels[1].UpstreamModel = "new-model"
						err = e.Store.UpdateRoute(context.Background(), current)
					}
				}
				if err != nil {
					t.Error(err)
				}
				w.WriteHeader(401)
			}
			var key string
			var route domain.Route
			e, key, route, _ = setup(t, upstream, 2)
			routeID = route.ID
			w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`)
			// The last upstream authentication rejection is returned as 502;
			// withdrawn fallbacks must never produce a second upstream request.
			require.EqualValues(t, 1, calls.Load(), "%d calls, HTTP %d: %s", calls.Load(), w.Code, w.Body.String())
			require.EqualValues(t, 502, w.Code, "%d calls, HTTP %d: %s", calls.Load(), w.Code, w.Body.String())
			d := lastDetail(t, e)
			require.EqualValues(t, 1, len(d.Attempts), "incorrect audit %v", d)
			require.EqualValues(t, 1, d.Request.AttemptCount, "incorrect audit %v", d)
			if mode == "disable-channel" || mode == "replace-channel" {
				found := false
				for _, v := range d.Request.Decision.Candidates {
					if v.Channel.ID == route.Channels[1].ID {
						found = v.Reason == "channel_disabled" && !v.Eligible
					}
				}
				require.True(t, found, "withdrawal missing from decision")
			}
		})
	}
}

func TestRouteCandidateOrderAndDisableUsedByAllSixStrategies(t *testing.T) {
	e, key, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 3)
	ctx := context.Background()
	r := liveRoute(t, e, route.ID)
	r.Channels[0], r.Channels[2] = r.Channels[2], r.Channels[0]
	for i := range r.Channels {
		r.Channels[i].Priority = 0
	}
	r.Channels[0].Disabled = true
	require.NoError(t, e.Store.UpdateRoute(ctx, r))
	r = liveRoute(t, e, route.ID)
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	require.NoError(t, err)
	for _, strategy := range []string{"priority", "round_robin", "cost_first", "stable_first", "balanced", "fair_share"} {
		t.Run(strategy, func(t *testing.T) {
			cfg := *r.Gateway
			cfg.Strategy = strategy
			d, err := e.Plan(ctx, p, r, cfg, "chat", 1, 1, nil)
			require.NoError(t, err)
			for n := 0; n < 12; n++ {
				chosen := e.Select(d, true)
				require.NotNil(t, chosen, "disabled candidate chosen %v", chosen)
				require.NotEqualValues(t, r.Channels[0].ID, chosen.Channel.ID, "disabled candidate chosen %v", chosen)
				require.False(t, strategy == "priority" && chosen.Channel.ID != r.Channels[1].ID, "same-priority order ignored")
			}
		})
	}
}
