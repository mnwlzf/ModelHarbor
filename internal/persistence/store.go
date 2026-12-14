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
	db   *sql.DB
	path string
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
