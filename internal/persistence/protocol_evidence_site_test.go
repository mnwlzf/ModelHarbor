package persistence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"modelharbor/internal/secure"
)

// imageEvidenceFixture gives both keys of the fixture a protocol snapshot, which
// is what SaveProtocolEvidence requires.
func imageEvidenceFixture(t *testing.T) (*Store, int64, int64, int64) {
	t.Helper()
	s, site, _, one, two := modelStore(t)
	ctx := context.Background()
	for _, token := range []int64{one, two} {
		_, err := s.RefreshTokenModels(ctx, token, []string{"m"}, true)
		require.NoError(t, err)
	}
	return s, site, one, two
}

// The evidence row records the site it was written for, derived from
// token → account → site, and the per-site aggregate can then be computed.
func TestEvidenceRecordsSiteID(t *testing.T) {
	s, site, one, two := imageEvidenceFixture(t)
	ctx := context.Background()
	now := time.Now()
	snapshot, err := s.ProtocolSnapshot(ctx, one)
	require.NoError(t, err)
	require.NoError(t, s.SaveProtocolEvidence(ctx, one, "m", "chat", "chat", "multimodal", "passed", "", "business_request", snapshot, now, time.Hour))

	ev, err := s.ProtocolEvidence(ctx, one, "m", "chat", "chat", "multimodal")
	require.NoError(t, err)
	require.EqualValues(t, site, ev.SiteID, "evidence did not record its site: %+v", ev)
	require.EqualValues(t, "passed", ev.Status)

	// A failure of the sibling key lands in the same site bucket.
	snapshot, err = s.ProtocolSnapshot(ctx, two)
	require.NoError(t, err)
	require.NoError(t, s.SaveProtocolEvidence(ctx, two, "m", "chat", "chat", "multimodal", "failed", "upstream_request_rejected", "business_request", snapshot, now, time.Hour))
	counts, err := s.CapabilityBySite(ctx, "m", "chat", "multimodal")
	require.NoError(t, err)
	require.Len(t, counts, 1, "both keys belong to one site: %+v", counts)
	require.EqualValues(t, site, counts[0].SiteID)
	require.Equal(t, 1, counts[0].Passed)
	require.Equal(t, 1, counts[0].Failed)
	require.Equal(t, 0, counts[0].Unverified)
}

// An existing database gets the column through the migration, twice in a row and
// without losing the row: a restart must not try to add it again.
func TestEvidenceMigrationIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "evidence.db")
	vault, _ := secure.New(make([]byte, 32))
	s, err := Open(path, vault)
	require.NoError(t, err)
	// Rebuild the pre-site_id shape, exactly like a database written by an older
	// binary, and keep one legacy row in it.
	for _, q := range []string{
		`DROP TABLE protocol_evidence`,
		`CREATE TABLE protocol_evidence(token_id INTEGER NOT NULL,model TEXT NOT NULL,client_protocol TEXT NOT NULL,upstream_protocol TEXT NOT NULL,feature TEXT NOT NULL,status TEXT NOT NULL,tested_at INTEGER NOT NULL,valid_until INTEGER NOT NULL,error_code TEXT NOT NULL DEFAULT '',source TEXT NOT NULL,credential TEXT NOT NULL,endpoint TEXT NOT NULL,config TEXT NOT NULL DEFAULT '',version INTEGER NOT NULL,observation TEXT NOT NULL DEFAULT '{}',fail_count INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(token_id,model,client_protocol,upstream_protocol,feature))`,
		`INSERT INTO protocol_evidence(token_id,model,client_protocol,upstream_protocol,feature,status,tested_at,valid_until,source,credential,endpoint,config,version) VALUES(7,'m','chat','chat','basic','passed',1,2,'test','credential','http://example.com','',1)`,
	} {
		_, err = s.DB.Exec(q)
		require.NoError(t, err)
	}
	s.DB.Close()

	for i := 0; i < 2; i++ {
		s, err = Open(path, vault)
		require.NoError(t, err, "restart %d failed on the site_id migration", i+1)
		var site int64
		require.NoError(t, s.DB.QueryRow(`SELECT site_id FROM protocol_evidence WHERE token_id=7 AND feature='basic'`).Scan(&site))
		require.EqualValues(t, 0, site, "a legacy row must keep the documented default")
		s.DB.Close()
	}
}

// The site hint is a ranking signal only. A sibling's pass never rewrites this
// key's own verdict, and an expired pass stops hinting.
func TestSiteInheritedHintDoesNotOverrideFailed(t *testing.T) {
	s, site, one, two := imageEvidenceFixture(t)
	ctx := context.Background()
	now := time.Now()
	snapshot, err := s.ProtocolSnapshot(ctx, one)
	require.NoError(t, err)
	require.NoError(t, s.SaveProtocolEvidence(ctx, one, "m", "chat", "chat", "multimodal", "passed", "", "business_request", snapshot, now, time.Hour))

	proven, err := s.SiteImageEvidence(ctx, site, two, "m", "chat", now)
	require.NoError(t, err)
	require.True(t, proven, "a proven sibling key must hint")
	// The hint names *other* keys: a key never inherits its own pass.
	proven, err = s.SiteImageEvidence(ctx, site, one, "m", "chat", now)
	require.NoError(t, err)
	require.False(t, proven, "a key inherited its own evidence")

	// This key's own failure stays its own verdict; the hint does not erase it.
	snapshot, err = s.ProtocolSnapshot(ctx, two)
	require.NoError(t, err)
	require.NoError(t, s.SaveProtocolEvidence(ctx, two, "m", "chat", "chat", "multimodal", "failed", "upstream_request_rejected", "business_request", snapshot, now, time.Hour))
	ev, err := s.ProtocolEvidence(ctx, two, "m", "chat", "chat", "multimodal")
	require.NoError(t, err)
	require.EqualValues(t, "failed", ev.Status, "the sibling hint overwrote a failure: %+v", ev)

	// A stale pass hints nothing, and an unknown site hints nothing at all.
	proven, err = s.SiteImageEvidence(ctx, site, two, "m", "chat", now.Add(2*time.Hour))
	require.NoError(t, err)
	require.False(t, proven, "an expired pass still hinted")
	proven, err = s.SiteImageEvidence(ctx, 0, two, "m", "chat", now)
	require.NoError(t, err)
	require.False(t, proven, "a site-less (migrated) evidence hinted")
}
