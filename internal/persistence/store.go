// Package persistence 提供 SQLite（WAL）存储：单写连接、显式事务、幂等迁移。
// 需求编号见 MH-SPEC-09 NFR-REL-001/002/004 与 MH-SPEC-10 §2。
package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"modelharbor/internal/secure"
)

var (
	ErrNotFound          = errors.New("not found")
	ErrVersionConflict   = errors.New("version conflict")
	ErrDuplicate         = errors.New("duplicate record")
	ErrStorage           = errors.New("storage error")
	ErrKeyStateConflict  = errors.New("key state conflict")
	ErrSecretUnavailable = errors.New("secret unavailable")
)

// Store 是唯一的持久化入口。同一数据目录只允许单进程（NFR-REL-005）。
type Store struct {
	db                     *sql.DB
	path                   string
	vault                  *secure.Vault
	billingFirstReadJitter time.Duration // set at startup before workers start
}

// SetBillingFirstReadJitter configures the startup fallback before work begins.
func (s *Store) SetBillingFirstReadJitter(jitter time.Duration) {
	s.billingFirstReadJitter = jitter
}

// SetVault 注入主密钥加解密能力（M4）：会话 Refresh Token 托管、Key 导入与凭证轮换
// 需要在持久层内完成加密/解密与常量时间比对。app.Build 与测试助手必须调用；
// 未注入时相关方法返回明确错误，而不是落明文。
func (s *Store) SetVault(v *secure.Vault) { s.vault = v }

// encrypt / decrypt 是持久层内部的加解密入口；未注入主密钥时报错（FR-UP-021）。
func (s *Store) encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if s.vault == nil {
		return "", fmt.Errorf("主密钥未配置")
	}
	return s.vault.Encrypt(plain)
}

