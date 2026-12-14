package persistence

import (
	"context"
	"database/sql"
	"time"

	"modelharbor/internal/domain"
)

// ----------------------------- 分发 Key -----------------------------

func (s *Store) CreateKey(ctx context.Context, policy domain.KeyPolicy, keyHash, secretCipher string) (domain.KeyPolicy, error) {
	policy.Version = 1
	policy.Revoked = false
	policy.ID = 0
	policy.CreatedAt = time.Now()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO downstream_keys(key_hash, policy, secret, created_at) VALUES(?,?,?,?)`,
		keyHash, jsonString(policy), secretCipher, FormatTime(policy.CreatedAt))
	if err != nil {
		return policy, wrap("create key", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return policy, wrap("create key id", err)
	}
	policy.ID = id
	if _, err := s.BumpCatalog(ctx); err != nil {
		return policy, err
	}
	return policy, nil
}

func (s *Store) ListKeys(ctx context.Context) ([]domain.KeyPolicy, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT k.id, k.policy, k.created_at, (SELECT MAX(r.started_at) FROM proxy_requests r WHERE r.key_id = k.id)
		FROM downstream_keys k ORDER BY k.id`)
	if err != nil {
		return nil, wrap("list keys", err)
	}
	defer rows.Close()
	var out []domain.KeyPolicy
	for rows.Next() {
		var (
			id      int64
			raw     string
			created string
			last    sql.NullString
		)
		if err := rows.Scan(&id, &raw, &created, &last); err != nil {
			return nil, wrap("scan key", err)
		}
		var p domain.KeyPolicy
		if err := decodeJSON(raw, &p); err != nil {
			return nil, wrap("decode key", err)
		}
		p.ID = id
		p.CreatedAt = parseTime(created)
		p.LastUsedAt = parseTimePtr(last)
		out = append(out, p)
	}
	return out, wrap("list keys", rows.Err())
}

func (s *Store) GetKey(ctx context.Context, id int64) (domain.KeyPolicy, error) {
	var raw, created string
	var last sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT k.id, k.policy, k.created_at, (SELECT MAX(r.started_at) FROM proxy_requests r WHERE r.key_id = k.id)
		FROM downstream_keys k WHERE k.id = ?`, id).Scan(&id, &raw, &created, &last)
	if err != nil {
		return domain.KeyPolicy{}, wrap("get key", err)
	}
	var p domain.KeyPolicy
	if err := decodeJSON(raw, &p); err != nil {
		return p, wrap("decode key", err)
	}
	p.ID = id
	p.CreatedAt = parseTime(created)
	p.LastUsedAt = parseTimePtr(last)
	return p, nil
}

func (s *Store) GetKeyByHash(ctx context.Context, keyHash string) (domain.KeyPolicy, error) {
	var (
		id      int64
		raw     string
		created string
		last    sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT k.id, k.policy, k.created_at, (SELECT MAX(r.started_at) FROM proxy_requests r WHERE r.key_id = k.id)
		FROM downstream_keys k WHERE k.key_hash = ?`, keyHash).Scan(&id, &raw, &created, &last)
	if err != nil {
		return domain.KeyPolicy{}, wrap("get key by hash", err)
	}
	var p domain.KeyPolicy
	if err := decodeJSON(raw, &p); err != nil {
		return p, wrap("decode key", err)
	}
	p.ID = id
	p.CreatedAt = parseTime(created)
	p.LastUsedAt = parseTimePtr(last)
	return p, nil
}

// UpdateKeyPolicy 保留生命周期字段，按 version 做乐观锁（FR-DK-003）。
// incoming.Version=0 表示 last-write-wins（兼容旧客户端）。
func (s *Store) UpdateKeyPolicy(ctx context.Context, id int64, incoming domain.KeyPolicy) (domain.KeyPolicy, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return incoming, wrap("begin update key", err)
	}
	defer tx.Rollback()

	var raw, created string
	if err := tx.QueryRowContext(ctx, `SELECT policy, created_at FROM downstream_keys WHERE id=?`, id).
		Scan(&raw, &created); err != nil {
		return incoming, wrap("load key", err)
	}
	var current domain.KeyPolicy
	if err := decodeJSON(raw, &current); err != nil {
		return incoming, wrap("decode key", err)
	}
	if incoming.Version != 0 && incoming.Version != current.Version {
		return incoming, ErrVersionConflict
	}
	next := incoming
	next.ID = id
	next.Prefix = current.Prefix
	next.Revoked = current.Revoked
	next.CreatedAt = parseTime(created)
	next.Version = current.Version + 1
	if _, err := tx.ExecContext(ctx, `UPDATE downstream_keys SET policy=? WHERE id=?`, jsonString(next), id); err != nil {
		return incoming, wrap("update key", err)
	}
	if err := tx.Commit(); err != nil {
		return incoming, wrap("commit update key", err)
	}
	if _, err := s.BumpCatalog(ctx); err != nil {
		return next, err
	}
	return next, nil
}

