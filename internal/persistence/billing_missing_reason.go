package persistence

// An attempt that never received an HTTP response (timeout, reset, caller gone)
// stores no correlation ID, and rows written before the two causes were
// separated all carry "upstream_client_request_id_missing". That label sends
// operators to look for a provider-side header problem, so the historical rows
// whose attempt has httpStatus=0 are relabelled once. Rows that were answered
// keep the original code: there the header really was absent.
func (s *Store) migrateBillingMissingReason() error {
	if _, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations(name TEXT PRIMARY KEY)`); err != nil {
		return err
	}
	var applied int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='billing_response_missing_v1'`).Scan(&applied); err != nil {
		return err
	}
	if applied != 0 {
		return nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`UPDATE billing_pending SET billing=json_set(billing,'$.reconcileError','upstream_response_missing')
 WHERE status='unmatchable' AND json_extract(billing,'$.reconcileError')='upstream_client_request_id_missing'
 AND EXISTS(SELECT 1 FROM proxy_attempts a WHERE a.request_id=billing_pending.request_id AND a.sequence=billing_pending.sequence
  AND CAST(json_extract(a.data,'$.httpStatus') AS INTEGER)=0)`); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('billing_response_missing_v1')`); err != nil {
		return err
	}
	return tx.Commit()
}
