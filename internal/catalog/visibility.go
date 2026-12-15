package catalog

import (
	"context"
	"sort"
	"time"

	"modelharbor/internal/domain"
)

// 可见性原因码（FR-DK-031/032、FR-RT-015）。
//
// 能精确对应 domain 常量的直接复用 domain 量；domain 没有对应量、但 FR-DK-032
// 明确要求的预览码在此定义。这里返回的是"最精确的静态阻塞点"：
//   - Explain 给 /v1/models 排查与预览使用；
//   - 预览接口再把它们收敛到 FR-DK-032 的模型侧封闭集合（PreviewReason）。
const (
	// ReasonKeyExpired 对应 FR-DK-008：到期后请求被拒，原因是 key_expired。
	ReasonKeyExpired = "key_expired"
	// ReasonModelDisallowed 对应 FR-DK-032：模型不在 Key 的 scope/旧 models 授权内。
	ReasonModelDisallowed = "model_disallowed"
	// ReasonCredentialMissing 对应 FR-DK-032 来源侧：上游 Key 没有凭证。
	ReasonCredentialMissing = "credential_missing"
	// ReasonSourceKeyDisabled 是"上游 Key 停用"（FR-DK-032 来源侧 key_disabled）。
	// 它与下游分发 Key 自身的 key_disabled 语义不同，故意分开命名，避免预览把
	// "上游 Key 停用"误报成"这把分发 Key 被停用"。
	ReasonSourceKeyDisabled = "source_key_disabled"
	// ReasonTokenMissing 对应 FR-DK-032 来源侧 token_missing：渠道引用的上游 Key 已不存在。
	ReasonTokenMissing = "token_missing"
	// ReasonProtocolUnsupported 对应 FR-DK-032/FR-POOL-030：没有可用的协议证据。
	ReasonProtocolUnsupported = "protocol_unsupported"
	// ReasonNoEnabledSource 对应 FR-DK-032：整条来源链（站点/账号/Key/渠道）都不可用。
	ReasonNoEnabledSource = "no_enabled_source"
)

// channelVerdict 描述一条渠道走到了哪一步，以及第一处不满足的原因。
// stage 越大表示越接近可用；取"走得最远"的渠道的原因，才能报出真正的阻塞点。
type channelVerdict struct {
	stage  int
	reason string
}

const (
	stageSourceAuthorization = iota + 1
	stageSourceChain
	stageModelEnabled
	stageModelAvailable
	stageBilling
	stageRate
	stageProtocol
	stageUsable
)

// Evaluator 是一次快照上针对单把 Key 的判定器：来源规则只编译一次，
// 对一个 Key 的多个模型/多次 Explain 复用（FR-DK-022：规则不落库，每次现算）。
type Evaluator struct {
	facts   *Facts
	key     domain.KeyPolicy
	now     time.Time
	sources *domain.SourceSet
}

// Evaluator 构造判定器；非法来源规则返回 *domain.ValidationError。
func (f *Facts) Evaluator(key domain.KeyPolicy, now time.Time) (*Evaluator, error) {
	set, err := domain.NewSourceSet(key)
	if err != nil {
		return nil, err
	}
	return &Evaluator{facts: f, key: key, now: now, sources: set}, nil
}

// Visible 返回该 Key 静态可见的全部路由名，按字典序升序（输出稳定）。
// Key 被停用/吊销/到期时返回空列表而不是错误：可见性回答"按配置能看到什么"。
func (e *Evaluator) Visible() []string {
	names := make([]string, 0, len(e.facts.Routes))
	for _, route := range e.facts.Routes {
		if ok, _ := e.Explain(route.Name); ok {
			names = append(names, route.Name)
		}
	}
	sort.Strings(names)
	return names
}

