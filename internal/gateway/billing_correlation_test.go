package gateway

import (
	"context"
	"modelharbor/internal/domain"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSub2APIBillingUsesExactClientCorrelationHeader(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", "provider-response-id")
		w.Header().Set("X-Client-Request-ID", "client-correlation-id")
		success(w)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	d := lastDetail(t, e)
	a := d.Attempts[0]
	if a.UpstreamRequestID != "provider-response-id" || a.UpstreamClientRequestID != "client-correlation-id" {
		t.Fatalf("%+v", a)
	}
	if err := e.Store.SeedBillingPending(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	var persisted string
	if err := e.Store.DB.QueryRow("SELECT upstream_id FROM billing_pending WHERE request_id=? AND sequence=1", d.Request.ID).Scan(&persisted); err != nil || persisted != "client:client-correlation-id" {
		t.Fatal(persisted, err)
	}
}

func TestCorrelationIDValidation(t *testing.T) {
	cases := []struct{ value, want string }{
		{"client-id", "client:client-id"}, {"", ""}, {"two,values", ""}, {"bad\rid", ""}, {" padded ", ""}, {strings.Repeat("a", 201), ""}, {"中文", ""},
	}
	for _, tc := range cases {
		if got := domain.Sub2APIBillingRequestID(tc.value); got != tc.want {
			t.Fatalf("%q -> %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestMissingOrAmbiguousClientHeaderNeverUsesDiagnosticID(t *testing.T) {
	for _, headers := range [][]string{nil, {"one", "two"}, {"one,two"}} {
		t.Run(strings.Join(headers, "-"), func(t *testing.T) {
			e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Request-ID", "diagnostic-id")
				for _, v := range headers {
					w.Header().Add("X-Client-Request-ID", v)
				}
				success(w)
			}, 1)
			w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
			if w.Code != 200 {
				t.Fatal(w.Code)
			}
			d := lastDetail(t, e)
			if d.Attempts[0].UpstreamClientRequestID != "" {
				t.Fatal("ambiguous header accepted")
			}
			if err := e.Store.SeedBillingPending(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
			b, err := e.Store.AttemptBilling(context.Background(), d.Request.ID, 1)
			if err != nil || b.Status != "unmatchable" || b.RequestID != "" || b.ReconcileError != "upstream_client_request_id_missing" {
				t.Fatal(b, err)
			}
			tasks, err := e.Store.DueBillingTasks(context.Background(), time.Now().Add(time.Hour))
			if err != nil || len(tasks) != 0 {
				t.Fatal("unmatchable request should not poll", tasks, err)
			}
		})
	}
}
