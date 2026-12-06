package persistence

import (
	"context"
	"encoding/json"
	"net/url"
	"time"

	"modelharbor/internal/domain"
	"modelharbor/internal/platform"
)

// sameEndpointOptions compares only the fields that change how a request is sent.
// Scheduling-only settings (currently just the local weight) must not invalidate
// probe evidence or force a re-discovery.
func sameEndpointOptions(a, b string) bool {
	return normalizeEndpointOptions(a) == normalizeEndpointOptions(b)
}

func (s *Store) migrateSiteOptions() error {
	exists, e := s.columnExists("sites", "options")
	if e != nil {
		return e
	}
	if !exists {
		tx, e := s.DB.Begin()
		if e != nil {
			return e
		}
		defer tx.Rollback()
		if _, e = tx.Exec(`ALTER TABLE sites ADD COLUMN options TEXT NOT NULL DEFAULT '{"globalWeight":1,"apiEndpoints":[],"customHeaders":[]}'`); e != nil {
			return e
		}
		if e = tx.Commit(); e != nil {
			return e
		}
	}
	return s.stripLegacyProxyCredentials()
}

// stripLegacyProxyCredentials removes inline proxy credentials that earlier
// versions stored in plaintext in sites.options. Credentials are no longer
// accepted for proxy URLs, so keeping them would keep returning a secret in
// every site listing.
func (s *Store) stripLegacyProxyCredentials() error {
	rows, err := s.DB.Query(`SELECT id,options FROM sites`)
	if err != nil {
		return err
	}
	type fix struct {
		id   int64
		opts string
	}
	fixes := []fix{}
	for rows.Next() {
		var id int64
		var raw string
		if err = rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		if cleaned, changed := stripProxyCredentials(raw); changed {
			fixes = append(fixes, fix{id: id, opts: cleaned})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, f := range fixes {
		if _, err = s.DB.Exec(`UPDATE sites SET options=? WHERE id=?`, f.opts, f.id); err != nil {
			return err
		}
	}
	return nil
}

func stripProxyCredentials(raw string) (string, bool) {
	fields := map[string]any{}
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return raw, false
	}
	proxy, _ := fields["proxyUrl"].(string)
	if proxy == "" {
		return raw, false
	}
	u, err := url.Parse(proxy)
	if err != nil || u.User == nil {
		return raw, false
	}
	u.User = nil
	fields["proxyUrl"] = u.String()
	encoded, err := json.Marshal(fields)
	if err != nil {
		return raw, false
	}
	return string(encoded), true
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
	if old != base || !sameEndpointOptions(oldOptions, string(raw)) {
		tokenWhere := `token_id IN (SELECT t.id FROM account_tokens t JOIN accounts a ON a.id=t.account_id WHERE a.site_id=?)`
		if _, e = tx.ExecContext(ctx, `UPDATE model_pool_probes SET valid_until=0,next_at=0,fail_count=0,tested_at=0,status='pending',endpoint='' WHERE `+tokenWhere, id); e != nil {
			return e
		}
		// Catalog availability belongs to the previous endpoint as well: force a
		// fresh read instead of admitting a model row that may not exist there.
		if _, e = tx.ExecContext(ctx, `UPDATE token_models SET available=0 WHERE `+tokenWhere, id); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `DELETE FROM model_pool_first_attempts WHERE `+tokenWhere, id); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE model_pool_config SET catalog_version=catalog_version+1,next_refresh=0,lease_until=0,backoff_until=0 WHERE `+tokenWhere, id); e != nil {
			return e
		}
		// A key backoff or a provider gate is a consequence of the old address, not
		// of the new one: leaving them in place kept a repaired site unprobed for the
		// whole 15–60 minute backoff window even though the cause was gone.
		if _, e = tx.ExecContext(ctx, `DELETE FROM model_pool_account_backoffs WHERE account_id IN (SELECT id FROM accounts WHERE site_id=?)`, id); e != nil {
			return e
		}
		if origin := PoolOrigin(base); origin != "" {
			if _, e = tx.ExecContext(ctx, `DELETE FROM model_pool_gates WHERE origin=?`, origin); e != nil {
				return e
			}
		}
		if origin := PoolOrigin(old); origin != "" && origin != PoolOrigin(base) {
			if _, e = tx.ExecContext(ctx, `DELETE FROM model_pool_gates WHERE origin=?`, origin); e != nil {
				return e
			}
		}
		// The first-discovery lane belongs to the previous endpoint too, but an
		// explicitly skipped key must not be revived by an unrelated edit.
		if _, e = tx.ExecContext(ctx, `UPDATE model_pool_first_queue SET status='pending',catalog_done=0,catalog_attempts=0,probe_requests=0,next_at=0,expires_at=MAX(expires_at,?) WHERE status<>'skipped' AND `+tokenWhere, time.Now().Add(24*time.Hour).Unix(), id); e != nil {
			return e
		}
		// Retire candidates whose evidence just became void, without waiting for
		// the next maintenance tick.
		if e = reconcileModelPools(ctx, tx, time.Now()); e != nil {
			return e
		}
	}
	return tx.Commit()
}
