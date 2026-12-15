package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"modelharbor/internal/domain"
)

// 上游 Key 管理/核验的哨兵错误（docs/plan-m4.md §5）。
var (
	// ErrTokenRouted 表示上游 Key 仍被路由渠道引用，删除闸门拒绝（FR-UP-037）。
	ErrTokenRouted = errors.New("invocation key is still referenced by a route")
	// ErrBillingManual 表示计费设置归操作员所有（billingSource=manual），核验不得覆盖（FR-UP-017）。
	ErrBillingManual = errors.New("billing configuration is operator-owned")
	// ErrBillingInspectionStale 表示核验开始时依据的账号管理代次已经变化，结果不得落库。
	ErrBillingInspectionStale = errors.New("billing inspection evidence is stale")
	// ErrBillingTokenGone 表示核验目标 Key 已在上游调用期间被删除。
	ErrBillingTokenGone = errors.New("billing target key no longer exists")
)

// queryRower 抽象 *sql.DB / *sql.Tx 的单行查询能力（同包内部使用）。
type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// sanitizeTokenSettings 清空瞬时字段：LogRate/LogRateAt/LogRateMatchedAt 只由
// token_log_rates 在读取时填充，绝不写入 token_gateway_settings（docs/plan-m4.md §3）。
func sanitizeTokenSettings(v domain.TokenGatewaySettings) domain.TokenGatewaySettings {
	v.LogRate = nil
	v.LogRateAt = ""
	v.LogRateMatchedAt = ""
	return v
}

