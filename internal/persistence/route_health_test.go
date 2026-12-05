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

	"github.com/stretchr/testify/require"
)

func TestCooldownResetCASIsolationAuditAndRollback(t *testing.T) {
	s, _, account, key, other := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "health", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a"}}})
	require.NoError(t, err)
	r := currentRoute(t, s, id)
	channel := r.Channels[0].ID
	until := time.Now().Add(time.Hour).UTC()
	scopes := []string{fmt.Sprintf("account:%d", account), fmt.Sprintf("token:%d", key), fmt.Sprintf("channel:%d", channel)}
	expected := func(scope string) domain.GatewayCooldown {
		return domain.GatewayCooldown{Scope: scope, Until: until.Format(time.RFC3339Nano), Reason: "upstream_rate_limited"}
	}
	for _, scope := range scopes {
		err = s.SetCooldown(ctx, scope, "upstream_rate_limited", until)
		require.NoError(t, err)
	}
	err = s.SetCooldown(ctx, fmt.Sprintf("token:%d", other), "unrelated", until)
	require.NoError(t, err)
	_, err = s.DB.Exec(`INSERT INTO billing_gates(scope,next_at,cooldown,paused) VALUES('origin:test',123,456,1)`)
	require.NoError(t, err)
	err = s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(fmt.Sprintf("token:%d", other)))
	require.True(t, errors.Is(err, ErrRouteChannel), "unrelated scope reset", err)
	err = s.ResetRouteCooldown(ctx, id, r.Version+1, channel, expected(scopes[0]))
	require.True(t, errors.Is(err, ErrRouteConflict), "stale route reset", err)
	err = s.ResetRouteCooldown(ctx, id, r.Version, channel+999, expected(scopes[0]))
	require.True(t, errors.Is(err, sql.ErrNoRows), "unrelated candidate reset", err)
	_, err = s.DB.Exec(`CREATE TRIGGER fail_reset_audit BEFORE INSERT ON gateway_cooldown_resets BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`)
	require.NoError(t, err)
	err = s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(scopes[0]))
	require.Error(t, err, "audit failure accepted")
	if got, _, err := s.Cooldown(ctx, scopes[0]); err != nil || got == "" {
		t.Fatal("audit failure deleted cooldown", err)
	}
	_, err = s.DB.Exec(`DROP TRIGGER fail_reset_audit`)
	require.NoError(t, err)
	// A concurrent extension after the page read invalidates the displayed value.
	err = s.SetCooldown(ctx, scopes[0], "new_failure", until.Add(time.Minute))
	require.NoError(t, err)
	err = s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(scopes[0]))
	require.True(t, errors.Is(err, ErrCooldownConflict), "old display cleared newer failure", err)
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
	require.Equal(t, r.Version, currentRoute(t, s, id).Version, "operational reset changed route config")
	otherRoute, err := s.CreateRoute(ctx, domain.Route{Name: "shared", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a"}}})
	require.NoError(t, err)
	shared := currentRoute(t, s, otherRoute)
	untilText, reason, err := s.Cooldown(ctx, scopes[0])
	require.NoError(t, err)
	err = s.ResetRouteCooldown(ctx, shared.ID, shared.Version, shared.Channels[0].ID, domain.GatewayCooldown{Scope: scopes[0], Until: untilText, Reason: reason})
	require.NoError(t, err)
	if got, _, err := s.Cooldown(ctx, scopes[0]); err != nil || got != "" {
		t.Fatal("shared account scope not cleared", got, err)
	}
	sharedAudit, err := s.RouteCooldownResets(ctx, shared.ID)
	if err != nil || len(sharedAudit) != 1 || sharedAudit[0].Scope != scopes[0] {
		t.Fatal("shared-scope action missing audit", sharedAudit, err)
	}
	err = s.ChangeRouteState(ctx, id, r.Version, nil)
	require.NoError(t, err)
	err = s.ResetRouteCooldown(ctx, id, r.Version, channel, expected(scopes[2]))
	require.True(t, errors.Is(err, sql.ErrNoRows), "archived route reset", err)
}

func TestCooldownCannotBeShortenedAndExpiredCannotBeReset(t *testing.T) {
	s, _, _, key, _ := modelStore(t)
	ctx := context.Background()
	id, err := s.CreateRoute(ctx, domain.Route{Name: "health", Strategy: "priority", Enabled: true, Channels: []domain.Channel{{TokenID: key, UpstreamModel: "a"}}})
	require.NoError(t, err)
	r := currentRoute(t, s, id)
	scope := fmt.Sprintf("channel:%d", r.Channels[0].ID)
	until := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	err = s.SetCooldown(ctx, scope, "long", until)
	require.NoError(t, err)
	err = s.SetCooldown(ctx, scope, "short", until.Add(-time.Millisecond))
	require.NoError(t, err)
	got, reason, err := s.Cooldown(ctx, scope)
	if err != nil || got != until.Format(time.RFC3339Nano) || reason != "long" {
		t.Fatal("shortened long cooldown", got, reason, err)
	}
	_, err = s.DB.Exec(`UPDATE gateway_cooldowns SET until_at=? WHERE scope=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), scope)
	require.NoError(t, err)
	expired, reason, err := s.Cooldown(ctx, scope)
	require.NoError(t, err)
	err = s.ResetRouteCooldown(ctx, id, r.Version, r.Channels[0].ID, domain.GatewayCooldown{Scope: scope, Until: expired, Reason: reason})
	require.True(t, errors.Is(err, ErrCooldownConflict), "expired cooldown reset", err)
	audit, err := s.RouteCooldownResets(ctx, id)
	if err != nil || len(audit) != 0 {
		t.Fatal("false audit", audit, err)
	}
}
