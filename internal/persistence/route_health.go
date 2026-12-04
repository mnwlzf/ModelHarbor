package persistence

import (
	"context"
	"errors"
	"fmt"
	"modelharbor/internal/domain"
	"time"
)

var ErrCooldownConflict = errors.New("cooldown changed since displayed")

// Reset only the exact scope/value the operator observed. A newer concurrent
// upstream rejection must survive an old page's reset. No billing gates or
// request history are touched; account and token scopes are shared by routes.
func (s *Store) ResetRouteCooldown(ctx context.Context, routeID, version, channelID int64, expected domain.GatewayCooldown) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current, account, token int64
	if err = tx.QueryRowContext(ctx, `SELECT r.version,t.account_id,t.id FROM routes r JOIN route_channels c ON c.route_id=r.id JOIN account_tokens t ON t.id=c.token_id WHERE r.id=? AND r.deleted_at='' AND c.id=? AND c.retired=0`, routeID, channelID).Scan(&current, &account, &token); err != nil {
		return err
	}
	if current != version || version < 1 {
		return ErrRouteConflict
	}
	if expected.Scope != fmt.Sprintf("account:%d", account) && expected.Scope != fmt.Sprintf("token:%d", token) && expected.Scope != fmt.Sprintf("channel:%d", channelID) {
		return ErrRouteChannel
	}
	until, err := time.Parse(time.RFC3339Nano, expected.Until)
	if err != nil {
		return ErrCooldownConflict
	}
	if !until.After(time.Now()) {
		var pending bool
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT json_extract(config,'$.enabled') AND json_extract(config,'$.autoProbe') FROM model_pool_config WHERE token_id=?),0)`, token).Scan(&pending); err != nil {
			return err
		}
		if !pending {
			return ErrCooldownConflict
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope=? AND until_at=? AND reason=?`, expected.Scope, expected.Until, expected.Reason)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrCooldownConflict
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO gateway_cooldown_resets(route_id,channel_id,scope,until_at,reason,reset_at) VALUES(?,?,?,?,?,?)`, routeID, channelID, expected.Scope, expected.Until, expected.Reason, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

// Audit is deliberately bounded; no credentials, prompts or provider payloads.
func (s *Store) RouteCooldownResets(ctx context.Context, routeID int64) ([]domain.CooldownReset, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,route_id,channel_id,scope,until_at,reason,reset_at FROM gateway_cooldown_resets WHERE route_id=? ORDER BY id DESC LIMIT 20`, routeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.CooldownReset{}
	for rows.Next() {
		var v domain.CooldownReset
		if err = rows.Scan(&v.ID, &v.RouteID, &v.ChannelID, &v.Scope, &v.Until, &v.Reason, &v.ResetAt); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}