// marshalTokenSettings 把计费设置编码为落库 JSON（先清空瞬时字段）。
func marshalTokenSettings(v domain.TokenGatewaySettings) (string, error) {
	raw, err := json.Marshal(sanitizeTokenSettings(v))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// tokenLogRate 读取某 Key 最近一条实测日志倍率（按 occurred_at 倒序，时间相同取较新写入）。
// 返回的 rate 无法解析或越界时为 nil；occurred/matched 为落库的 RFC3339 文本。
func tokenLogRate(ctx context.Context, q queryRower, tokenID int64) (rate *float64, occurredAt, matchedAt string, err error) {
	var rateRaw string
	err = q.QueryRowContext(ctx, `
		SELECT rate, occurred_at, matched_at FROM token_log_rates
		WHERE token_id=? ORDER BY julianday(occurred_at) DESC, id DESC LIMIT 1`, tokenID).
		Scan(&rateRaw, &occurredAt, &matchedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", "", nil
	}
	if err != nil {
		return nil, "", "", wrap("read token log rate", err)
	}
	if v, parseErr := strconv.ParseFloat(strings.TrimSpace(rateRaw), 64); parseErr == nil && usableRateValue(v) {
		rate = &v
	}
	return rate, occurredAt, matchedAt, nil
}

// TokenUpstreamID 返回本地 Key 绑定的上游 Key 编号（FR-UP-026/027）：
// 优先读 account_tokens.upstream_id；为 0 时回退到最近快照中 localTokenId 对应的 Key ID
// （兼容 upstream_id 列引入前导入的旧行）。未绑定返回 0；Key 不存在 → ErrNotFound。
func (s *Store) TokenUpstreamID(ctx context.Context, tokenID int64) (int64, error) {
	var upstream, accountID int64
	if err := s.db.QueryRowContext(ctx, `SELECT upstream_id, account_id FROM account_tokens WHERE id=?`, tokenID).
		Scan(&upstream, &accountID); err != nil {
		return 0, wrap("read token upstream id", err)
	}
	if upstream > 0 {
		return upstream, nil
	}
	state, err := s.ManagementState(ctx, accountID)
	if err != nil {
		return 0, err
	}
	if state.Snapshot != nil {
		for _, key := range state.Snapshot.Keys {
			if key.LocalTokenID == tokenID {
				return key.ID, nil
			}
		}
	}
	return 0, nil
}

// TokenOwner 返回 Key 所属的站点与账号（不写库、不联网；不返回明文凭证）。
// 站点选项一并解码，供写回上游时复用代理/自定义请求头（FR-UP-025/027）。
func (s *Store) TokenOwner(ctx context.Context, tokenID int64) (domain.Site, domain.Account, error) {
	var site domain.Site
	var account domain.Account
	var options, siteCreated, accountCreated string
	var siteEnabled, accountEnabled int
	err := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.name, s.platform, s.base_url, s.enabled, s.options, s.created_at,
		       a.id, a.site_id, a.name, a.credential, a.enabled, a.created_at, a.management_epoch
		FROM account_tokens t
		JOIN accounts a ON a.id = t.account_id
		JOIN sites s ON s.id = a.site_id
		WHERE t.id=?`, tokenID).
		Scan(&site.ID, &site.Name, &site.Platform, &site.BaseURL, &siteEnabled, &options, &siteCreated,
			&account.ID, &account.SiteID, &account.Name, &account.Credential, &accountEnabled, &accountCreated, &account.ManagementEpoch)
	if err != nil {
		return site, account, wrap("load token owner", err)
	}
	site.Enabled = intBool(siteEnabled)
	site.CreatedAt = parseTime(siteCreated)
	if err := decodeJSON(options, &site.Options); err != nil {
		return site, account, wrap("decode site options", err)
	}
	account.Enabled = intBool(accountEnabled)
	account.CreatedAt = parseTime(accountCreated)
	account.HasManagementCredential = account.Credential != ""
	return site, account, nil
}

// TokenSecret 解密一把调用 Key 的完整密钥（管理员明文核对，FR-UP-027）。
// 未保存密钥副本 → ErrSecretUnavailable；Key 不存在 → ErrNotFound。
func (s *Store) TokenSecret(ctx context.Context, tokenID int64) (string, error) {
	var cipher string
	if err := s.db.QueryRowContext(ctx, `SELECT credential FROM account_tokens WHERE id=?`, tokenID).Scan(&cipher); err != nil {
		return "", wrap("load token secret", err)
	}
	if cipher == "" {
		return "", ErrSecretUnavailable
	}
	plain, err := s.decrypt(cipher)
	if err != nil {
		return "", err
	}
	if plain == "" {
		return "", ErrSecretUnavailable
	}
	return plain, nil
}

// UpdateTokenName 只改本地 Key 名称（写回上游成功后由调用方调用；FR-UP-027）。
// 空名称/超长（>180 字节）→ *domain.ValidationError（invalid_token_name）；
// 同账号重名 → ErrDuplicate；Key 不存在 → ErrNotFound。
func (s *Store) UpdateTokenName(ctx context.Context, tokenID int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.Invalid(domain.CodeInvalidTokenName, "Key 名称不能为空")
	}
	if len(name) > 180 {
		return domain.Invalid(domain.CodeInvalidTokenName, "Key 名称不能超过 180 字节")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE account_tokens SET name=? WHERE id=?`, name, tokenID)
	if err != nil {
		return wrap("update token name", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrap("update token name rows", err)
	} else if n == 0 {
		return ErrNotFound
	}
	s.bumpCatalogFromWrite(ctx)
	return nil
}

// EnableTokensByUpstream 仅启用匹配 upstream_id 的本地 Key（按分组批量创建后启用新建的 Key；
// 不影响其他本地开关）。返回本次由停用变为启用的数量。
func (s *Store) EnableTokensByUpstream(ctx context.Context, accountID int64, upstreamIDs []int64) (int, error) {
	if accountID <= 0 || len(upstreamIDs) == 0 {
		return 0, nil
	}
	enabled := 0
	seen := make(map[int64]bool, len(upstreamIDs))
	for _, upstreamID := range upstreamIDs {
		if upstreamID <= 0 || seen[upstreamID] {
			continue
		}
		seen[upstreamID] = true
		res, err := s.db.ExecContext(ctx, `
			UPDATE account_tokens SET enabled=1 WHERE account_id=? AND upstream_id=? AND enabled=0`,
			accountID, upstreamID)
		if err != nil {
			return enabled, wrap("enable tokens by upstream", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return enabled, wrap("enable tokens rows affected", err)
		}
		enabled += int(n)
	}
	if enabled > 0 {
		s.bumpCatalogFromWrite(ctx)
	}
	return enabled, nil
}

// TokenRouted 报告该 Key 是否仍被路由渠道引用（删除闸门，FR-UP-037）。
func (s *Store) TokenRouted(ctx context.Context, tokenID int64) (bool, error) {
	n, err := s.CountChannelsForToken(ctx, tokenID)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ApplyBillingInspection 落库一次现场计费核验的结果（FR-UP-031/032；docs/plan-m4.md §5.4）：
//
//   - 事务内校验账号 management_epoch == expectedEpoch（否则 ErrBillingInspectionStale）；
//   - Key 已被删除 → ErrBillingTokenGone；
//   - 当前 billingSource=manual → 返回当前设置与 ErrBillingManual（不覆盖人工配置）；
//   - 合并时保留 Concurrency/RPMLimit/ManualRate/SnapshotRate/MaxAccountInflight；
//     瞬时倍率字段不落库，返回值按 token_log_rates 最新一条回填。
func (s *Store) ApplyBillingInspection(ctx context.Context, tokenID int64, next domain.TokenGatewaySettings, expectedEpoch int64) (domain.TokenGatewaySettings, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.TokenGatewaySettings{}, wrap("begin billing inspection", err)
	}
	defer tx.Rollback()

	var epoch int64
	err = tx.QueryRowContext(ctx, `
		SELECT a.management_epoch FROM account_tokens t JOIN accounts a ON a.id=t.account_id WHERE t.id=?`, tokenID).
		Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.TokenGatewaySettings{}, ErrBillingTokenGone
	}
	if err != nil {
		return domain.TokenGatewaySettings{}, wrap("load billing target", err)
	}
	if epoch != expectedEpoch {
		return domain.TokenGatewaySettings{}, ErrBillingInspectionStale
	}

	current, hasCurrent, err := loadTokenSettingsTx(ctx, tx, tokenID)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	if hasCurrent && current.BillingSource == domain.BillingSourceManual {
		return current, ErrBillingManual
	}
	merged := next
	if hasCurrent {
		// 并发/RPM/人工倍率/快照倍率属于操作员或快照，核验只回答"现在实际倍率是多少"。
		merged.Concurrency = current.Concurrency
		merged.RPMLimit = current.RPMLimit
		merged.ManualRate = current.ManualRate
		merged.SnapshotRate = current.SnapshotRate
		merged.MaxAccountInflight = current.MaxAccountInflight
	}
	if err := saveTokenSettingsTx(ctx, tx, tokenID, merged); err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	rate, rateAt, matchedAt, err := tokenLogRate(ctx, tx, tokenID)
	if err != nil {
		return domain.TokenGatewaySettings{}, err
	}
	merged.LogRate, merged.LogRateAt, merged.LogRateMatchedAt = rate, rateAt, matchedAt
	if err := tx.Commit(); err != nil {
		return domain.TokenGatewaySettings{}, wrap("commit billing inspection", err)
	}
	s.bumpCatalogFromWrite(ctx)
	return merged, nil
}
