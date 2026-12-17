// Package upstreamsync 负责上游模型目录刷新与自动排探（MH-SPEC-02 §3.3/§3.5）。
//
// 职责边界：
//   - 通过 platform.Adapter 读取上游目录（FR-UP-028 的回退顺序由适配器实现）；
//   - 目录落库后保留人工禁用（FR-UP-029），并按 (模型 × 协议) 生成 pending 探测（FR-UP-030）；
//   - 更新 Key 的下次刷新时间与最近刷新结果，并递增目录版本（NFR-PERF-003）；
//   - 批量刷新串行逐 Key，单个失败不中断（FR-UP-020）。
//
// 不负责：管理面同步（快照/余额/倍率，M1）、真实探测执行（internal/modelpool）。
package upstreamsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"modelharbor/internal/bizclock"
	"modelharbor/internal/domain"
	"modelharbor/internal/persistence"
	"modelharbor/internal/platform"
	"modelharbor/internal/secure"
)

var (
	// ErrNoCredential 表示上游 Key 没有可用凭证（无法读取目录）。
	ErrNoCredential = errors.New("上游 Key 缺少凭证")

	// ErrModelsUnavailable 表示读取上游模型目录失败；调用方应保留旧目录并返回 502
	// （MH-SPEC-10 §5 upstream_models_failed）。
	ErrModelsUnavailable = errors.New("上游模型目录读取失败")
)

// Service 是目录刷新入口。依赖由集成层注入，字段允许为 nil 的部分见各辅助方法。
type Service struct {
	Store   *persistence.Store
	Vault   *secure.Vault
	Clock   *bizclock.Clock
	Adapter platform.Adapter
	Logger  *slog.Logger
	// OnDiscovered 在目录刷新成功后回调（用于唤醒探测 worker / 目录快照）。
	// 回调在 DiscoverToken 返回前同步执行。
	OnDiscovered func(tokenID int64)
}

// Result 是批量刷新时单个 Key 的结果（FR-UP-020：逐 Key 返回）。
type Result struct {
	TokenID     int64  `json:"tokenId"`
	TokenName   string `json:"tokenName"`
	AccountID   int64  `json:"accountId"`
	AccountName string `json:"accountName"`
	SiteID      int64  `json:"siteId"`
	SiteName    string `json:"siteName"`
	Models      int    `json:"models"`
	Error       string `json:"error,omitempty"`
}

