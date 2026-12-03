package persistence

import "fmt"

// Schema modules collided on user_version in historical parallel branches.
// Presence/columns, rather than that ambiguous number, are authoritative.
func (s *Store) tableExists(name string) (bool, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n != 0, err
}
func (s *Store) columnExists(table, column string) (bool, error) {
	rows, err := s.DB.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var def any
		if err = rows.Scan(&cid, &name, &typ, &notnull, &def, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}
func (s *Store) requireColumns(table string, definitions map[string]string) error {
	for column, definition := range definitions {
		exists, err := s.columnExists(table, column)
		if err != nil {
			return err
		}
		if !exists {
			if _, err = s.DB.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition)); err != nil {
				return err
			}
		}
	}
	return nil
}
