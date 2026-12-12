package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
	_ "modernc.org/sqlite"
)

var ErrModelDisabled = errors.New("model manually disabled for this key")
var ErrInvalidModels = errors.New("invalid model selection")
var ErrTokenSecretEmpty = errors.New("invocation key has no stored secret")

// TokenSecret decrypts exactly one key for an explicit operator reveal request.
func (s *Store) TokenSecret(ctx context.Context, id int64) (string, error) {
	var enc string
	if err := s.DB.QueryRowContext(ctx, `SELECT credential FROM account_tokens WHERE id=?`, id).Scan(&enc); err != nil {
		return "", err
	}
	if enc == "" {
		return "", ErrTokenSecretEmpty
	}
	return s.Vault.Open(enc, fmt.Sprintf("token:%d", id))
}

type Store struct {
	DB           *sql.DB
	Vault        *secure.Vault
	accountMu    sync.Mutex
	accountLocks map[int64]*accountLock
	// probePrune carries the probe-history retention policy and its throttle
	// clock (see probe_events.go). Zero value means "use the defaults".
	probePrune probePruneState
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
	if err = s.migrateGateway(); err != nil {
		db.Close()
		return nil, err
	}
	for _, migrate := range []func() error{s.migrateBillingReconciliation, s.migrateSub2APICorrelation, s.migrateBillingMissingReason, s.migrateManagement, s.migrateManagementInterval, s.migrateSiteOptions, s.migrateSessions, s.migrateTokenTimestamps, s.migrateSmallBillingPages, s.migrateRecentBillingProbe, s.migrateAccountEpoch, s.migrateIncrementalBilling, s.migrateConsumption, s.migrateRouteLifecycle, s.migrateModelPool, s.migratePoolTraffic, s.migrateProbeDailyUnlimited, s.migrateProbeLimitsOff, s.migrateProbeEvents, s.migrateProbeCostColumns, func() error { return s.EnableDefaultProbing(context.Background()) }, s.migrateContinuation, s.migrateIdentitySequences, s.migrateProtocolRuntime, s.migrateProtocolEvidenceBackoff} {
		if err = migrate(); err != nil {
			db.Close()
			return nil, err
		}
	}
	if _, err = s.DB.Exec("PRAGMA user_version=16"); err != nil {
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
	if version > 16 {
		return fmt.Errorf("database schema is newer than this application")
	}
	hasSites, err := s.tableExists("sites")
	if err != nil {
		return err
	}
	if !hasSites {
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
			`CREATE TABLE token_models(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,name TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1,available INTEGER NOT NULL DEFAULT 1,PRIMARY KEY(token_id,name))`,
			`CREATE INDEX token_models_available_idx ON token_models(token_id,available,enabled,name)`,
			`PRAGMA user_version=3`,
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
	legacy, err := s.columnExists("sites", "credential")
	if err != nil {
		return err
	}
	if legacy {
		if err := s.migrateV1(); err != nil {
			return err
		}
	}
	hasModels, err := s.tableExists("token_models")
	if err != nil {
		return err
	}
	if !hasModels {
		tx, err := s.DB.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, stmt := range []string{
			`CREATE TABLE token_models(token_id INTEGER NOT NULL REFERENCES account_tokens(id) ON DELETE CASCADE,name TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1,available INTEGER NOT NULL DEFAULT 1,PRIMARY KEY(token_id,name))`,
			`CREATE INDEX token_models_available_idx ON token_models(token_id,available,enabled,name)`,
			`PRAGMA user_version=3`,
		} {
			if _, err = tx.Exec(stmt); err != nil {
				return err
			}
		}
		return tx.Commit()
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
	rows, err := s.DB.QueryContext(ctx, `SELECT s.id,s.name,s.platform,s.base_url,s.enabled,s.created_at,s.options,(SELECT COUNT(*) FROM accounts a WHERE a.site_id=s.id),(SELECT COUNT(*) FROM account_tokens t JOIN accounts a ON a.id=t.account_id WHERE a.site_id=s.id) FROM sites s ORDER BY s.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.Site{}
	for rows.Next() {
		var v domain.Site
		var options string
		if err = rows.Scan(&v.ID, &v.Name, &v.Platform, &v.BaseURL, &v.Enabled, &v.CreatedAt, &options, &v.AccountCount, &v.KeyCount); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(options), &v.SiteOptions); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	costs, err := s.accountCosts(ctx)
	if err != nil {
		return nil, err
	}
	for i := range items {
		var balance, today float64
		foundBalance, foundToday, partial := false, false, false
		// 余额合计的新鲜度由最旧的那份快照决定：只要有一个账号很久没同步，
		// 这个总数就已经不可信，时间必须按最早的显示。
		var earliest time.Time
		balanceAccounts := 0
		for _, cost := range costs {
			if cost.siteID != items[i].ID {
				continue
			}
			if cost.balance != nil {
				balance += *cost.balance
				foundBalance = true
				balanceAccounts++
				if !cost.syncedAt.IsZero() && (earliest.IsZero() || cost.syncedAt.Before(earliest)) {
					earliest = cost.syncedAt
				}
			}
			if cost.today != nil {
				today += *cost.today
				foundToday = true
			} else {
				partial = true
			}
		}
		if foundBalance {
			items[i].Balance = &balance
			items[i].BalanceAccounts = balanceAccounts
			if !earliest.IsZero() {
				items[i].BalanceSyncedAt = earliest.UTC().Format(time.RFC3339Nano)
			}
		}
		if foundToday {
			items[i].TodayCost = &today
		}
		items[i].TodayCostPartly = partial
	}
	return items, nil
}

// accountCosts reads the last successful management snapshot per account. A
// missing snapshot means "unknown", never zero.
type accountCost struct {
	siteID         int64
	balance, today *float64
	// syncedAt 是这份快照的抓取时间；站点余额的「获取时间」取参与合计的账号里最早的一个。
	syncedAt time.Time
}

func (s *Store) accountCosts(ctx context.Context) (map[int64]accountCost, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT a.id,a.site_id,am.snapshot FROM accounts a LEFT JOIN account_management am ON am.account_id=a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]accountCost{}
	for rows.Next() {
		var id, siteID int64
		var raw sql.NullString
		if err = rows.Scan(&id, &siteID, &raw); err != nil {
			return nil, err
		}
		cost := accountCost{siteID: siteID}
		if raw.Valid && raw.String != "" {
			var snap struct {
				Profile struct {
					Balance *float64 `json:"balance"`
				} `json:"profile"`
				Usage struct {
					TodayActualCost *float64 `json:"todayActualCost"`
				} `json:"usage"`
				SyncedAt string `json:"syncedAt"`
			}
			if json.Unmarshal([]byte(raw.String), &snap) == nil {
				cost.balance = snap.Profile.Balance
				cost.today = snap.Usage.TodayActualCost
				if at, e := time.Parse(time.RFC3339Nano, snap.SyncedAt); e == nil {
					cost.syncedAt = at
				}
			}
		}
		out[id] = cost
	}
	return out, rows.Err()
}

func (s *Store) CreateSite(ctx context.Context, v domain.Site) (int64, error) {
	var err error
	v.SiteOptions, err = platform.ValidateSiteOptions(v.SiteOptions)
	if err != nil {
		return 0, err
	}
	raw, err := json.Marshal(v.SiteOptions)
	if err != nil {
		return 0, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := nextIdentity(ctx, tx, "sites")
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sites(id,name,platform,base_url,enabled,options) VALUES(?,?,?,?,?,?)`, id, v.Name, v.Platform, v.BaseURL, v.Enabled, string(raw))
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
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
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	costs, err := s.accountCosts(ctx)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if cost, ok := costs[items[i].ID]; ok {
			items[i].Balance = cost.balance
			items[i].TodayCost = cost.today
			// 账号行也要能说明「这个余额是什么时候的」，否则列表里只有一个数字。
			if !cost.syncedAt.IsZero() {
				items[i].CostSyncedAt = cost.syncedAt.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	return items, nil
}

func (s *Store) CreateAccount(ctx context.Context, v domain.Account, accessToken string) (int64, error) {
	return s.createAccount(ctx, v, accessToken, 0)
}

// CreateAccountWithIdentity creates the account and binds the verified upstream
// user in one transaction.
//
// The uniqueness check, the accounts insert and the account_sessions row must
// share one lock and one transaction: checking first and binding afterwards let
// two concurrent requests bind the same upstream user to two local accounts,
// which forks concurrency, cooldowns and billing for one credential. A conflict
// rolls the whole insert back and reports ErrSessionAccountDuplicate.
func (s *Store) CreateAccountWithIdentity(ctx context.Context, v domain.Account, accessToken string, upstreamUserID int64) (int64, error) {
	return s.createAccount(ctx, v, accessToken, upstreamUserID)
}

func (s *Store) createAccount(ctx context.Context, v domain.Account, accessToken string, upstreamUserID int64) (int64, error) {
	unlock, err := s.LockAccount(ctx, -v.SiteID)
	if err != nil {
		return 0, err
	}
	defer unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := nextIdentity(ctx, tx, "accounts")
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO accounts(id,site_id,name,enabled) VALUES(?,?,?,?)`, id, v.SiteID, v.Name, v.Enabled); err != nil {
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
	if upstreamUserID > 0 {
		if err = ensureUniqueBinding(ctx, tx, id, upstreamUserID); err != nil {
			return 0, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO account_sessions(account_id,site_id,upstream_user_id) SELECT a.id,a.site_id,? FROM accounts a WHERE a.id=? ON CONFLICT(account_id) DO UPDATE SET upstream_user_id=excluded.upstream_user_id,site_id=excluded.site_id`, upstreamUserID, id); err != nil {
			return 0, sessionWriteError(err)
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
	rows, err := s.DB.QueryContext(ctx, `SELECT t.id,t.account_id,t.name,t.enabled,t.is_default,t.credential<>'',s.name,COALESCE(NULLIF(t.updated_at,''),t.created_at),t.created_at,t.upstream_id FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.account_id=? ORDER BY t.is_default DESC,t.id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.AccountToken{}
	for rows.Next() {
		var v domain.AccountToken
		if err = rows.Scan(&v.ID, &v.AccountID, &v.Name, &v.Enabled, &v.IsDefault, &v.HasKey, &v.SiteName, &v.UpdatedAt, &v.CreatedAt, &v.UpstreamID); err != nil {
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
	id, err := nextIdentity(ctx, tx, "account_tokens")
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO account_tokens(id,account_id,name,credential,enabled,is_default) VALUES(?,?,?, '',1,?)`, id, accountID, name, isDefault); err != nil {
		return 0, err
	}
	enc, err := s.Vault.Seal(key, fmt.Sprintf("token:%d", id))
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE account_tokens SET credential=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, enc, id); err != nil {
		return 0, err
	}
	return id, tx.Commit()

}

func (s *Store) ToggleAccountToken(ctx context.Context, id int64, enabled bool) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE account_tokens SET enabled=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, enabled, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// migrateTokenTimestamps records the last local change of each invocation key
// and the upstream identifier needed for direct upstream operations.
// Column presence, not user_version, decides whether work is needed.
func (s *Store) migrateTokenTimestamps() error {
	if err := s.requireColumns("account_tokens", map[string]string{
		"updated_at":  "TEXT NOT NULL DEFAULT ''",
		"upstream_id": "INTEGER NOT NULL DEFAULT 0",
	}); err != nil {
		return err
	}
	_, err := s.DB.Exec(`UPDATE account_tokens SET updated_at=created_at WHERE updated_at=''`)
	return err
}

// TokenUpstreamID resolves the Sub2API key id, falling back to the last
// management snapshot for keys imported before the column existed.
func (s *Store) TokenUpstreamID(ctx context.Context, tokenID int64) (int64, error) {
	var upstream, accountID int64
	if err := s.DB.QueryRowContext(ctx, `SELECT upstream_id,account_id FROM account_tokens WHERE id=?`, tokenID).Scan(&upstream, &accountID); err != nil {
		return 0, err
	}
	if upstream > 0 {
		return upstream, nil
	}
	state, err := s.ManagementState(ctx, accountID)
	if err != nil {
		return 0, err
	}
	if state.Snapshot != nil {
		for _, key := range state.Snapshot.Keys {
			if key.LocalTokenID == tokenID {
				return key.ID, nil
			}
		}
	}
	return 0, nil
}

// UpdateAccountTokenName renames a key locally; the caller updates upstream first.
func (s *Store) UpdateAccountTokenName(ctx context.Context, id int64, name string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE account_tokens SET name=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, name, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

// TokenOwnerByAccount returns the site owning an account without decrypting it.
func (s *Store) TokenOwnerByAccount(ctx context.Context, accountID int64) (domain.Site, domain.Account, error) {
	var site domain.Site
	var account domain.Account
	err := s.DB.QueryRowContext(ctx, `SELECT s.id,s.name,s.platform,s.base_url,s.enabled,s.created_at,a.id,a.site_id,a.name,a.enabled,a.credential<>'',a.created_at FROM accounts a JOIN sites s ON s.id=a.site_id WHERE a.id=?`, accountID).Scan(&site.ID, &site.Name, &site.Platform, &site.BaseURL, &site.Enabled, &site.CreatedAt, &account.ID, &account.SiteID, &account.Name, &account.Enabled, &account.HasManagementToken, &account.CreatedAt)
	return site, account, err
}

// EnableTokensByUpstream enables explicitly selected upstream identities after
// an operator create request without modifying other local key switches.
func (s *Store) EnableTokensByUpstream(ctx context.Context, accountID int64, upstreamIDs []int64) (int, error) {
	if len(upstreamIDs) == 0 {
		return 0, nil
	}
	enabled := 0
	for _, upstreamID := range upstreamIDs {
		if upstreamID <= 0 {
			continue
		}
		res, err := s.DB.ExecContext(ctx, `UPDATE account_tokens SET enabled=1,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE account_id=? AND upstream_id=? AND enabled=0`, accountID, upstreamID)
		if err != nil {
			return enabled, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			enabled += int(n)
		}
	}
	return enabled, nil
}

var ErrTokenRouted = errors.New("invocation key is still referenced by a route")

// TokenOwner returns the site and account owning a key without decrypting it.
func (s *Store) TokenOwner(ctx context.Context, id int64) (domain.Site, domain.Account, error) {
	var site domain.Site
	var account domain.Account
	err := s.DB.QueryRowContext(ctx, `SELECT s.id,s.name,s.platform,s.base_url,s.enabled,s.created_at,a.id,a.site_id,a.name,a.enabled,a.credential<>'',a.created_at FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, id).Scan(&site.ID, &site.Name, &site.Platform, &site.BaseURL, &site.Enabled, &site.CreatedAt, &account.ID, &account.SiteID, &account.Name, &account.Enabled, &account.HasManagementToken, &account.CreatedAt)
	return site, account, err
}

// TokenRouted reports whether a live route channel still depends on this key.
// Retired channels and archived routes are history and do not block deletion.
// TokenRouted reports whether a live *manual* route channel still depends on this
// key. Auto-managed channels are system-owned: the delete flow disables the key and
// reconciles the pool, so they must not block removal forever.
func (s *Store) TokenRouted(ctx context.Context, id int64) (bool, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM route_channels rc JOIN routes r ON r.id=rc.route_id WHERE rc.token_id=? AND rc.retired=0 AND rc.auto_managed=0 AND r.deleted_at=''`, id).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// DeleteAccountToken removes a local key only when no route depends on it.
func (s *Store) DeleteAccountToken(ctx context.Context, id int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Only a live manual reference blocks deletion. Auto-managed channels are
	// system-owned and get retired by the delete flow's reconcile pass; retired
	// rows are history and, once their route is archived too, they no longer hold
	// the key in place.
	var routed int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM route_channels rc JOIN routes r ON r.id=rc.route_id WHERE rc.token_id=? AND rc.retired=0 AND rc.auto_managed=0 AND r.deleted_at=''`, id).Scan(&routed); err != nil {
		return err
	}
	if routed > 0 {
		return ErrTokenRouted
	}
	// Drop the remaining historical channel rows (and their gateway settings) so
	// the restrictive foreign key cannot keep the key alive forever.
	rows, err := tx.QueryContext(ctx, `SELECT id,route_id FROM route_channels WHERE token_id=?`, id)
	if err != nil {
		return err
	}
	type retiredRef struct {
		id      int64
		routeID int64
	}
	refs := []retiredRef{}
	for rows.Next() {
		var ref retiredRef
		if err = rows.Scan(&ref.id, &ref.routeID); err != nil {
			rows.Close()
			return err
		}
		refs = append(refs, ref)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	removedByRoute := map[int64][]int64{}
	for _, ref := range refs {
		removedByRoute[ref.routeID] = append(removedByRoute[ref.routeID], ref.id)
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM route_channels WHERE token_id=?`, id); err != nil {
		return err
	}
	for _, ref := range refs {
		if _, err = tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope=?`, fmt.Sprintf("channel:%d", ref.id)); err != nil {
			return err
		}
	}
	for routeID, removed := range removedByRoute {
		if err = pruneRouteSettings(ctx, tx, routeID, removed); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope=?`, fmt.Sprintf("token:%d", id)); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM account_tokens WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	return tx.Commit()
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
	site.SiteOptions, err = s.SiteOptions(ctx, site.ID)
	if err != nil {
		return site, account, token, "", err
	}
	key, err := s.Vault.Open(enc, fmt.Sprintf("token:%d", id))
	return site, account, token, key, err
}

func (s *Store) Routes(ctx context.Context) ([]domain.Route, error) { return s.loadRoutes(ctx) }

func (s *Store) CreateRoute(ctx context.Context, v domain.Route) (int64, error) {
	return s.saveRoute(ctx, v, true)
}

// RefreshTokenModels reconciles upstream discovery atomically while retaining operator enabled state.
func (s *Store) RefreshTokenModels(ctx context.Context, tokenID int64, names []string, enableNew ...bool) ([]domain.TokenModel, error) {
	// Discovery always enables newly discovered models by default. Keep the
	// variadic argument for source compatibility with older callers, but do not
	// let stale clients suppress newly fetched models; explicit operator denies
	// remain protected by manual_disabled below.
	newEnabled := true
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var exists int
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM account_tokens WHERE id=?`, tokenID).Scan(&exists); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	if len(names) > domain.MaxTokenModels {
		return nil, fmt.Errorf("too many models")
	}
	for _, name := range names {
		if !domain.ValidModelName(name) || seen[name] {
			return nil, fmt.Errorf("invalid or duplicate model")
		}
		seen[name] = true
	}
	if _, err = tx.ExecContext(ctx, `UPDATE token_models SET available=0 WHERE token_id=?`, tokenID); err != nil {
		return nil, err
	}
	for _, name := range names {
		if _, err = tx.ExecContext(ctx, `INSERT INTO token_models(token_id,name,enabled,available) VALUES(?,?,?,1) ON CONFLICT(token_id,name) DO UPDATE SET available=1,enabled=CASE WHEN token_models.manual_disabled=0 THEN 1 ELSE token_models.enabled END`, tokenID, name, newEnabled); err != nil {
			return nil, err
		}
	}
	// A manually refreshed catalog must also create the per-model probe rows;
	// otherwise a newly discovered model is never probed and never becomes routable.
	var poolConfig string
	if err = tx.QueryRowContext(ctx, `SELECT config FROM model_pool_config WHERE token_id=?`, tokenID).Scan(&poolConfig); err == nil {
		var cfg domain.ModelPoolConfig
		if json.Unmarshal([]byte(poolConfig), &cfg) == nil {
			for _, name := range names {
				for _, protocol := range cfg.Protocols {
					if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_probes(token_id,model,protocol,status,next_at) VALUES(?,?,?,'pending',0) ON CONFLICT(token_id,model,protocol) DO NOTHING`, tokenID, name, protocol); err != nil {
						return nil, err
					}
				}
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probes SET valid_until=0,next_at=0,fail_count=0,status='pending' WHERE token_id=? AND model NOT IN (SELECT name FROM token_models WHERE token_id=? AND available=1)`, tokenID, tokenID); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_evidence WHERE token_id=? AND model NOT IN (SELECT name FROM token_models WHERE token_id=? AND available=1)`, tokenID, tokenID); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE token_id=? AND model NOT IN (SELECT name FROM token_models WHERE token_id=? AND available=1)`, tokenID, tokenID); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_states WHERE token_id=? AND model NOT IN (SELECT name FROM token_models WHERE token_id=? AND available=1)`, tokenID, tokenID); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET catalog_version=catalog_version+1,lease_until=0 WHERE token_id=?`, tokenID); err != nil {
		return nil, err
	}
	if err = reconcileModelPools(ctx, tx, time.Now()); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return s.TokenModels(ctx, tokenID)
}

func (s *Store) TokenModels(ctx context.Context, tokenID int64) ([]domain.TokenModel, error) {
	var exists int
	if err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM account_tokens WHERE id=?`, tokenID).Scan(&exists); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT name,enabled,available FROM token_models WHERE token_id=? ORDER BY name`, tokenID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.TokenModel{}
	for rows.Next() {
		var v domain.TokenModel
		if err = rows.Scan(&v.Name, &v.Enabled, &v.Available); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) SetTokenModelsEnabled(ctx context.Context, tokenID int64, names []string, enabled bool) error {
	if len(names) == 0 || len(names) > domain.MaxTokenModels {
		return fmt.Errorf("invalid model count")
	}
	seen := map[string]bool{}
	for _, name := range names {
		if !domain.ValidModelName(name) || seen[name] {
			return fmt.Errorf("invalid or duplicate model")
		}
		seen[name] = true
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM account_tokens WHERE id=?`, tokenID).Scan(&exists); err != nil {
		return err
	}
	for _, name := range names {
		if enabled {
			res, e := tx.ExecContext(ctx, `UPDATE token_models SET enabled=1,manual_disabled=0 WHERE token_id=? AND name=?`, tokenID, name)
			if e != nil {
				return e
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				return ErrInvalidModels
			}
			// Re-enabling a model is the operator's explicit "try this again":
			// clear a parked failure backoff instead of leaving the pair out of
			// service until its parked re-check comes due.
			if _, e = tx.ExecContext(ctx, `UPDATE model_pool_probes SET fail_count=0,next_at=0,status=CASE WHEN status='failed' THEN 'pending' ELSE status END WHERE token_id=? AND model=?`, tokenID, name); e != nil {
				return e
			}
		} else {
			if _, err = tx.ExecContext(ctx, `INSERT INTO token_models(token_id,name,enabled,available,manual_disabled) VALUES(?,?,0,0,1) ON CONFLICT(token_id,name) DO UPDATE SET enabled=0,manual_disabled=1`, tokenID, name); err != nil {
				return err
			}
		}
	}
	if err = reconcileModelPools(ctx, tx, time.Now()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ProbeTargetModels(ctx context.Context, tokenID int64) ([]string, error) {
	var enabled bool
	if err := s.DB.QueryRowContext(ctx, `SELECT s.enabled AND a.enabled AND t.enabled AND t.credential<>'' FROM account_tokens t JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE t.id=?`, tokenID).Scan(&enabled); err != nil {
		return nil, err
	}
	items := []string{}
	if !enabled {
		return items, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT name FROM token_models WHERE token_id=? AND enabled=1 AND available=1 ORDER BY name`, tokenID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		items = append(items, name)
	}
	return items, rows.Err()
}

func (s *Store) ModelSetting(ctx context.Context, tokenID int64, name string) (domain.TokenModel, error) {
	var v domain.TokenModel
	err := s.DB.QueryRowContext(ctx, `SELECT name,enabled,available FROM token_models WHERE token_id=? AND name=?`, tokenID, name).Scan(&v.Name, &v.Enabled, &v.Available)
	return v, err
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
