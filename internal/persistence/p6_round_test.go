package persistence

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A 403 is "this key may not use this model", not "the site is down". Classifying
// it by code alone (upstream_auth_rejected is not a model-level code) dropped it
// through to the site branch, which closed the shared origin gate for every sibling
// account and cleared the operator's manual window.
func TestForbiddenProbeDoesNotGateTheOrigin(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	_, err := s.DB.ExecContext(ctx, `UPDATE model_pool_config SET manual_until=? WHERE token_id=?`, now.Add(10*time.Minute).Unix(), token)
	require.NoError(t, err)

	job := poolJob(t, s, token)
	job.Model, job.Protocol = "m", "chat"
	// The origin is what the shared gate is keyed by. Without it the assertion
	// below could never fail: a regression that gated the site would have written
	// the row under an empty origin, and the lookup would just report ErrNoRows.
	job.Origin = PoolOrigin("http://example.com")
	require.NotEmpty(t, job.Origin)
	require.NoError(t, s.PoolWorkFailedStatus(ctx, job, "upstream_auth_rejected", 403, now))

	var gate int64
	err = s.DB.QueryRow(`SELECT next_at FROM model_pool_gates WHERE origin=?`, PoolOrigin("http://example.com")).Scan(&gate)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	require.True(t, errors.Is(err, sql.ErrNoRows) || gate <= now.Unix(), "a 403 closed the shared site gate")

	var manual int64
	require.NoError(t, s.DB.QueryRow(`SELECT manual_until FROM model_pool_config WHERE token_id=?`, token).Scan(&manual))
	require.Greater(t, manual, now.Unix(), "a 403 cleared the manual probe window")
}

// The same rule applies to the one-time first-check lane: a model-level rejection
// must not queue every other key's first check behind one unusable model.
func TestFirstLaneModelFailureDoesNotGateTheOrigin(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	firstBilling(t, s, token, now)
	firstQueueSetup(t, s, token, now)
	catalog := firstReserve(t, s, token, now)
	require.NoError(t, s.CommitPoolCatalog(ctx, catalog, []string{"m"}, now))
	job := firstReserve(t, s, token, now.Add(time.Second))

	require.NoError(t, s.PoolWorkFailedStatus(ctx, job, "upstream_auth_rejected", 403, now.Add(2*time.Second)))

	var gate int64
	err := s.DB.QueryRow(`SELECT next_at FROM model_pool_first_gates WHERE origin=?`, "https://first.example").Scan(&gate)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	// The reservation itself paces the origin by about a second; a 15–60 minute
	// backoff would be far beyond that.
	require.True(t, errors.Is(err, sql.ErrNoRows) || gate <= now.Add(5*time.Second).Unix(), "a 403 closed the first-check gate")
}

// A 401 still parks the account: that is the credential, not the model.
func TestUnauthorizedProbeStillParksTheAccount(t *testing.T) {
	s, _, account, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))

	job := poolJob(t, s, token)
	job.Model, job.Protocol = "m", "chat"
	require.NoError(t, s.PoolWorkFailedStatus(ctx, job, "upstream_auth_rejected", 401, now))
	require.True(t, accountBackedOff(t, s, account, now), "a 401 no longer parks the account")
}

// The shared origin gate is a lower bound: a manual or recovery reservation must
// never pull a 15–60 minute backoff back to the pacing interval.
func TestReservationCannotShortenOriginGate(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	// Paid probes need a confirmed balance mode, otherwise the lane stops at "billing".
	firstBilling(t, s, token, now)
	origin := PoolOrigin("http://example.com")
	far := now.Add(45 * time.Minute).Unix()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_gates(origin,next_at) VALUES(?,?) ON CONFLICT(origin) DO UPDATE SET next_at=excluded.next_at`, origin, far)
	require.NoError(t, err)

	// A manual reservation (manual_until in the future) is allowed to bypass the
	// gate, but it must not lower it for everyone else.
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_config SET manual_until=? WHERE token_id=?`, now.Add(10*time.Minute).Unix(), token)
	require.NoError(t, err)
	_, ok, e := s.ReservePoolWork(ctx, token, origin, now)
	require.NoError(t, e)
	require.True(t, ok, "fixture did not reserve anything")
	if ok {
		var gate int64
		require.NoError(t, s.DB.QueryRow(`SELECT next_at FROM model_pool_gates WHERE origin=?`, origin).Scan(&gate))
		require.GreaterOrEqual(t, gate, far, "a reservation shortened the origin backoff")
	}
}

// "N / M Key 可用" counts keys that hold the model; a protocol the operator did not
// select, or a source that never listed the model, must not turn a pending model
// into a blocked one.
func TestOverviewIgnoresUnselectedProtocolsAndNonHolders(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	// A second protocol the operator did not select is present as a probe row.
	_, err := s.DB.ExecContext(ctx, `INSERT INTO model_pool_probes(token_id,model,protocol,status) VALUES(?,?,?,'pending') ON CONFLICT DO NOTHING`, token, "m", "gemini")
	require.NoError(t, err)

	overview, err := s.ModelPoolOverview(ctx, 1, 20, "m")
	require.NoError(t, err)
	require.Len(t, overview.Models, 1)
	require.NotEqual(t, "blocked", overview.Models[0].State, "an unselected protocol marked a pending model as blocked")
	require.Equal(t, "pending", overview.Models[0].State)
}
