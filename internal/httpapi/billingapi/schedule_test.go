package billingapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/httpapi/httpx"
	"modelharbor/internal/persistence"
)

func TestBillingSchedule(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schedule.db")
	ctx := context.Background()
	open := func() *persistence.Store {
		t.Helper()
		store, err := persistence.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	store := open()
	if got, err := store.GetBillingSchedule(ctx); got != nil || err != nil {
		t.Fatalf("no override: got %+v, %v", got, err)
	}
	const endpoint = "/api/v1/admin/billing/schedule"
	mux := http.NewServeMux()
	request := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, endpoint, strings.NewReader(body)))
		return rec
	}
	assertSchedule := func(rec *httptest.ResponseRecorder, want domain.BillingSchedule) {
		t.Helper()
		var got domain.BillingSchedule
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got != want {
			t.Fatalf("want %+v, got HTTP %d %s", want, rec.Code, rec.Body)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil || len(fields) != 6 {
			t.Fatalf("expected six unwrapped fields: HTTP %d %s", rec.Code, rec.Body)
		}
	}
	Mount(mux, Deps{Store: store})
	fallback := domain.BillingSchedule{
		FirstReadDelaySeconds: 42, PageIntervalSeconds: 0, JitterSeconds: 0,
		RoundIntervalSeconds: 7, AccountBudgetPerHour: 8, OriginBudgetPerHour: 9,
	}
	assertSchedule(request(http.MethodGet, ""), domain.DefaultBillingSchedule())
	mux = http.NewServeMux()
	Mount(mux, Deps{Store: store, ScheduleFallback: &fallback})
	assertSchedule(request(http.MethodGet, ""), fallback)
	if got, err := store.GetBillingSchedule(ctx); got != nil || err != nil {
		t.Fatalf("GET fallback must not save: got %+v, %v", got, err)
	}
	const valid = `{"firstReadDelaySeconds":0,"pageIntervalSeconds":1,"jitterSeconds":3600,"roundIntervalSeconds":86400,"accountBudgetPerHour":1,"originBudgetPerHour":3600}`
	saved := domain.BillingSchedule{
		FirstReadDelaySeconds: 0, PageIntervalSeconds: 1, JitterSeconds: 3600,
		RoundIntervalSeconds: 86400, AccountBudgetPerHour: 1, OriginBudgetPerHour: 3600,
	}
	assertSchedule(request(http.MethodPut, valid), saved)
	for _, tc := range []struct{ name, body, code string }{
		{"missing first delay", strings.Replace(valid, `"firstReadDelaySeconds":0,`, "", 1), domain.CodeInvalidBillingSchedule},
		{"null", strings.Replace(valid, `"firstReadDelaySeconds":0`, `"firstReadDelaySeconds":null`, 1), domain.CodeInvalidBillingSchedule},
		{"fraction", strings.Replace(valid, `"pageIntervalSeconds":1`, `"pageIntervalSeconds":1.5`, 1), domain.CodeInvalidJSON},
		{"number string", strings.Replace(valid, `"pageIntervalSeconds":1`, `"pageIntervalSeconds":"1"`, 1), domain.CodeInvalidJSON},
		{"unknown field", strings.TrimSuffix(valid, "}") + `,"other":1}`, domain.CodeInvalidJSON},
		{"trailing object", valid + `{}`, domain.CodeInvalidJSON},
		{"negative first delay", strings.Replace(valid, `"firstReadDelaySeconds":0`, `"firstReadDelaySeconds":-1`, 1), domain.CodeInvalidBillingSchedule},
		{"short page interval", strings.Replace(valid, `"pageIntervalSeconds":1`, `"pageIntervalSeconds":0`, 1), domain.CodeInvalidBillingSchedule},
		{"excess jitter", strings.Replace(valid, `"jitterSeconds":3600`, `"jitterSeconds":3601`, 1), domain.CodeInvalidBillingSchedule},
		{"excess round interval", strings.Replace(valid, `"roundIntervalSeconds":86400`, `"roundIntervalSeconds":86401`, 1), domain.CodeInvalidBillingSchedule},
		{"zero account budget", strings.Replace(valid, `"accountBudgetPerHour":1`, `"accountBudgetPerHour":0`, 1), domain.CodeInvalidBillingSchedule},
		{"excess origin budget", strings.Replace(valid, `"originBudgetPerHour":3600`, `"originBudgetPerHour":3601`, 1), domain.CodeInvalidBillingSchedule},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := request(http.MethodPut, tc.body)
			var body httpx.ErrorEnvelope
			if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Error.Code != tc.code {
				t.Fatalf("want 400 %s, got HTTP %d %s", tc.code, rec.Code, rec.Body)
			}
		})
	}
	assertSchedule(request(http.MethodGet, ""), saved)
	updated := saved
	updated.FirstReadDelaySeconds = 86400
	updated.OriginBudgetPerHour = 3
	updatedBody, err := json.Marshal(updated)
	if err != nil {
		t.Fatal(err)
	}
	assertSchedule(request(http.MethodPut, string(updatedBody)), updated)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	mux = http.NewServeMux()
	Mount(mux, Deps{Store: open(), ScheduleFallback: &fallback})
	assertSchedule(request(http.MethodGet, ""), updated)
}
