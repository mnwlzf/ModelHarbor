package persistence

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"modelharbor/internal/domain"
)

// ----------------------------- 全局探测策略 -----------------------------

// GetProbeSettings 读取全局探测策略；从未保存过时返回默认值（FR-POOL-038/039）。
func (s *Store) GetProbeSettings(ctx context.Context) (domain.ProbeSettings, error) {
	out := domain.DefaultProbeSettings()
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT settings FROM probe_settings WHERE id=1`).Scan(&raw)
	if err == sql.ErrNoRows {
		return out, nil
	}
	if err != nil {
		return out, wrap("get probe settings", err)
	}
	if err := decodeJSON(raw, &out); err != nil {
		return domain.DefaultProbeSettings(), wrap("decode probe settings", err)
	}
	return out, nil
}

// PutProbeSettings 保存全局探测策略（单行 JSON，id 恒为 1）。
func (s *Store) PutProbeSettings(ctx context.Context, settings domain.ProbeSettings) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO probe_settings(id, settings, updated_at) VALUES(1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET settings=excluded.settings, updated_at=excluded.updated_at`,
		jsonString(settings), nowString())
	return wrap("put probe settings", err)
}

// ----------------------------- 首探独立队列 -----------------------------

// FirstQueueItem 是首探队列的一行（model_pool_first_queue）。
type FirstQueueItem struct {
	TokenID    int64
	Model      string
	Protocol   string
	Status     string
	Attempts   int
	NextAt     time.Time
	EnqueuedAt time.Time
	ExpiresAt  time.Time
	LastError  string
	TestedAt   *time.Time
}

// EnsureFirstProbe 为"从未验证"的组合建 pending 证据行（owner=first）并入队；
// 已有证据行时只补缺失的队列行（INSERT OR IGNORE，不覆盖证据、不重置退避）；
// 证据行是新建的（说明这对组合此前没有证据）时，队列行强制复位为 pending，
// 避免残留的 done/failed 行让新建的 pending 永远排不上。
func (s *Store) EnsureFirstProbe(ctx context.Context, tokenID int64, model, protocol string, now time.Time, ttl time.Duration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin ensure first probe", err)
	}
	defer tx.Rollback()

	var status, owner string
	scanErr := tx.QueryRowContext(ctx,
		`SELECT status, owner FROM model_pool_probes WHERE token_id=? AND model=? AND protocol=?`,
		tokenID, model, protocol).Scan(&status, &owner)
	created := false
	switch {
	case errors.Is(scanErr, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO model_pool_probes(token_id, model, protocol, status, owner)
			VALUES(?,?,?,?,?)`,
			tokenID, model, protocol, domain.ProbePending, domain.ProbeOwnerFirst); err != nil {
			return wrap("ensure first probe row", err)
		}
		created = true
	case scanErr != nil:
		return wrap("read probe row", scanErr)
	}

	if created {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO model_pool_first_queue(token_id, model, protocol, status, attempts, next_at, enqueued_at, expires_at)
			VALUES(?,?,?,?,0,?,?,?)
			ON CONFLICT(token_id, model, protocol) DO UPDATE SET
				status=excluded.status, attempts=0, next_at=excluded.next_at,
				enqueued_at=excluded.enqueued_at, expires_at=excluded.expires_at, last_error=NULL, tested_at=NULL`,
			tokenID, model, protocol, domain.FirstQueuePending,
			FormatTime(now), FormatTime(now), FormatTime(now.Add(ttl))); err != nil {
			return wrap("reset first queue row", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO model_pool_first_queue(token_id, model, protocol, status, attempts, next_at, enqueued_at, expires_at)
			VALUES(?,?,?,?,0,?,?,?)`,
			tokenID, model, protocol, domain.FirstQueuePending,
			FormatTime(now), FormatTime(now), FormatTime(now.Add(ttl))); err != nil {
			return wrap("ensure first queue row", err)
		}
	}
	return wrap("commit ensure first probe", tx.Commit())
}

// EnsureFirstQueueRow 入队（INSERT OR IGNORE）：已有行时保持原状。
func (s *Store) EnsureFirstQueueRow(ctx context.Context, tokenID int64, model, protocol string, now time.Time, ttl time.Duration) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO model_pool_first_queue(token_id, model, protocol, status, attempts, next_at, enqueued_at, expires_at)
		VALUES(?,?,?,?,0,?,?,?)`,
		tokenID, model, protocol, domain.FirstQueuePending,
		FormatTime(now), FormatTime(now), FormatTime(now.Add(ttl)))
	return wrap("ensure first queue row", err)
}

// RequeueExpiredFirstProbe 把已过期的队列行重新入队（重置尝试次数与有效期）；
// 非过期行不动，避免每轮 tick 重置退避。
func (s *Store) RequeueExpiredFirstProbe(ctx context.Context, tokenID int64, model, protocol string, now time.Time, ttl time.Duration) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_first_queue(token_id, model, protocol, status, attempts, next_at, enqueued_at, expires_at)
		VALUES(?,?,?,?,0,?,?,?)
		ON CONFLICT(token_id, model, protocol) DO UPDATE SET
			status=excluded.status, attempts=0, next_at=excluded.next_at,
			enqueued_at=excluded.enqueued_at, expires_at=excluded.expires_at, last_error=NULL
		WHERE model_pool_first_queue.status=?`,
		tokenID, model, protocol, domain.FirstQueuePending,
		FormatTime(now), FormatTime(now), FormatTime(now.Add(ttl)), domain.FirstQueueExpired)
	return wrap("requeue expired first probe", err)
}

// SaveFirstQueueItem 写回一条队列行（状态、尝试次数、下次时间、错误）。
func (s *Store) SaveFirstQueueItem(ctx context.Context, item FirstQueueItem) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_first_queue(token_id, model, protocol, status, attempts, next_at, enqueued_at, expires_at, last_error, tested_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(token_id, model, protocol) DO UPDATE SET
			status=excluded.status, attempts=excluded.attempts, next_at=excluded.next_at,
			expires_at=excluded.expires_at, last_error=excluded.last_error, tested_at=excluded.tested_at`,
		item.TokenID, item.Model, item.Protocol, item.Status, item.Attempts,
		FormatTime(item.NextAt), FormatTime(item.EnqueuedAt), FormatTime(item.ExpiresAt),
		nullString(item.LastError), nullTime(item.TestedAt))
	return wrap("save first queue item", err)
}

