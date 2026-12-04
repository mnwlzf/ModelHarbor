package gateway

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func TestUnboundKeyUsesModelCandidatesAndSourceRestrictions(t *testing.T) {
	e, _, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	p, secret, err := e.Store.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "unbound", TokenIDs: []int64{tokens[1]}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.RouteIDs) != 0 {
		t.Fatal("key bound to route", p)
	}
	d, err := e.Plan(ctx, p, route, *route.Gateway, "chat", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Candidates[0].Eligible || d.Candidates[0].Reason != "upstream_key_not_allowed" || !d.Candidates[1].Eligible {
		t.Fatalf("source restrictions not applied: %+v", d.Candidates)
	}
	w := invoke(e, secret, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`)
	if w.Code != 200 {
		t.Fatalf("unbound request: %d %s", w.Code, w.Body.String())
	}
}

func TestZeroLimitsAllowConcurrentAdmissionsAndUnlimitedUpstream(t *testing.T) {
	e, secret, route, _ := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 1)
	ctx := context.Background()
	p, err := e.Store.AuthenticateDownstream(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxRpm, p.MaxInflight = 0, 0
	for i := 0; i < 12; i++ {
		r := domain.ProxyRequest{ID: fmt.Sprintf("unlimited-%d", i), KeyID: p.ID, RouteID: route.ID, Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if err := e.Admit(ctx, p, r); err != nil {
			t.Fatal(i, err)
		}
		defer e.ReleaseKey(p.ID)
	}
	c := domain.GatewayCandidate{Channel: route.Channels[0], TokenSettings: domain.TokenGatewaySettings{MaxKeyInflight: 0}}
	for i := 0; i < 12; i++ {
		if !e.Acquire(c, 0) {
			t.Fatal("unlimited upstream blocked", i)
		}
		defer e.Release(c)
	}
	if e.Acquire(c, 1) {
		t.Fatal("positive account cap ignored")
	}
	c.TokenSettings.MaxKeyInflight = 1
	if e.Acquire(c, 0) {
		t.Fatal("positive key cap ignored")
	}
}

func TestManualModelRequiresKeyScopedProbe(t *testing.T) {
	e, secret, route, tokens := setup(t, func(w http.ResponseWriter, r *http.Request) { success(w) }, 2)
	ctx := context.Background()
	if _, err := e.Store.DB.ExecContext(ctx, "DELETE FROM protocol_evidence WHERE token_id=?", tokens[0]); err != nil {
		t.Fatal(err)
	}
	p, err := e.Store.AuthenticateDownstream(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.Plan(ctx, p, route, *route.Gateway, "chat", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Candidates[0].Reason != "model_probe_required" || d.Candidates[0].Eligible || !d.Candidates[1].Eligible {
		t.Fatalf("probe gate not key scoped: %+v", d.Candidates)
	}
	var enabled bool
	if err := e.Store.DB.QueryRowContext(ctx, "SELECT enabled FROM account_tokens WHERE id=?", tokens[0]).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Fatal("unprobed model disabled entire key")
	}
}