// DiscoverToken 刷新一个上游 Key 的模型目录（FR-UP-028/029/030）：
//
//  1. 读取 Key、解密凭证、读取站点；
//  2. Adapter.ListModels 读取上游目录（失败保留旧目录）；
//  3. ReplaceTokenModels 落库（新模型默认启用，人工禁用不被覆盖）；
//  4. 对每个"仍被上游列出"的模型 × poolConfig.Protocols，没有 probe 记录时排入 pending；
//  5. 更新 next_refresh = now + RefreshMinutes、记录最近刷新、递增目录版本、触发回调。
func (s *Service) DiscoverToken(ctx context.Context, tokenID int64) ([]domain.TokenModel, error) {
	if s.Store == nil || s.Vault == nil || s.Adapter == nil {
		return nil, fmt.Errorf("upstreamsync: service dependencies are not configured")
	}
	token, err := s.Store.GetToken(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token.Credential) == "" {
		return nil, ErrNoCredential
	}
	plain, err := s.Vault.Decrypt(token.Credential)
	if err != nil {
		return nil, fmt.Errorf("解密上游 Key 凭证失败: %w", err)
	}
	if strings.TrimSpace(plain) == "" {
		return nil, ErrNoCredential
	}
	site, err := s.Store.GetSite(ctx, token.SiteID)
	if err != nil {
		return nil, err
	}

	now := s.now()
	names, err := s.Adapter.ListModels(ctx, site, plain)
	if err != nil {
		// 失败保留旧目录（FR-UP-015/FR-UP-020）；只记录分类，不写上游原文（NFR-SEC-010）。
		_ = s.Store.RecordPoolRefresh(ctx, tokenID, now, "upstream_models_failed")
		s.logger().Warn("upstream.models_failed",
			"tokenId", tokenID,
			"siteId", token.SiteID,
			"errorCode", "upstream_models_failed")
		return nil, fmt.Errorf("%w: %v", ErrModelsUnavailable, err)
	}

	models, err := s.Store.ReplaceTokenModels(ctx, tokenID, names)
	if err != nil {
		return nil, err
	}

	pool, err := s.Store.GetPoolState(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	config := pool.Config.Normalize()
	protocols := config.Protocols
	if len(protocols) == 0 {
		protocols = domain.DefaultModelPoolConfig().Protocols
	}

	due := now
	// FR-POOL-038：从未验证的组合入独立首探队列（建 pending 证据行 owner=first + 队列行），
	// 不再由主动探测的 discovery 档处理。队列有效期取全局设置。
	probeSettings, err := s.Store.GetProbeSettings(ctx)
	if err != nil {
		return nil, err
	}
	firstTTL := time.Duration(probeSettings.FirstQueueTTLHours) * time.Hour
	for _, model := range models {
		// 只给"仍被上游列出"的模型排探；手动禁用的模型也保留 pending 记录，
		// 由探测 worker 按 token_models.enabled 过滤（FR-UP-029：启用 ≠ 可用）。
		if !model.Available {
			continue
		}
		for _, protocol := range protocols {
			_, err := s.Store.GetProbe(ctx, tokenID, model.Name, protocol)
			if err == nil {
				continue // 已有记录（pending/passed/failed）不重置，避免清掉证据
			}
			if !errors.Is(err, persistence.ErrNotFound) {
				return nil, err
			}
			if err := s.Store.EnsureFirstProbe(ctx, tokenID, model.Name, protocol, due, firstTTL); err != nil {
				return nil, err
			}
		}
	}

	nextRefresh := now.Add(time.Duration(config.RefreshMinutes) * time.Minute)
	if _, err := s.Store.PutPoolState(ctx, tokenID, config, &nextRefresh, 0); err != nil {
		return nil, err
	}
	if err := s.Store.RecordPoolRefresh(ctx, tokenID, now, ""); err != nil {
		return nil, err
	}
	if _, err := s.Store.BumpCatalog(ctx); err != nil {
		return nil, err
	}
	if s.OnDiscovered != nil {
		s.OnDiscovered(tokenID)
	}
	s.logger().Info("upstream.catalog_refreshed",
		"tokenId", tokenID,
		"siteId", token.SiteID,
		"models", len(models),
		"protocols", len(protocols))
	return models, nil
}

// DiscoverAccount 串行刷新一个账号下所有 Key（FR-UP-020）。
func (s *Service) DiscoverAccount(ctx context.Context, accountID int64) ([]Result, error) {
	if _, err := s.Store.GetAccount(ctx, accountID); err != nil {
		return nil, err
	}
	tokens, err := s.Store.ListTokens(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return s.discoverTokens(ctx, tokens), nil
}

// DiscoverSite 串行刷新一个站点下所有账号的 Key（FR-UP-020）。
func (s *Service) DiscoverSite(ctx context.Context, siteID int64) ([]Result, error) {
	if _, err := s.Store.GetSite(ctx, siteID); err != nil {
		return nil, err
	}
	accounts, err := s.Store.ListAccounts(ctx, siteID)
	if err != nil {
		return nil, err
	}
	results := make([]Result, 0, len(accounts))
	for _, account := range accounts {
		tokens, err := s.Store.ListTokens(ctx, account.ID)
		if err != nil {
			results = append(results, Result{
				AccountID: account.ID, AccountName: account.Name,
				SiteID: siteID, SiteName: account.SiteName,
				Error: "读取账号下的上游 Key 失败",
			})
			continue
		}
		results = append(results, s.discoverTokens(ctx, tokens)...)
	}
	return results, nil
}

// DiscoverAll 串行刷新全部站点/账号/Key（FR-UP-020）。
func (s *Service) DiscoverAll(ctx context.Context) ([]Result, error) {
	sites, err := s.Store.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	var results []Result
	for _, site := range sites {
		accounts, err := s.Store.ListAccounts(ctx, site.ID)
		if err != nil {
			results = append(results, Result{SiteID: site.ID, SiteName: site.Name, Error: "读取站点账号失败"})
			continue
		}
		for _, account := range accounts {
			tokens, err := s.Store.ListTokens(ctx, account.ID)
			if err != nil {
				results = append(results, Result{
					AccountID: account.ID, AccountName: account.Name,
					SiteID: site.ID, SiteName: site.Name,
					Error: "读取账号下的上游 Key 失败",
				})
				continue
			}
			results = append(results, s.discoverTokens(ctx, tokens)...)
		}
	}
	return results, nil
}

func (s *Service) discoverTokens(ctx context.Context, tokens []domain.UpstreamToken) []Result {
	results := make([]Result, 0, len(tokens))
	for _, token := range tokens {
		models, err := s.DiscoverToken(ctx, token.ID)
		result := Result{
			TokenID:     token.ID,
			TokenName:   token.Name,
			AccountID:   token.AccountID,
			AccountName: token.AccountName,
			SiteID:      token.SiteID,
			SiteName:    token.SiteName,
			Models:      len(models),
		}
		if err != nil {
			result.Error = describeError(err)
			s.logger().Warn("upstream.discover_failed",
				"tokenId", token.ID,
				"errorCode", errorClass(err))
		}
		results = append(results, result)
	}
	return results
}

// describeError 输出可读原因，不包含凭证、上游原文或完整 URL（NFR-SEC-010）。
func describeError(err error) string {
	switch {
	case errors.Is(err, ErrModelsUnavailable):
		return "上游模型目录读取失败"
	case errors.Is(err, ErrNoCredential):
		return "上游 Key 缺少凭证"
	case errors.Is(err, persistence.ErrNotFound):
		return "记录不存在"
	default:
		return "目录刷新失败"
	}
}

// errorClass 返回稳定错误分类，供日志与接口使用。
func errorClass(err error) string {
	switch {
	case errors.Is(err, ErrModelsUnavailable):
		return "upstream_models_failed"
	case errors.Is(err, ErrNoCredential):
		return "account_token_disabled"
	case errors.Is(err, persistence.ErrNotFound):
		return "not_found"
	default:
		return "storage_error"
	}
}

func (s *Service) now() time.Time {
	if s.Clock != nil {
		return s.Clock.Now()
	}
	return time.Now().UTC()
}

func (s *Service) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}