func (s *Store) ListFirstQueueByToken(ctx context.Context, tokenID int64) ([]FirstQueueItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT token_id, model, protocol, status, attempts, next_at, enqueued_at, expires_at, last_error, tested_at
		FROM model_pool_first_queue WHERE token_id=? ORDER BY model, protocol`, tokenID)
	if err != nil {
		return nil, wrap("list first queue", err)
	}
	defer rows.Close()
	var out []FirstQueueItem
	for rows.Next() {
		var (
			item                      FirstQueueItem
			next, enqueued, expires   string
			lastError, tested         sql.NullString
		)
		if err := rows.Scan(&item.TokenID, &item.Model, &item.Protocol, &item.Status, &item.Attempts,
			&next, &enqueued, &expires, &lastError, &tested); err != nil {
			return nil, wrap("scan first queue", err)
		}
		item.NextAt = parseTime(next)
		item.EnqueuedAt = parseTime(enqueued)
		item.ExpiresAt = parseTime(expires)
		item.LastError = lastError.String
		item.TestedAt = parseTimePtr(tested)
		out = append(out, item)
	}
	return out, wrap("list first queue", rows.Err())
}

func (s *Store) DeleteFirstQueueByToken(ctx context.Context, tokenID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM model_pool_first_queue WHERE token_id=?`, tokenID)
	return wrap("delete first queue", err)
}

// SetProbeOwner 改调度归属；首探给出结论后把证据行交回主动探测（FR-POOL-038）。
func (s *Store) SetProbeOwner(ctx context.Context, tokenID int64, model, protocol, owner string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE model_pool_probes SET owner=? WHERE token_id=? AND model=? AND protocol=?`,
		owner, tokenID, model, protocol)
	return wrap("set probe owner", err)
}

// AdoptPendingProbe 把旧的 pending 行（owner=active）收养进首探队列；非 pending 行不动。
func (s *Store) AdoptPendingProbe(ctx context.Context, tokenID int64, model, protocol string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE model_pool_probes SET owner=?
		WHERE token_id=? AND model=? AND protocol=? AND status=? AND owner<>?`,
		domain.ProbeOwnerFirst, tokenID, model, protocol, domain.ProbePending, domain.ProbeOwnerFirst)
	return wrap("adopt pending probe", err)
}

// ----------------------------- 首探自己的预算与租约 -----------------------------

func (s *Store) AddFirstRead(ctx context.Context, origin, kind string, at time.Time, count int) error {
	if count <= 0 {
		count = 1
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO model_pool_first_reads(origin, at, kind, request_count) VALUES(?,?,?,?)`,
		origin, FormatTime(at), kind, count)
	return wrap("add first read", err)
}

func (s *Store) CountFirstReads(ctx context.Context, origin, kind string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(request_count),0) FROM model_pool_first_reads WHERE origin=? AND kind=? AND at >= ?`,
		origin, kind, FormatTime(since)).Scan(&n)
	return n, wrap("count first reads", err)
}

// AcquireFirstLease 保证同一 Key 在任一时刻只有一个首探在跑（独立于主动探测的租约）。
func (s *Store) AcquireFirstLease(ctx context.Context, tokenID int64, until time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO model_pool_first_leases(token_id, until) VALUES(?,?)
		ON CONFLICT(token_id) DO UPDATE SET until=excluded.until
		WHERE model_pool_first_leases.until < ?`,
		tokenID, FormatTime(until), nowString())
	if err != nil {
		return false, wrap("acquire first lease", err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrap("acquire first lease", err)
}

func (s *Store) ReleaseFirstLease(ctx context.Context, tokenID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM model_pool_first_leases WHERE token_id=?`, tokenID)
	return wrap("release first lease", err)
}
