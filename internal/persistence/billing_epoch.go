package persistence

import "database/sql"

func (s *Store) migrateAccountEpoch() error {
	if err := s.requireColumns("accounts", map[string]string{"management_epoch": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	if err := s.requireColumns("billing_pending", map[string]string{"account_epoch": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	return s.migrateBillingMatchEpoch()
}

// Preserve old matched charges while giving a replacement management identity
// an independent external-log ID namespace.
func (s *Store) migrateBillingMatchEpoch() error {
	rows, err := s.DB.Query(`PRAGMA table_info(billing_matches)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var index, required, key int
		var name, typ string
		var def sql.NullString
		if err = rows.Scan(&index, &name, &typ, &required, &def, &key); err != nil {
			rows.Close()
			return err
		}
		if name == "account_epoch" {
			found = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if found {
		return nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`ALTER TABLE billing_matches RENAME TO billing_matches_legacy_epoch`,
		`CREATE TABLE billing_matches(account_id INTEGER NOT NULL,account_epoch INTEGER NOT NULL DEFAULT 0,external_id INTEGER NOT NULL,request_id TEXT NOT NULL,sequence INTEGER NOT NULL,PRIMARY KEY(account_id,account_epoch,external_id),UNIQUE(request_id,sequence))`,
		`INSERT INTO billing_matches(account_id,external_id,request_id,sequence) SELECT account_id,external_id,request_id,sequence FROM billing_matches_legacy_epoch`,
		`DROP TABLE billing_matches_legacy_epoch`,
	} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}
