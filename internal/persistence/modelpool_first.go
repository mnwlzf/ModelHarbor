package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"modelharbor/internal/domain"
)

// FirstPoolTokens lists only explicitly queued new imports, never historical keys.
// Deferred/disabled sources remain queued for at most 24 hours, so a permanently
// blocked first check cannot prevent normal maintenance indefinitely.
func (s *Store) FirstPoolTokens(ctx context.Context, now time.Time) ([]int64, error) {
	if _, err := s.DB.ExecContext(ctx, `UPDATE model_pool_first_queue SET status='expired' WHERE status='pending' AND expires_at<=?`, now.Unix()); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT q.token_id FROM model_pool_first_queue q JOIN model_pool_config p ON p.token_id=q.token_id JOIN account_tokens t ON t.id=q.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE q.status='pending' AND q.expires_at>? AND q.next_at<=? AND q.credential=t.credential AND t.credential<>'' AND s.enabled=1 AND a.enabled=1 AND t.enabled=1 AND json_extract(p.config,'$.enabled')=1 ORDER BY COALESCE((SELECT MAX(v.id) FROM model_pool_visits v WHERE v.token_id=q.token_id AND v.kind IN ('first_catalog','first_probe')),0),q.token_id LIMIT 1000`, now.Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ReserveFirstPoolWork shares the normal token lease/visit fence, but has its
// own origin gate and lifetime budget. A model/protocol is attempted at most
// once even if a process dies after sending the request and before committing.
func (s *Store) ReserveFirstPoolWork(ctx context.Context, token int64, origin string, now time.Time) (PoolWork, bool, error) {
	w := PoolWork{TokenID: token, Origin: origin, First: true, Tier: TierBootstrap}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return w, false, err
	}
	defer tx.Rollback()
	var raw, credential, status string
	var next, expires, lease int64
	var catalogDone, attempts, requests int
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT p.version,p.catalog_version,p.config,p.lease_until,t.credential,s.enabled AND a.enabled AND t.enabled,q.credential,q.status,q.next_at,q.expires_at,q.catalog_done,q.catalog_attempts,q.probe_requests FROM model_pool_first_queue q JOIN model_pool_config p ON p.token_id=q.token_id JOIN account_tokens t ON t.id=q.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id WHERE q.token_id=?`, token).Scan(&w.Version, &w.CatalogVersion, &raw, &lease, &w.SealedKey, &active, &credential, &status, &next, &expires, &catalogDone, &attempts, &requests)
	if errors.Is(err, sql.ErrNoRows) {
		return w, false, nil
	}
	if err != nil {
		return w, false, err
	}
	if err = json.Unmarshal([]byte(raw), &w.Config); err != nil {
		return w, false, err
	}
	if status != "pending" || expires <= now.Unix() || credential != w.SealedKey || w.SealedKey == "" || !active || !w.Config.Enabled || lease > now.Unix() || next > now.Unix() {
		return w, false, nil
	}
	if reason, e := upstreamStatusReason(ctx, tx, token, now); e != nil {
		return w, false, e
	} else if reason != "" {
		return w, false, nil
	}
	var gate, originLease int64
	err = tx.QueryRowContext(ctx, `SELECT next_at,lease_until FROM model_pool_first_gates WHERE origin=?`, origin).Scan(&gate, &originLease)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return w, false, err
	}
	if gate > now.Unix() || originLease > now.Unix() {
		return w, false, nil
	}
	// The first-discovery lane shares the site's hourly visit budget with normal
	// maintenance; without this a single key could fire thousands of paid probes.
	var hourly int
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE origin=? AND at>=? AND kind IN ('catalog','probe','recovery','first_catalog','first_probe')`, origin, now.Add(-time.Hour).Unix()).Scan(&hourly); err != nil {
		return w, false, err
	}
	if hourly >= 30 {
		return w, false, nil
	}
	finish := func() (PoolWork, bool, error) {
		_, e := tx.ExecContext(ctx, `UPDATE model_pool_first_queue SET status='done' WHERE token_id=?`, token)
		if e != nil {
			return w, false, e
		}
		return w, false, tx.Commit()
	}
	// A temporarily expired billing confirmation is renewable by the next
	// management sync; ending the one-time queue here would silently drop the
	// key's only paid discovery pass.
	deferPaid := func() (PoolWork, bool, error) {
		if _, e := tx.ExecContext(ctx, `UPDATE model_pool_first_queue SET next_at=? WHERE token_id=?`, now.Add(15*time.Minute).Unix(), token); e != nil {
			return w, false, e
		}
		return w, false, tx.Commit()
	}
	kind := "first_catalog"
	if catalogDone != 0 {
		if !w.Config.AutoProbe || requests >= domain.MaxTokenModels*4 {
			return finish()
		}
		var billing string
		err = tx.QueryRowContext(ctx, `SELECT settings FROM token_gateway_settings WHERE token_id=?`, token).Scan(&billing)
		if errors.Is(err, sql.ErrNoRows) {
			return finish()
		}
		if err != nil {
			return w, false, err
		}
		var settings domain.TokenGatewaySettings
		if err = json.Unmarshal([]byte(billing), &settings); err != nil {
			return w, false, err
		}
		until, e := time.Parse(time.RFC3339, settings.ValidUntil)
		if e != nil || !now.Before(until) {
			// A balance key whose confirmation lapsed can still be renewed by the
			// next sync; defer instead of burning its only first-check pass.
			if settings.BillingMode == "balance" {
				return deferPaid()
			}
			return finish()
		}
		if settings.BillingMode != "balance" {
			return finish()
		}
		// Paid first-discovery probes share the normal per-key daily budget;
		// otherwise the first lane could double the configured spend cap.
		var usedToday int
		if e = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(request_count),0) FROM model_pool_visits WHERE token_id=? AND kind IN ('probe','first_probe','recovery') AND at>=?`, token, now.UTC().Truncate(24*time.Hour).Unix()).Scan(&usedToday); e != nil {
			return w, false, e
		}
		if usedToday+1 > w.Config.ProbeDailyLimit {
			return finish()
		}
		rows, e := tx.QueryContext(ctx, `SELECT p.model,p.protocol FROM model_pool_probes p JOIN token_models m ON m.token_id=p.token_id AND m.name=p.model WHERE p.token_id=? AND p.tested_at=0 AND m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND NOT EXISTS(SELECT 1 FROM model_pool_first_attempts f WHERE f.token_id=p.token_id AND f.model=p.model AND f.protocol=p.protocol) ORDER BY p.model,p.protocol`, token)
		if e != nil {
			return w, false, e
		}
		for rows.Next() {
			var model, protocol string
			if e = rows.Scan(&model, &protocol); e != nil {
				rows.Close()
				return w, false, e
			}
			if slices.Contains(w.Config.Protocols, protocol) {
				if skip, _ := ProbeModelExcluded(model); skip {
					continue
				}
				w.Model, w.Protocol = model, protocol
				break
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return w, false, e
		}
		if w.Model == "" {
			return finish()
		}
		if _, blocked, e := recoveryScopes(ctx, tx, w, now); e != nil {
			return w, false, e
		} else if blocked {
			return w, false, nil
		}
		kind = "first_probe"
		if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_first_attempts(token_id,model,protocol) VALUES(?,?,?)`, token, w.Model, w.Protocol); err != nil {
			return w, false, err
		}
		// A crashed first worker must not hand its just-attempted pair straight
		// to normal maintenance when the queue drains after lease expiry.
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probes SET next_at=MAX(next_at,?),credential=? WHERE token_id=? AND model=? AND protocol=?`, now.Add(30*time.Minute).Unix(), w.SealedKey, token, w.Model, w.Protocol); err != nil {
			return w, false, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_first_queue SET probe_requests=probe_requests+1 WHERE token_id=?`, token); err != nil {
			return w, false, err
		}
	} else {
		if attempts >= 3 {
			return finish()
		}
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_first_queue SET catalog_attempts=catalog_attempts+1 WHERE token_id=?`, token); err != nil {
			return w, false, err
		}
	}
	w.ProtocolSnapshot, err = protocolSnapshot(ctx, tx, token)
	if err != nil {
		return w, false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO model_pool_visits(token_id,origin,at,kind,request_count) VALUES(?,?,?,?,1)`, token, origin, now.Unix(), kind)
	if err != nil {
		return w, false, err
	}
	w.VisitID, err = res.LastInsertId()
	if err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=?,lease_visit=? WHERE token_id=?`, now.Add(5*time.Minute).Unix(), w.VisitID, token); err != nil {
		return w, false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO model_pool_first_gates(origin,next_at,lease_until,lease_visit) VALUES(?,?,?,?) ON CONFLICT(origin) DO UPDATE SET next_at=excluded.next_at,lease_until=excluded.lease_until,lease_visit=excluded.lease_visit`, origin, now.Add(time.Second).Unix(), now.Add(5*time.Minute).Unix(), w.VisitID); err != nil {
		return w, false, err
	}
	return w, true, tx.Commit()
}

func releaseFirstOrigin(ctx context.Context, tx *sql.Tx, w PoolWork) error {
	if !w.First {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE model_pool_first_gates SET lease_until=0 WHERE origin=? AND lease_visit=?`, w.Origin, w.VisitID)
	return err
}

