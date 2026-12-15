package persistence

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// TestM2SchemaMigrationOnLegacyDatabase 模拟 M0 旧库（model_pool_probe_events 无计费列），
// 验证 Open 的幂等迁移会补齐列、新建 billing_* 表并保留旧行（MH-SPEC-10 §2.3 / NFR-REL-002）。
func TestM2SchemaMigrationOnLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy: %v", err)
	}
	legacy := `
CREATE TABLE schema_migrations (name TEXT PRIMARY KEY, applied_at TEXT NOT NULL);
CREATE TABLE model_pool_probe_events (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	token_id      INTEGER NOT NULL,
	model         TEXT NOT NULL,
	protocol      TEXT NOT NULL,
	tier          TEXT NOT NULL,
	status        TEXT NOT NULL,
	http_status   INTEGER NOT NULL DEFAULT 0,
	error_code    TEXT,
	failure_class TEXT,
	duration_ms   INTEGER NOT NULL DEFAULT 0,
	at            TEXT NOT NULL
);
INSERT INTO model_pool_probe_events(token_id, model, protocol, tier, status, at) VALUES(1,'m','chat','discovery','passed','2026-12-14T00:00:00Z');
`
	if _, err := raw.Exec(legacy); err != nil {
		raw.Close()
		t.Fatalf("create legacy schema: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close legacy: %v", err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer store.Close()

	for _, col := range []string{"account_id", "external_id", "cost_usd", "rate_multiplier", "cost_source", "input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens"} {
		var found int
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('model_pool_probe_events') WHERE name=?`, col).Scan(&found); err != nil {
			t.Fatalf("table_info %s: %v", col, err)
		}
		if found != 1 {
			t.Fatalf("column %s was not added by migration", col)
		}
	}
	// 旧行保留，默认值生效
	var n int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM model_pool_probe_events WHERE token_id=1 AND account_id=0 AND external_id=''`).Scan(&n); err != nil {
		t.Fatalf("legacy row: %v", err)
	}
	if n != 1 {
		t.Fatalf("legacy probe event row lost after migration: n=%d", n)
	}
	// 新表存在
	for _, table := range []string{"billing_pending", "billing_ledger", "billing_matches", "billing_tasks", "billing_gates", "billing_reads", "billing_options", "token_log_rates"} {
		var name string
		if err := store.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("missing table %s: %v", table, err)
		}
	}
	// 幂等：再次 Open 不报错
	store.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatalf("second Open should be idempotent: %v", err)
	}
	again.Close()
}
