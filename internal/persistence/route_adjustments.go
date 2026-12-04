package persistence

import (
	"context"
	"encoding/json"

	"modelharbor/internal/domain"
)

// AdjustRoute changes only operator-owned controls, never pool membership or
// model/token identities. Channels is an exact permutation of active candidates.
func (s *Store) AdjustRoute(ctx context.Context, r domain.Route) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int64
	var managed bool
	if err = tx.QueryRowContext(ctx, `SELECT version,managed FROM routes WHERE id=? AND deleted_at=''`, r.ID).Scan(&version, &managed); err != nil {
		return err
	}
	if !managed {
		return ErrPoolManaged
	}
	if version != r.Version || r.Version < 1 {
		return ErrRouteConflict
	}
	if !routeStrategyValid(r.Strategy) {
		return ErrRouteChannel
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM route_channels WHERE route_id=? AND retired=0`, r.ID)
	if err != nil {
		return err
	}
	ids := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(ids) != len(r.Channels) {
		return ErrRouteChannel
	}
	for i, c := range r.Channels {
		if !ids[c.ID] || c.Priority < 0 || c.Priority > 10000 {
			return ErrRouteChannel
		}
		delete(ids, c.ID)
		if _, err = tx.ExecContext(ctx, `UPDATE route_channels SET priority=?,disabled=?,position=? WHERE id=? AND route_id=?`, c.Priority, c.Disabled, i, c.ID, r.ID); err != nil {
			return err
		}
	}
	var raw string
	if err = tx.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, r.ID).Scan(&raw); err != nil {
		return err
	}
	var cfg domain.RouteGatewaySettings
	if err = json.Unmarshal([]byte(raw), &cfg); err != nil {
		return err
	}
	cfg.Strategy = r.Strategy
	cfg.Version = 0
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE route_gateway_settings SET settings=? WHERE route_id=?`, string(data), r.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routes SET strategy=?,scheduling_strategy=?,enabled=?,version=version+1 WHERE id=?`, routeBaseStrategy(r.Strategy), r.Strategy, r.Enabled, r.ID); err != nil {
		return err
	}
	return tx.Commit()
}
