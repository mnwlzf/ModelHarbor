package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"modelharbor/internal/domain"

	"github.com/stretchr/testify/require"
)

// A key sitting in a drawing/audio group must not be enabled for paid probing by
// the startup backfill. Those groups are billed per item, outside the token
// accounting this gateway performs, and a restart used to re-enable every key that
// had no stored configuration row.
func TestEnableDefaultProbingSkipsNonTextGroups(t *testing.T) {
	s, account, access, token := managementStore(t)
	ctx := context.Background()
	_, err := s.DB.ExecContext(ctx, `UPDATE account_tokens SET upstream_id=77 WHERE id=?`, token)
	require.NoError(t, err)
	group := int64(3)
	snap := domain.ManagementSnapshot{
		Source:  "sub2api-management",
		Profile: domain.ManagementProfile{ID: 9, Status: "active"},
		Groups:  []domain.ManagementGroup{{ID: group, Name: "画图分组", Platform: "openai", Status: "active", SubscriptionType: "standard"}},
		Keys:    []domain.ManagementKey{{ID: 77, Name: "drawing", Status: "active", GroupID: &group}},
	}
	require.NoError(t, s.SaveManagementSnapshot(ctx, account, snap, access))
	// An old database may have no pool configuration for this key at all.
	_, err = s.DB.ExecContext(ctx, `DELETE FROM model_pool_config WHERE token_id=?`, token)
	require.NoError(t, err)

	require.NoError(t, s.EnableDefaultProbing(ctx))
	var raw string
	require.NoError(t, s.DB.QueryRow(`SELECT config FROM model_pool_config WHERE token_id=?`, token).Scan(&raw))
	var cfg domain.ModelPoolConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &cfg))
	require.False(t, cfg.AutoProbe, "drawing-group key was enabled for paid probing")
	require.True(t, cfg.Enabled, "the key must stay usable by hand")
}

// A site that disabled automatic probing must get an explicit disabled row, not
// silence: returning without one made the backfill treat the key as never
// configured, so flipping the switch back on enabled every historical key.
func TestSiteAutoProbeOptOutIsPersisted(t *testing.T) {
	s, account, _, token := managementStore(t)
	ctx := context.Background()
	_, err := s.DB.ExecContext(ctx, `UPDATE sites SET options='{"autoProbeDefault":false}' WHERE id=(SELECT site_id FROM accounts WHERE id=?)`, account)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `DELETE FROM model_pool_config WHERE token_id=?`, token)
	require.NoError(t, err)

	require.NoError(t, s.EnableDefaultProbing(ctx))
	var raw string
	require.NoError(t, s.DB.QueryRow(`SELECT config FROM model_pool_config WHERE token_id=?`, token).Scan(&raw))
	var cfg domain.ModelPoolConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &cfg))
	require.False(t, cfg.Enabled)
	require.False(t, cfg.AutoProbe)

	// Turning the switch back on must not resurrect the old opt-out, because the
	// key now carries its own explicit configuration.
	_, err = s.DB.ExecContext(ctx, `UPDATE sites SET options='{}' WHERE id=(SELECT site_id FROM accounts WHERE id=?)`, account)
	require.NoError(t, err)
	require.NoError(t, s.EnableDefaultProbing(ctx))
	require.NoError(t, s.DB.QueryRow(`SELECT config FROM model_pool_config WHERE token_id=?`, token).Scan(&raw))
	require.NoError(t, json.Unmarshal([]byte(raw), &cfg))
	require.False(t, cfg.Enabled, "site switch flip retro-enabled a key the operator had opted out")
}

// A manual reset must be one transaction and must fence in-flight work: the visit
// id and the catalog version move, protocol evidence is cleared, and a key that no
// longer exists is reported instead of silently doing nothing.
func TestResetTokenProbesFencesInFlightWork(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	poolSetup(t, s, token, "chat")
	require.NoError(t, s.CommitPoolCatalog(ctx, poolJob(t, s, token), []string{"m"}, now))
	poolPass(t, s, token, "m", "chat", now)

	var visitBefore, catalogBefore int64
	require.NoError(t, s.DB.QueryRow(`SELECT lease_visit,catalog_version FROM model_pool_config WHERE token_id=?`, token).Scan(&visitBefore, &catalogBefore))
	require.NoError(t, s.SaveProtocolEvidence(ctx, token, "m", "chat", "chat", "basic", "passed", "", "probe", mustSnapshot(t, s, token), now, time.Hour))

	rows, err := s.ResetTokenProbes(ctx, token, now)
	require.NoError(t, err)
	require.GreaterOrEqual(t, rows, 1)

	var visitAfter, catalogAfter int64
	require.NoError(t, s.DB.QueryRow(`SELECT lease_visit,catalog_version FROM model_pool_config WHERE token_id=?`, token).Scan(&visitAfter, &catalogAfter))
	require.Greater(t, visitAfter, visitBefore, "reset did not fence in-flight probes")
	require.Greater(t, catalogAfter, catalogBefore)

	// The gateway falls back to protocol evidence when the pool probe is not ready;
	// a reset that left it alone still looked ready.
	var status string
	var valid int64
	require.NoError(t, s.DB.QueryRow(`SELECT status,valid_until FROM protocol_evidence WHERE token_id=? AND model='m' AND feature='basic'`, token).Scan(&status, &valid))
	require.NotEqual(t, "passed", status)
	require.EqualValues(t, 0, valid)

	var probeStatus string
	require.NoError(t, s.DB.QueryRow(`SELECT status FROM model_pool_probes WHERE token_id=? AND model='m' AND protocol='chat'`, token).Scan(&probeStatus))
	require.Equal(t, "pending", probeStatus)

	_, err = s.ResetTokenProbes(ctx, 1<<40, now)
	require.ErrorIs(t, err, sql.ErrNoRows, "reset of a missing key was accepted")
}

func mustSnapshot(t *testing.T, s *Store, token int64) ProtocolSnapshot {
	t.Helper()
	snapshot, err := s.ProtocolSnapshot(context.Background(), token)
	require.NoError(t, err)
	return snapshot
}
