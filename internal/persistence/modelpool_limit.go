package persistence

import "encoding/json"

// migrateProbeDailyUnlimited 把存量的「每日探测上限」清成 0（不限）。
//
// 每日额度不再是可配置项：是否探测由频率决定（站点级每分钟 + 每小时 + pacing），
// 操作员不再需要一个每日数字。旧库里写死的 48/12 会继续在当天把探测停掉，而界面上
// 已经没有地方能改它——所以这里一次性清零。
//
// 一次性：用 schema_migrations 记名；只有表里真的有条目时才写标记，避免「先建库、
// 后导入旧配置」时永远错过迁移。之后操作员若通过接口显式写了别的数值，不会被再次覆盖。
func (s *Store) migrateProbeDailyUnlimited() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='probe_daily_unlimited_v1'`).Scan(&applied); err != nil {
		return err
	}
	if applied > 0 {
		return nil
	}
	rows, err := tx.Query(`SELECT token_id,config FROM model_pool_config`)
	if err != nil {
		return err
	}
	type poolRow struct {
		tokenID int64
		raw     string
	}
	items := []poolRow{}
	for rows.Next() {
		var item poolRow
		if err = rows.Scan(&item.tokenID, &item.raw); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, item := range items {
		// 用 map 保留未知字段：这里的责任只是把每日额度清零，不是重写整份配置。
		payload := map[string]any{}
		if json.Unmarshal([]byte(item.raw), &payload) != nil || payload == nil {
			continue
		}
		// 只改旧版本的默认值（48 与分层前的 12），其它数值一律视为操作员的显式选择。
		// 这样即使标记行因为「先建库、后配置」而不存在，也不会覆盖后来写下的 100。
		limit, ok := payload["probeDailyLimit"].(float64)
		if !ok || (int(limit) != 48 && int(limit) != 12) {
			continue
		}
		payload["probeDailyLimit"] = 0
		encoded, encodeErr := json.Marshal(payload)
		if encodeErr != nil {
			return encodeErr
		}
		if _, err = tx.Exec(`UPDATE model_pool_config SET config=? WHERE token_id=?`, string(encoded), item.tokenID); err != nil {
			return err
		}
	}
	if len(items) > 0 {
		if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('probe_daily_unlimited_v1')`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// migrateProbeLimitsOff 关闭存量配置里的全部探测预算：频率、发现配额与每日额度一起归零。
//
// 上一次迁移只把「每日额度」的旧默认（48/12）清零，但频率默认 2、发现默认 12 还留在
// 每一行旧配置里——界面上没设过，实际却仍按 2 次/分与 12 个新模型/天在挡。这里把三者
// 一起写成 0（不限），之后探测只受调度轮次与失败退避约束；操作员若显式写回正数，
// 迁移不会再次覆盖（用 schema_migrations 记名，一次性）。
func (s *Store) migrateProbeLimitsOff() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name='probe_limits_off_v1'`).Scan(&applied); err != nil {
		return err
	}
	if applied > 0 {
		return nil
	}
	rows, err := tx.Query(`SELECT token_id,config FROM model_pool_config`)
	if err != nil {
		return err
	}
	type poolRow struct {
		tokenID int64
		raw     string
	}
	items := []poolRow{}
	for rows.Next() {
		var item poolRow
		if err = rows.Scan(&item.tokenID, &item.raw); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, item := range items {
		payload := map[string]any{}
		if json.Unmarshal([]byte(item.raw), &payload) != nil || payload == nil {
			continue
		}
		payload["probeRatePerMinute"] = 0
		payload["discoveryDailyLimit"] = 0
		payload["probeDailyLimit"] = 0
		encoded, encodeErr := json.Marshal(payload)
		if encodeErr != nil {
			return encodeErr
		}
		if _, err = tx.Exec(`UPDATE model_pool_config SET config=? WHERE token_id=?`, string(encoded), item.tokenID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT INTO schema_migrations(name) VALUES('probe_limits_off_v1')`); err != nil {
		return err
	}
	return tx.Commit()
}
