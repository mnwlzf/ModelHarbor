package persistence

import (
	"context"
	"database/sql"

	"modelharbor/internal/domain"
)

// ----------------------------- 站点 -----------------------------

func (s *Store) ListSites(ctx context.Context) ([]domain.Site, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.name, s.platform, s.base_url, s.enabled, s.options, s.created_at,
		       (SELECT COUNT(1) FROM accounts a WHERE a.site_id = s.id)
		FROM sites s ORDER BY s.id`)
	if err != nil {
		return nil, wrap("list sites", err)
	}
	defer rows.Close()
	var out []domain.Site
	for rows.Next() {
		site, err := scanSite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, site)
	}
	return out, wrap("list sites", rows.Err())
}

func (s *Store) GetSite(ctx context.Context, id int64) (domain.Site, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.name, s.platform, s.base_url, s.enabled, s.options, s.created_at,
		       (SELECT COUNT(1) FROM accounts a WHERE a.site_id = s.id)
		FROM sites s WHERE s.id = ?`, id)
	site, err := scanSite(row)
	return site, wrap("get site", err)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSite(row rowScanner) (domain.Site, error) {
	var site domain.Site
	var enabled int
	var options, created string
	if err := row.Scan(&site.ID, &site.Name, &site.Platform, &site.BaseURL, &enabled, &options, &created, &site.Accounts); err != nil {
		return site, err
	}
	site.Enabled = intBool(enabled)
	site.CreatedAt = parseTime(created)
	if err := decodeJSON(options, &site.Options); err != nil {
		return site, err
	}
	return site, nil
}

func (s *Store) CreateSite(ctx context.Context, site domain.Site) (domain.Site, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO sites(name, platform, base_url, enabled, options, created_at)
		VALUES(?,?,?,?,?,?)`,
		site.Name, site.Platform, site.BaseURL, boolInt(site.Enabled), jsonString(site.Options), nowString())
	if err != nil {
		return site, wrap("create site", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return site, wrap("create site id", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return s.GetSite(ctx, id)
}

func (s *Store) UpdateSite(ctx context.Context, site domain.Site) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE sites SET name=?, base_url=?, enabled=?, options=? WHERE id=?`,
		site.Name, site.BaseURL, boolInt(site.Enabled), jsonString(site.Options), site.ID)
	if err == nil {
		s.bumpCatalogFromWrite(ctx)
	}
	return wrap("update site", err)
}

func (s *Store) UpdateSiteFields(ctx context.Context, id int64, name, baseURL string, options domain.SiteOptions) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE sites SET name=?, base_url=?, options=? WHERE id=?`,
		name, baseURL, jsonString(options), id)
	if err == nil {
		s.bumpCatalogFromWrite(ctx)
	}
	return wrap("update site", err)
}

func (s *Store) SetSiteEnabled(ctx context.Context, id int64, enabled bool) error {
	if err := execAffected(s.db.ExecContext(ctx, `UPDATE sites SET enabled=? WHERE id=?`, boolInt(enabled), id)); err != nil {
		return err
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

func (s *Store) DeleteSite(ctx context.Context, id int64) error {
	if err := execAffected(s.db.ExecContext(ctx, `DELETE FROM sites WHERE id=?`, id)); err != nil {
		return err
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

func (s *Store) CountAccounts(ctx context.Context, siteID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM accounts WHERE site_id=?`, siteID).Scan(&n)
	return n, wrap("count accounts", err)
}

// ----------------------------- 账号 -----------------------------

