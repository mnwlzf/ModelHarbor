package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"modelharbor/internal/domain"
)

// ReconcileModelPools only owns managed routes and auto-managed channels.
// Retired channel identities and route IDs are never reused for another model.
func (s *Store) ReconcileModelPools(ctx context.Context, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_turns WHERE expires_at<=?`, now.Unix()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM response_bindings WHERE expires_at<=?`, now.Unix()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM protocol_probe_states WHERE expires_at<=?`, now.Unix()); err != nil {
		return err
	}
	err = reconcileModelPools(ctx, tx, now)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func reconcileModelPools(ctx context.Context, tx *sql.Tx, now time.Time) error {
	type source struct {
		token     int64
		protocols []string
		strategy  string
	}
	pools := map[string][]source{}
	names := []string{}
	allowed := map[int64]map[string]bool{}
	allowedFor := func(token int64) (map[string]bool, error) {
		if set, ok := allowed[token]; ok {
			return set, nil
		}
		hashes, e := protocolEndpointHashes(ctx, tx, token)
		if e != nil {
			return nil, e
		}
		set := map[string]bool{"": true}
		for _, h := range hashes {
			set[h] = true
		}
		allowed[token] = set
		return set, nil
	}
	// A candidate exists where the protocol was discovered and the channel is not
	// currently failed. A pass writes a permanent validity horizon, so the 24-hour
	// lease no longer takes an idle native Messages/Responses path out of service;
	// a protocol the upstream does not speak is status='unsupported' and therefore
	// excluded by the status filter, not by time.
	rows, err := tx.QueryContext(ctx, `SELECT x.model,x.token_id,x.protocol,x.endpoint,c.config FROM model_pool_probes x
 JOIN model_pool_config c ON c.token_id=x.token_id
 JOIN token_models m ON m.token_id=x.token_id AND m.name=x.model
 JOIN account_tokens t ON t.id=x.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id
 WHERE m.enabled=1 AND m.available=1 AND m.manual_disabled=0 AND t.enabled=1 AND t.credential<>'' AND a.enabled=1 AND s.enabled=1
 AND x.credential=t.credential AND json_extract(c.config,'$.enabled')=1 AND x.status IN ('passed','retry') AND x.valid_until>?
 AND EXISTS(SELECT 1 FROM json_each(c.config,'$.protocols') WHERE value=x.protocol)
 ORDER BY x.model,x.token_id,x.protocol`, now.Unix())
	if err != nil {
		return err
	}
	for rows.Next() {
		var model, protocol, endpoint, raw string
		var token int64
		if err = rows.Scan(&model, &token, &protocol, &endpoint, &raw); err != nil {
			rows.Close()
			return err
		}
		set, e := allowedFor(token)
		if e != nil {
			rows.Close()
			return e
		}
		if !set[endpoint] {
			continue
		}
		var cfg domain.ModelPoolConfig
		if err = json.Unmarshal([]byte(raw), &cfg); err != nil {
			rows.Close()
			return err
		}
		list, exists := pools[model]
		if !exists {
			names = append(names, model)
		}
		if len(list) > 0 && list[len(list)-1].token == token {
			list[len(list)-1].protocols = append(list[len(list)-1].protocols, protocol)
		} else {
			list = append(list, source{token: token, protocols: []string{protocol}, strategy: cfg.Strategy})
		}
		pools[model] = list
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// Include empty pools so disappearance retires their old candidates.
	rows, err = tx.QueryContext(ctx, `SELECT name FROM routes WHERE managed=1 AND deleted_at='' ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if err = rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		if _, ok := pools[n]; !ok {
			pools[n] = nil
			names = append(names, n)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, name := range names {
		var id int64
		var managed bool
		var deleted, strategy string
		err = tx.QueryRowContext(ctx, `SELECT id,managed,deleted_at,COALESCE(NULLIF(scheduling_strategy,''),strategy) FROM routes WHERE name=?`, name).Scan(&id, &managed, &deleted, &strategy)
		if errors.Is(err, sql.ErrNoRows) {
			if len(pools[name]) == 0 {
				continue
			}
			strategy = pools[name][0].strategy
			res, e := tx.ExecContext(ctx, `INSERT INTO routes(name,strategy,scheduling_strategy,enabled,managed) VALUES(?,?,?,1,1)`, name, routeBaseStrategy(strategy), strategy)
			if e != nil {
				return e
			}
			id, err = res.LastInsertId()
			if err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if deleted != "" {
			continue
		} else if !managed {
			// Adopt legacy/manual route identity for automatic ownership. Preserve
			// the route ID for request history/grants, but retire every old channel
			// so no hand-authored candidate can participate in the new pool.
			if _, err = tx.ExecContext(ctx, `UPDATE routes SET managed=1,version=version+1 WHERE id=?`, id); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE route_channels SET retired=1 WHERE route_id=?`, id); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE route_channels SET auto_managed=1,disabled=0,priority=0,position=0 WHERE route_id=? AND upstream_model=?`, id, name); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM route_gateway_settings WHERE route_id=?`, id); err != nil {
				return err
			}
			managed = true
		}
		cfg := domain.RouteGatewaySettings{AllowConversion: true, Strategy: strategy, MaxAttempts: 3, TimeoutSeconds: 180, Channels: []domain.ChannelGatewaySettings{}}
		var raw string
		err = tx.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, id).Scan(&raw)
		if err == nil {
			if err = json.Unmarshal([]byte(raw), &cfg); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		old := map[int64]domain.ChannelGatewaySettings{}
		for _, c := range cfg.Channels {
			old[c.ChannelID] = c
		}
		before := cfg
		type identity struct {
			id, token int64
			model     string
			auto      bool
			retired   bool
		}
		previous := []identity{}
		// Include retired channels: a channel that stopped qualifying on an
		// earlier tick is already retired, and reading only live rows would drop
		// its stored weight/prices on the next tick and rewrite them away.
		rows, err = tx.QueryContext(ctx, `SELECT id,token_id,upstream_model,auto_managed,retired FROM route_channels WHERE route_id=? ORDER BY id`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var c identity
			if err = rows.Scan(&c.id, &c.token, &c.model, &c.auto, &c.retired); err != nil {
				rows.Close()
				return err
			}
			previous = append(previous, c)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE route_channels SET retired=1 WHERE route_id=? AND auto_managed=1`, id); err != nil {
			return err
		}
		cfg.Channels = []domain.ChannelGatewaySettings{}
		desired := map[int64]bool{}
		for _, src := range pools[name] {
			var cid int64
			var auto bool
			err = tx.QueryRowContext(ctx, `SELECT id,auto_managed FROM route_channels WHERE route_id=? AND token_id=? AND upstream_model=?`, id, src.token, name).Scan(&cid, &auto)
			if errors.Is(err, sql.ErrNoRows) {
				cid, err = nextIdentity(ctx, tx, "route_channels")
				if err != nil {
					return err
				}
				_, err = tx.ExecContext(ctx, `INSERT INTO route_channels(id,route_id,token_id,upstream_model,priority,auto_managed) VALUES(?,?,?, ?,0,1)`, cid, id, src.token, name)
				if err != nil {
					return err
				}
				auto = true
			} else if err != nil {
				return err
			} else if auto {
				if _, err = tx.ExecContext(ctx, `UPDATE route_channels SET retired=0 WHERE id=?`, cid); err != nil {
					return err
				}
			}
			if !auto {
				continue
			}
			desired[cid] = true
			c, ok := old[cid]
			if !ok {
				c = domain.ChannelGatewaySettings{ChannelID: cid, Weight: 1}
			}
			c.Protocols = src.protocols
			c.Protocol = src.protocols[0]
			cfg.Channels = append(cfg.Channels, c)
		}
		changed := false
		for _, c := range previous {
			if c.auto {
				live := desired[c.id]
				// Only a real state transition bumps the route version. Without this
				// check a route that keeps one retired channel rewrote its settings
				// and incremented routes.version on every tick, so any operator edit
				// collided with 409 within 15 seconds.
				if live == c.retired {
					changed = true
				}
				if !live {
					// Preserve the operator's weight/price for a temporarily
					// retired channel: the runtime already filters retired rows, so
					// keeping the settings restores intent when the channel returns.
					if keep, ok := old[c.id]; ok {
						cfg.Channels = append(cfg.Channels, keep)
					}
				}
				delete(desired, c.id)
			} else if keep, ok := old[c.id]; ok {
				cfg.Channels = append(cfg.Channels, keep)
			}
		}
		// Anything still desired is a channel that did not exist before.
		if len(desired) > 0 {
			changed = true
		}
		cfg.Version = 0
		if !reflect.DeepEqual(before, cfg) {
			changed = true
		}
		if changed {
			data, e := json.Marshal(cfg)
			if e != nil {
				return e
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO route_gateway_settings(route_id,settings) VALUES(?,?) ON CONFLICT(route_id) DO UPDATE SET settings=excluded.settings`, id, string(data)); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE routes SET version=version+1 WHERE id=?`, id); err != nil {
				return err
			}
		}
	}
	return nil
}
