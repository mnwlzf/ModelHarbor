package persistence

import (
	"context"
	"database/sql"

	"modelharbor/internal/domain"
)

// ----------------------------- 路由 -----------------------------

func (s *Store) ListRoutes(ctx context.Context) ([]domain.Route, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, strategy, enabled, created_at FROM routes ORDER BY id`)
	if err != nil {
		return nil, wrap("list routes", err)
	}
	var basics []domain.Route
	for rows.Next() {
		var r domain.Route
		var enabled int
		var created string
		if err := rows.Scan(&r.ID, &r.Name, &r.Strategy, &enabled, &created); err != nil {
			rows.Close()
			return nil, wrap("scan route", err)
		}
		r.Enabled = intBool(enabled)
		r.CreatedAt = parseTime(created)
		basics = append(basics, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, wrap("list routes", err)
	}
	out := make([]domain.Route, 0, len(basics))
	for _, r := range basics {
		full, err := s.loadRouteDetails(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, full)
	}
	return out, nil
}

func (s *Store) GetRoute(ctx context.Context, id int64) (domain.Route, error) {
	var r domain.Route
	var enabled int
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT id, name, strategy, enabled, created_at FROM routes WHERE id=?`, id).
		Scan(&r.ID, &r.Name, &r.Strategy, &enabled, &created)
	if err != nil {
		return r, wrap("get route", err)
	}
	r.Enabled = intBool(enabled)
	r.CreatedAt = parseTime(created)
	return s.loadRouteDetails(ctx, r)
}

func (s *Store) GetRouteByName(ctx context.Context, name string) (domain.Route, error) {
	canonical, err := s.ResolveModelName(ctx, name)
	if err != nil {
		return domain.Route{}, wrap("resolve route model name", err)
	}
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM routes WHERE name=?`, canonical).Scan(&id); err != nil {
		return domain.Route{}, wrap("get route by name", err)
	}
	return s.GetRoute(ctx, id)
}

func (s *Store) loadRouteDetails(ctx context.Context, r domain.Route) (domain.Route, error) {
	settings := domain.DefaultRouteSettings()
	var raw string
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT settings, version FROM route_gateway_settings WHERE route_id=?`, r.ID).
		Scan(&raw, &version)
	if err == nil {
		if err := decodeJSON(raw, &settings); err != nil {
			return r, wrap("decode route settings", err)
		}
	} else if err != sql.ErrNoRows {
		return r, wrap("load route settings", err)
	}
	settings.Version = version
	if settings.Strategy == "" {
		settings.Strategy = r.Strategy
	}
	channels, err := s.ListChannels(ctx, r.ID)
	if err != nil {
		return r, err
	}
	settings.Channels = make([]domain.ChannelGatewaySettings, 0, len(channels))
	for _, ch := range channels {
		settings.Channels = append(settings.Channels, ch.Settings)
	}
	r.Settings = settings
	r.Channels = channels
	return r, nil
}

