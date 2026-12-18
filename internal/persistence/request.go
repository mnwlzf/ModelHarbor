package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"modelharbor/internal/domain"
)

// ----------------------------- 请求与尝试 -----------------------------

func (s *Store) CreateRequest(ctx context.Context, rec domain.RequestRecord) (int64, error) {
	status := rec.Status
	if status == "" {
		status = domain.RequestRunning
	}
	if rec.StartedAt.IsZero() {
		rec.StartedAt = time.Now()
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO proxy_requests(key_id, route_id, started_at, status, reserved_micro, settled_micro, data)
		VALUES(?,?,?,?,?,?,?)`,
		nullableID(rec.KeyID), nullableID(rec.RouteID), FormatTime(rec.StartedAt), status,
		nullInt64(rec.ReservedMicro), nullInt64(rec.SettledMicro), jsonString(rec.Data))
	if err != nil {
		return 0, wrap("create request", err)
	}
	return res.LastInsertId()
}

func nullableID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

func (s *Store) FinishRequest(ctx context.Context, id int64, status string, settled *int64, data domain.RequestData) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE proxy_requests SET status=?, settled_micro=?, data=? WHERE id=?`,
		status, nullInt64(settled), jsonString(data), id)
	return execAffected(res, err)
}

func (s *Store) AddAttempt(ctx context.Context, a domain.Attempt) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO proxy_attempts(request_id, sequence, token_id, channel_id, status, data)
		VALUES(?,?,?,?,?,?)`,
		a.RequestID, a.Sequence, a.TokenID, a.ChannelID, a.Status, jsonString(a.Data))
	return wrap("add attempt", err)
}

func (s *Store) requestWhere(f domain.RequestFilter) (string, []any) {
	where := " WHERE 1=1"
	var args []any
	if f.KeyID > 0 {
		where += " AND key_id = ?"
		args = append(args, f.KeyID)
	}
	if f.Status != "" {
		where += " AND status = ?"
		args = append(args, f.Status)
	}
	if f.From != nil {
		where += " AND started_at >= ?"
		args = append(args, FormatTime(*f.From))
	}
	if f.To != nil {
		where += " AND started_at < ?"
		args = append(args, FormatTime(*f.To))
	}
	return where, args
}

func (s *Store) ListRequests(ctx context.Context, f domain.RequestFilter) ([]domain.RequestRecord, error) {
	// FR-BILL-035: include upstream actual costs after reconciliation.
	f = f.Normalize()
	all, err := s.listAllRequests(ctx, f)
	if err != nil {
		return nil, err
	}
	start := (f.Page - 1) * f.PageSize
	if start >= len(all) {
		return []domain.RequestRecord{}, nil
	}
	end := start + f.PageSize
	if end > len(all) {
		end = len(all)
	}
	page := make([]*domain.RequestRecord, 0, end-start)
	for i := start; i < end; i++ {
		page = append(page, &all[i])
	}
	if err := s.attachUpstreamActualCosts(ctx, page); err != nil {
		return nil, err
	}
	return all[start:end], nil
}

// FR-BILL-035: attachUpstreamActualCosts adds exact upstream actual_cost totals only when every
// billed attempt for a request has been reconciled and has an actual amount.
func (s *Store) attachUpstreamActualCosts(ctx context.Context, records []*domain.RequestRecord) error {
	if len(records) == 0 {
		return nil
	}
	ids := make([]any, len(records))
	placeholders := make([]string, len(records))
	byID := make(map[int64]int, len(records))
	for i, record := range records {
		ids[i] = record.ID
		placeholders[i] = "?"
		byID[record.ID] = i
	}
	query := `SELECT p.request_id,
		CASE
			WHEN COUNT(*) = SUM(CASE WHEN p.status='matched' AND json_extract(p.billing, '$.costSource')='actual' AND json_type(p.billing, '$.actualCostUsd')='text' THEN 1 ELSE 0 END)
			THEN json_group_array(json_extract(p.billing, '$.actualCostUsd'))
			ELSE NULL
		END
		FROM billing_pending p WHERE p.request_id IN (` + strings.Join(placeholders, ",") + `)
		GROUP BY p.request_id`
	rows, err := s.db.QueryContext(ctx, query, ids...)
	if err != nil {
		return wrap("read request upstream actual cost", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw sql.NullString
		if err := rows.Scan(&id, &raw); err != nil {
			return wrap("scan request upstream actual cost", err)
		}
		if !raw.Valid || raw.String == "" {
			continue
		}
		var parts []*string
		if err := json.Unmarshal([]byte(raw.String), &parts); err != nil {
			return wrap("decode request upstream actual cost", err)
		}
		if total, ok := domain.SumCosts(parts...); ok {
			records[byID[id]].UpstreamActualCostUSD = total
		}
	}
	return wrap("read request upstream actual cost", rows.Err())
}

func (s *Store) listAllRequests(ctx context.Context, f domain.RequestFilter) ([]domain.RequestRecord, error) {
	where, args := s.requestWhere(f)
	resolver, err := s.ModelNameResolver(ctx)
	if err != nil {
		return nil, err
	}
	filterModel := ""
	if strings.TrimSpace(f.Model) != "" {
		filterModel = resolver.Canonical(f.Model)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(key_id,0), COALESCE(route_id,0), started_at, status, reserved_micro, settled_micro, data
		FROM proxy_requests`+where+` ORDER BY id DESC`, args...)
	if err != nil {
		return nil, wrap("list requests", err)
	}
	defer rows.Close()
	var all []domain.RequestRecord
	for rows.Next() {
		var rec domain.RequestRecord
		var started, raw string
		var reserved, settled sql.NullInt64
		if err := rows.Scan(&rec.ID, &rec.KeyID, &rec.RouteID, &started, &rec.Status, &reserved, &settled, &raw); err != nil {
			return nil, wrap("scan request", err)
		}
		rec.StartedAt = parseTime(started)
		rec.ReservedMicro = ptrIfValid(reserved)
		rec.SettledMicro = ptrIfValid(settled)
		if err := decodeJSON(raw, &rec.Data); err != nil {
			return nil, wrap("decode request", err)
		}
		// FR-POOL-036：历史请求记录可能保存大小写不同的原始模型名，读取时归一后再筛选/聚合。
		normalizeRequestModels(&rec.Data, resolver)
		all = append(all, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list requests", err)
	}
	// 模型与切换标记存在 data JSON 中，M0 在内存里过滤（数据量小；后续迁移为列）。
	filtered := all[:0]
	for _, rec := range all {
		if filterModel != "" && rec.Data.Model != filterModel {
			continue
		}
		// FR-UI-015：平台由请求公开模型名归类（FR-POOL-036 归一后），不落库、不改写历史。
		if f.Platform != "" && domain.ModelPlatformFor(rec.Data.Model) != f.Platform {
			continue
		}
		if f.Switched && len(rec.Data.Attempts) <= 1 {
			continue
		}
		filtered = append(filtered, rec)
	}
	return filtered, nil
}

