package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/secure"
)

func fixture(t *testing.T, handler http.HandlerFunc) (*persistence.Store, *Worker, int64, string) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	vault, _ := secure.New(bytes.Repeat([]byte{4}, 32))
	s, err := persistence.Open(filepath.Join(t.TempDir(), "billing.db"), vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Close() })
	ctx := context.Background()
	site, err := s.CreateSite(ctx, domain.Site{Name: "site", Platform: "sub2api", BaseURL: srv.URL, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.CreateAccount(ctx, domain.Account{SiteID: site, Name: "account", Enabled: true}, "management-secret")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateAccountToken(ctx, account, "ds", "invocation-secret", true)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "project", MaxRpm: 100, MaxInflight: 3})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	req := domain.ProxyRequest{ID: "local-request", KeyID: p.ID, RouteID: 1, Status: "running", StartedAt: now.Format(time.RFC3339)}
	if err := s.BeginProxyRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	a := domain.ProxyAttempt{RequestID: req.ID, Sequence: 1, SiteID: site, AccountID: account, TokenID: token, Protocol: "responses", UpstreamProtocol: "chat", UpstreamRequestID: "provider-response-id", UpstreamClientRequestID: "target-id", UpstreamModel: "actual-model", Status: "succeeded", StartedAt: now.Format(time.RFC3339), FinishedAt: now.Add(time.Second).Format(time.RFC3339), Usage: domain.Usage{Input: ptr(99), Source: "upstream_reported"}}
	if err := s.SaveAttempt(ctx, a); err != nil {
		t.Fatal(err)
	}
	req.Status = "succeeded"
	req.AttemptCount = 1
	if err := s.FinishProxyRequest(ctx, req, 123, 0); err != nil {
		t.Fatal(err)
	}
	w := New(s)
	w.Jitter = func() time.Duration { return 0 }
	return s, w, account, srv.URL
}
func ptr(v int64) *int64 { return &v }

func TestDiagnosticIDCannotMatchButClientPrefixedIDCan(t *testing.T) {
	s, w, _, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{record(2, "client:target-id"), record(1, "provider-response-id")}, "total": 2, "page": 1, "page_size": 20}})
	})
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var external int64
	if err := s.DB.QueryRow("SELECT external_id FROM billing_matches WHERE request_id='local-request' AND sequence=1").Scan(&external); err != nil || external != 2 {
		t.Fatal("matched wrong response ID", external, err)
	}
	b, err := s.AttemptBilling(ctx, "local-request", 1)
	if err != nil || b.Status != "matched" || b.RequestID != "client:target-id" {
		t.Fatal(b, err)
	}
}