func (s *Store) CreateRoute(ctx context.Context, name, strategy string) (domain.Route, error) {
	canonical, err := s.ResolveModelName(ctx, name)
	if err != nil {
		return domain.Route{}, wrap("resolve created route model name", err)
	}
	name = canonical
	if strategy == "" {
		strategy = domain.StrategyPriority
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO routes(name, strategy, enabled, created_at) VALUES(?,?,1,?)`,
		name, strategy, nowString())
	if err != nil {
		return domain.Route{}, wrap("create route", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return domain.Route{}, wrap("create route id", err)
	}
	settings := domain.DefaultRouteSettings()
	settings.Strategy = strategy
	if _, err := s.db.ExecContext(ctx, `INSERT INTO route_gateway_settings(route_id, settings, version) VALUES(?,?,1)`,
		id, jsonString(settings)); err != nil {
		return domain.Route{}, wrap("create route settings", err)
	}
	if _, err := s.BumpCatalog(ctx); err != nil {
		return domain.Route{}, err
	}
	return s.GetRoute(ctx, id)
}

// UpdateRouteSettings 要求路由版本；version=0 表示 last-write-wins（兼容预演工具）。
func (s *Store) UpdateRouteSettings(ctx context.Context, id int64, incoming domain.RouteGatewaySettings, version int) (domain.RouteGatewaySettings, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return incoming, wrap("begin route settings", err)
	}
	defer tx.Rollback()
	var currentVersion int
	if err := tx.QueryRowContext(ctx, `SELECT version FROM route_gateway_settings WHERE route_id=?`, id).
		Scan(&currentVersion); err != nil {
		return incoming, wrap("load route version", err)
	}
	if version != 0 && version != currentVersion {
		return incoming, ErrVersionConflict
	}
	next := incoming.Normalize()
	next.Version = currentVersion + 1
	next.Channels = nil // 渠道设置单独落 route_channels.settings
	if _, err := tx.ExecContext(ctx, `UPDATE route_gateway_settings SET settings=?, version=? WHERE route_id=?`,
		jsonString(next), next.Version, id); err != nil {
		return incoming, wrap("update route settings", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE routes SET strategy=? WHERE id=?`, next.Strategy, id); err != nil {
		return incoming, wrap("update route strategy", err)
	}
	// 渠道级设置：按 channelId 合并（协议/权重/四项价格/有效期/来源）。
	// 合并而非整段替换，避免只改价格时把探测得到的 protocols 抹掉（FR-RT-004/023）。
	for _, chIn := range incoming.Channels {
		if chIn.ChannelID <= 0 {
			continue
		}
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT settings FROM route_channels WHERE id=? AND route_id=?`,
			chIn.ChannelID, id).Scan(&raw); err != nil {
			if err == sql.ErrNoRows {
				continue // 不认识的渠道忽略，不隐式新建
			}
			return incoming, wrap("load channel settings", err)
		}
		var merged domain.ChannelGatewaySettings
		if err := decodeJSON(raw, &merged); err != nil {
			return incoming, wrap("decode channel settings", err)
		}
		merged.ChannelID = chIn.ChannelID
		if chIn.Protocol != "" {
			merged.Protocol = chIn.Protocol
		}
		if len(chIn.Protocols) > 0 {
			merged.Protocols = chIn.Protocols
		}
		if chIn.Weight != 0 {
			merged.Weight = chIn.Weight
		}
		if chIn.InputPriceMicro != nil {
			merged.InputPriceMicro = chIn.InputPriceMicro
		}
		if chIn.OutputPriceMicro != nil {
			merged.OutputPriceMicro = chIn.OutputPriceMicro
		}
		if chIn.CacheReadPriceMicro != nil {
			merged.CacheReadPriceMicro = chIn.CacheReadPriceMicro
		}
		if chIn.CacheWritePriceMicro != nil {
			merged.CacheWritePriceMicro = chIn.CacheWritePriceMicro
		}
		if chIn.PriceValidUntil != nil {
			merged.PriceValidUntil = chIn.PriceValidUntil
		}
		if chIn.PriceSource != "" {
			merged.PriceSource = chIn.PriceSource
		}
		if _, err := tx.ExecContext(ctx, `UPDATE route_channels SET settings=? WHERE id=?`,
			jsonString(merged), chIn.ChannelID); err != nil {
			return incoming, wrap("update channel settings", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return incoming, wrap("commit route settings", err)
	}
	if _, err := s.BumpCatalog(ctx); err != nil {
		return next, err
	}
	return next, nil
}

func (s *Store) SetRouteEnabled(ctx context.Context, id int64, enabled bool) error {
	if err := execAffected(s.db.ExecContext(ctx, `UPDATE routes SET enabled=? WHERE id=?`, boolInt(enabled), id)); err != nil {
		return err
	}
	_, err := s.BumpCatalog(ctx)
	return err
}

// DeleteRoute 删除后写墓碑，下一轮自动维护不得重建（FR-POOL-004）。
func (s *Store) DeleteRoute(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin delete route", err)
	}
	defer tx.Rollback()
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM routes WHERE id=?`, id).Scan(&name); err != nil {
		return wrap("load route name", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM routes WHERE id=?`, id); err != nil {
		return wrap("delete route", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO route_tombstones(name, deleted_at) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET deleted_at=excluded.deleted_at`,
		name, nowString()); err != nil {
		return wrap("write route tombstone", err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("commit delete route", err)
	}
	_, err = s.BumpCatalog(ctx)
	return err
}

func (s *Store) IsRouteTombstoned(ctx context.Context, name string) (bool, error) {
	canonical, err := s.ResolveModelName(ctx, name)
	if err != nil {
		return false, wrap("resolve tombstone model name", err)
	}
	var n int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM route_tombstones WHERE name=?`, canonical).Scan(&n)
	return n > 0, wrap("route tombstone", err)
}

// ----------------------------- 渠道 -----------------------------

func (s *Store) ListChannels(ctx context.Context, routeID int64) ([]domain.RouteChannel, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id, c.route_id, c.token_id, c.upstream_model, c.priority, c.enabled, c.settings,
		       t.name, a.id, a.name, s.id, s.name
		FROM route_channels c
		JOIN account_tokens t ON t.id = c.token_id
		JOIN accounts a ON a.id = t.account_id
		JOIN sites s ON s.id = a.site_id
		WHERE c.route_id = ? ORDER BY c.priority, c.id`, routeID)
	if err != nil {
		return nil, wrap("list channels", err)
	}
	defer rows.Close()
	var out []domain.RouteChannel
	for rows.Next() {
		var ch domain.RouteChannel
		var enabled int
		var raw string
		if err := rows.Scan(&ch.ID, &ch.RouteID, &ch.TokenID, &ch.UpstreamModel, &ch.Priority, &enabled, &raw,
			&ch.TokenName, &ch.AccountID, &ch.AccountName, &ch.SiteID, &ch.SiteName); err != nil {
			return nil, wrap("scan channel", err)
		}
		ch.Enabled = intBool(enabled)
		if err := decodeJSON(raw, &ch.Settings); err != nil {
			return nil, wrap("decode channel settings", err)
		}
		ch.Settings.ChannelID = ch.ID
		out = append(out, ch)
	}
	return out, wrap("list channels", rows.Err())
}

func (s *Store) GetChannel(ctx context.Context, id int64) (domain.RouteChannel, error) {
	var routeID int64
	if err := s.db.QueryRowContext(ctx, `SELECT route_id FROM route_channels WHERE id=?`, id).Scan(&routeID); err != nil {
		return domain.RouteChannel{}, wrap("get channel route", err)
	}
	channels, err := s.ListChannels(ctx, routeID)
	if err != nil {
		return domain.RouteChannel{}, err
	}
	for _, ch := range channels {
		if ch.ID == id {
			return ch, nil
		}
	}
	return domain.RouteChannel{}, ErrNotFound
}

// UpsertChannel 只在不存在时插入，保留人工调整过的优先级/启停（FR-RT-002）。
func (s *Store) UpsertChannel(ctx context.Context, routeID, tokenID int64, upstreamModel string, priority int) (int64, error) {
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO route_channels(route_id, token_id, upstream_model, priority, enabled, settings)
		VALUES(?,?,?,?,1,'{}') ON CONFLICT(route_id, token_id, upstream_model) DO NOTHING`,
		routeID, tokenID, upstreamModel, priority); err != nil {
		return 0, wrap("upsert channel", err)
	}
	var id int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT id FROM route_channels WHERE route_id=? AND token_id=? AND upstream_model=?`,
		routeID, tokenID, upstreamModel).Scan(&id); err != nil {
		return 0, wrap("select channel", err)
	}
	return id, nil
}

