package persistence

import (
	"encoding/json"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
)

// Schema 6 discards v5's incorrect use of X-Request-ID as a Sub2API bill ID.
// Ledger evidence, budget reservations and collection gates are preserved.
func (s *Store) migrateSub2APICorrelation() error {
	if _, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations(name TEXT PRIMARY KEY)`); err != nil {
		return err
	}
	var applied int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='sub2api_client_correlation_v1'`).Scan(&applied); err != nil {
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
	rows, err := tx.Query("SELECT p.request_id,p.sequence,a.data,p.status,p.billing FROM billing_pending p JOIN proxy_attempts a ON a.request_id=p.request_id AND a.sequence=p.sequence")
	if err != nil {
		return err
	}
	type item struct {
		id          string
		seq         int
		a           domain.ProxyAttempt
		status, raw string
	}
	items := []item{}
	for rows.Next() {
		var v item
		var raw string
		if err = rows.Scan(&v.id, &v.seq, &raw, &v.status, &v.raw); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal([]byte(raw), &v.a); err != nil {
			rows.Close()
			return err
		}
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, v := range items {
		if v.status == "not_applicable" {
			continue
		}
		correctID := domain.Sub2APIBillingRequestID(v.a.UpstreamClientRequestID)
		var previous domain.UpstreamBilling
		if err = json.Unmarshal([]byte(v.raw), &previous); err != nil {
			return err
		}
		if correctID != "" && previous.RequestID == correctID {
			continue
		}
		b := domain.UpstreamBilling{Status: "pending", Source: "sub2api_usage_log", RequestID: correctID}
		if correctID == "" {
			b.Status = "unmatchable"
			b.ReconcileError = "upstream_client_request_id_missing"
		} else if start, e := time.Parse(time.RFC3339Nano, v.a.StartedAt); e == nil && now.Sub(start) > 7*24*time.Hour {
			b.Status = "expired"
			b.ReconcileError = "reconciliation_window_expired"
		}
		raw, err := json.Marshal(b)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM billing_matches WHERE request_id=? AND sequence=?", v.id, v.seq); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE billing_pending SET upstream_id=?,status=?,billing=? WHERE request_id=? AND sequence=?", correctID, b.Status, string(raw), v.id, v.seq); err != nil {
			return err
		}
		if b.Status == "pending" {
			// Re-scan corrected scopes without resetting origin/account protection.
			if _, err = tx.Exec(`INSERT INTO billing_tasks(account_id,model,day,next_at,page_size)
 SELECT account_id,model,day,?,COALESCE((SELECT page_size FROM billing_options o WHERE o.account_id=p.account_id),20)
 FROM billing_pending p WHERE request_id=? AND sequence=?
 ON CONFLICT(account_id,model,day) DO UPDATE SET page=1,total=-1,highest_id=0,next_at=MAX(billing_tasks.next_at,excluded.next_at)`, now.Add(90*time.Second).Unix(), v.id, v.seq); err != nil {
				return err
			}
			if end, e := time.Parse(time.RFC3339Nano, v.a.FinishedAt); e == nil {
				if _, err = tx.Exec(`INSERT INTO billing_tasks(account_id,model,day,next_at,page_size)
 SELECT account_id,model,?, ?,COALESCE((SELECT page_size FROM billing_options o WHERE o.account_id=p.account_id),20)
 FROM billing_pending p WHERE request_id=? AND sequence=? AND day<>?
 ON CONFLICT(account_id,model,day) DO UPDATE SET page=1,total=-1,highest_id=0,next_at=MAX(billing_tasks.next_at,excluded.next_at)`, bizclock.DayKey(end), now.Add(90*time.Second).Unix(), v.id, v.seq, bizclock.DayKey(end)); err != nil {
					return err
				}
			}
		}
	}
	if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('sub2api_client_correlation_v1')`); err != nil {
		return err
	}
	return tx.Commit()
}