// Explain 判定单个模型（路由名）是否静态可见，并给出原因码（FR-DK-031/032）。
// 只算静态条件：冷却与探测失败不参与（FR-DK-031，AGENTS.md §3 不变量 8）。
func (e *Evaluator) Explain(model string) (bool, string) {
	// FR-DK-031：Key 启用/未吊销/未过期是可见性的第一道静态条件。
	switch {
	case e.key.Revoked || !e.key.Enabled:
		return false, domain.ReasonKeySourceDisabled // "key_disabled"
	case e.key.ExpiresAt != nil && !e.key.ExpiresAt.After(e.now):
		return false, ReasonKeyExpired
	}
	route, ok := e.facts.Route(model)
	if !ok {
		return false, domain.ReasonNoModel
	}
	if !route.Enabled {
		return false, domain.ReasonRouteDisabled
	}
	// FR-DK-013：scope 存在则 scope 说了算，否则回落旧版 models 精确名单。
	if allowed, _, _ := e.key.ModelsAllow(route.Name); !allowed {
		return false, ReasonModelDisallowed
	}
	best := channelVerdict{}
	for _, channel := range route.Channels {
		verdict := e.channelVerdict(channel)
		if verdict.stage > best.stage {
			best = verdict
		}
		if best.stage == stageUsable {
			return true, ""
		}
	}
	if best.reason == "" {
		// 没有任何渠道可评估（如路由没有渠道）：来源整体不可用。
		return false, ReasonNoEnabledSource
	}
	return false, best.reason
}

// channelVerdict 按 FR-DK-031 的静态条件顺序检查一条渠道，返回第一处不满足。
func (e *Evaluator) channelVerdict(channel domain.RouteChannel) channelVerdict {
	source := domain.Source{
		SiteID:      channel.SiteID,
		AccountID:   channel.AccountID,
		TokenID:     channel.TokenID,
		SiteName:    channel.SiteName,
		AccountName: channel.AccountName,
		TokenName:   channel.TokenName,
	}
	// FR-DK-017/018/021：来源授权只回答"是否在授权范围内"，不回答健康。
	if !e.sources.Allows(source) {
		return channelVerdict{stage: stageSourceAuthorization, reason: domain.ReasonSourceNotAllowed}
	}
	token, ok := e.facts.Tokens[channel.TokenID]
	if !ok {
		return channelVerdict{stage: stageSourceChain, reason: ReasonTokenMissing}
	}
	// FR-POOL-002：站点/账号/上游 Key 启用 + 有凭证，缺一不可。
	if !token.SiteEnabled {
		return channelVerdict{stage: stageSourceChain, reason: domain.ReasonSiteDisabled}
	}
	if !token.AccountEnabled {
		return channelVerdict{stage: stageSourceChain, reason: domain.ReasonAccountDisabled}
	}
	if !token.Token.Enabled {
		return channelVerdict{stage: stageSourceChain, reason: ReasonSourceKeyDisabled}
	}
	if !token.HasCredential {
		return channelVerdict{stage: stageSourceChain, reason: ReasonCredentialMissing}
	}
	if !channel.Enabled {
		return channelVerdict{stage: stageSourceChain, reason: domain.ReasonChannelDisabled}
	}
	// L1 目录：模型 enabled && available（FR-POOL-001/002）。
	models := e.facts.TokenModels[channel.TokenID]
	model, ok := models[channel.UpstreamModel]
	if !ok {
		return channelVerdict{stage: stageModelEnabled, reason: domain.ReasonModelNotAvailable}
	}
	if !model.Enabled {
		return channelVerdict{stage: stageModelEnabled, reason: domain.ReasonModelManuallyDisabled}
	}
	if !model.Available {
		return channelVerdict{stage: stageModelAvailable, reason: domain.ReasonModelNotAvailable}
	}
	// 计费：balance 且未过期（FR-DK-031 / FR-POOL-002）。
	settings := e.facts.TokenSettings[channel.TokenID]
	if ready, reason := settings.BillingReady(e.now); !ready {
		return channelVerdict{stage: stageBilling, reason: reason}
	}
	// 倍率窗口（FR-DK-023）：24h 日志倍率 → 人工锁定 → 快照 → 实际有效倍率；
	// 未知倍率不是"在范围内"。
	windowRate, _ := settings.WindowRate(e.now)
	if within, reason := e.key.RateWithin(windowRate); !within {
		return channelVerdict{stage: stageRate, reason: reason}
	}
	// 协议可承载：至少一个协议有 supported 且未过期的证据（FR-DK-031/FR-POOL-030）。
	if !e.protocolSupported(channel.TokenID, channel.UpstreamModel) {
		return channelVerdict{stage: stageProtocol, reason: ReasonProtocolUnsupported}
	}
	return channelVerdict{stage: stageUsable}
}