func (s *Store) ListAccounts(ctx context.Context, siteID int64) ([]domain.Account, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.site_id, a.name, a.credential, a.enabled, a.created_at, a.management_epoch, s.name
		FROM accounts a JOIN sites s ON s.id = a.site_id
		WHERE a.site_id = ? ORDER BY a.id`, siteID)
	if err != nil {
		return nil, wrap("list accounts", err)
	}
	defer rows.Close()
	var out []domain.Account
	for rows.Next() {
		var a domain.Account
		var enabled int
		var created string
		if err := rows.Scan(&a.ID, &a.SiteID, &a.Name, &a.Credential, &enabled, &created, &a.ManagementEpoch, &a.SiteName); err != nil {
			return nil, wrap("scan account", err)
		}
		a.Enabled = intBool(enabled)
		a.CreatedAt = parseTime(created)
		a.HasManagementCredential = a.Credential != ""
		out = append(out, a)
	}
	return out, wrap("list accounts", rows.Err())
}

func (s *Store) GetAccount(ctx context.Context, id int64) (domain.Account, error) {
	var a domain.Account
	var enabled int
	var created string
	err := s.db.QueryRowContext(ctx, `
		SELECT a.id, a.site_id, a.name, a.credential, a.enabled, a.created_at, a.management_epoch, s.name
		FROM accounts a JOIN sites s ON s.id = a.site_id WHERE a.id = ?`, id).
		Scan(&a.ID, &a.SiteID, &a.Name, &a.Credential, &enabled, &created, &a.ManagementEpoch, &a.SiteName)
	a.Enabled = intBool(enabled)
	a.CreatedAt = parseTime(created)
	a.HasManagementCredential = a.Credential != ""
	return a, wrap("get account", err)
}

func (s *Store) CreateAccount(ctx context.Context, a domain.Account) (domain.Account, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO accounts(site_id, name, credential, enabled, created_at) VALUES(?,?,?,?,?)`,
		a.SiteID, a.Name, a.Credential, boolInt(a.Enabled), nowString())
	if err != nil {
		return a, wrap("create account", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return a, wrap("create account id", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return s.GetAccount(ctx, id)
}

func (s *Store) UpdateAccount(ctx context.Context, id int64, name, credential string) error {
	if err := execAffected(s.db.ExecContext(ctx, `UPDATE accounts SET name=?, credential=? WHERE id=?`, name, credential, id)); err != nil {
		return err
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

func (s *Store) SetAccountEnabled(ctx context.Context, id int64, enabled bool) error {
	if err := execAffected(s.db.ExecContext(ctx, `UPDATE accounts SET enabled=? WHERE id=?`, boolInt(enabled), id)); err != nil {
		return err
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

func (s *Store) DeleteAccount(ctx context.Context, id int64) error {
	if err := execAffected(s.db.ExecContext(ctx, `DELETE FROM accounts WHERE id=?`, id)); err != nil {
		return err
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

// ----------------------------- 上游 Key -----------------------------

const tokenSelect = `
	SELECT t.id, t.account_id, t.name, t.credential, t.enabled, t.is_default, t.created_at,
	       t.upstream_id, a.name, a.site_id, s.name, s.platform
	FROM account_tokens t
	JOIN accounts a ON a.id = t.account_id
	JOIN sites s ON s.id = a.site_id`

func scanToken(row rowScanner) (domain.UpstreamToken, error) {
	var t domain.UpstreamToken
	var enabled, isDefault int
	var created string
	if err := row.Scan(&t.ID, &t.AccountID, &t.Name, &t.Credential, &enabled, &isDefault, &created,
		&t.UpstreamID, &t.AccountName, &t.SiteID, &t.SiteName, &t.Platform); err != nil {
		return t, err
	}
	t.Enabled = intBool(enabled)
	t.IsDefault = intBool(isDefault)
	t.CreatedAt = parseTime(created)
	return t, nil
}

func (s *Store) ListTokens(ctx context.Context, accountID int64) ([]domain.UpstreamToken, error) {
	rows, err := s.db.QueryContext(ctx, tokenSelect+` WHERE t.account_id = ? ORDER BY t.id`, accountID)
	if err != nil {
		return nil, wrap("list tokens", err)
	}
	defer rows.Close()
	var out []domain.UpstreamToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, wrap("scan token", err)
		}
		out = append(out, t)
	}
	return out, wrap("list tokens", rows.Err())
}

func (s *Store) ListAllTokens(ctx context.Context) ([]domain.UpstreamToken, error) {
	rows, err := s.db.QueryContext(ctx, tokenSelect+` ORDER BY t.id`)
	if err != nil {
		return nil, wrap("list all tokens", err)
	}
	defer rows.Close()
	var out []domain.UpstreamToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, wrap("scan token", err)
		}
		out = append(out, t)
	}
	return out, wrap("list all tokens", rows.Err())
}

func (s *Store) GetToken(ctx context.Context, id int64) (domain.UpstreamToken, error) {
	t, err := scanToken(s.db.QueryRowContext(ctx, tokenSelect+` WHERE t.id = ?`, id))
	return t, wrap("get token", err)
}

func (s *Store) CreateToken(ctx context.Context, t domain.UpstreamToken) (domain.UpstreamToken, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO account_tokens(account_id, name, credential, enabled, is_default, created_at, upstream_id)
		VALUES(?,?,?,?,?,?,?)`,
		t.AccountID, t.Name, t.Credential, boolInt(t.Enabled), boolInt(t.IsDefault), nowString(), t.UpstreamID)
	if err != nil {
		return t, wrap("create token", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return t, wrap("create token id", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return s.GetToken(ctx, id)
}

func (s *Store) UpdateToken(ctx context.Context, id int64, name, credential string) error {
	if err := execAffected(s.db.ExecContext(ctx, `UPDATE account_tokens SET name=?, credential=? WHERE id=?`, name, credential, id)); err != nil {
		return err
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

func (s *Store) SetTokenEnabled(ctx context.Context, id int64, enabled bool) error {
	if err := execAffected(s.db.ExecContext(ctx, `UPDATE account_tokens SET enabled=? WHERE id=?`, boolInt(enabled), id)); err != nil {
		return err
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

func (s *Store) DeleteToken(ctx context.Context, id int64) error {
	if err := execAffected(s.db.ExecContext(ctx, `DELETE FROM account_tokens WHERE id=?`, id)); err != nil {
		return err
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

// ----------------------------- 目录与设置 -----------------------------

func (s *Store) ListTokenModels(ctx context.Context, tokenID int64) ([]domain.TokenModel, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT token_id, name, enabled, available, updated_at FROM token_models
		WHERE token_id = ? ORDER BY name`, tokenID)
	if err != nil {
		return nil, wrap("list token models", err)
	}
	defer rows.Close()
	var out []domain.TokenModel
	for rows.Next() {
		var m domain.TokenModel
		var enabled, available int
		var updated string
		if err := rows.Scan(&m.TokenID, &m.Name, &enabled, &available, &updated); err != nil {
			return nil, wrap("scan token model", err)
		}
		m.Enabled = intBool(enabled)
		m.Available = intBool(available)
		m.UpdatedAt = parseTime(updated)
		out = append(out, m)
	}
	return out, wrap("list token models", rows.Err())
}

// ReplaceTokenModels 以本次目录为准：
//   - 新模型 available=1、enabled=1；
//   - 已存在模型只更新 available，保留人工禁用（FR-UP-029）；
//   - 上游不再列出的模型置 available=0，并清除其证据（FR-POOL-001）。
func (s *Store) ReplaceTokenModels(ctx context.Context, tokenID int64, names []string) ([]domain.TokenModel, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrap("begin token models", err)
	}
	defer tx.Rollback()

	now := nowString()
	if _, err := tx.ExecContext(ctx, `UPDATE token_models SET available=0 WHERE token_id=?`, tokenID); err != nil {
		return nil, wrap("mark stale models", err)
	}
	for _, name := range names {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO token_models(token_id, name, enabled, available, updated_at) VALUES(?,?,1,1,?)
			ON CONFLICT(token_id, name) DO UPDATE SET available=1, updated_at=excluded.updated_at`,
			tokenID, name, now); err != nil {
			return nil, wrap("upsert token model", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM model_pool_probes WHERE token_id=? AND model NOT IN (
			SELECT name FROM token_models WHERE token_id=? AND available=1)`, tokenID, tokenID); err != nil {
		return nil, wrap("clear stale probes", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM protocol_evidence WHERE token_id=? AND model NOT IN (
			SELECT name FROM token_models WHERE token_id=? AND available=1)`, tokenID, tokenID); err != nil {
		return nil, wrap("clear stale evidence", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrap("commit token models", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return s.ListTokenModels(ctx, tokenID)
}

func (s *Store) SetTokenModelsEnabled(ctx context.Context, tokenID int64, names []string, enabled bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin models enabled", err)
	}
	defer tx.Rollback()
	for _, name := range names {
		res, err := tx.ExecContext(ctx, `UPDATE token_models SET enabled=? WHERE token_id=? AND name=?`,
			boolInt(enabled), tokenID, name)
		if err != nil {
			return wrap("set model enabled", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
	}
	if err := tx.Commit(); err != nil {
		return wrap("commit models enabled", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

func (s *Store) GetTokenSettings(ctx context.Context, tokenID int64) (domain.TokenGatewaySettings, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, tokenID).Scan(&raw)
	var out domain.TokenGatewaySettings
	switch {
	case err == sql.ErrNoRows:
		out = domain.TokenGatewaySettings{BillingMode: domain.BillingUnknown}
	case err != nil:
		return domain.TokenGatewaySettings{}, wrap("get token settings", err)
	default:
		if err := decodeJSON(raw, &out); err != nil {
			return out, wrap("decode token settings", err)
		}
		if out.BillingMode == "" {
			out.BillingMode = domain.BillingUnknown
		}
	}
	// 瞬时字段：实测日志倍率只从 token_log_rates 读最近一条，不落 token_gateway_settings
	// （docs/plan-m4.md §3/§5.4；FR-DK-023 倍率窗口第一顺位）。
	rate, rateAt, matchedAt, err := tokenLogRate(ctx, s.db, tokenID)
	if err != nil {
		return out, err
	}
	out.LogRate, out.LogRateAt, out.LogRateMatchedAt = rate, rateAt, matchedAt
	return out, nil
}

func (s *Store) PutTokenSettings(ctx context.Context, tokenID int64, settings domain.TokenGatewaySettings) error {
	// 落库前清空瞬时字段，避免把读取时回填的日志倍率写进设置 JSON。
	encoded, err := marshalTokenSettings(settings)
	if err != nil {
		return wrap("encode token settings", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO token_gateway_settings(token_id, settings) VALUES(?,?)
		ON CONFLICT(token_id) DO UPDATE SET settings=excluded.settings`,
		tokenID, encoded)
	if err == nil {
		s.bumpCatalogFromWrite(ctx)
	}
	return wrap("put token settings", err)
}

// TokenHasCredential 是静态准入的一环（FR-POOL-002）。
func (s *Store) TokenHasCredential(ctx context.Context, tokenID int64) (bool, error) {
	var credential string
	err := s.db.QueryRowContext(ctx, `SELECT credential FROM account_tokens WHERE id=?`, tokenID).Scan(&credential)
	if err != nil {
		return false, wrap("token credential", err)
	}
	return credential != "", nil
}

// IsTokenModelEnabled 用于实时目录判定。
func (s *Store) IsTokenModelEnabled(ctx context.Context, tokenID int64, model string) (bool, bool, error) {
	var enabled, available int
	err := s.db.QueryRowContext(ctx, `SELECT enabled, available FROM token_models WHERE token_id=? AND name=?`, tokenID, model).
		Scan(&enabled, &available)
	if err == sql.ErrNoRows {
		return false, false, nil
	}
	if err != nil {
		return false, false, wrap("token model state", err)
	}
	return intBool(enabled), intBool(available), nil
}
