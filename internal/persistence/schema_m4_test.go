package persistence

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// TestM4SchemaMigrationOnLegacyDatabase 模拟 M3 旧库（无 account_sessions 表；
// accounts/account_tokens/billing_* 缺 M4 列），验证 Open 的幂等迁移会补列/建表/建索引、
// 保留旧行与默认值，并在二次 Open 时不报错（MH-SPEC-10 §2.3 / NFR-REL-002）。
func TestM4SchemaMigrationOnLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-m3.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy: %v", err)
	}
	legacy := `
CREATE TABLE schema_migrations (name TEXT PRIMARY KEY, applied_at TEXT NOT NULL);
CREATE TABLE sites (
	id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE,
	platform TEXT NOT NULL CHECK (platform IN ('sub2api','new-api')),
	base_url TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1,
	options TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL
);
CREATE TABLE accounts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	site_id INTEGER NOT NULL, name TEXT NOT NULL, credential TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL
);
CREATE TABLE account_tokens (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	account_id INTEGER NOT NULL, name TEXT NOT NULL, credential TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1, is_default INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE TABLE billing_pending (
	request_id INTEGER NOT NULL, sequence INTEGER NOT NULL,
	account_id INTEGER NOT NULL DEFAULT 0, site_id INTEGER NOT NULL DEFAULT 0,
	token_id INTEGER NOT NULL DEFAULT 0, origin TEXT NOT NULL DEFAULT '',
	upstream_id TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
	day TEXT NOT NULL DEFAULT '', queued_at TEXT NOT NULL,
	started_at TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'pending',
	billing TEXT NOT NULL DEFAULT '{}', matched_at TEXT,
	PRIMARY KEY (request_id, sequence)
);
CREATE TABLE billing_matches (
	request_id INTEGER NOT NULL, sequence INTEGER NOT NULL,
	account_id INTEGER NOT NULL DEFAULT 0, external_id TEXT NOT NULL DEFAULT '',
	matched_at TEXT NOT NULL, PRIMARY KEY (request_id, sequence)
);
CREATE TABLE billing_tasks (
	account_id INTEGER NOT NULL, model TEXT NOT NULL, day TEXT NOT NULL,
	page INTEGER NOT NULL DEFAULT 1, page_size INTEGER NOT NULL DEFAULT 20,
	total INTEGER NOT NULL DEFAULT -1, head_time TEXT NOT NULL DEFAULT '',
	head_id INTEGER NOT NULL DEFAULT 0, scan_count INTEGER NOT NULL DEFAULT 0,
	next_at TEXT NOT NULL DEFAULT '', last_at TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '', checkpoint_time TEXT NOT NULL DEFAULT '',
	checkpoint_id INTEGER NOT NULL DEFAULT 0, checkpoint_hit INTEGER NOT NULL DEFAULT 0,
	approximate INTEGER NOT NULL DEFAULT 0, cursor_version INTEGER NOT NULL DEFAULT 1,
	active_until TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (account_id, model, day)
);
INSERT INTO sites(id,name,platform,base_url,enabled,options,created_at) VALUES(1,'s','sub2api','https://up.example.com',1,'{}','2026-12-14T00:00:00Z');
INSERT INTO accounts(id,site_id,name,credential,enabled,created_at) VALUES(7,1,'acc','cipher',1,'2026-12-14T00:00:00Z');
INSERT INTO account_tokens(id,account_id,name,credential,enabled,is_default,created_at) VALUES(11,7,'key','cipher',1,0,'2026-12-14T00:00:00Z');
INSERT INTO billing_pending(request_id,sequence,account_id,upstream_id,model,day,queued_at,status)
VALUES(1,1,7,'ext-1','m','2026-12-14','2026-12-14T00:00:00Z','pending');
INSERT INTO billing_matches(request_id,sequence,account_id,external_id,matched_at)
VALUES(2,1,7,'ext-2','2026-12-14T00:00:00Z');
INSERT INTO billing_tasks(account_id,model,day) VALUES(7,'m','2026-12-14');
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

	columns := map[string][]string{
		"accounts":        {"management_epoch"},
		"account_tokens":  {"upstream_id"},
		"billing_pending": {"account_epoch"},
		"billing_matches": {"account_epoch"},
		"billing_tasks":   {"account_epoch"},
	}
	for table, names := range columns {
		for _, name := range names {
			var found int
			if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('`+table+`') WHERE name=?`, name).Scan(&found); err != nil {
				t.Fatalf("table_info %s.%s: %v", table, name, err)
			}
			if found != 1 {
				t.Fatalf("%s.%s column was not added by migration", table, name)
			}
		}
	}

	// 新表与新列默认值。
	var userID sql.NullInt64
	if err := store.db.QueryRow(`SELECT upstream_user_id FROM account_sessions WHERE account_id=7`).Scan(&userID); err == nil {
		t.Fatalf("account_sessions should start empty, got row")
	}
	// 旧行保留且新列取默认 0。
	var epoch int
	if err := store.db.QueryRow(`SELECT management_epoch FROM accounts WHERE id=7`).Scan(&epoch); err != nil || epoch != 0 {
		t.Fatalf("legacy account epoch = %d, %v", epoch, err)
	}
	var upstreamID int64
	if err := store.db.QueryRow(`SELECT upstream_id FROM account_tokens WHERE id=11`).Scan(&upstreamID); err != nil || upstreamID != 0 {
		t.Fatalf("legacy token upstream_id = %d, %v", upstreamID, err)
	}
	var pendingEpoch, matchEpoch, taskEpoch int
	if err := store.db.QueryRow(`SELECT account_epoch FROM billing_pending WHERE request_id=1`).Scan(&pendingEpoch); err != nil || pendingEpoch != 0 {
		t.Fatalf("legacy pending epoch = %d, %v", pendingEpoch, err)
	}
	if err := store.db.QueryRow(`SELECT account_epoch FROM billing_matches WHERE request_id=2`).Scan(&matchEpoch); err != nil || matchEpoch != 0 {
		t.Fatalf("legacy match epoch = %d, %v", matchEpoch, err)
	}
	if err := store.db.QueryRow(`SELECT account_epoch FROM billing_tasks WHERE account_id=7 AND model='m' AND day='2026-12-14'`).Scan(&taskEpoch); err != nil || taskEpoch != 0 {
		t.Fatalf("legacy task epoch = %d, %v", taskEpoch, err)
	}

	// 同站点同一上游用户唯一索引：第二条绑定必须被数据库拒绝。
	if _, err := store.db.Exec(`INSERT INTO account_sessions(account_id,site_id,upstream_user_id) VALUES(7,1,42)`); err != nil {
		t.Fatalf("insert first session binding: %v", err)
	}
	_, err = store.db.Exec(`INSERT INTO accounts(id,site_id,name,credential,enabled,created_at) VALUES(8,1,'acc2','cipher',1,'2026-12-14T00:00:00Z')`)
	if err != nil {
		t.Fatalf("insert second account: %v", err)
	}
	if _, err := store.db.Exec(`INSERT INTO account_sessions(account_id,site_id,upstream_user_id) VALUES(8,1,42)`); err == nil {
		t.Fatalf("duplicate upstream user binding should be rejected by unique index")
	}

	// 幂等：再次 Open 不报错。
	store.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatalf("second Open should be idempotent: %v", err)
	}
	again.Close()
}
