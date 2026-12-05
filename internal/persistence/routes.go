package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"modelharbor/internal/domain"
)

var ErrRouteConflict = errors.New("route version changed")
var ErrRouteName = errors.New("route name already reserved")
var ErrRouteChannel = errors.New("invalid route channel")

func (s *Store) migrateRouteLifecycle() error {
	if err := s.requireColumns("routes", map[string]string{"version": "INTEGER NOT NULL DEFAULT 1", "deleted_at": "TEXT NOT NULL DEFAULT ''", "scheduling_strategy": "TEXT NOT NULL DEFAULT ''"}); err != nil {
		return err
	}
	if err := s.requireColumns("route_channels", map[string]string{"disabled": "INTEGER NOT NULL DEFAULT 0", "position": "INTEGER NOT NULL DEFAULT 0", "retired": "INTEGER NOT NULL DEFAULT 0"}); err != nil {
		return err
	}
	_, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS gateway_cooldown_resets(id INTEGER PRIMARY KEY,route_id INTEGER NOT NULL,channel_id INTEGER NOT NULL,scope TEXT NOT NULL,until_at TEXT NOT NULL,reason TEXT NOT NULL,reset_at TEXT NOT NULL)`)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(`CREATE INDEX IF NOT EXISTS gateway_cooldown_resets_route_idx ON gateway_cooldown_resets(route_id,id DESC)`)
	return err
}

type routeQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func routeSettings(ctx context.Context, q routeQuery, r domain.Route) (domain.RouteGatewaySettings, error) {
	v := domain.RouteGatewaySettings{Version: r.Version, Strategy: r.Strategy, MaxAttempts: 3, TimeoutSeconds: 180, MaxContextTokens: 20000000, Channels: []domain.ChannelGatewaySettings{}}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, r.ID).Scan(&raw)
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &v); err != nil {
			return v, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	byID := map[int64]domain.ChannelGatewaySettings{}
	for _, c := range v.Channels {
		byID[c.ChannelID] = c
	}
	v.Channels = []domain.ChannelGatewaySettings{}
	for _, c := range r.Channels {
		setting, ok := byID[c.ID]
		if !ok {
			setting = domain.ChannelGatewaySettings{ChannelID: c.ID, Protocol: "chat", Protocols: []string{"chat"}, Weight: 1}
		}
		v.Channels = append(v.Channels, setting)
	}
	v.Version = r.Version
	return v, nil
}

// Read all route identities, channels and configuration in one SQLite snapshot.
// The internal Gateway pointer is excluded from public route JSON and avoids a
// second read mixing an old channel list with new pricing/protocol settings.
func (s *Store) loadRoutes(ctx context.Context) ([]domain.Route, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,name,COALESCE(NULLIF(scheduling_strategy,''),strategy),enabled,version,managed FROM routes WHERE deleted_at='' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	items := []domain.Route{}
	for rows.Next() {
		var v domain.Route
		if err = rows.Scan(&v.ID, &v.Name, &v.Strategy, &v.Enabled, &v.Version, &v.Managed); err != nil {
			rows.Close()
			return nil, err
		}
		v.Channels = []domain.Channel{}
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range items {
		rows, err = tx.QueryContext(ctx, `SELECT rc.id,t.id,a.id,s.id,s.name,a.name,t.name,s.platform,s.enabled,a.enabled,t.enabled,t.credential<>'',
 EXISTS(SELECT 1 FROM token_models tm WHERE tm.token_id=t.id AND tm.name=rc.upstream_model AND tm.enabled=0),rc.upstream_model,rc.priority,rc.disabled,rc.position,rc.auto_managed
 FROM route_channels rc JOIN account_tokens t ON t.id=rc.token_id JOIN accounts a ON a.id=t.account_id JOIN sites s ON s.id=a.site_id
 WHERE rc.route_id=? AND rc.retired=0 ORDER BY rc.priority,rc.position,rc.id`, items[i].ID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c domain.Channel
			if err = rows.Scan(&c.ID, &c.TokenID, &c.AccountID, &c.SiteID, &c.SiteName, &c.AccountName, &c.TokenName, &c.Platform, &c.SiteEnabled, &c.AccountEnabled, &c.TokenEnabled, &c.HasKey, &c.ModelDisabled, &c.UpstreamModel, &c.Priority, &c.Disabled, &c.Position, &c.AutoManaged); err != nil {
				rows.Close()
				return nil, err
			}
			items[i].Channels = append(items[i].Channels, c)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		cfg, e := routeSettings(ctx, tx, items[i])
		if e != nil {
			return nil, e
		}
		items[i].Strategy = cfg.Strategy
		items[i].Gateway = &cfg
		for j, c := range items[i].Channels {
			if c.AutoManaged {
				for _, setting := range cfg.Channels {
					if setting.ChannelID == c.ID {
						items[i].Channels[j].VerifiedProtocols = setting.Protocols
						break
					}
				}
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

func routeBaseStrategy(strategy string) string {
	if strategy == "round_robin" {
		return strategy
	}
	return "priority"
}
func routeStrategyValid(strategy string) bool {
	switch strategy {
	case "priority", "round_robin", "cost_first", "stable_first", "balanced", "fair_share":
		return true
	}
	return false
}

func validateRoute(ctx context.Context, tx *sql.Tx, r domain.Route) error {
	if !domain.ValidModelName(r.Name) || !routeStrategyValid(r.Strategy) || len(r.Channels) < 1 || len(r.Channels) > 100 {
		return ErrRouteChannel
	}
	seen := map[string]bool{}
	for _, c := range r.Channels {
		key := fmt.Sprintf("%d:%s", c.TokenID, c.UpstreamModel)
		if c.TokenID <= 0 || !domain.ValidModelName(c.UpstreamModel) || c.Priority < 0 || c.Priority > 10000 || seen[key] {
			return ErrRouteChannel
		}
		seen[key] = true
		var hasKey, disabled bool
		err := tx.QueryRowContext(ctx, `SELECT credential<>'',EXISTS(SELECT 1 FROM token_models tm WHERE tm.token_id=account_tokens.id AND tm.name=? AND tm.enabled=0) FROM account_tokens WHERE id=?`, c.UpstreamModel, c.TokenID).Scan(&hasKey, &disabled)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !hasKey {
			return ErrRouteChannel
		}
		if err != nil {
			return err
		}
		// Existing disabled models can be retained for future recovery. New
		// candidate identities must respect the model catalog's manual deny list.
		var retained int
		if r.ID > 0 {
			if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM route_channels WHERE route_id=? AND token_id=? AND upstream_model=? AND retired=0`, r.ID, c.TokenID, c.UpstreamModel).Scan(&retained); err != nil {
				return err
			}
		}
		if disabled && retained == 0 {
			return ErrModelDisabled
		}
	}
	return nil
}