func (s *Store) SetChannelEnabled(ctx context.Context, id int64, enabled bool) error {
	if err := execAffected(s.db.ExecContext(ctx, `UPDATE route_channels SET enabled=? WHERE id=?`, boolInt(enabled), id)); err != nil {
		return err
	}
	_, err := s.BumpCatalog(ctx)
	return err
}

func (s *Store) UpdateChannelSettings(ctx context.Context, id int64, settings domain.ChannelGatewaySettings) error {
	settings.ChannelID = id
	if err := execAffected(s.db.ExecContext(ctx, `UPDATE route_channels SET settings=? WHERE id=?`, jsonString(settings), id)); err != nil {
		return err
	}
	_, err := s.BumpCatalog(ctx)
	return err
}

func (s *Store) DeleteChannel(ctx context.Context, id int64) error {
	if err := execAffected(s.db.ExecContext(ctx, `DELETE FROM route_channels WHERE id=?`, id)); err != nil {
		return err
	}
	_, err := s.BumpCatalog(ctx)
	return err
}

func (s *Store) ChannelExists(ctx context.Context, routeID, tokenID int64, upstreamModel string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM route_channels WHERE route_id=? AND token_id=? AND upstream_model=?`,
		routeID, tokenID, upstreamModel).Scan(&n)
	return n > 0, wrap("channel exists", err)
}

// CountChannelsForToken 用于删除闸门（token_in_use）。
func (s *Store) CountChannelsForToken(ctx context.Context, tokenID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM route_channels WHERE token_id=?`, tokenID).Scan(&n)
	return n, wrap("count token channels", err)
}