func (s *Store) CountRequests(ctx context.Context, f domain.RequestFilter) (int, error) {
	list, err := s.listAllRequests(ctx, f)
	return len(list), err
}

func (s *Store) GetRequest(ctx context.Context, id int64) (domain.RequestRecord, error) {
	var rec domain.RequestRecord
	var started, raw string
	var reserved, settled sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, COALESCE(key_id,0), COALESCE(route_id,0), started_at, status, reserved_micro, settled_micro, data
		FROM proxy_requests WHERE id=?`, id).
		Scan(&rec.ID, &rec.KeyID, &rec.RouteID, &started, &rec.Status, &reserved, &settled, &raw)
	if err != nil {
		return rec, wrap("get request", err)
	}
	rec.StartedAt = parseTime(started)
	rec.ReservedMicro = ptrIfValid(reserved)
	rec.SettledMicro = ptrIfValid(settled)
	if err := decodeJSON(raw, &rec.Data); err != nil {
		return rec, wrap("decode request", err)
	}
	if err := s.attachUpstreamActualCosts(ctx, []*domain.RequestRecord{&rec}); err != nil {
		return rec, err
	}
	if resolver, err := s.ModelNameResolver(ctx); err != nil {
		return rec, err
	} else {
		normalizeRequestModels(&rec.Data, resolver)
	}
	attempts, err := s.ListAttempts(ctx, id)
	if err != nil {
		return rec, err
	}
	rec.Attempts = attempts
	rec.Data.Attempts = attempts
	return rec, nil
}

// normalizeRequestModels 统一请求公开维度模型名；attempts.upstreamModel 保留原始上游名不在此处改写。
func normalizeRequestModels(data *domain.RequestData, resolver domain.ModelNameResolver) {
	data.Model = resolver.Canonical(data.Model)
	data.Platform = ""
	if data.Model != "" {
		data.Platform = domain.ModelPlatformFor(data.Model)
	}
	for i := range data.Decision.Candidates {
		data.Decision.Candidates[i].PublicModel = resolver.Canonical(data.Decision.Candidates[i].PublicModel)
	}
}

func (s *Store) ListAttempts(ctx context.Context, requestID int64) ([]domain.Attempt, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, request_id, sequence, token_id, channel_id, status, data
		FROM proxy_attempts WHERE request_id=? ORDER BY sequence`, requestID)
	if err != nil {
		return nil, wrap("list attempts", err)
	}
	defer rows.Close()
	var out []domain.Attempt
	for rows.Next() {
		var a domain.Attempt
		var raw string
		if err := rows.Scan(&a.ID, &a.RequestID, &a.Sequence, &a.TokenID, &a.ChannelID, &a.Status, &raw); err != nil {
			return nil, wrap("scan attempt", err)
		}
		if err := decodeJSON(raw, &a.Data); err != nil {
			return nil, wrap("decode attempt", err)
		}
		out = append(out, a)
	}
	return out, wrap("list attempts", rows.Err())
}

