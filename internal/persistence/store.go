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
	if version > 2 {
		return fmt.Errorf("database schema is newer than this application")
	}
	if version == 0 {
		statements := []string{
			`CREATE TABLE sites(id INTEGER PRIMARY KEY,name TEXT NOT NULL,platform TEXT NOT NULL CHECK(platform IN ('sub2api','new-api')),base_url TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1,created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')))`,
			`CREATE TABLE accounts(id INTEGER PRIMARY KEY,site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,name TEXT NOT NULL,credential TEXT NOT NULL DEFAULT '',enabled INTEGER NOT NULL DEFAULT 1,created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),UNIQUE(site_id,name))`,
			`CREATE TABLE account_tokens(id INTEGER PRIMARY KEY,account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,name TEXT NOT NULL,credential TEXT NOT NULL DEFAULT '',enabled INTEGER NOT NULL DEFAULT 1,is_default INTEGER NOT NULL DEFAULT 0,created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),UNIQUE(account_id,name))`,
			`CREATE INDEX accounts_site_idx ON accounts(site_id,id)`, `CREATE INDEX account_tokens_account_idx ON account_tokens(account_id,id)`,
			`CREATE TABLE routes(id INTEGER PRIMARY KEY,name TEXT NOT NULL UNIQUE,strategy TEXT NOT NULL CHECK(strategy IN ('priority','round_robin')),enabled INTEGER NOT NULL DEFAULT 1)`,
			`CREATE TABLE route_channels(id INTEGER PRIMARY KEY,route_id INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE,token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE RESTRICT,upstream_model TEXT NOT NULL,priority INTEGER NOT NULL,UNIQUE(route_id,token_id,upstream_model))`,
			`CREATE TABLE sync_jobs(id TEXT PRIMARY KEY,scope TEXT NOT NULL,cursor TEXT NOT NULL DEFAULT '',status TEXT NOT NULL DEFAULT 'pending',pages INTEGER NOT NULL DEFAULT 0,read_count INTEGER NOT NULL DEFAULT 0,inserted_count INTEGER NOT NULL DEFAULT 0,error_code TEXT NOT NULL DEFAULT '',updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')))`,
			`CREATE TABLE upstream_call_logs(scope TEXT NOT NULL,external_id TEXT NOT NULL,occurred_at TEXT NOT NULL,model TEXT NOT NULL,input_tokens INTEGER NOT NULL,output_tokens INTEGER NOT NULL,PRIMARY KEY(scope,external_id))`,
			`CREATE TABLE sync_seen_cursors(job_id TEXT NOT NULL REFERENCES sync_jobs(id) ON DELETE CASCADE,cursor TEXT NOT NULL,PRIMARY KEY(job_id,cursor))`,
			`PRAGMA user_version=2`,
		}
		tx, err := s.DB.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, stmt := range statements {
			if _, err = tx.Exec(stmt); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	if version == 1 {
		return s.migrateV1()
	}
	return nil
}

func (s *Store) migrateV1() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`CREATE TABLE accounts(id INTEGER PRIMARY KEY,site_id INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,name TEXT NOT NULL,credential TEXT NOT NULL DEFAULT '',enabled INTEGER NOT NULL DEFAULT 1,created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),UNIQUE(site_id,name))`,
		`CREATE TABLE account_tokens(id INTEGER PRIMARY KEY,account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,name TEXT NOT NULL,credential TEXT NOT NULL DEFAULT '',enabled INTEGER NOT NULL DEFAULT 1,is_default INTEGER NOT NULL DEFAULT 0,created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),UNIQUE(account_id,name))`,
		`CREATE INDEX accounts_site_idx ON accounts(site_id,id)`, `CREATE INDEX account_tokens_account_idx ON account_tokens(account_id,id)`,
		`ALTER TABLE route_channels RENAME TO route_channels_v1`,
		`CREATE TABLE route_channels(id INTEGER PRIMARY KEY,route_id INTEGER NOT NULL REFERENCES routes(id) ON DELETE CASCADE,token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE RESTRICT,upstream_model TEXT NOT NULL,priority INTEGER NOT NULL,UNIQUE(route_id,token_id,upstream_model))`,
	}
	for _, stmt := range stmts {
		if _, err = tx.Exec(stmt); err != nil {
			return err
		}
	}
	rows, err := tx.Query(`SELECT id,name,platform,base_url,enabled,credential,created_at FROM sites ORDER BY id`)
	if err != nil {
		return err
	}
	type legacySite struct {
		id                                        int64
		name, platform, base, created, credential string
		enabled                                   bool
	}
	sites := []legacySite{}
	for rows.Next() {
		var v legacySite
		if err = rows.Scan(&v.id, &v.name, &v.platform, &v.base, &v.enabled, &v.credential, &v.created); err != nil {
			rows.Close()
			return err
		}
		sites = append(sites, v)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	defaultToken := map[int64]int64{}
	for _, site := range sites {
		res, e := tx.Exec(`INSERT INTO accounts(site_id,name,enabled,created_at) VALUES(?,?,1,?)`, site.id, "默认账号", site.created)
		if e != nil {
			return e
		}
		accountID, e := res.LastInsertId()
		if e != nil {
			return e
		}
		plain := ""
		if site.credential != "" {
			if s.Vault == nil {
				return fmt.Errorf("credential vault required for schema migration")
			}
			plain, e = s.Vault.Open(site.credential, fmt.Sprintf("site:%d", site.id))
			if e != nil {
				return fmt.Errorf("cannot migrate credentials for site %d: %w", site.id, e)
			}
		}
		if plain != "" || len(site.credential) == 0 {
			res, e = tx.Exec(`INSERT INTO account_tokens(account_id,name,credential,enabled,is_default,created_at) VALUES(?,?,'',1,1,?)`, accountID, "默认 Key", site.created)
			if e != nil {
				return e
			}
			tokenID, e := res.LastInsertId()
			if e != nil {
				return e
			}
			defaultToken[site.id] = tokenID
			if plain != "" {
				enc, e := s.Vault.Seal(plain, fmt.Sprintf("token:%d", tokenID))
				if e != nil {
					return e
				}
				if _, e = tx.Exec(`UPDATE account_tokens SET credential=? WHERE id=?`, enc, tokenID); e != nil {
					return e
				}
			}
		} else {
			return fmt.Errorf("site %d has a legacy credential but it was empty", site.id)
		}
		if _, e = tx.Exec(`UPDATE sites SET credential='' WHERE id=?`, site.id); e != nil {
			return e
		}
	}
	legacy, err := tx.Query(`SELECT route_id,site_id,upstream_model,priority FROM route_channels_v1 ORDER BY id`)
	if err != nil {
		return err
	}
	type legacyChannel struct {
		route, site int64
		model       string
		priority    int
	}
	channels := []legacyChannel{}
	for legacy.Next() {
		var c legacyChannel
		if err = legacy.Scan(&c.route, &c.site, &c.model, &c.priority); err != nil {
			legacy.Close()
			return err
		}
		channels = append(channels, c)
	}
	if err = legacy.Err(); err != nil {
		legacy.Close()
		return err
	}
	legacy.Close()
	for _, c := range channels {
		tokenID := defaultToken[c.site]
		if tokenID == 0 {
			return fmt.Errorf("cannot preserve route for site %d during schema migration", c.site)
		}
		if _, err = tx.Exec(`INSERT INTO route_channels(route_id,token_id,upstream_model,priority) VALUES(?,?,?,?)`, c.route, tokenID, c.model, c.priority); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`DROP TABLE route_channels_v1`); err != nil {
		return err
	}
	if _, err = tx.Exec(`ALTER TABLE sites DROP COLUMN credential`); err != nil {
		return err
	}
	if _, err = tx.Exec(`PRAGMA user_version=2`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Sites(ctx context.Context) ([]domain.Site, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.id,s.name,s.platform,s.base_url,s.enabled,s.created_at,(SELECT COUNT(*) FROM accounts a WHERE a.site_id=s.id),(SELECT COUNT(*) FROM account_tokens t JOIN accounts a ON a.id=t.account_id WHERE a.site_id=s.id) FROM sites s ORDER BY s.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.Site{}
	for rows.Next() {
		var v domain.Site
		if err = rows.Scan(&v.ID, &v.Name, &v.Platform, &v.BaseURL, &v.Enabled, &v.CreatedAt, &v.AccountCount, &v.KeyCount); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) CreateSite(ctx context.Context, v domain.Site) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO sites(name,platform,base_url,enabled) VALUES(?,?,?,?)`, v.Name, v.Platform, v.BaseURL, v.Enabled)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) ToggleSite(ctx context.Context, id int64, enabled bool) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sites SET enabled=? WHERE id=?`, enabled, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) Accounts(ctx context.Context, siteID int64) ([]domain.Account, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT a.id,a.site_id,a.name,a.enabled,a.credential<>'',(SELECT COUNT(*) FROM account_tokens t WHERE t.account_id=a.id),a.created_at FROM accounts a WHERE a.site_id=? ORDER BY a.id`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.Account{}
	for rows.Next() {
		var v domain.Account
		if err = rows.Scan(&v.ID, &v.SiteID, &v.Name, &v.Enabled, &v.HasManagementToken, &v.KeyCount, &v.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) CreateAccount(ctx context.Context, v domain.Account, accessToken string) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO accounts(site_id,name,enabled) VALUES(?,?,?)`, v.SiteID, v.Name, v.Enabled)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if accessToken != "" {
		encrypted, err := s.Vault.Seal(accessToken, fmt.Sprintf("account:%d", id))
		if err != nil {
			return 0, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE accounts SET credential=? WHERE id=?`, encrypted, id); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (s *Store) ToggleAccount(ctx context.Context, id int64, enabled bool) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE accounts SET enabled=? WHERE id=?`, enabled, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) AccountTokens(ctx context.Context, accountID int64) ([]domain.AccountToken, error) {
	var exists int
	if err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id=?`, accountID).Scan(&exists); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id,account_id,name,enabled,is_default,credential<>'',created_at FROM account_tokens WHERE account_id=? ORDER BY is_default DESC,id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.AccountToken{}
	for rows.Next() {
		var v domain.AccountToken
		if err = rows.Scan(&v.ID, &v.AccountID, &v.Name, &v.Enabled, &v.IsDefault, &v.HasKey, &v.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) CreateAccountToken(ctx context.Context, accountID int64, name, key string, isDefault bool) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var enabled bool
	if err = tx.QueryRowContext(ctx, `SELECT enabled FROM accounts WHERE id=?`, accountID).Scan(&enabled); err != nil {
		return 0, err
	}
	if isDefault {
		if _, err = tx.ExecContext(ctx, `UPDATE account_tokens SET is_default=0 WHERE account_id=?`, accountID); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO account_tokens(account_id,name,credential,enabled,is_default) VALUES(?,?, '',1,?)`, accountID, name, isDefault)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	enc, err := s.Vault.Seal(key, fmt.Sprintf("token:%d", id))
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE account_tokens SET credential=? WHERE id=?`, enc, id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) ToggleAccountToken(ctx context.Context, id int64, enabled bool) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE account_tokens SET enabled=? WHERE id=?`, enabled, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) TokenCredential(ctx context.Context, id int64) (domain.Site, domain.Account, domain.AccountToken, string, error) {
	var site domain.Site
	var account domain.Account
	var token domain.AccountToken
	var enc string
	err := s.DB.QueryRowContext(ctx, `SELECT s.id,s.name,s.platform,s.base_url,s.enabled,s.created_at,a.id,a.site_id,a.name,a.enabled,a.credential<>'',a.created_at,t.id,t.account_id,t.name,t.enabled,t.is_default,t.credential<>'',t.credential,t.created_at FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, id).Scan(&site.ID, &site.Name, &site.Platform, &site.BaseURL, &site.Enabled, &site.CreatedAt, &account.ID, &account.SiteID, &account.Name, &account.Enabled, &account.HasManagementToken, &account.CreatedAt, &token.ID, &token.AccountID, &token.Name, &token.Enabled, &token.IsDefault, &token.HasKey, &enc, &token.CreatedAt)
	if err != nil {
		return site, account, token, "", err
	}
	key, err := s.Vault.Open(enc, fmt.Sprintf("token:%d", id))
	return site, account, token, key, err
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
		r, e := s.DB.QueryContext(ctx, `SELECT rc.id,t.id,a.id,s.id,s.name,a.name,t.name,s.platform,s.enabled,a.enabled,t.enabled,t.credential<>'',rc.upstream_model,rc.priority FROM route_channels rc JOIN account_tokens t ON t.id=rc.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE rc.route_id=? ORDER BY rc.priority,rc.id`, items[i].ID)
		if e != nil {
			return nil, e
		}
		for r.Next() {
			var c domain.Channel
			if e = r.Scan(&c.ID, &c.TokenID, &c.AccountID, &c.SiteID, &c.SiteName, &c.AccountName, &c.TokenName, &c.Platform, &c.SiteEnabled, &c.AccountEnabled, &c.TokenEnabled, &c.HasKey, &c.UpstreamModel, &c.Priority); e != nil {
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
	res, err := tx.ExecContext(ctx, `INSERT INTO routes(name,strategy,enabled) VALUES(?,?,?)`, v.Name, v.Strategy, v.Enabled)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, c := range v.Channels {
		if _, err = tx.ExecContext(ctx, `INSERT INTO route_channels(route_id,token_id,upstream_model,priority) VALUES(?,?,?,?)`, id, c.TokenID, c.UpstreamModel, c.Priority); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (s *Store) ValidateCredentials(ctx context.Context) error {
	for _, target := range []struct{ table, prefix string }{{"accounts", "account"}, {"account_tokens", "token"}} {
		rows, err := s.DB.QueryContext(ctx, `SELECT id,credential FROM `+target.table+` WHERE credential<>''`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var encrypted string
			if err = rows.Scan(&id, &encrypted); err != nil {
				rows.Close()
				return err
			}
			if _, err = s.Vault.Open(encrypted, fmt.Sprintf("%s:%d", target.prefix, id)); err != nil {
				rows.Close()
				return err
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
