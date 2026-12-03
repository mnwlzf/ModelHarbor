package persistence

import (
	"context"
	"database/sql"
	"fmt"

	"modelharbor/internal/domain"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

type Store struct {
	DB    *sql.DB
	Vault *secure.Vault
}

func Open(path string, vault *secure.Vault) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{DB: db, Vault: vault}
	if err = s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	var version int
	if err := s.DB.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > 1 {
		return fmt.Errorf("database schema is newer than this application")
	}
	if version == 1 {
		return nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statements := []string{
		`CREATE TABLE sites(id INTEGER PRIMARY KEY, name TEXT NOT NULL, platform TEXT NOT NULL CHECK(platform IN ('sub2api','new-api')), base_url TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1, credential TEXT NOT NULL, created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')))`,
		`CREATE TABLE routes(id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, strategy TEXT NOT NULL CHECK(strategy IN ('priority','round_robin')), enabled INTEGER NOT NULL DEFAULT 1)`,
		`CREATE TABLE route_channels(id INTEGER PRIMARY KEY, route_id INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE, site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE RESTRICT, upstream_model TEXT NOT NULL, priority INTEGER NOT NULL, UNIQUE(route_id,site_id,upstream_model))`,
		`CREATE TABLE sync_jobs(id TEXT PRIMARY KEY, scope TEXT NOT NULL, cursor TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'pending', pages INTEGER NOT NULL DEFAULT 0, read_count INTEGER NOT NULL DEFAULT 0, inserted_count INTEGER NOT NULL DEFAULT 0, error_code TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')))`,
		`CREATE TABLE upstream_call_logs(scope TEXT NOT NULL, external_id TEXT NOT NULL, occurred_at TEXT NOT NULL, model TEXT NOT NULL, input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, PRIMARY KEY(scope,external_id))`,
		`CREATE TABLE sync_seen_cursors(job_id TEXT NOT NULL REFERENCES sync_jobs(id) ON DELETE CASCADE,cursor TEXT NOT NULL,PRIMARY KEY(job_id,cursor))`,
		`PRAGMA user_version=1`,
	}
	for _, statement := range statements {
		if _, err = tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Sites(ctx context.Context) ([]domain.Site, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,name,platform,base_url,enabled,credential <> '',created_at FROM sites ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.Site{}
	for rows.Next() {
		var v domain.Site
		if err = rows.Scan(&v.ID, &v.Name, &v.Platform, &v.BaseURL, &v.Enabled, &v.HasCredential, &v.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) CreateSite(ctx context.Context, v domain.Site, key string) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `INSERT INTO sites(name,platform,base_url,enabled,credential) VALUES(?,?,?,?, '')`, v.Name, v.Platform, v.BaseURL, v.Enabled)
	if err != nil {
		return 0, err
	}
	id, err := r.LastInsertId()
	if err != nil {
		return 0, err
	}
	encrypted, err := s.Vault.Seal(key, fmt.Sprintf("site:%d", id))
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sites SET credential=? WHERE id=?`, encrypted, id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) ToggleSite(ctx context.Context, id int64, enabled bool) error {
	r, err := s.DB.ExecContext(ctx, `UPDATE sites SET enabled=? WHERE id=?`, enabled, id)
	if err != nil {
		return err
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) SiteCredential(ctx context.Context, id int64) (domain.Site, string, error) {
	var v domain.Site
	var encrypted string
	err := s.DB.QueryRowContext(ctx, `SELECT id,name,platform,base_url,enabled,credential,created_at FROM sites WHERE id=?`, id).Scan(&v.ID, &v.Name, &v.Platform, &v.BaseURL, &v.Enabled, &encrypted, &v.CreatedAt)
	if err != nil {
		return v, "", err
	}
	key, err := s.Vault.Open(encrypted, fmt.Sprintf("site:%d", id))
	v.HasCredential = true
	return v, key, err
}

func (s *Store) Routes(ctx context.Context) ([]domain.Route, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,name,strategy,enabled FROM routes ORDER BY id`)
	if err != nil {
		return nil, err
	}
	items := []domain.Route{}
	for rows.Next() {
		var v domain.Route
		if err = rows.Scan(&v.ID, &v.Name, &v.Strategy, &v.Enabled); err != nil {
			rows.Close()
			return nil, err
		}
		v.Channels = []domain.Channel{}
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range items {
		r, e := s.DB.QueryContext(ctx, `SELECT id,site_id,upstream_model,priority FROM route_channels WHERE route_id=? ORDER BY priority,id`, items[i].ID)
		if e != nil {
			return nil, e
		}
		for r.Next() {
			var c domain.Channel
			if e = r.Scan(&c.ID, &c.SiteID, &c.UpstreamModel, &c.Priority); e != nil {
				r.Close()
				return nil, e
			}
			items[i].Channels = append(items[i].Channels, c)
		}
		e = r.Err()
		r.Close()
		if e != nil {
			return nil, e
		}
	}
	return items, nil
}

func (s *Store) CreateRoute(ctx context.Context, v domain.Route) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `INSERT INTO routes(name,strategy,enabled) VALUES(?,?,?)`, v.Name, v.Strategy, v.Enabled)
	if err != nil {
		return 0, err
	}
	id, err := r.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, c := range v.Channels {
		if _, err = tx.ExecContext(ctx, `INSERT INTO route_channels(route_id,site_id,upstream_model,priority) VALUES(?,?,?,?)`, id, c.SiteID, c.UpstreamModel, c.Priority); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}
