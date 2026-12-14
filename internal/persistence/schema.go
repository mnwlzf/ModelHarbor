package persistence

// schemaV1 是重写实现的首版 schema（M0 主链路）。新列一律 ALTER TABLE ADD COLUMN，
// 不重建表；迁移在 Open 中按 schema_migrations 幂等执行（NFR-REL-002）。
const schemaV1 = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	name       TEXT PRIMARY KEY,
	applied_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS identity_sequences (
	name  TEXT PRIMARY KEY,
	value INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sites (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT NOT NULL UNIQUE,
	platform   TEXT NOT NULL CHECK (platform IN ('sub2api','new-api')),
	base_url   TEXT NOT NULL,
	enabled    INTEGER NOT NULL DEFAULT 1,
	options    TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS accounts (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	site_id    INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
	name       TEXT NOT NULL,
	credential TEXT NOT NULL,
	enabled    INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	UNIQUE (site_id, name)
);

CREATE TABLE IF NOT EXISTS account_management (
	account_id      INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
	settings        TEXT NOT NULL DEFAULT '{}',
	snapshot        TEXT NOT NULL DEFAULT '{}',
	last_attempt_at TEXT,
	last_error      TEXT
);

CREATE TABLE IF NOT EXISTS account_tokens (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
	name       TEXT NOT NULL,
	credential TEXT NOT NULL,
	enabled    INTEGER NOT NULL DEFAULT 1,
	is_default INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	UNIQUE (account_id, name)
);

CREATE TABLE IF NOT EXISTS token_models (
	token_id   INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
	name       TEXT NOT NULL,
	enabled    INTEGER NOT NULL DEFAULT 1,
	available  INTEGER NOT NULL DEFAULT 1,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (token_id, name)
);

CREATE TABLE IF NOT EXISTS token_gateway_settings (
	token_id INTEGER PRIMARY KEY REFERENCES account_tokens(id) ON DELETE CASCADE,
	settings TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS downstream_keys (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	key_hash   TEXT NOT NULL UNIQUE,
	policy     TEXT NOT NULL,
	secret     TEXT,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS routes (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT NOT NULL UNIQUE,
	strategy   TEXT NOT NULL DEFAULT 'priority' CHECK (strategy IN ('priority','round_robin','fair_share','cost_first','stable_first','balanced')),
	enabled    INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS route_gateway_settings (
	route_id INTEGER PRIMARY KEY REFERENCES routes(id) ON DELETE CASCADE,
	settings TEXT NOT NULL DEFAULT '{}',
	version  INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS route_channels (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	route_id       INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
	token_id       INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
	upstream_model TEXT NOT NULL,
	priority       INTEGER NOT NULL DEFAULT 0,
	enabled        INTEGER NOT NULL DEFAULT 1,
	settings       TEXT NOT NULL DEFAULT '{}',
	UNIQUE (route_id, token_id, upstream_model)
);

CREATE TABLE IF NOT EXISTS route_tombstones (
	name       TEXT PRIMARY KEY,
	deleted_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS model_pool_config (
	token_id        INTEGER PRIMARY KEY REFERENCES account_tokens(id) ON DELETE CASCADE,
	version         INTEGER NOT NULL DEFAULT 1,
	config          TEXT NOT NULL DEFAULT '{}',
	next_refresh    TEXT,
	last_refresh    TEXT,
	last_error      TEXT,
	catalog_version INTEGER NOT NULL DEFAULT 0,
	lease_until     TEXT,
	lease_visit     INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS model_pool_probes (
	token_id      INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
	model         TEXT NOT NULL,
	protocol      TEXT NOT NULL,
	status        TEXT NOT NULL DEFAULT 'pending',
	tested_at     TEXT,
	valid_until   TEXT,
	due_at        TEXT,
	next_at       TEXT,
	error_code    TEXT,
	failure_class TEXT,
	http_status   INTEGER NOT NULL DEFAULT 0,
	fail_count    INTEGER NOT NULL DEFAULT 0,
	last_event_id INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (token_id, model, protocol)
);

CREATE TABLE IF NOT EXISTS protocol_evidence (
	token_id          INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
	model             TEXT NOT NULL,
	client_protocol   TEXT NOT NULL,
	upstream_protocol TEXT NOT NULL,
	feature           TEXT NOT NULL DEFAULT 'basic',
	status            TEXT NOT NULL,
	tested_at         TEXT NOT NULL,
	valid_until       TEXT NOT NULL,
	error_code        TEXT,
	source            TEXT,
	endpoint          TEXT,
	version           INTEGER NOT NULL DEFAULT 0,
	site_id           INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (token_id, model, client_protocol, upstream_protocol, feature)
);

CREATE TABLE IF NOT EXISTS model_pool_traffic (
	token_id        INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
	model           TEXT NOT NULL,
	protocol        TEXT NOT NULL,
	last_success_at TEXT NOT NULL,
	PRIMARY KEY (token_id, model, protocol)
);

CREATE TABLE IF NOT EXISTS model_pool_origin_reads (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	origin        TEXT NOT NULL,
	at            TEXT NOT NULL,
	kind          TEXT NOT NULL,
	request_count INTEGER NOT NULL DEFAULT 1
);

CREATE INDEX IF NOT EXISTS idx_pool_origin_reads ON model_pool_origin_reads(origin, at);

CREATE TABLE IF NOT EXISTS model_pool_gates (
	origin  TEXT PRIMARY KEY,
	next_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS model_pool_account_backoffs (
	account_id INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
	next_at    TEXT NOT NULL,
	reason     TEXT
);

CREATE TABLE IF NOT EXISTS model_pool_probe_events (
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

CREATE INDEX IF NOT EXISTS idx_probe_events_token ON model_pool_probe_events(token_id, at);

CREATE TABLE IF NOT EXISTS model_pool_probe_decisions (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	token_id   INTEGER NOT NULL,
	decision   TEXT NOT NULL,
	reason     TEXT,
	tier       TEXT,
	at         TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS proxy_requests (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	key_id         INTEGER,
	route_id       INTEGER,
	started_at     TEXT NOT NULL,
	status         TEXT NOT NULL,
	reserved_micro INTEGER,
	settled_micro  INTEGER,
	data           TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_proxy_requests_started ON proxy_requests(started_at);
CREATE INDEX IF NOT EXISTS idx_proxy_requests_key ON proxy_requests(key_id);

CREATE TABLE IF NOT EXISTS proxy_attempts (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	request_id  INTEGER NOT NULL REFERENCES proxy_requests(id) ON DELETE CASCADE,
	sequence    INTEGER NOT NULL,
	token_id    INTEGER NOT NULL DEFAULT 0,
	channel_id  INTEGER NOT NULL DEFAULT 0,
	status      TEXT NOT NULL,
	data        TEXT NOT NULL,
	UNIQUE (request_id, sequence)
);

CREATE TABLE IF NOT EXISTS gateway_cooldowns (
	scope    TEXT PRIMARY KEY,
	until_at TEXT NOT NULL,
	reason   TEXT
);

CREATE TABLE IF NOT EXISTS gateway_cooldown_resets (
	scope TEXT PRIMARY KEY,
	at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS gateway_settings (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_token_models_name ON token_models(name);
CREATE INDEX IF NOT EXISTS idx_route_channels_token ON route_channels(token_id);
CREATE INDEX IF NOT EXISTS idx_pool_probes_due ON model_pool_probes(status, next_at);
`