func record(id int, request string) map[string]any {
	return map[string]any{"id": id, "request_id": request, "model": "actual-model", "created_at": "2026-12-03T09:30:01Z", "input_tokens": 16, "output_tokens": 2, "cache_read_tokens": 12, "cache_creation_tokens": 3, "actual_cost": 0.000000012345, "total_cost": 0.000000154321}
}
func TestThirteenPageResumeExactMatchPrecisionAndBudget(t *testing.T) {
	calls := []int{}
	s, w, account, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer management-secret" {
			t.Error("wrong credential")
		}
		q := r.URL.Query()
		if q.Get("sort_by") != "created_at" || q.Get("sort_order") != "desc" || q.Get("start_date") != "2026-12-03" || q.Get("timezone") != bizclock.Name() {
			t.Error(q)
		}
		p, _ := strconv.Atoi(q.Get("page"))
		size, _ := strconv.Atoi(q.Get("page_size"))
		calls = append(calls, p)
		items := []any{}
		for i := 25 - (p-1)*size; i > max(25-p*size, 0); i-- {
			id := fmt.Sprintf("client:other-%d", i)
			if i == 1 {
				id = "client:target-id"
			}
			items = append(items, record(i, id))
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items, "total": 25, "page": p, "page_size": size}})
	})
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatal("initial jitter bypassed")
	}
	if _, err := s.DB.Exec("UPDATE billing_tasks SET page_size=2,recent=0"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		now = now.Add(302 * time.Second)
		if err := w.Tick(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 12 {
		t.Fatal("expected 12 budgeted pages", calls)
	}
	// New worker instances and manual resume may not reset persisted budgets.
	w = New(s)
	w.Jitter = func() time.Duration { return 0 }
	if err := s.ResumeBillingAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 12 {
		t.Fatal("hour budget bypassed")
	}
	now = now.Add(302 * time.Second)
	if err := w.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 13 || calls[12] != 13 {
		t.Fatal("did not resume page 13", calls)
	}
	d, err := s.ProxyRequestDetail(ctx, "local-request")
	if err != nil {
		t.Fatal(err)
	}
	b := d.Attempts[0].Billing
	if b.Status != "matched" || b.ActualCostUSD == nil || *b.ActualCostUSD != "0.000000012345" || *b.CacheRead != 12 || *b.CacheCreation != 3 || *b.Input != 16 {
		t.Fatalf("%+v", b)
	}
	if d.Attempts[0].Usage.Input == nil || *d.Attempts[0].Usage.Input != 99 {
		t.Fatal("provider ledger overwrote response usage")
	}
	var reserve int64
	if err := s.DB.QueryRow("SELECT reserved_micro FROM proxy_requests WHERE id='local-request'").Scan(&reserve); err != nil || reserve != 123 {
		t.Fatal("USD altered local reservation", reserve, err)
	}
	if err := w.Tick(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 14 || calls[13] != 1 {
		t.Fatal("active scope must resume at the head for incremental collection", calls)
	}
	var count int
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM billing_ledger").Scan(&count)
	if count != 24 {
		t.Fatal(count)
	}
}
func TestDefensesPausePersistAcrossWorkers(t *testing.T) {
	for _, code := range []int{401, 403, 429} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			var calls atomic.Int32
			s, w, account, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				rw.Header().Set("Retry-After", "7200")
				rw.WriteHeader(code)
			})
			ctx := context.Background()
			now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
			_ = w.Tick(ctx, now)
			now = now.Add(2 * time.Minute)
			if err := w.Tick(ctx, now); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatal(calls.Load())
			}
			w = New(s)
			w.Jitter = func() time.Duration { return 0 }
			if err := w.Tick(ctx, now.Add(10*time.Minute)); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatal("cooldown reset", calls.Load())
			}
			d, err := s.ProxyRequestDetail(ctx, "local-request")
			if err != nil {
				t.Fatal(err)
			}
			if code != 429 && d.Attempts[0].Billing.Status != "paused" {
				t.Fatal(d.Attempts[0].Billing)
			}
			if err := s.ResumeBillingAccount(ctx, account); err != nil {
				t.Fatal(err)
			}
			if err := w.Tick(ctx, now.Add(11*time.Minute)); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatal("resume bypassed cooldown")
			}
		})
	}
}
func TestMissingCredentialDoesNotSendAndSourceCannotReplaceUsage(t *testing.T) {
	var calls atomic.Int32
	s, w, account, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) { calls.Add(1) })
	if _, err := s.DB.Exec("UPDATE accounts SET credential='' WHERE id=?", account); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if err := w.Tick(context.Background(), now.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("sent unauthenticated read")
	}
	detail, err := s.ProxyRequestDetail(context.Background(), "local-request")
	if err != nil {
		t.Fatal(err)
	}
	if b := detail.Attempts[0].Billing; b.Status != "paused" || b.ReconcileError != "management_credential_required" {
		t.Fatal(b)
	}
}
func TestIdempotentPageAndZeroCost(t *testing.T) {
	s, w, _, _ := fixture(t, func(rw http.ResponseWriter, r *http.Request) { t.Fatal("unneeded network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	if err != nil || len(tasks) != 1 {
		t.Fatal(tasks, err)
	}
	zero := "0.000000000000"
	r := domain.Sub2APIUsageRecord{ID: 8, RequestID: "client:target-id", Model: "actual-model", CreatedAt: "2026-12-03T09:30:01Z", Input: ptr(16), Output: ptr(2), CacheRead: ptr(0), CacheCreation: ptr(0), ActualCostUSD: &zero}
	if err := s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{r}, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{r}, 1, now); err == nil {
		t.Fatal("stale probe checkpoint should be rejected")
	}
	var ledger, matches int
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM billing_ledger").Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM billing_matches").Scan(&matches); err != nil {
		t.Fatal(err)
	}
	if ledger != 0 || matches != 1 {
		t.Fatal("stale page duplicated bills", ledger, matches)
	}
	d, err := s.ProxyRequestDetail(ctx, "local-request")
	if err != nil || d.Request.Billing.ActualCostUSD == nil || *d.Request.Billing.ActualCostUSD != "0.000000000000000000" {
		t.Fatal(d, err)
	}
	if err := w.Tick(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
}
func TestSharedOriginGateAndHourlyCeiling(t *testing.T) {
	s, _, account, origin := fixture(t, func(rw http.ResponseWriter, r *http.Request) { t.Fatal("not needed") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	a := persistence.BillingTask{AccountID: account, Origin: origin}
	ok, err := s.ReserveBillingRead(ctx, a, now, 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	other := persistence.BillingTask{AccountID: account + 100, Origin: origin}
	if ok, err = s.ReserveBillingRead(ctx, other, now.Add(time.Second), 0); err != nil || ok {
		t.Fatal("origin gate bypass", ok, err)
	}
	for i := 1; i < 30; i++ {
		var siteID int64
		if err = s.DB.QueryRow(`SELECT site_id FROM accounts WHERE id=?`, account).Scan(&siteID); err != nil {
			t.Fatal(err)
		}
		other.AccountID, err = s.CreateAccount(ctx, domain.Account{SiteID: siteID, Name: fmt.Sprintf("budget-account-%d", i), Enabled: true}, "management-secret")
		if err != nil {
			t.Fatal(err)
		}
		ok, err = s.ReserveBillingRead(ctx, other, now.Add(time.Duration(i)*time.Minute), 0)
		if err != nil || !ok {
			t.Fatal(i, ok, err)
		}
	}
	other.AccountID = account
	if ok, err = s.ReserveBillingRead(ctx, other, now.Add(31*time.Minute), 0); err != nil || ok {
		t.Fatal("origin hourly budget bypass", ok, err)
	}
}

func TestPageSizeChangeKeepsReadBudgetsAndResetsCursor(t *testing.T) {
	s, _, account, origin := fixture(t, func(w http.ResponseWriter, r *http.Request) { t.Fatal("unneeded network") })
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 9, 31, 0, 0, time.UTC)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE billing_tasks SET page=5,total=1000,highest_id=800"); err != nil {
		t.Fatal(err)
	}
	task := persistence.BillingTask{AccountID: account, Origin: origin}
	if ok, err := s.ReserveBillingRead(ctx, task, now, 0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := s.SetBillingPageSize(ctx, account, 50); err != nil {
		t.Fatal(err)
	}
	stale := persistence.BillingTask{AccountID: account, Origin: origin, Model: "actual-model", Day: "2026-12-03", Page: 5, PageSize: 20, Total: 1000}
	cost := "0.01"
	r := domain.Sub2APIUsageRecord{ID: 999, RequestID: "client:target-id", Model: "actual-model", ActualCostUSD: &cost}
	if err := s.ApplyBillingPage(ctx, stale, []domain.Sub2APIUsageRecord{r}, 1000, now); err == nil {
		t.Fatal("stale in-flight page overrode new pagination")
	}
	var written int
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM billing_ledger").Scan(&written); err != nil || written != 0 {
		t.Fatal("stale page partially committed", written, err)
	}
	var page, size int
	if err := s.DB.QueryRow("SELECT page,page_size FROM billing_tasks WHERE account_id=?", account).Scan(&page, &size); err != nil || page != 1 || size != 50 {
		t.Fatal(page, size, err)
	}
	if ok, err := s.ReserveBillingRead(ctx, task, now.Add(time.Second), 0); err != nil || ok {
		t.Fatal("settings bypassed gate", ok, err)
	}
	var seq int
	var name, file string
	if err := s.DB.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	vault, _ := secure.New(bytes.Repeat([]byte{4}, 32))
	reopened, err := persistence.Open(file, vault)
	if err != nil {
		t.Fatal(err)
	}
	s.DB = reopened.DB
	if ok, err := s.ReserveBillingRead(ctx, task, now.Add(time.Second), 0); err != nil || ok {
		t.Fatal("restart bypassed persisted gate", ok, err)
	}
}
