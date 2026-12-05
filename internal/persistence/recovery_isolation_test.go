package persistence

import (
	"context"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// A model-level rejection must not freeze the whole origin: one broken model
// would otherwise stop the catalog and every other model of the site.
func TestModelLevelFailureDoesNotFreezeOrigin(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	w := poolJob(t, s, token)
	w.Origin = "https://example.test"
	now := time.Now()
	err := s.PoolWorkFailed(ctx, w, "upstream_request_rejected", now)
	require.NoError(t, err)
	var gates int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM model_pool_gates WHERE origin=?`, w.Origin).Scan(&gates); err != nil || gates != 0 {
		t.Fatalf("model-level failure gated origin: %d %v", gates, err)
	}
	// A site-level failure still backs the whole origin off.
	err = s.PoolWorkFailed(ctx, w, "network_error", now)
	require.NoError(t, err)
	var next int64
	err = s.DB.QueryRow(`SELECT next_at FROM model_pool_gates WHERE origin=?`, w.Origin).Scan(&next)
	require.NoError(t, err)
	require.False(t, next < now.Add(10*time.Minute).Unix(), "site-level failure did not back off: %d", next)
}

// Recovery candidate selection only considers combinations that ever worked and
// rotates by oldest test instead of a fixed alphabetical order.
func TestReserveRecoverySkipsFailedProbeAndRotates(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	now := time.Now()
	models, err := s.RefreshTokenModels(ctx, token, []string{"alpha", "beta", "broken"}, true)
	if err != nil || len(models) != 3 {
		t.Fatalf("models=%d err=%v", len(models), err)
	}
	// The catalog commit is what creates the per-model probe rows.
	catalog := poolJob(t, s, token)
	err = s.CommitPoolCatalog(ctx, catalog, []string{"alpha", "beta", "broken"}, now.Add(-5*time.Hour))
	require.NoError(t, err)
	// alpha worked longest ago, beta worked recently, broken was rejected hard.
	poolPassAt(t, s, token, "alpha", now.Add(-4*time.Hour))
	poolPassAt(t, s, token, "beta", now.Add(-1*time.Hour))
	failedJob := poolJob(t, s, token)
	failedJob.Model, failedJob.Protocol = "broken", "chat"
	err = s.CommitPoolProbe(ctx, failedJob, "failed", "upstream_request_rejected", domain.Usage{}, now)
	require.NoError(t, err)
	expired := now.Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	_, err = s.DB.ExecContext(ctx, `INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?)`, "token:"+itoa64(token), expired, "upstream_auth_rejected")
	require.NoError(t, err)
	var probes int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_pool_probes WHERE token_id=?`, token).Scan(&probes); err != nil || probes != 3 {
		t.Fatalf("probes=%d err=%v", probes, err)
	}
	// poolJob uses the shared connection, so resolve it before opening the tx.
	w := poolJob(t, s, token)
	tx, err := s.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	err = reserveRecovery(ctx, tx, &w, now)
	require.NoError(t, err)
	require.EqualValues(t, "alpha", w.Model, "expected oldest working model, got %q", w.Model)
}

// A model-level rejection during recovery must not push the account/key
// cooldown again; only the model's channel cooldown is extended.
func TestFinishRecoveryKeepsAccountCooldownForModelLevelFailure(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now()
	past := now.Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	recovery := []domain.GatewayCooldown{
		{Scope: "account:1", Until: past, Reason: "upstream_rate_limited"},
		{Scope: "token:" + itoa64(token), Until: past, Reason: "upstream_auth_rejected"},
		{Scope: "channel:9", Until: past, Reason: "upstream_temporary_failure"},
	}
	run := func(code string) map[string]string {
		t.Helper()
		tx, err := s.DB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		w := PoolWork{TokenID: token, Recovery: recovery}
		err = finishRecovery(ctx, tx, w, "failed", code, now)
		require.NoError(t, err)
		out := map[string]string{}
		rows, err := tx.QueryContext(ctx, `SELECT scope,until_at FROM gateway_cooldowns`)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var scope, until string
			err = rows.Scan(&scope, &until)
			require.NoError(t, err)
			out[scope] = until
		}
		return out
	}
	for _, c := range recovery {
		_, err := s.DB.ExecContext(ctx, `INSERT INTO gateway_cooldowns(scope,until_at,reason) VALUES(?,?,?)`, c.Scope, c.Until, c.Reason)
		require.NoError(t, err)
	}
	after := run("upstream_request_rejected")
	if after["account:1"] != past || after["token:"+itoa64(token)] != past {
		t.Fatalf("account/key cooldown extended by a model-level failure: %+v", after)
	}
	require.NotEqual(t, past, after["channel:9"], "channel cooldown not extended: %+v", after)
	after = run("upstream_rate_limited")
	require.NotEqual(t, past, after["account:1"], "account-level failure should extend its cooldown: %+v", after)
}

func TestProbePrerequisites(t *testing.T) {
	blocked := map[string]bool{"tools": true}
	if !prereqBlocked("tool_roundtrip", blocked) || !prereqBlocked("streaming_tools", blocked) {
		t.Fatal("dependent feature not skipped")
	}
	if prereqBlocked("reasoning", blocked) || prereqBlocked("streaming", blocked) || prereqBlocked("continuation", blocked) {
		t.Fatal("independent feature skipped")
	}
}

// poolPassAt commits a passed probe with an explicit test time.
func poolPassAt(t *testing.T, s *Store, token int64, model string, at time.Time) {
	t.Helper()
	w := poolJob(t, s, token)
	w.Model, w.Protocol = model, "chat"
	err := s.CommitPoolProbe(context.Background(), w, "passed", "", domain.Usage{}, at)
	require.NoError(t, err)
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	digits := ""
	for v > 0 {
		digits = string(rune('0'+v%10)) + digits
		v /= 10
	}
	return digits
}
