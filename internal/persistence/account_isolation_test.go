package persistence

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"modelharbor/internal/domain"
)

func seedIsolationRequest(t *testing.T, s *Store, account, token int64, id string, epoch int64) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().Add(-time.Minute)
	site, _, err := s.TokenOwner(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: id, MaxRpm: 100, MaxInflight: 10})
	if err != nil {
		t.Fatal(err)
	}
	r := domain.ProxyRequest{ID: id, KeyID: p.ID, RouteID: 1, Status: "running", StartedAt: now.Format(time.RFC3339Nano)}
	if err = s.BeginProxyRequest(ctx, r); err != nil {
		t.Fatal(err)
	}
	a := domain.ProxyAttempt{ManagementEpoch: epoch, RequestID: id, Sequence: 1, SiteID: site.ID, AccountID: account, TokenID: token, SiteName: site.Name, AccountName: "original-account", TokenName: "original-key", UpstreamModel: "m", UpstreamClientRequestID: "request-" + id, Status: "succeeded", StartedAt: now.Format(time.RFC3339Nano), FinishedAt: now.Add(time.Second).Format(time.RFC3339Nano)}
	if err = s.SaveAttempt(ctx, a); err != nil {
		t.Fatal(err)
	}
	r.Status = "succeeded"
	r.AttemptCount = 1
	if err = s.FinishProxyRequest(ctx, r, 0, 0); err != nil {
		t.Fatal(err)
	}
}

func TestAccountRebindDetachesOldBillsAndRejectsStalePages(t *testing.T) {
	s, account, access, token := managementStore(t)
	ctx := context.Background()
	now := time.Now()
	snap := domain.ManagementSnapshot{Profile: domain.ManagementProfile{ID: 9}, Keys: []domain.ManagementKey{{ID: 99, Secret: "already-here"}}}
	if err := s.SaveManagementSnapshot(ctx, account, snap, access); err != nil {
		t.Fatal(err)
	}
	seedIsolationRequest(t, s, account, token, "before-rebind", 0)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	if err != nil || len(tasks) != 1 {
		t.Fatal(tasks, err)
	}
	old := tasks[0]
	if _, err = s.DB.Exec(`INSERT INTO billing_ledger(account_id,external_id,request_id,model,record) VALUES(?,1,'cached','m','{}')`, account); err != nil {
		t.Fatal(err)
	}
	if err = s.SetAccountManagementCredential(ctx, account, "replacement-management"); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyBillingPage(ctx, old, nil, 0, now); !errors.Is(err, ErrManagementChanged) {
		t.Fatal("old page accepted after rebind", err)
	}
	if err = s.BillingReadFailed(ctx, old, now, "upstream_unauthorized", time.Hour, true); err != nil {
		t.Fatal(err)
	}
	var count int
	for _, q := range []string{`SELECT COUNT(*) FROM billing_tasks`, `SELECT COUNT(*) FROM billing_ledger`, `SELECT COUNT(*) FROM billing_gates`} {
		if err = s.DB.QueryRow(q).Scan(&count); err != nil || count != 0 {
			t.Fatal("stale work recreated state", q, count, err)
		}
	}
	b, err := s.AttemptBilling(ctx, "before-rebind", 1)
	if err != nil || b.Status != "detached" {
		t.Fatal("pending not isolated", b, err)
	}
	// A generation admitted before rebinding may finish later. Its old epoch
	// must still prevent seeding a task under the replacement management user.
	seedIsolationRequest(t, s, account, token, "late-finish", 0)
	if err = s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	b, err = s.AttemptBilling(ctx, "late-finish", 1)
	if err != nil || b.Status != "detached" {
		t.Fatal("late request inherited replacement identity", b, err)
	}
}