// SetKeyState 处理启停/吊销：吊销不可恢复（FR-DK-004）。
func (s *Store) SetKeyState(ctx context.Context, id int64, enabled *bool, revoke *bool) (domain.KeyPolicy, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.KeyPolicy{}, wrap("begin key state", err)
	}
	defer tx.Rollback()

	var raw, created string
	if err := tx.QueryRowContext(ctx, `SELECT policy, created_at FROM downstream_keys WHERE id=?`, id).
		Scan(&raw, &created); err != nil {
		return domain.KeyPolicy{}, wrap("load key", err)
	}
	var p domain.KeyPolicy
	if err := decodeJSON(raw, &p); err != nil {
		return p, wrap("decode key", err)
	}
	if revoke != nil && *revoke {
		p.Revoked = true
	}
	if enabled != nil {
		if p.Revoked && *enabled {
			return p, ErrKeyStateConflict
		}
		p.Enabled = *enabled
	}
	p.ID = id
	p.CreatedAt = parseTime(created)
	p.Version++
	if _, err := tx.ExecContext(ctx, `UPDATE downstream_keys SET policy=? WHERE id=?`, jsonString(p), id); err != nil {
		return p, wrap("update key state", err)
	}
	if err := tx.Commit(); err != nil {
		return p, wrap("commit key state", err)
	}
	if _, err := s.BumpCatalog(ctx); err != nil {
		return p, err
	}
	return p, nil
}

func (s *Store) RotateKey(ctx context.Context, id int64, keyHash, secretCipher string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE downstream_keys SET key_hash=?, secret=? WHERE id=?`, keyHash, secretCipher, id)
	if err := execAffected(res, err); err != nil {
		return err
	}
	_, err = s.BumpCatalog(ctx)
	return err
}

func (s *Store) DeleteKey(ctx context.Context, id int64) error {
	if err := execAffected(s.db.ExecContext(ctx, `DELETE FROM downstream_keys WHERE id=?`, id)); err != nil {
		return err
	}
	_, err := s.BumpCatalog(ctx)
	return err
}

func (s *Store) GetKeySecret(ctx context.Context, id int64) (string, error) {
	var secret sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT secret FROM downstream_keys WHERE id=?`, id).Scan(&secret); err != nil {
		return "", wrap("get key secret", err)
	}
	if !secret.Valid || secret.String == "" {
		return "", ErrSecretUnavailable
	}
	return secret.String, nil
}

// SumKeyCommittedMicro 计算"已结算 + 所有预留"（FR-DK-025 / FR-RT-034）。
// settled_micro 非空按结算值；为空表示结果未知，按 reserved_micro 计入。
func (s *Store) SumKeyCommittedMicro(ctx context.Context, keyID int64) (int64, error) {
	var sum sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT SUM(COALESCE(settled_micro, reserved_micro, 0)) FROM proxy_requests WHERE key_id = ?`, keyID).Scan(&sum)
	if err != nil {
		return 0, wrap("sum key committed", err)
	}
	return sum.Int64, nil
}

// FindKeyByPrefix 仅用于诊断（不返回密钥）。
func (s *Store) FindKeyByPrefix(ctx context.Context, prefix string) (domain.KeyPolicy, error) {
	keys, err := s.ListKeys(ctx)
	if err != nil {
		return domain.KeyPolicy{}, err
	}
	for _, k := range keys {
		if k.Prefix == prefix {
			return k, nil
		}
	}
	return domain.KeyPolicy{}, ErrNotFound
}
