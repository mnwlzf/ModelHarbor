package persistence

import (
	"context"
	"encoding/json"
	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
)

func (s *Store) migrateSiteOptions() error {
	exists, e := s.columnExists("sites", "options")
	if e != nil {
		return e
	}
	if exists {
		return nil
	}
	tx, e := s.DB.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.Exec(`ALTER TABLE sites ADD COLUMN options TEXT NOT NULL DEFAULT '{"globalWeight":1,"apiEndpoints":[],"customHeaders":[]}'`); e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Store) SiteOptions(ctx context.Context, id int64) (domain.SiteOptions, error) {
	var raw string
	var o domain.SiteOptions
	e := s.DB.QueryRowContext(ctx, "SELECT options FROM sites WHERE id=?", id).Scan(&raw)
	if e != nil {
		return o, e
	}
	if e = json.Unmarshal([]byte(raw), &o); e != nil {
		return o, e
	}
	return platform.ValidateSiteOptions(o)
}
func (s *Store) UpdateSiteConfiguration(ctx context.Context, id int64, name, base string, o domain.SiteOptions) error {
	// Bound-address guard remains authoritative. Options update and rename must be atomic.
	o, e := platform.ValidateSiteOptions(o)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(o)
	if e != nil {
		return e
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var old string
	var oldOptions string
	var count int
	if e = tx.QueryRowContext(ctx, `SELECT base_url,options,(SELECT COUNT(*) FROM accounts WHERE site_id=sites.id) FROM sites WHERE id=?`, id).Scan(&old, &oldOptions, &count); e != nil {
		return e
	}
	if old != base && count > 0 {
		return ErrSiteAddressBound
	}
	if _, e = tx.ExecContext(ctx, `UPDATE sites SET name=?,base_url=?,options=? WHERE id=?`, name, base, string(raw), id); e != nil {
		return e
	}
	if old != base || oldOptions != string(raw) {
		if _, e = tx.ExecContext(ctx, `UPDATE model_pool_probes SET valid_until=0,next_at=0,status='pending' WHERE token_id IN (SELECT t.id FROM account_tokens t JOIN accounts a ON a.id=t.account_id WHERE a.site_id=?)`, id); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE model_pool_config SET catalog_version=catalog_version+1,next_refresh=0,lease_until=0 WHERE token_id IN (SELECT t.id FROM account_tokens t JOIN accounts a ON a.id=t.account_id WHERE a.site_id=?)`, id); e != nil {
			return e
		}
	}
	return tx.Commit()
}