func TestAttemptAdmissionRejectsReboundIdentityBeforeReservation(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	p, _, err := s.CreateDownstreamKey(ctx, domain.KeyPolicy{Name: "admission", MaxInflight: 2, MaxRpm: 10})
	if err != nil {
		t.Fatal(err)
	}
	r := domain.ProxyRequest{ID: "admission", KeyID: p.ID, Status: "running", StartedAt: time.Now().Format(time.RFC3339Nano)}
	if err = s.BeginProxyRequest(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err = s.SetAccountManagementCredential(ctx, account, "replacement-access"); err != nil {
		t.Fatal(err)
	}
	a := domain.ProxyAttempt{RequestID: r.ID, Sequence: 1, AccountID: account, TokenID: token, ManagementEpoch: 0}
	r.AttemptCount = 1
	if err = s.RecordAttemptStart(ctx, r, a, 100); !errors.Is(err, ErrManagementChanged) {
		t.Fatal("old selected source admitted after rebind", err)
	}
	var attempts, reserved int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM proxy_attempts WHERE request_id=?`, r.ID).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatal(attempts, err)
	}
	if err = s.DB.QueryRow(`SELECT reserved_micro FROM proxy_requests WHERE id=?`, r.ID).Scan(&reserved); err != nil || reserved != 0 {
		t.Fatal("failed admission reserved budget", reserved, err)
	}
}

func TestRebindCanMatchReusedExternalIDWithoutChangingHistoricalCharge(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	now := time.Now()
	seedIsolationRequest(t, s, account, token, "old-billed", 0)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	cost := "0.125"
	record := domain.Sub2APIUsageRecord{ID: 55, RequestID: "client:request-old-billed", Model: "m", CreatedAt: now.Add(-time.Minute).Format(time.RFC3339Nano), ActualCostUSD: &cost}
	tasks, err := s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	if err != nil || len(tasks) != 1 {
		t.Fatal(tasks, err)
	}
	if err = s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{record}, 1, now); err != nil {
		t.Fatal(err)
	}
	if err = s.SetAccountManagementCredential(ctx, account, "replacement-access"); err != nil {
		t.Fatal(err)
	}
	seedIsolationRequest(t, s, account, token, "new-billed", 1)
	if err = s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	tasks, err = s.DueBillingTasks(ctx, now.Add(2*time.Minute))
	if err != nil || len(tasks) != 1 {
		t.Fatal(tasks, err)
	}
	record.RequestID = "client:request-new-billed"
	newCost := "0.375"
	record.ActualCostUSD = &newCost
	if err = s.ApplyBillingPage(ctx, tasks[0], []domain.Sub2APIUsageRecord{record}, 1, now); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"old-billed": cost, "new-billed": newCost} {
		b, err := s.AttemptBilling(ctx, id, 1)
		if err != nil || b.Status != "matched" || b.ActualCostUSD == nil || *b.ActualCostUSD != want {
			t.Fatal("rebind charge namespace mixed", id, b, err)
		}
	}
	var count int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM billing_matches WHERE account_id=? AND external_id=55`, account).Scan(&count); err != nil || count != 2 {
		t.Fatal("historical match overwritten", count, err)
	}
}

func TestDeleteRollbackAndHistoricalRequestRetention(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	seedIsolationRequest(t, s, account, token, "history", 0)
	if err := s.SeedBillingPending(ctx, now); err != nil {
		t.Fatal(err)
	}
	scope := fmt.Sprintf("account:%d", account)
	if err := s.SetCooldown(ctx, scope, "upstream_rate_limited", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`CREATE TRIGGER fail_account_delete BEFORE DELETE ON accounts BEGIN SELECT RAISE(ABORT,'injected rollback'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteAccountCascade(ctx, account); err == nil {
		t.Fatal("injected deletion failure ignored")
	}
	b, err := s.AttemptBilling(ctx, "history", 1)
	if err != nil || b.Status != "pending" {
		t.Fatal("failed deletion changed pending", b, err)
	}
	if _, reason, err := s.Cooldown(ctx, scope); err != nil || reason == "" {
		t.Fatal("failed deletion cleared cooldown", reason, err)
	}
	if _, err = s.DB.Exec(`DROP TRIGGER fail_account_delete`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DeleteAccountCascade(ctx, account); err != nil {
		t.Fatal(err)
	}
	detail, err := s.ProxyRequestDetail(ctx, "history")
	if err != nil || len(detail.Attempts) != 1 || detail.Attempts[0].AccountName != "original-account" || detail.Attempts[0].Billing.Status != "detached" {
		t.Fatal("history lost after delete", detail, err)
	}
}
