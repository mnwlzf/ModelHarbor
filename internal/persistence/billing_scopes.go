package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type BillingScope struct {
	Model           string `json:"model"`
	Day             string `json:"day"`
	Page            int    `json:"page"`
	PageSize        int    `json:"pageSize"`
	Total           int    `json:"total"`
	CompletedRounds int    `json:"completedRounds"`
	CheckpointAt    string `json:"checkpointAt"`
	CheckpointID    int64  `json:"checkpointId"`
	HeadAt          string `json:"headAt"`
	HeadID          int64  `json:"headId"`
	TailAt          string `json:"tailAt"`
	TailID          int64  `json:"tailId"`
	NextAt          string `json:"nextAt"`
	LastAt          string `json:"lastAt"`
	Status          string `json:"status"`
	LastError       string `json:"lastError"`
}

type BillingScopePage struct {
	Items    []BillingScope `json:"items"`
	Total    int            `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
}

func (s *Store) BillingScopes(ctx context.Context, account int64, page, size int) (BillingScopePage, error) {
	v := BillingScopePage{Items: []BillingScope{}, Page: page, PageSize: size}
	if page < 1 || page > 1000000 || size < 1 || size > 100 {
		return v, fmt.Errorf("invalid pagination")
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return v, err
	}
	defer tx.Rollback()
	var exists int
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id=?`, account).Scan(&exists); err != nil {
		return v, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM billing_tasks WHERE account_id=?`, account).Scan(&v.Total); err != nil {
		return v, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT model,day,page,page_size,total,scan_count,checkpoint_time,checkpoint_id,head_time,head_id,tail_time,tail_id,next_at,last_at,last_error,active_until FROM billing_tasks WHERE account_id=? ORDER BY CASE WHEN page>1 OR head_id>0 THEN 0 ELSE 1 END,day DESC,model LIMIT ? OFFSET ?`, account, size, (page-1)*size)
	if err != nil {
		return v, err
	}
	stamp := func(n int64, nano bool) string {
		if n == 0 {
			return ""
		}
		if nano {
			return time.Unix(0, n).UTC().Format(time.RFC3339Nano)
		}
		return time.Unix(n, 0).UTC().Format(time.RFC3339)
	}
	for rows.Next() {
		var item BillingScope
		var checkpoint, head, tail, next, last, active int64
		if err = rows.Scan(&item.Model, &item.Day, &item.Page, &item.PageSize, &item.Total, &item.CompletedRounds, &checkpoint, &item.CheckpointID, &head, &item.HeadID, &tail, &item.TailID, &next, &last, &item.LastError, &active); err != nil {
			rows.Close()
			return v, err
		}
		item.CheckpointAt, item.HeadAt, item.TailAt = stamp(checkpoint, true), stamp(head, true), stamp(tail, true)
		item.NextAt, item.LastAt = stamp(next, false), stamp(last, false)
		item.Status = "waiting"
		if active <= time.Now().Unix() {
			item.Status = "inactive"
		}
		if item.Page > 1 || item.HeadID > 0 {
			item.Status = "scanning"
		}
		if item.LastError != "" {
			item.Status = "retrying"
		}
		if item.LastError == "checkpoint_missing" {
			item.Status = "boundary_missing"
		}
		v.Items = append(v.Items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return v, err
	}
	return v, tx.Commit()
}
