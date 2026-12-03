package persistence

// A bounded latest-page probe finds recent requests without making small pages
// walk the entire day's history first. Ascending coverage remains independent.
func (s *Store) migrateRecentBillingProbe() error {
	if err := s.requireColumns("billing_tasks", map[string]string{"recent": "INTEGER NOT NULL DEFAULT 1"}); err != nil {
		return err
	}
	return nil
}
