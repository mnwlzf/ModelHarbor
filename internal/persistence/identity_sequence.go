package persistence

import (
	"context"
	"database/sql"
	"fmt"
)

// Persistent high-water marks prevent deleted identities from being reused by
// SQLite ROWID allocation, including after restart and after deleting all rows.
func (s *Store) migrateIdentitySequences() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS identity_sequences(name TEXT PRIMARY KEY,value INTEGER NOT NULL)`); err != nil {
		return err
	}
	for _, table := range []string{"sites", "accounts", "account_tokens", "route_channels"} {
		if _, err = tx.Exec(`INSERT INTO identity_sequences(name,value) SELECT ?,COALESCE(MAX(id),0) FROM `+table+` WHERE true ON CONFLICT(name) DO UPDATE SET value=MAX(value,excluded.value)`, table); err != nil {
			return err
		}
		// Also account for direct SQL imports/maintenance outside creation helpers.
		if _, err = tx.Exec(fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS %s_identity_watermark AFTER INSERT ON %s BEGIN UPDATE identity_sequences SET value=MAX(value,NEW.id) WHERE name='%s'; END`, table, table, table)); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`UPDATE identity_sequences SET value=MAX(value,COALESCE((SELECT MAX(account_id) FROM billing_pending),0),COALESCE((SELECT MAX(account_id) FROM billing_matches),0),COALESCE((SELECT MAX(account_id) FROM billing_reads),0),COALESCE((SELECT MAX(json_extract(data,'$.accountId')) FROM proxy_attempts),0)) WHERE name='accounts'`,
		`UPDATE identity_sequences SET value=MAX(value,COALESCE((SELECT MAX(site_id) FROM billing_pending),0),COALESCE((SELECT MAX(json_extract(data,'$.siteId')) FROM proxy_attempts),0)) WHERE name='sites'`,
		`UPDATE identity_sequences SET value=MAX(value,COALESCE((SELECT MAX(token_id) FROM proxy_attempts),0)) WHERE name='account_tokens'`,
		`UPDATE identity_sequences SET value=MAX(value,COALESCE((SELECT MAX(channel_id) FROM proxy_attempts),0)) WHERE name='route_channels'`,
	} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	for _, entry := range []struct{ table, scope, policy string }{{"sites", "site", "siteIds"}, {"accounts", "account", "accountIds"}, {"account_tokens", "token", "tokenIds"}, {"route_channels", "channel", ""}} {
		if _, err = tx.Exec(`UPDATE identity_sequences SET value=MAX(value,COALESCE((SELECT MAX(CAST(substr(scope,instr(scope,':')+1) AS INTEGER)) FROM gateway_cooldowns WHERE scope LIKE ?),0)) WHERE name=?`, entry.scope+":%", entry.table); err != nil {
			return err
		}
		if entry.policy != "" {
			if _, err = tx.Exec(`UPDATE identity_sequences SET value=MAX(value,COALESCE((SELECT MAX(CAST(j.value AS INTEGER)) FROM downstream_keys d,json_each(d.policy,?) j),0)) WHERE name=?`, "$."+entry.policy, entry.table); err != nil {
				return err
			}
		}
	}
	if _, err = tx.Exec(`UPDATE identity_sequences SET value=MAX(value,COALESCE((SELECT MAX(channel_id) FROM gateway_cooldown_resets),0)) WHERE name='route_channels'`); err != nil {
		return err
	}
	return tx.Commit()
}

func nextIdentity(ctx context.Context, tx *sql.Tx, table string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `UPDATE identity_sequences SET value=value+1 WHERE name=? AND value<9223372036854775807 RETURNING value`, table).Scan(&id)
	return id, err
}