func (e *Evaluator) protocolSupported(tokenID int64, model string) bool {
	for _, protocol := range []string{
		domain.ProtocolChat, domain.ProtocolMessages, domain.ProtocolResponses, domain.ProtocolGemini,
	} {
		if e.facts.ProtocolSupport[EvidenceKey{TokenID: tokenID, Model: model, Protocol: protocol}] {
			return true
		}
	}
	return false
}

// Explain 是 Facts 上的便捷判定（预览与排查用）。
func (f *Facts) Explain(key domain.KeyPolicy, model string, now time.Time) (bool, string) {
	evaluator, err := f.Evaluator(key, now)
	if err != nil {
		// 存库的规则本应在保存时校验过；运行期非法规则按"不授权任何来源"处理（FR-DK-012）。
		return false, domain.ReasonSourceNotAllowed
	}
	return evaluator.Explain(model)
}

// Visible 是 Facts 上的便捷判定，按字典序升序返回。
func (f *Facts) Visible(key domain.KeyPolicy, now time.Time) []string {
	evaluator, err := f.Evaluator(key, now)
	if err != nil {
		return []string{}
	}
	return evaluator.Visible()
}

// Visible 用快照自身的时钟判定可见模型（FR-DK-031）；请求路径零联网。
func (c *Catalog) Visible(ctx context.Context, key domain.KeyPolicy) ([]string, error) {
	return c.VisibleAt(ctx, key, c.now())
}

// VisibleAt 用调用方给定的时刻判定可见模型（gateway 传请求开始时间，保证一次
// 请求内口径一致）。返回按字典序升序，读端可直接渲染。
func (c *Catalog) VisibleAt(ctx context.Context, key domain.KeyPolicy, now time.Time) ([]string, error) {
	facts, err := c.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	evaluator, err := facts.Evaluator(key, now)
	if err != nil {
		return nil, err
	}
	return evaluator.Visible(), nil
}

// Explain 供 /v1/models 与预览排查：返回静态可见性与原因码。
// 快照不可用时返回 routing_unavailable，而不是把"读不到"伪装成"不可见"。
func (c *Catalog) Explain(ctx context.Context, key domain.KeyPolicy, model string) (bool, string) {
	facts, err := c.Snapshot(ctx)
	if err != nil {
		return false, domain.ReasonRoutingUnavailable
	}
	return facts.Explain(key, model, c.now())
}

// PreviewReason 把 Explain 的精确原因收敛到 FR-DK-032 的模型侧封闭集合。
// 前端为每个码准备一条文案，因此这里只输出清单内的码；无法识别的原因按
// no_enabled_source 处理（都表示"静态条件不满足"，不会凭空放行）。
func PreviewReason(reason string) string {
	switch reason {
	case domain.ReasonKeySourceDisabled: // 下游 Key 停用/吊销
		return "key_disabled"
	case ReasonKeyExpired:
		return "key_expired"
	case domain.ReasonRouteDisabled:
		return "route_disabled"
	case ReasonModelDisallowed, domain.ReasonNoModel:
		return "model_disallowed"
	case domain.ReasonModelManuallyDisabled:
		return "model_disabled"
	case domain.ReasonModelNotAvailable:
		return "model_unavailable"
	case domain.ReasonBillingUnverified, domain.ReasonBillingExpired:
		return "billing_invalid"
	case domain.ReasonRateUnknown, domain.ReasonRateBelowMinimum, domain.ReasonRateAboveMaximum:
		return "rate_out_of_range"
	case ReasonProtocolUnsupported:
		return "protocol_unsupported"
	default:
		// source_not_allowed / site_disabled / account_disabled / source_key_disabled /
		// credential_missing / channel_disabled / token_missing 都归为来源不可用。
		return "no_enabled_source"
	}
}
