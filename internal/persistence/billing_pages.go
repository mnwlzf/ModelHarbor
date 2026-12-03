package persistence

// migrateSmallBillingPages changes pagination geometry, never visit budgets or
// cooldowns. A module marker keeps repeated startup from resetting progress.
func (s *Store) migrateSmallBillingPages() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied int
	if err = tx.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE name='billing_small_pages_v1'").Scan(&applied); err != nil {
		return err
	}
	if applied != 0 {
		return nil
	}
	// Include all accounts so older database DEFAULT 200 cannot reappear later.
	for _, q := range []string{
		`INSERT INTO billing_options(account_id,page_size) SELECT id,20 FROM accounts WHERE true ON CONFLICT DO NOTHING`,
		`UPDATE billing_options SET page_size=20 WHERE page_size NOT IN (20,50,100)`,
		`UPDATE billing_tasks SET page_size=20,page=1,total=-1,highest_id=0 WHERE page_size NOT IN (20,50,100)`,
		`INSERT INTO schema_migrations(name) VALUES('billing_small_pages_v1')`,
	} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}