func (s *Store) decrypt(cipher string) (string, error) {
	if cipher == "" {
		return "", nil
	}
	if s.vault == nil {
		return "", fmt.Errorf("主密钥未配置")
	}
	return s.vault.Decrypt(cipher)
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// SQLite 单写连接；所有读写串行化，避免长查询阻塞写入导致的 database is locked。
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;`); err != nil {
		db.Close()
		return nil, fmt.Errorf("configure database: %w", err)
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	// FR-POOL-037：启动时按当前映射/大小写归一合并存量路由与渠道（幂等，不重写历史账本）。
	if err := s.ReconcileModelNames(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schemaV1); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	// M2：旧库的 model_pool_probe_events 缺少探测计费列，按列幂等补齐后再建索引。
	// M3：再补 client_protocol（转换探测事件记录客户端协议，原生事件为空串）。
	if err := ensureColumns(ctx, tx, "model_pool_probe_events", []columnDef{
		{"account_id", "INTEGER NOT NULL DEFAULT 0"},
		{"external_id", "TEXT NOT NULL DEFAULT ''"},
		{"cost_usd", "TEXT"},
		{"rate_multiplier", "TEXT"},
		{"cost_source", "TEXT NOT NULL DEFAULT ''"},
		{"input_tokens", "INTEGER"},
		{"output_tokens", "INTEGER"},
		{"cache_read_tokens", "INTEGER"},
		{"cache_write_tokens", "INTEGER"},
		{"client_protocol", "TEXT NOT NULL DEFAULT ''"},
	}); err != nil {
		return fmt.Errorf("migrate probe billing columns: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_probe_events_billing ON model_pool_probe_events(account_id, external_id)`); err != nil {
		return fmt.Errorf("create probe billing index: %w", err)
	}
	// M4（docs/plan-m4.md §2）：管理面闭环的旧库补列；全部幂等，旧行取默认值。
	// account_sessions 由 schemaV1 的 CREATE TABLE IF NOT EXISTS 新建；唯一索引见 schema.go。
	if err := ensureColumns(ctx, tx, "accounts", []columnDef{
		{"management_epoch", "INTEGER NOT NULL DEFAULT 0"},
	}); err != nil {
		return fmt.Errorf("migrate account management epoch: %w", err)
	}
	if err := ensureColumns(ctx, tx, "account_tokens", []columnDef{
		{"upstream_id", "INTEGER NOT NULL DEFAULT 0"},
	}); err != nil {
		return fmt.Errorf("migrate token upstream id: %w", err)
	}
	if err := ensureColumns(ctx, tx, "billing_pending", []columnDef{
		{"account_epoch", "INTEGER NOT NULL DEFAULT 0"},
	}); err != nil {
		return fmt.Errorf("migrate billing pending epoch: %w", err)
	}
	if err := ensureColumns(ctx, tx, "billing_matches", []columnDef{
		{"account_epoch", "INTEGER NOT NULL DEFAULT 0"},
	}); err != nil {
		return fmt.Errorf("migrate billing matches epoch: %w", err)
	}
	if err := ensureColumns(ctx, tx, "billing_tasks", []columnDef{
		{"account_epoch", "INTEGER NOT NULL DEFAULT 0"},
	}); err != nil {
		return fmt.Errorf("migrate billing tasks epoch: %w", err)
	}
	// FR-POOL-038（DEC-014）：旧库的 model_pool_probes 补 owner 列；旧行默认 active，
	// 其中仍为 pending 的行由 modelpool.Maintain 收养进首探队列。
	if err := ensureColumns(ctx, tx, "model_pool_probes", []columnDef{
		{"owner", "TEXT NOT NULL DEFAULT 'active'"},
	}); err != nil {
		return fmt.Errorf("migrate probe owner: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_account_tokens_upstream ON account_tokens(account_id, upstream_id)`); err != nil {
		return fmt.Errorf("create token upstream index: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_billing_pending_epoch ON billing_pending(account_id, account_epoch, status)`); err != nil {
		return fmt.Errorf("create billing pending epoch index: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations(name, applied_at) VALUES('v1', ?) ON CONFLICT(name) DO NOTHING`,
		nowString()); err != nil {
		return fmt.Errorf("record migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}
	return nil
}

// Ping 用于 /healthz（NFR-OPS-001）。
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// ----------------------------- 小工具 -----------------------------

func nowString() string { return FormatTime(time.Now()) }

// FormatTime 统一 UTC RFC3339Nano；API 层再转本地展示。
func FormatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

func parseTimePtr(raw sql.NullString) *time.Time {
	if !raw.Valid || raw.String == "" {
		return nil
	}
	t := parseTime(raw.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

func nullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return FormatTime(*t)
}

func nullInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func ptrInt64(v int64) *int64 { return &v }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func intBool(v int) bool { return v != 0 }

func jsonString(v any) string {
	if v == nil {
		return "{}"
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func decodeJSON(raw string, out any) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return json.Unmarshal([]byte(raw), out)
}

// bumpCatalogFromWrite 用于目录相关写操作：递增版本，让 catalog 快照立即失效。
// 失败不掩盖主操作错误（版本号是优化，TTL 30s 兜底）。
func (s *Store) bumpCatalogFromWrite(ctx context.Context) {
	_, _ = s.BumpCatalog(ctx)
}

// BumpCatalog 递增目录版本；任何影响目录的写操作都必须调用（FR-DK-010 / NFR-PERF-003）。
func (s *Store) BumpCatalog(ctx context.Context) (int64, error) {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO identity_sequences(name, value) VALUES('catalog_version', 1)
		ON CONFLICT(name) DO UPDATE SET value = value + 1`)
	if err != nil {
		return 0, wrap("bump catalog", err)
	}
	return s.CatalogVersion(ctx)
}

func (s *Store) CatalogVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx,
		`SELECT value FROM identity_sequences WHERE name='catalog_version'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, wrap("read catalog version", err)
	}
	return v, nil
}

func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
		return fmt.Errorf("%w: %v", ErrDuplicate, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

// columnDef 是幂等加列所需的最小描述（列名 + 列定义）。
type columnDef struct {
	Name       string
	Definition string
}

// ensureColumns 在事务内按 PRAGMA table_info 补齐缺失列；只做 ADD COLUMN，不重建表
// （MH-SPEC-10 §2.3 / NFR-REL-002）。表名与列定义只能来自代码常量，不拼接外部输入。
func ensureColumns(ctx context.Context, tx *sql.Tx, table string, columns []columnDef) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[strings.ToLower(name)] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, col := range columns {
		if existing[strings.ToLower(col.Name)] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+col.Name+` `+col.Definition); err != nil {
			return fmt.Errorf("add column %s.%s: %w", table, col.Name, err)
		}
	}
	return nil
}

func execAffected(res sql.Result, err error) error {
	if err != nil {
		return wrap("exec", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrap("rows affected", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
