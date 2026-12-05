package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"modelharbor/internal/domain"
)

func liveRoute(t *testing.T, e *Engine, id int64) domain.Route {
	t.Helper()
	routes, err := e.Store.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if r.ID == id {
			return r
		}
	}
	t.Fatal("route missing")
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
	if w.Code != 200 || calls.Load() != 2 || !strings.Contains(w.Body.String(), `"model":"public"`) {
		t.Fatalf("%d %d %s", w.Code, calls.Load(), w.Body.String())
	}
	d := lastDetail(t, e)
	if d.Request.CostMicro == nil || *d.Request.CostMicro != 21 || d.Request.RouteSnapshot.Version != originalVersion || d.Request.RouteSnapshot.Strategy != "priority" {
		t.Fatalf("mixed price or config snapshot: %+v", d.Request)
	}
	for _, a := range d.Attempts {
		if a.Decision.RouteVersion != originalVersion || a.Decision.Strategy != "priority" || a.Decision.Model != "public" {
			t.Fatal("mixed decision snapshot", a.Decision)
		}
	}
	// Archival must retain the exact detail and permanently hide the model.
	current := liveRoute(t, e, routeID)
	if err := e.Store.ChangeRouteState(context.Background(), routeID, current.Version, nil); err != nil {
		t.Fatal(err)
	}
	after, err := e.Store.ProxyRequestDetail(context.Background(), d.Request.ID)
	if err != nil || len(after.Attempts) != 2 || after.Request.RouteSnapshot.Version != originalVersion {
		t.Fatal("history lost on delete", err)
	}
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	models := httptest.NewRecorder()
	e.ServeHTTP(models, r)
	if models.Code != 200 || strings.Contains(models.Body.String(), "renamed") || strings.Contains(models.Body.String(), "public") {
		t.Fatal("deleted model advertised", models.Body.String())
	}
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
			if calls.Load() != 1 || w.Code != 502 {
				t.Fatalf("%d calls, HTTP %d: %s", calls.Load(), w.Code, w.Body.String())
			}
			d := lastDetail(t, e)
			if len(d.Attempts) != 1 || d.Request.AttemptCount != 1 {
				t.Fatal("incorrect audit", d)
			}
			if mode == "disable-channel" || mode == "replace-channel" {
				found := false
				for _, v := range d.Request.Decision.Candidates {
					if v.Channel.ID == route.Channels[1].ID {
						found = v.Reason == "channel_disabled" && !v.Eligible
					}
				}
				if !found {
					t.Fatal("withdrawal missing from decision")
				}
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
	if err := e.Store.UpdateRoute(ctx, r); err != nil {
		t.Fatal(err)
	}
	r = liveRoute(t, e, route.ID)
	p, err := e.Store.AuthenticateDownstream(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, strategy := range []string{"priority", "round_robin", "cost_first", "stable_first", "balanced", "fair_share"} {
		t.Run(strategy, func(t *testing.T) {
			cfg := *r.Gateway
			cfg.Strategy = strategy
			d, err := e.Plan(ctx, p, r, cfg, "chat", 1, 1, nil)
			if err != nil {
				t.Fatal(err)
			}
			for n := 0; n < 12; n++ {
				chosen := e.Select(d, true)
				if chosen == nil || chosen.Channel.ID == r.Channels[0].ID {
					t.Fatal("disabled candidate chosen", chosen)
				}
				if strategy == "priority" && chosen.Channel.ID != r.Channels[1].ID {
					t.Fatal("same-priority order ignored")
				}
			}
		})
	}
}
