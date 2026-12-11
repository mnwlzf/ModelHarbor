package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"modelharbor/internal/bizclock"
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

type BillingTaskProgress struct {
	CheckpointTime  int64
	HeadTime        int64
	TailTime        int64
	Page            int    `json:"page"`
	PageSize        int    `json:"pageSize"`
	Total           int    `json:"total"`
	CompletedRounds int    `json:"completedRounds"`
	CheckpointID    int64  `json:"checkpointId"`
	HeadID          int64  `json:"headId"`
	TailID          int64  `json:"tailId"`
	NextAt          string `json:"nextAt"`
	Status          string `json:"status"`
	LastError       string `json:"lastError"`
	PendingCount    int    `json:"pendingCount"`
	MatchedCount    int    `json:"matchedCount"`
}

func (s *Store) BillingTaskProgress(ctx context.Context, account int64, model, day string) (BillingTaskProgress, error) {
	var v BillingTaskProgress
	var next, active int64
	err := s.DB.QueryRowContext(ctx, `SELECT t.page,t.page_size,t.total,t.scan_count,t.checkpoint_id,t.head_id,t.tail_id,t.next_at,t.active_until,t.last_error,t.checkpoint_time,t.head_time,t.tail_time,
(SELECT COUNT(*) FROM billing_pending p WHERE p.account_id=t.account_id AND p.model=t.model AND p.day=t.day AND p.status='pending'),
(SELECT COUNT(*) FROM billing_pending p WHERE p.account_id=t.account_id AND p.model=t.model AND p.day=t.day AND p.status='matched')
FROM billing_tasks t WHERE t.account_id=? AND t.model=? AND t.day=?`, account, model, day).Scan(&v.Page, &v.PageSize, &v.Total, &v.CompletedRounds, &v.CheckpointID, &v.HeadID, &v.TailID, &next, &active, &v.LastError, &v.CheckpointTime, &v.HeadTime, &v.TailTime, &v.PendingCount, &v.MatchedCount)
	if err != nil {
		return v, err
	}
	if next > 0 {
		v.NextAt = bizclock.StampNano(time.Unix(next, 0))
	}
	v.Status = "waiting"
	if active <= time.Now().Unix() {
		v.Status = "inactive"
	}
	if v.Page > 1 || v.HeadID > 0 {
		v.Status = "scanning"
	}
	if v.LastError != "" {
		v.Status = "retrying"
	}
	if v.LastError == "checkpoint_missing" {
		v.Status = "boundary_missing"
	}
	return v, nil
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
			return bizclock.StampNano(time.Unix(0, n))
		}
		return bizclock.Stamp(time.Unix(n, 0))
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
