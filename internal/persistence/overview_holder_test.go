package persistence

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A probe recorded against an endpoint that no longer matches the site must not
// erase the key from the model's source list: that made the card claim
// "没有 Key 目录含此模型" while the key did carry the model.
func TestOverviewKeepsHolderWhoseProbeUsedOldEndpoint(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	poolSetup(t, s, token, "chat")
	_, err := s.RefreshTokenModels(ctx, token, []string{"m1"}, true)
	require.NoError(t, err)
	var sealed string
	err = s.DB.QueryRowContext(ctx, `SELECT credential FROM account_tokens WHERE id=?`, token).Scan(&sealed)
	require.NoError(t, err)
	now := time.Now()
	// Same credential, valid evidence, but the probe was taken on another endpoint.
	_, err = s.DB.ExecContext(ctx, `UPDATE model_pool_probes SET status='passed',tested_at=?,valid_until=?,next_at=0,error_code='',credential=?,endpoint=?
		WHERE token_id=? AND model='m1' AND protocol='chat'`, now.Unix(), now.Add(time.Hour).Unix(), sealed, "stale-endpoint-hash", token)
	require.NoError(t, err)
	overview, err := s.ModelPoolOverview(ctx, 1, 50, "")
	require.NoError(t, err)
	if len(overview.Models) != 1 || overview.Models[0].Name != "m1" {
		t.Fatalf("model missing: %+v", overview.Models)
	}
	m := overview.Models[0]
	require.EqualValues(t, 1, m.HolderSources, "holder dropped: %+v", m)
	if len(m.Sources) != 1 || !m.Sources[0].Holds {
		t.Fatalf("source row dropped: %+v", m.Sources)
	}
	require.EqualValues(t, 1, len(m.Sources[0].Protocols), "probe entry dropped: %+v", m.Sources[0].Protocols)
	state := m.Sources[0].Protocols[0].RouteState
	require.EqualValues(t, "probe_required", state, "stale endpoint not treated as unverified: %s", state)
	require.EqualValues(t, 0, m.ReadySources, "stale endpoint counted as ready: %d", m.ReadySources)
}

// Every listed model must have at least one key that actually carries it; a card
// showing "0 / 0 Key 可用" is the bug this guards against.
func TestOverviewNeverListsModelWithoutHolder(t *testing.T) {
	s, _, _, token, _ := modelStore(t)
	ctx := context.Background()
	_, err := s.RefreshTokenModels(ctx, token, []string{"held", "dropped"}, true)
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, `UPDATE token_models SET available=0 WHERE token_id=? AND name='dropped'`, token)
	require.NoError(t, err)
	overview, err := s.ModelPoolOverview(ctx, 1, 50, "")
	require.NoError(t, err)
	for _, m := range overview.Models {
		require.NotEqualValues(t, 0, m.HolderSources, "model listed with no holder: %+v", m)
	}
	if len(overview.Models) != 1 || overview.Models[0].Name != "held" {
		t.Fatalf("unexpected model set: %+v", overview.Models)
	}
}
