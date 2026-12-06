package persistence

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"

	"github.com/stretchr/testify/require"
)

// The acceptance harness copies the live database. A filesystem copy of
// modelharbor.db* while a writer is active can capture a torn snapshot, so the copy
// must go through the engine's own online backup path and still contain committed
// data.
func TestSnapshotDatabaseCopiesCommittedData(t *testing.T) {
	vault, err := secure.New(bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	src := filepath.Join(t.TempDir(), "live.db")
	store, err := Open(src, vault)
	require.NoError(t, err)
	t.Cleanup(func() { store.DB.Close() })
	ctx := context.Background()
	_, err = store.CreateSite(ctx, domain.Site{Name: "snapshot-site", Platform: "sub2api", BaseURL: "https://snapshot.test", Enabled: true})
	require.NoError(t, err)

	dst := filepath.Join(t.TempDir(), "copy.db")
	require.NoError(t, SnapshotDatabase(ctx, src, dst))

	copy, err := Open(dst, vault)
	require.NoError(t, err)
	t.Cleanup(func() { copy.DB.Close() })
	sites, err := copy.Sites(ctx)
	require.NoError(t, err)
	require.Len(t, sites, 1)
	require.Equal(t, "snapshot-site", sites[0].Name)

	// The destination is never overwritten: an acceptance run must not silently
	// reuse a stale copy from a previous attempt.
	require.Error(t, SnapshotDatabase(ctx, src, dst))
}
