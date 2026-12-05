package gateway

import (
	"context"
	"modelharbor/internal/domain"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSub2APIBillingUsesExactClientCorrelationHeader(t *testing.T) {
	e, key, _, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", "provider-response-id")
		w.Header().Set("X-Client-Request-ID", "client-correlation-id")
		success(w)
	}, 1)
	w := invoke(e, key, "/v1/chat/completions", `{"model":"public","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	require.EqualValues(t, 200, w.Code, "%v %v", w.Code, w.Body.String())
	d := lastDetail(t, e)
	a := d.Attempts[0]
	require.EqualValues(t, "provider-response-id", a.UpstreamRequestID, "%+v", a)
	require.EqualValues(t, "client-correlation-id", a.UpstreamClientRequestID, "%+v", a)
	require.NoError(t, e.Store.SeedBillingPending(context.Background(), time.Now()))
	var persisted string
	if err := e.Store.DB.QueryRow("SELECT upstream_id FROM billing_pending WHERE request_id=? AND sequence=1", d.Request.ID).Scan(&persisted); err != nil || persisted != "client:client-correlation-id" {
		require.NoError(t, err, "%v %v", persisted, err)
		require.EqualValues(t, "client:client-correlation-id", persisted, "%v %v", persisted, err)
	}
}

func TestCorrelationIDValidation(t *testing.T) {
	cases := []struct{ value, want string }{
		{"client-id", "client:client-id"}, {"", ""}, {"two,values", ""}, {"bad\rid", ""}, {" padded ", ""}, {strings.Repeat("a", 201), ""}, {"中文", ""},
	}
	for _, tc := range cases {
		if got := domain.Sub2APIBillingRequestID(tc.value); got != tc.want {
			require.EqualValues(t, tc.want, got, "%q -> %q, want %q", tc.value, got, tc.want)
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
			require.EqualValues(t, 200, w.Code, w.Code)
			d := lastDetail(t, e)
			require.EqualValues(t, "", d.Attempts[0].UpstreamClientRequestID, "ambiguous header accepted")
			require.NoError(t, e.Store.SeedBillingPending(context.Background(), time.Now()))
			b, err := e.Store.AttemptBilling(context.Background(), d.Request.ID, 1)
			require.NoError(t, err, "%v %v", b, err)
			require.EqualValues(t, "unmatchable", b.Status, "%v %v", b, err)
			require.EqualValues(t, "", b.RequestID, "%v %v", b, err)
			require.EqualValues(t, "upstream_client_request_id_missing", b.ReconcileError, "%v %v", b, err)
			tasks, err := e.Store.DueBillingTasks(context.Background(), time.Now().Add(time.Hour))
			require.NoError(t, err, "unmatchable request should not poll %v %v", tasks, err)
			require.EqualValues(t, 0, len(tasks), "unmatchable request should not poll %v %v", tasks, err)
		})
	}
}