func (s *Store) saveRoute(ctx context.Context, r domain.Route, create bool) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if create {
		r.ID = 0
	} else {
		var version int64
		var managed bool
		if err = tx.QueryRowContext(ctx, `SELECT version,managed FROM routes WHERE id=? AND deleted_at=''`, r.ID).Scan(&version, &managed); err != nil {
			return 0, err
		}
		if managed {
			return 0, ErrPoolManaged
		}
		if r.Version < 1 || version != r.Version {
			return 0, ErrRouteConflict
		}
	}
	if err = validateRoute(ctx, tx, r); err != nil {
		return 0, err
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routes WHERE name=? AND id<>?`, r.Name, r.ID).Scan(&count); err != nil {
		return 0, err
	}
	if count > 0 {
		return 0, ErrRouteName
	}
	if create {
		res, e := tx.ExecContext(ctx, `INSERT INTO routes(name,strategy,scheduling_strategy,enabled) VALUES(?,?,?,?)`, r.Name, routeBaseStrategy(r.Strategy), r.Strategy, r.Enabled)
		if e != nil {
			return 0, e
		}
		r.ID, err = res.LastInsertId()
		if err != nil {
			return 0, err
		}
		r.Version = 1
	} else {
		if _, err = tx.ExecContext(ctx, `UPDATE routes SET name=?,strategy=?,scheduling_strategy=?,enabled=?,version=version+1 WHERE id=?`, r.Name, routeBaseStrategy(r.Strategy), r.Strategy, r.Enabled, r.ID); err != nil {
			return 0, err
		}
	}
	// Identity is token+model, never position. Retire instead of deleting so
	// historical channel IDs and downstream route grants can never be reused.
	if _, err = tx.ExecContext(ctx, `UPDATE route_channels SET retired=1 WHERE route_id=?`, r.ID); err != nil {
		return 0, err
	}
	for i, c := range r.Channels {
		cid, e := nextIdentity(ctx, tx, "route_channels")
		if e != nil {
			return 0, e
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO route_channels(id,route_id,token_id,upstream_model,priority,disabled,position) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(route_id,token_id,upstream_model) DO UPDATE SET priority=excluded.priority,disabled=excluded.disabled,position=excluded.position,retired=0`, cid, r.ID, c.TokenID, c.UpstreamModel, c.Priority, c.Disabled, i); err != nil {
			return 0, err
		}
	}
	// Keep settings for unchanged identities, prune removed ones, initialize
	// genuinely new candidates with unknown prices rather than inheriting others.
	var cfg domain.RouteGatewaySettings
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT settings FROM route_gateway_settings WHERE route_id=?`, r.ID).Scan(&raw)
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &cfg); err != nil {
			return 0, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	} else {
		cfg = domain.RouteGatewaySettings{MaxAttempts: 3, TimeoutSeconds: 180, MaxContextTokens: 20000000}
	}
	settings := map[int64]domain.ChannelGatewaySettings{}
	for _, c := range cfg.Channels {
		settings[c.ChannelID] = c
	}
	cfg.Channels = []domain.ChannelGatewaySettings{}
	cfg.Strategy = r.Strategy
	cfg.Version = 0
	for _, c := range r.Channels {
		var id int64
		if err = tx.QueryRowContext(ctx, `SELECT id FROM route_channels WHERE route_id=? AND token_id=? AND upstream_model=?`, r.ID, c.TokenID, c.UpstreamModel).Scan(&id); err != nil {
			return 0, err
		}
		setting, ok := settings[id]
		if !ok {
			setting = domain.ChannelGatewaySettings{ChannelID: id, Protocol: "chat", Protocols: []string{"chat"}, Weight: 1}
		}
		cfg.Channels = append(cfg.Channels, setting)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO route_gateway_settings(route_id,settings) VALUES(?,?) ON CONFLICT(route_id) DO UPDATE SET settings=excluded.settings`, r.ID, string(data)); err != nil {
		return 0, err
	}
	return r.ID, tx.Commit()
}

func (s *Store) UpdateRoute(ctx context.Context, r domain.Route) error {
	_, err := s.saveRoute(ctx, r, false)
	return err
}

func (s *Store) ChangeRouteState(ctx context.Context, id, version int64, enabled *bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current int64
	var managed bool
	if err = tx.QueryRowContext(ctx, `SELECT version,managed FROM routes WHERE id=? AND deleted_at=''`, id).Scan(&current, &managed); err != nil {
		return err
	}
	if version < 1 || current != version {
		return ErrRouteConflict
	}
	// Enable/disable only makes sense for automatically maintained routes; a
	// legacy hand-written route may be deleted but never re-enabled here.
	if enabled != nil && !managed {
		return ErrPoolManaged
	}
	if enabled == nil {
		_, err = tx.ExecContext(ctx, `UPDATE routes SET enabled=0,deleted_at=?,version=version+1 WHERE id=?`, time.Now().UTC().Format(time.RFC3339Nano), id)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE routes SET enabled=?,version=version+1 WHERE id=?`, *enabled, id)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
