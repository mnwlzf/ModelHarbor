package persistence

import (
	"context"
	"fmt"
	"modelharbor/internal/logsync"
)

func (s *Store) CreateSyncJob(ctx context.Context, id, scope string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sync_jobs(id,scope) VALUES(?,?)`, id, scope)
	return err
}

func (s *Store) Load(ctx context.Context, id string) (logsync.Job, error) {
	var j logsync.Job
	err := s.DB.QueryRowContext(ctx, `SELECT id,scope,cursor,status,pages,read_count,inserted_count,error_code FROM sync_jobs WHERE id=?`, id).Scan(&j.ID, &j.Scope, &j.Cursor, &j.Status, &j.Pages, &j.Read, &j.Inserted, &j.ErrorCode)
	return j, err
}

func (s *Store) Seen(ctx context.Context, id, cursor string) (bool, error) {
	var count int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_seen_cursors WHERE job_id=? AND cursor=?`, id, cursor).Scan(&count)
	return count > 0, err
}

func (s *Store) Commit(ctx context.Context, j logsync.Job, previous string, page logsync.Page) (logsync.Job, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return j, err
	}
	defer tx.Rollback()
	status := "running"
	if page.Complete {
		status = "complete"
	}
	// Optimistic checkpoint comparison prevents two workers advancing one job.
	r, err := tx.ExecContext(ctx, `UPDATE sync_jobs SET cursor=?,status=?,pages=pages+1,read_count=read_count+?,error_code='',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=? AND cursor=? AND pages=? AND status<>'complete'`, page.NextCursor, status, len(page.Records), j.ID, previous, j.Pages)
	if err != nil {
		return j, err
	}
	n, _ := r.RowsAffected()
	if n != 1 {
		return j, fmt.Errorf("sync checkpoint conflict")
	}
	inserted := 0
	for _, v := range page.Records {
		// Stable external ID is scoped to the upstream account, not the job.
		r, err = tx.ExecContext(ctx, `INSERT INTO upstream_call_logs(scope,external_id,occurred_at,model,input_tokens,output_tokens) VALUES(?,?,?,?,?,?) ON CONFLICT(scope,external_id) DO NOTHING`, j.Scope, v.ID, v.OccurredAt, v.Model, v.InputTokens, v.OutputTokens)
		if err != nil {
			return j, err
		}
		n, _ = r.RowsAffected()
		inserted += int(n)
		if n == 0 {
			_, err = tx.ExecContext(ctx, `UPDATE upstream_call_logs SET occurred_at=?,model=?,input_tokens=?,output_tokens=? WHERE scope=? AND external_id=?`, v.OccurredAt, v.Model, v.InputTokens, v.OutputTokens, j.Scope, v.ID)
			if err != nil {
				return j, err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO sync_seen_cursors(job_id,cursor) VALUES(?,?)`, j.ID, previous); err != nil {
		return j, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sync_jobs SET inserted_count=inserted_count+? WHERE id=?`, inserted, j.ID); err != nil {
		return j, err
	}
	if err = tx.Commit(); err != nil {
		return j, err
	}
	return s.Load(ctx, j.ID)
}

func (s *Store) Fail(ctx context.Context, id, code string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sync_jobs SET status='partial',error_code=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=? AND status<>'complete'`, code, id)
	return err
}

func (s *Store) SyncJobs(ctx context.Context) ([]logsync.Job, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,scope,status,pages,read_count,inserted_count,error_code FROM sync_jobs ORDER BY updated_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []logsync.Job{}
	for rows.Next() {
		var j logsync.Job
		if err = rows.Scan(&j.ID, &j.Scope, &j.Status, &j.Pages, &j.Read, &j.Inserted, &j.ErrorCode); err != nil {
			return nil, err
		}
		items = append(items, j)
	}
	return items, rows.Err()
}

var _ logsync.Repository = (*Store)(nil)