// SkipFirstPoolWork ends this one-time queue for a changed/disabled source or
// unreadable credential. The visit fence prevents releasing a newer worker.
func (s *Store) SkipFirstPoolWork(ctx context.Context, w PoolWork, now time.Time) error {
	if !w.First {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_first_queue SET status='done' WHERE token_id=? AND status='pending' AND EXISTS(SELECT 1 FROM model_pool_config p WHERE p.token_id=? AND p.lease_visit=?)`, w.TokenID, w.TokenID, w.VisitID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0 WHERE token_id=? AND lease_visit=?`, w.TokenID, w.VisitID); err != nil {
		return err
	}
	if err = releaseFirstOrigin(ctx, tx, w); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) firstPoolWorkFailed(ctx context.Context, w PoolWork, code string, now time.Time, delays ...time.Duration) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = poolCurrent(ctx, tx, w); errors.Is(err, ErrRouteConflict) || errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	delay := 5 * time.Second
	if w.Model == "" {
		var attempts int
		if err = tx.QueryRowContext(ctx, `SELECT catalog_attempts FROM model_pool_first_queue WHERE token_id=?`, w.TokenID).Scan(&attempts); err != nil {
			return err
		}
		if attempts > 1 {
			delay = 10 * time.Second
		}
		if attempts > 2 {
			delay = 20 * time.Second
		}
	}
	for _, d := range delays {
		if d > delay {
			delay = d
		}
	}
	if delay > time.Hour {
		delay = time.Hour
	}
	if w.Model == "" {
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_first_queue SET next_at=?,status=CASE WHEN catalog_attempts>=3 THEN 'done' ELSE status END WHERE token_id=?`, now.Add(delay).Unix(), w.TokenID); err != nil {
			return err
		}
	} else {
		// Transport/endpoint failure still consumes this pair's single attempt.
		snapshot, snapErr := protocolSnapshot(ctx, tx, w.TokenID)
		if snapErr != nil {
			return snapErr
		}
		endpoint := w.ProtocolSnapshot.Endpoint
		if endpoint == "" {
			endpoint = snapshot.Endpoint
		}
		if _, err = tx.ExecContext(ctx, `UPDATE model_pool_probes SET status='failed',tested_at=?,next_at=?,fail_count=fail_count+1,error_code=?,credential=?,endpoint=? WHERE token_id=? AND model=? AND protocol=? AND tested_at=0`, now.Unix(), now.Add(30*time.Minute).Unix(), code, w.SealedKey, endpoint, w.TokenID, w.Model, w.Protocol); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_config SET lease_until=0,last_error=? WHERE token_id=?`, code, w.TokenID); err != nil {
		return err
	}
	// Server cooldowns apply across all first-check keys on this origin, not
	// just the failing token, while remaining separate from normal quotas.
	if _, err = tx.ExecContext(ctx, `UPDATE model_pool_first_gates SET next_at=MAX(next_at,?) WHERE origin=? AND lease_visit=?`, now.Add(delay).Unix(), w.Origin, w.VisitID); err != nil {
		return err
	}
	if err = releaseFirstOrigin(ctx, tx, w); err != nil {
		return err
	}
	return tx.Commit()
}
