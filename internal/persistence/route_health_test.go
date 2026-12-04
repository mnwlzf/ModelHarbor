package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"modelharbor/internal/domain"
	"sync"
	"testing"
	"time"
)

func TestCooldownResetCASIsolationAuditAndRollback(t *testing.T) {
	s, _, account, key, other := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "health", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	r := currentRoute(t, s, id)
	channel := r.Channels[0].ID
	until := time.Now().Add(time.Hour).UTC()
	scopes := []string{fmt.Sprintf("account:%d", account), fmt.Sprintf("token:%d", key), fmt.Sprintf("channel:%d", channel)}
	expected := func(scope string) domain.GatewayCooldown {
		return domain.GatewayCooldown{Scope: scope, Until: until.Format(time.RFC3339Nano), Reason: "upstream_rate_limited"}
	}
	for _, scope := range scopes {
		if err = s.SetCooldown(ctx, scope, "upstream_rate_limited", until); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.SetCooldown(ctx, fmt.Sprintf("token:%d", other), "unrelated", until); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`INSERT INTO billing_gates(scope,next_at,cooldown,paused) VALUES('origin:test',123,456,1)`); err != nil {
		t.Fatal(err)
	}
	if err = s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(fmt.Sprintf("token:%d", other))); !errors.Is(err, ErrRouteChannel) {
		t.Fatal("unrelated scope reset", err)
	}
	if err = s.ResetRouteCooldown(ctx, id, r.Version+1, channel, expected(scopes[0])); !errors.Is(err, ErrRouteConflict) {
		t.Fatal("stale route reset", err)
	}
	if err = s.ResetRouteCooldown(ctx, id, r.Version, channel+999, expected(scopes[0])); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("unrelated candidate reset", err)
	}
	if _, err = s.DB.Exec(`CREATE TRIGGER fail_reset_audit BEFORE INSERT ON gateway_cooldown_resets BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if err = s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(scopes[0])); err == nil {
		t.Fatal("audit failure accepted")
	}
	if got, _, err := s.Cooldown(ctx, scopes[0]); err != nil || got == "" {
		t.Fatal("audit failure deleted cooldown", err)
	}
	if _, err = s.DB.Exec(`DROP TRIGGER fail_reset_audit`); err != nil {
		t.Fatal(err)
	}
	// A concurrent extension after the page read invalidates the displayed value.
	if err = s.SetCooldown(ctx, scopes[0], "new_failure", until.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err = s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(scopes[0])); !errors.Is(err, ErrCooldownConflict) {
		t.Fatal("old display cleared newer failure", err)
	}
	// Parallel clicks can clear the exact observed item only once.
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(scopes[1]))
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	wins, conflicts := 0, 0
	for err = range results {
		if err == nil {
			wins++
		} else if errors.Is(err, ErrCooldownConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatal("duplicate reset", wins, conflicts)
	}
	for _, scope := range []string{scopes[0], scopes[2], fmt.Sprintf("token:%d", other)} {
		if got, _, err := s.Cooldown(ctx, scope); err != nil || got == "" {
			t.Fatal("reset crossed scope", scope, err)
		}
	}
	audit, err := s.RouteCooldownResets(ctx, id)
	if err != nil || len(audit) != 1 || audit[0].Scope != scopes[1] || audit[0].Until != until.Format(time.RFC3339Nano) || audit[0].Reason != "upstream_rate_limited" {
		t.Fatal("missing exact audit", audit, err)
	}
	var gates int
	if err = s.DB.QueryRow(`SELECT COUNT(*) FROM billing_gates WHERE scope='origin:test' AND next_at=123 AND cooldown=456 AND paused=1`).Scan(&gates); err != nil || gates != 1 {
		t.Fatal("reset billing defenses", err)
	}
	if currentRoute(t, s, id).Version != r.Version {
		t.Fatal("operational reset changed route config")
	}
	otherRoute, err := s.CreateRoute(ctx, domain.Route{Name: "shared", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	shared := currentRoute(t, s, otherRoute)
	untilText, reason, err := s.Cooldown(ctx, scopes[0])
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ResetRouteCooldown(ctx, shared.ID, shared.Version, shared.Channels[0].ID, domain.GatewayCooldown{Scope: scopes[0], Until: untilText, Reason: reason}); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.Cooldown(ctx, scopes[0]); err != nil || got != "" {
		t.Fatal("shared account scope not cleared", got, err)
	}
	sharedAudit, err := s.RouteCooldownResets(ctx, shared.ID)
	if err != nil || len(sharedAudit) != 1 || sharedAudit[0].Scope != scopes[0] {
		t.Fatal("shared-scope action missing audit", sharedAudit, err)
	}
	if err = s.ChangeRouteState(ctx, id, r.Version, nil); err != nil {
		t.Fatal(err)
	}
	if err = s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(scopes[2])); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("archived route reset", err)
	}
}

func TestCooldownCannotBeShortenedAndExpiredCannotBeReset(t *testing.T) {
	s, _, _, key, _ := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "health", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	r := currentRoute(t, s, id)
	scope := fmt.Sprintf("channel:%d", r.Channels[0].ID)
	until := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	if err = s.SetCooldown(ctx, scope, "long", until); err != nil {
		t.Fatal(err)
	}
	if err = s.SetCooldown(ctx, scope, "short", until.Add(-time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	got, reason, err := s.Cooldown(ctx, scope)
	if err != nil || got != until.Format(time.RFC3339Nano) || reason != "long" {
		t.Fatal("shortened long cooldown", got, reason, err)
	}
	if _, err = s.DB.Exec(`UPDATE gateway_cooldowns SET until_at=? WHERE scope=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), scope); err != nil {
		t.Fatal(err)
	}
	expired, reason, err := s.Cooldown(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ResetRouteCooldown(ctx, id, r.Version, r.Channels[0].ID, domain.GatewayCooldown{Scope: scope, Until: expired, Reason: reason}); !errors.Is(err, ErrCooldownConflict) {
		t.Fatal("expired cooldown reset", err)
	}
	audit, err := s.RouteCooldownResets(ctx, id)
	if err != nil || len(audit) != 0 {
		t.Fatal("false audit", audit, err)
	}
}
