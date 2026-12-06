package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
)

// SnapshotDatabase copies a live database into dst through the engine's own
// online backup path (VACUUM INTO).
//
// A plain copy of modelharbor.db, -wal and -shm while a writer is active can
// capture a torn snapshot: the main file may lag behind the WAL, and the copy
// order decides whether the pair is consistent. VACUUM INTO reads the source in
// one read transaction and writes a complete database, so an acceptance copy is
// a consistent point-in-time view instead of a filesystem race.
func SnapshotDatabase(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("snapshot source: %w", err)
	}
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("snapshot destination already exists: %s", dst)
	} else if !os.IsNotExist(err) {
		return err
	}
	db, err := sql.Open("sqlite", src)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// The live instance may be checkpointing or writing; wait instead of failing
	// the acceptance run on a momentary lock.
	if _, err = db.ExecContext(ctx, `PRAGMA busy_timeout=10000`); err != nil {
		return err
	}
	quoted := "'" + strings.ReplaceAll(dst, "'", "''") + "'"
	if _, err = db.ExecContext(ctx, `VACUUM INTO `+quoted); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}
	return nil
}
