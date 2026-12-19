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

-- M4（docs/plan-m4.md §2）：会话凭证托管与身份绑定。
-- refresh 为 AES-GCM 密文；expires_at 为毫秒时间戳；metadata 存 SessionLifecycle JSON。
CREATE TABLE IF NOT EXISTS account_sessions (
	account_id       INTEGER PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
	site_id          INTEGER NOT NULL DEFAULT 0,
	refresh          TEXT NOT NULL DEFAULT '',
	expires_at       INTEGER,
	upstream_user_id INTEGER,
	metadata         TEXT NOT NULL DEFAULT '{}'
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

-- FR-POOL-036/037：模型名称映射（alias → target）。两侧均为裁剪并转小写后的名称；
-- 支持链式映射，环由写入校验拒绝。原始上游模型名保留在 token_models/route_channels。
CREATE TABLE IF NOT EXISTS model_name_mappings (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	alias      TEXT NOT NULL UNIQUE,
	target     TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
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
	-- FR-POOL-038：调度归属。first = 独立首探队列，active = 主动探测。
	owner         TEXT NOT NULL DEFAULT 'active',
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

-- M3：按需的转换链探测队列（FR-PROTO-013 / FR-POOL-024）。
-- 只有路由开启 allowConversion 且上游协议原生已证、客户端协议无原生支持时才排期。
CREATE TABLE IF NOT EXISTS model_pool_conversion_probes (
	token_id          INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
	model             TEXT NOT NULL,
	client_protocol   TEXT NOT NULL,
	upstream_protocol TEXT NOT NULL,
	status            TEXT NOT NULL DEFAULT 'pending',
	tested_at         TEXT,
	next_at           TEXT,
	fail_count        INTEGER NOT NULL DEFAULT 0,
	error_code        TEXT,
	PRIMARY KEY (token_id, model, client_protocol, upstream_protocol)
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

-- FR-POOL-038（DEC-014）：独立首探队列。自己的队列、预算与租约，不与主动探测共享。
CREATE TABLE IF NOT EXISTS model_pool_first_queue (
	token_id    INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,
	model       TEXT NOT NULL,
	protocol    TEXT NOT NULL,
	status      TEXT NOT NULL DEFAULT 'pending',
	attempts    INTEGER NOT NULL DEFAULT 0,
	next_at     TEXT NOT NULL,
	enqueued_at TEXT NOT NULL,
	expires_at  TEXT NOT NULL,
	last_error  TEXT,
	tested_at   TEXT,
	PRIMARY KEY (token_id, model, protocol)
);

CREATE INDEX IF NOT EXISTS idx_first_queue_due ON model_pool_first_queue(status, next_at);

CREATE TABLE IF NOT EXISTS model_pool_first_reads (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	origin        TEXT NOT NULL,
	at            TEXT NOT NULL,
	kind          TEXT NOT NULL,
	request_count INTEGER NOT NULL DEFAULT 1
);

CREATE INDEX IF NOT EXISTS idx_first_reads ON model_pool_first_reads(origin, at);

CREATE TABLE IF NOT EXISTS model_pool_first_leases (
	token_id INTEGER PRIMARY KEY REFERENCES account_tokens(id) ON DELETE CASCADE,
	until    TEXT NOT NULL
);

-- FR-POOL-038/039：全局探测策略（单行 JSON）。
CREATE TABLE IF NOT EXISTS probe_settings (
	id         INTEGER PRIMARY KEY CHECK (id = 1),
	settings   TEXT NOT NULL DEFAULT '{}',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS billing_schedule (
	id                       INTEGER PRIMARY KEY CHECK (id = 1),
	first_read_delay_seconds INTEGER NOT NULL CHECK (first_read_delay_seconds BETWEEN 0 AND 86400),
	page_interval_seconds    INTEGER NOT NULL CHECK (page_interval_seconds BETWEEN 1 AND 86400),
	jitter_seconds           INTEGER NOT NULL CHECK (jitter_seconds BETWEEN 1 AND 3600),
	round_interval_seconds   INTEGER NOT NULL CHECK (round_interval_seconds BETWEEN 1 AND 86400),
	account_budget_per_hour  INTEGER NOT NULL CHECK (account_budget_per_hour BETWEEN 1 AND 3600),
	origin_budget_per_hour   INTEGER NOT NULL CHECK (origin_budget_per_hour BETWEEN 1 AND 3600)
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
	id                 INTEGER PRIMARY KEY AUTOINCREMENT,
	token_id           INTEGER NOT NULL,
	model              TEXT NOT NULL,
	protocol           TEXT NOT NULL,
	tier               TEXT NOT NULL,
	status             TEXT NOT NULL,
	http_status        INTEGER NOT NULL DEFAULT 0,
	error_code         TEXT,
	failure_class      TEXT,
	duration_ms        INTEGER NOT NULL DEFAULT 0,
	at                 TEXT NOT NULL,
	account_id         INTEGER NOT NULL DEFAULT 0,
	external_id        TEXT NOT NULL DEFAULT '',
	cost_usd           TEXT,
	rate_multiplier    TEXT,
	cost_source        TEXT NOT NULL DEFAULT '',
	input_tokens       INTEGER,
	output_tokens      INTEGER,
	cache_read_tokens  INTEGER,
	cache_write_tokens INTEGER,
	-- M3：转换探测事件记录客户端协议（原生事件为空串）；protocol 列记上游协议。
	client_protocol    TEXT NOT NULL DEFAULT ''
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

-- M4：同站点同一上游用户只能绑定一个本地账号（FR-UP-011）。
-- 旧库首次打开时由 migrate 补建（见 store.go）。
CREATE UNIQUE INDEX IF NOT EXISTS account_sessions_site_user_idx
	ON account_sessions(site_id, upstream_user_id)
	WHERE upstream_user_id IS NOT NULL;

-- ----------------------------- M2 上游账单对账（MH-SPEC-07） -----------------------------
-- 见 docs/plan-m2.md §2。金额统一十进制字符串，未知为 NULL，不写 0。

CREATE TABLE IF NOT EXISTS billing_pending (
	request_id  INTEGER NOT NULL,
	sequence    INTEGER NOT NULL,
	account_id  INTEGER NOT NULL DEFAULT 0,
	site_id     INTEGER NOT NULL DEFAULT 0,
	token_id    INTEGER NOT NULL DEFAULT 0,
	origin      TEXT NOT NULL DEFAULT '',
	upstream_id TEXT NOT NULL DEFAULT '',
	model       TEXT NOT NULL DEFAULT '',
	day         TEXT NOT NULL DEFAULT '',
	queued_at   TEXT NOT NULL,
	started_at  TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL DEFAULT 'pending',
	billing     TEXT NOT NULL DEFAULT '{}',
	matched_at  TEXT,
	PRIMARY KEY (request_id, sequence)
);

CREATE INDEX IF NOT EXISTS idx_billing_pending_day ON billing_pending(day, status);
CREATE INDEX IF NOT EXISTS idx_billing_pending_upstream ON billing_pending(account_id, upstream_id, model);
CREATE INDEX IF NOT EXISTS idx_billing_pending_status ON billing_pending(status);

CREATE TABLE IF NOT EXISTS billing_ledger (
	account_id  INTEGER NOT NULL,
	external_id TEXT NOT NULL,
	request_id  TEXT NOT NULL DEFAULT '',
	model       TEXT NOT NULL DEFAULT '',
	record      TEXT NOT NULL DEFAULT '{}',
	expires_at  TEXT NOT NULL,
	conflicted  INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (account_id, external_id)
);

CREATE INDEX IF NOT EXISTS idx_billing_ledger_request ON billing_ledger(account_id, request_id);
CREATE INDEX IF NOT EXISTS idx_billing_ledger_expires ON billing_ledger(expires_at);

CREATE TABLE IF NOT EXISTS billing_matches (
	request_id  INTEGER NOT NULL,
	sequence    INTEGER NOT NULL,
	account_id  INTEGER NOT NULL DEFAULT 0,
	external_id TEXT NOT NULL DEFAULT '',
	matched_at  TEXT NOT NULL,
	PRIMARY KEY (request_id, sequence)
);

CREATE TABLE IF NOT EXISTS billing_tasks (
	account_id       INTEGER NOT NULL,
	model            TEXT NOT NULL,
	day              TEXT NOT NULL,
	page             INTEGER NOT NULL DEFAULT 1,
	page_size        INTEGER NOT NULL DEFAULT 20,
	total            INTEGER NOT NULL DEFAULT -1,
	head_time        TEXT NOT NULL DEFAULT '',
	head_id          INTEGER NOT NULL DEFAULT 0,
	scan_count       INTEGER NOT NULL DEFAULT 0,
	next_at          TEXT NOT NULL DEFAULT '',
	last_at          TEXT NOT NULL DEFAULT '',
	last_error       TEXT NOT NULL DEFAULT '',
	checkpoint_time  TEXT NOT NULL DEFAULT '',
	checkpoint_id    INTEGER NOT NULL DEFAULT 0,
	checkpoint_hit   INTEGER NOT NULL DEFAULT 0,
	approximate      INTEGER NOT NULL DEFAULT 0,
	cursor_version   INTEGER NOT NULL DEFAULT 1,
	active_until     TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (account_id, model, day)
);

CREATE INDEX IF NOT EXISTS idx_billing_tasks_next ON billing_tasks(next_at);

CREATE TABLE IF NOT EXISTS billing_gates (
	scope      TEXT PRIMARY KEY,
	next_at    TEXT NOT NULL DEFAULT '',
	cooldown   TEXT NOT NULL DEFAULT '',
	paused     INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	failures   INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS billing_reads (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	origin     TEXT NOT NULL,
	account_id INTEGER NOT NULL DEFAULT 0,
	at         TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_billing_reads_origin ON billing_reads(origin, at);
CREATE INDEX IF NOT EXISTS idx_billing_reads_account ON billing_reads(account_id, at);

CREATE TABLE IF NOT EXISTS billing_options (
	account_id INTEGER PRIMARY KEY,
	page_size  INTEGER NOT NULL DEFAULT 20
);

CREATE TABLE IF NOT EXISTS token_log_rates (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	token_id    INTEGER NOT NULL,
	rate        TEXT NOT NULL,
	occurred_at TEXT NOT NULL,
	matched_at  TEXT NOT NULL,
	request_id  INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_token_log_rates_token ON token_log_rates(token_id, occurred_at);
`