func ptrIfValid(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

// RequestSummary 是 GET /requests/summary 的本地聚合（FR-RT-032 / MH-SPEC-10 §3.4）。
type RequestSummary struct {
	Total        int            `json:"total"`
	Switched     int            `json:"switched"`
	ByStatus     map[string]int `json:"byStatus"`
	Reasons      map[string]int `json:"reasons"`
	Models       map[string]int `json:"models"`
	InputTokens  int64          `json:"inputTokens"`
	OutputTokens int64          `json:"outputTokens"`
	UsageKnown   int            `json:"usageKnown"`
	AverageMS    int64          `json:"durationMs"`
}

func (s *Store) SummarizeRequests(ctx context.Context, f domain.RequestFilter) (RequestSummary, error) {
	list, err := s.listAllRequests(ctx, f)
	if err != nil {
		return RequestSummary{}, err
	}
	out := RequestSummary{
		ByStatus: map[string]int{}, Reasons: map[string]int{}, Models: map[string]int{},
	}
	var totalMS int64
	for _, rec := range list {
		out.Total++
		out.ByStatus[rec.Status]++
		out.Models[rec.Data.Model]++
		if len(rec.Data.Attempts) > 1 {
			out.Switched++
		}
		for _, c := range rec.Data.Decision.Candidates {
			if c.Reason != domain.ReasonEligible {
				out.Reasons[c.Reason]++
			}
		}
		if rec.Data.Usage != nil {
			if rec.Data.Usage.PromptTokens != nil && rec.Data.Usage.CompletionTokens != nil {
				out.UsageKnown++
				out.InputTokens += *rec.Data.Usage.PromptTokens
				out.OutputTokens += *rec.Data.Usage.CompletionTokens
			}
		}
		totalMS += rec.Data.DurationMS
	}
	if out.Total > 0 {
		out.AverageMS = totalMS / int64(out.Total)
	}
	return out, nil
}

// ----------------------------- 冷却与全局设置 -----------------------------

func (s *Store) ListActiveCooldowns(ctx context.Context, now time.Time) ([]domain.Cooldown, error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE until_at <= ?`, FormatTime(now)); err != nil {
		return nil, wrap("purge cooldowns", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT scope, until_at, reason FROM gateway_cooldowns ORDER BY scope`)
	if err != nil {
		return nil, wrap("list cooldowns", err)
	}
	defer rows.Close()
	var out []domain.Cooldown
	for rows.Next() {
		var c domain.Cooldown
		var until string
		var reason sql.NullString
		if err := rows.Scan(&c.Scope, &until, &reason); err != nil {
			return nil, wrap("scan cooldown", err)
		}
		c.UntilAt = parseTime(until)
		c.Reason = reason.String
		out = append(out, c)
	}
	return out, wrap("list cooldowns", rows.Err())
}

func (s *Store) SetCooldown(ctx context.Context, scope string, until time.Time, reason string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO gateway_cooldowns(scope, until_at, reason) VALUES(?,?,?)
		ON CONFLICT(scope) DO UPDATE SET until_at=excluded.until_at, reason=excluded.reason`,
		scope, FormatTime(until), nullString(reason))
	return wrap("set cooldown", err)
}

// ResetCooldown 记录人工解除（写入 gateway_cooldown_resets 供审计），并删除冷却。
func (s *Store) ResetCooldown(ctx context.Context, scope string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin reset cooldown", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM gateway_cooldowns WHERE scope=?`, scope); err != nil {
		return wrap("delete cooldown", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO gateway_cooldown_resets(scope, at) VALUES(?,?)
		ON CONFLICT(scope) DO UPDATE SET at=excluded.at`, scope, nowString()); err != nil {
		return wrap("record cooldown reset", err)
	}
	return wrap("commit reset cooldown", tx.Commit())
}

func (s *Store) GetGatewaySettings(ctx context.Context) (domain.GatewaySettings, error) {
	out := domain.DefaultGatewaySettings()
	rows, err := s.db.QueryContext(ctx, `SELECT name, value FROM gateway_settings`)
	if err != nil {
		return out, wrap("get gateway settings", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return out, wrap("scan gateway settings", err)
		}
		switch name {
		case "gate.policy":
			if value != "" {
				out.GatePolicy = value
			}
		case "capability.softTtl":
			seconds, err := strconv.Atoi(value)
			if err == nil && seconds > 0 {
				out.CapabilitySoftTTL = seconds
			}
		}
	}
	return out, wrap("get gateway settings", rows.Err())
}

func (s *Store) PutGatewaySettings(ctx context.Context, settings domain.GatewaySettings) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("begin gateway settings", err)
	}
	defer tx.Rollback()
	for name, value := range map[string]string{
		"gate.policy":        settings.GatePolicy,
		"capability.softTtl": strconv.Itoa(settings.CapabilitySoftTTL),
	} {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO gateway_settings(name, value) VALUES(?,?)
			ON CONFLICT(name) DO UPDATE SET value=excluded.value`, name, value); err != nil {
			return wrap("put gateway settings", err)
		}
	}
	return wrap("commit gateway settings", tx.Commit())
}
