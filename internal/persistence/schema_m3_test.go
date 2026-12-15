package persistence

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// TestM3SchemaMigrationOnLegacyDatabase 模拟 M2 旧库（model_pool_probe_events 无
// client_protocol 列、无 model_pool_conversion_probes 表），验证 Open 的幂等迁移会
// 补齐列/建表、保留旧行，并在二次 Open 时不报错（MH-SPEC-10 §2.3 / NFR-REL-002）。
func TestM3SchemaMigrationOnLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-m2.db")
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
	at            TEXT NOT NULL,
	account_id    INTEGER NOT NULL DEFAULT 0,
	external_id   TEXT NOT NULL DEFAULT '',
	cost_usd      TEXT,
	rate_multiplier TEXT,
	cost_source   TEXT NOT NULL DEFAULT '',
	input_tokens  INTEGER,
	output_tokens INTEGER,
	cache_read_tokens INTEGER,
	cache_write_tokens INTEGER
);
INSERT INTO model_pool_probe_events(token_id, model, protocol, tier, status, at, account_id, external_id)
VALUES(1,'m','chat','discovery','passed','2026-12-15T00:00:00Z',3,'ext-1');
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

	var found int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('model_pool_probe_events') WHERE name='client_protocol'`).Scan(&found); err != nil {
		t.Fatalf("table_info client_protocol: %v", err)
	}
	if found != 1 {
		t.Fatalf("client_protocol column was not added by migration")
	}
	// 旧行保留且新列取默认值（空串）。
	var n int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM model_pool_probe_events WHERE token_id=1 AND account_id=3 AND external_id='ext-1' AND client_protocol=''`).Scan(&n); err != nil {
		t.Fatalf("legacy row: %v", err)
	}
	if n != 1 {
		t.Fatalf("legacy probe event row lost after migration: n=%d", n)
	}
	// 新表存在（转换探测队列）。
	var name string
	if err := store.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='model_pool_conversion_probes'`).Scan(&name); err != nil {
		t.Fatalf("missing model_pool_conversion_probes: %v", err)
	}
	// 幂等：再次 Open 不报错。
	store.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatalf("second Open should be idempotent: %v", err)
	}
	again.Close()
}
