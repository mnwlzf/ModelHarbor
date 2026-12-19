// Package domain 定义 ModelHarbor 重写的共享事实类型与准入规则。
//
// 这里不依赖持久层、HTTP 或上游适配器：所有包都只向下依赖本包，避免循环引用。
// 需求编号见 docs/03、04、05、06、10。
package domain

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 平台枚举（FR-UP-001：数据库约束只允许这两个值）。
const (
	PlatformSub2API = "sub2api"
	PlatformNewAPI  = "new-api"
)

// 对外/上游协议（MH-SPEC-06）。
const (
	ProtocolChat      = "chat"
	ProtocolMessages  = "messages"
	ProtocolResponses = "responses"
	ProtocolGemini    = "gemini"
)

// 探测状态（MH-SPEC-04 §2.2）。
const (
	ProbePending = "pending"
	ProbePassed  = "passed"
	ProbeFailed  = "failed"
	ProbeRetry   = "retry"
)

// 协议证据状态（MH-SPEC-04 FR-POOL-030/031）。
const (
	SupportSupported   = "supported"
	SupportUnsupported = "unsupported"
)

// 请求状态（MH-SPEC-05 §6 状态语言 / MH-SPEC-06 FR-PROTO-027）。
const (
	RequestRunning   = "running"
	RequestSucceeded = "succeeded"
	RequestFailed    = "failed"
	RequestUnknown   = "outcome_unknown"
	RequestCancelled = "cancelled"
)

// 计费模式（FR-UP-031 / FR-POOL-002）。
const (
	BillingBalance      = "balance"
	BillingSubscription = "subscription"
	BillingUnknown      = "unknown"
)

// 调度策略（FR-RT-011）。
const (
	StrategyPriority   = "priority"
	StrategyRoundRobin = "round_robin"
	StrategyFairShare  = "fair_share"
	StrategyCostFirst  = "cost_first"
	StrategyStable     = "stable_first"
	StrategyBalanced   = "balanced"
)

// 候选原因码（FR-RT-015 / §4.3）。M0 只使用其中可判定的子集。
const (
	ReasonEligible                   = "eligible"
	ReasonKeyDisabled                = "downstream_key_disabled"
	ReasonRouteNotAllowed            = "route_not_allowed"
	ReasonRouteDisabled              = "route_disabled"
	ReasonChannelDisabled            = "channel_disabled"
	ReasonSiteDisabled               = "site_disabled"
	ReasonAccountDisabled            = "account_disabled"
	ReasonKeySourceDisabled          = "key_disabled"
	ReasonModelManuallyDisabled      = "model_manually_disabled"
	ReasonSourceNotAllowed           = "source_not_allowed"
	ReasonSubscriptionNotSupported   = "subscription_not_supported"
	ReasonBillingUnverified          = "billing_mode_unverified"
	ReasonBillingExpired             = "billing_metadata_expired"
	ReasonProtocolUnsupported        = "protocol_conversion_unsupported"
	ReasonCapabilityUnverified       = "request_capability_unverified"
	ReasonEvidenceFailed             = "evidence_failed"
	ReasonAlreadyAttempted           = "already_attempted"
	ReasonRateUnknown                = "effective_rate_unknown"
	ReasonRateBelowMinimum           = "effective_rate_below_minimum"
	ReasonRateAboveMaximum           = "effective_rate_above_maximum"
	ReasonModelNotAvailable          = "model_not_available"
	ReasonRequestCostLimit           = "request_cost_limit"
	ReasonBudgetRequiresKnownPrice   = "budget_requires_known_price"
	ReasonBudgetExceeded             = "budget_exceeded"
	ReasonConcurrencyFull            = "upstream_concurrency_full"
	ReasonCooldownActive             = "cooldown_active"
	ReasonAllCoolingFallback         = "all_cooling_fallback"
	ReasonNoEligibleUpstream         = "no_eligible_upstream"
	ReasonCandidateRetryExhausted    = "candidate_retry_exhausted"
	ReasonRoutingUnavailable         = "routing_unavailable"
	ReasonAttemptLogUnavailable      = "attempt_log_unavailable"
	ReasonUpstreamStreamIncomplete   = "upstream_stream_incomplete"
	ReasonUpstreamNotSSE             = "upstream_not_sse"
	ReasonUpstreamStreamLineTooBig   = "upstream_stream_line_too_large"
	ReasonUpstreamExecutionStopped   = "upstream_execution_interrupted"
	ReasonRequestDeadlineExceeded    = "request_deadline_exceeded"
	ReasonRequestCancelled           = "request_cancelled"
	ReasonKeyDisabledDuringRequest   = "key_disabled_during_request"
	ReasonUnsupportedEndpoint        = "unsupported_endpoint"
	ReasonContinuationNotEnabled     = "continuation_not_enabled"
	ReasonContinuationStateUnavail   = "continuation_state_unavailable"
	ReasonContinuationContextLimit   = "continuation_context_limit"
	ReasonUpstreamSourceChanged      = "upstream_source_changed"
	ReasonInvalidConversation        = "invalid_conversation"
	ReasonCostOverflow               = "cost_overflow"
	ReasonCandidateStale             = "candidate_stale"
	ReasonKeyLimitOrBudgetExceeded   = "key_limit_or_budget_exceeded"
	ReasonNoModel                    = "no_model"
	ReasonModelNotConfirmed          = "model_not_confirmed"
	ReasonUpstreamRecoveryPending    = "upstream_recovery_pending"
	ReasonUnknownAllowed             = "unknown_allowed"
	ReasonDegraded                   = "degraded"
	ReasonMediaConversionUnsupported = "media_conversion_unsupported"
	ReasonRequestCapabilityFailed    = "request_capability_failed"
	// FR-RT-014：成本优先的门槛原因（M3 补齐）。
	ReasonCostRequiresKnownPrice    = "cost_requires_known_price"
	ReasonCostReliabilityBelowFloor = "cost_reliability_below_floor"

	// M4 上游状态时效过滤（FR-UP-016/038，docs/plan-m4.md §5.4/§8）。
	ReasonUpstreamStatusExpired         = "upstream_status_expired"
	ReasonUpstreamStatusUnverified      = "upstream_status_unverified"
	ReasonUpstreamAccountUnavailable    = "upstream_account_unavailable"
	ReasonUpstreamBalanceExhausted      = "upstream_balance_exhausted"
	ReasonUpstreamKeyIdentityUnverified = "upstream_key_identity_unverified"
	ReasonUpstreamKeyUnavailable        = "upstream_key_unavailable"
	ReasonUpstreamKeyExpired            = "upstream_key_expired"
	ReasonUpstreamQuotaExhausted        = "upstream_quota_exhausted"
	ReasonUpstreamGroupUnavailable      = "upstream_group_unavailable"
	ReasonUpstreamKeyMissing            = "upstream_key_missing"
)

// ----------------------------- 接入三层 -----------------------------

type SiteOptions struct {
	CustomHeaders map[string]string          `json:"customHeaders,omitempty"`
	ParamOverride map[string]json.RawMessage `json:"paramOverride,omitempty"`
	GlobalWeight  int                        `json:"globalWeight,omitempty"`
}

type Site struct {
	ID        int64       `json:"id"`
	Name      string      `json:"name"`
	Platform  string      `json:"platform"`
	BaseURL   string      `json:"baseUrl"`
	Enabled   bool        `json:"enabled"`
	Options   SiteOptions `json:"options,omitempty"`
	CreatedAt time.Time   `json:"createdAt"`
	// Accounts 是站点下的账号数（COUNT）。已知为 0 时必须序列化为 0：
	// 省略字段会被管理台读成"未知"并显示 —（AGENTS §3.1 未知 ≠ 0）。
	Accounts int `json:"accounts"`
}

type Account struct {
	ID         int64     `json:"id"`
	SiteID     int64     `json:"siteId"`
	Name       string    `json:"name"`
	Credential string    `json:"-"` // 密文；只在内部传给 platform 解密
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"createdAt"`
	SiteName   string    `json:"siteName,omitempty"`
	// M4：管理代次与是否已有管理凭证（只读展示；FR-UP-012/FR-UP-021）。
	ManagementEpoch         int64 `json:"managementEpoch,omitempty"`
	HasManagementCredential bool  `json:"hasManagementCredential,omitempty"`
}

// UpstreamToken 是真正计费与限流的单位（03 分册 §2）。
type UpstreamToken struct {
	ID          int64     `json:"id"`
	AccountID   int64     `json:"accountId"`
	Name        string    `json:"name"`
	Credential  string    `json:"-"` // 密文
	Enabled     bool      `json:"enabled"`
	IsDefault   bool      `json:"isDefault"`
	CreatedAt   time.Time `json:"createdAt"`
	AccountName string    `json:"accountName,omitempty"`
	SiteID      int64     `json:"siteId,omitempty"`
	SiteName    string    `json:"siteName,omitempty"`
	Platform    string    `json:"platform,omitempty"`
	// M4：上游 Key 编号（快照导入/写回绑定；0 = 本地手工录入未绑定）。
	UpstreamID int64 `json:"upstreamId,omitempty"`
	// 以下为列表富化只读字段（只从本地快照读取，不联网；未知为空/nil）。
	UpstreamStatus    string   `json:"upstreamStatus,omitempty"`
	UpstreamExpiresAt string   `json:"upstreamExpiresAt,omitempty"`
	Quota             *float64 `json:"quota,omitempty"`
	QuotaUsed         *float64 `json:"quotaUsed,omitempty"`
	GroupID           *int64   `json:"groupId,omitempty"`
	GroupName         string   `json:"groupName,omitempty"`
	GroupRate         *float64 `json:"groupRate,omitempty"`
	UpstreamSyncedAt  string   `json:"upstreamSyncedAt,omitempty"`
}

type TokenModel struct {
	TokenID   int64     `json:"tokenId"`
	Name      string    `json:"name"`
	Enabled   bool      `json:"enabled"`
	Available bool      `json:"available"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ----------------------------- 配置 -----------------------------

// TokenGatewaySettings 是每个上游 Key 的计费/容量设置（MH-SPEC-02 FR-UP-031）。
// BillingMode 为空视为"未确认"，不能被选路（FR-POOL-002）。
//
// M4 字段对齐见 docs/plan-m4.md §3 / DEC-009：
//   - 保留 M0 既有字段名（billingValidUntil/concurrency/rpmLimit/manualRate），不破坏既有 API/前端；
//   - 增量新增 billingSource/groupId/groupRate/effectiveRate/snapshotRate/logRate*；
//   - LogRate* 是瞬时字段（GetTokenSettings 从 token_log_rates 最近一条填充），不落库。
type TokenGatewaySettings struct {
	BillingMode       string     `json:"billingMode"`
	BillingValidUntil *time.Time `json:"billingValidUntil,omitempty"`
	Concurrency       int        `json:"concurrency"`
	RPMLimit          int        `json:"rpmLimit"`
	// ManualRate 是人工锁定的有效倍率（FR-DK-023 的"人工锁定"档）。
	// 未设置时倍率未知；设了窗口的分发 Key 会以 effective_rate_unknown 排除。
	ManualRate *float64 `json:"manualRate,omitempty"`

	// 以下为 M4 管理面对接字段（FR-UP-031 / FR-UP-018）。
	BillingSource    string   `json:"billingSource,omitempty"`
	GroupID          string   `json:"groupId,omitempty"`
	GroupRate        *float64 `json:"groupRate,omitempty"`
	EffectiveRate    *float64 `json:"effectiveRate,omitempty"`
	SnapshotRate     *float64 `json:"snapshotRate,omitempty"`
	LogRate          *float64 `json:"logRate,omitempty"`
	LogRateAt        string   `json:"logRateAt,omitempty"`
	LogRateMatchedAt string   `json:"logRateMatchedAt,omitempty"`
	// MaxAccountInflight 为账号级并发预留字段；本波不接入限流（GAP-M4-03）。
	MaxAccountInflight int `json:"maxAccountInflight,omitempty"`
}

func (s TokenGatewaySettings) BillingReady(now time.Time) (bool, string) {
	if s.BillingMode != BillingBalance {
		return false, ReasonBillingUnverified
	}
	if s.BillingValidUntil != nil && !s.BillingValidUntil.After(now) {
		return false, ReasonBillingExpired
	}
	return true, ""
}

// ModelPoolConfig 对应 MH-SPEC-04 §3.1；M0 只使用其中一部分字段。
type ModelPoolConfig struct {
	Enabled               bool     `json:"enabled"`
	AutoProbe             bool     `json:"autoProbe"`
	ProbeProfile          string   `json:"probeProfile"`
	ProbeReasoning        bool     `json:"probeReasoning"`
	ProbeContinuation     bool     `json:"probeContinuation"`
	ProbeClientProtocols  []string `json:"probeClientProtocols,omitempty"`
	RefreshMinutes        int      `json:"refreshMinutes"`
	ProbeDailyLimit       int      `json:"probeDailyLimit"`
	ProbeValidityHours    int      `json:"probeValidityHours"`
	ProbeRatePerMinute    int      `json:"probeRatePerMinute"`
	DiscoveryDailyLimit   int      `json:"discoveryDailyLimit"`
	RevalidateBeforeHours int      `json:"revalidateBeforeHours"`
	TrafficFreshMinutes   int      `json:"trafficFreshMinutes"`
	Protocols             []string `json:"protocols,omitempty"`
	Strategy              string   `json:"strategy,omitempty"`
}

func DefaultModelPoolConfig() ModelPoolConfig {
	return ModelPoolConfig{
		Enabled:             true,
		AutoProbe:           true,
		ProbeProfile:        "basic",
		RefreshMinutes:      30,
		ProbeValidityHours:  24,
		ProbeRatePerMinute:  2,
		DiscoveryDailyLimit: 12,
		TrafficFreshMinutes: 10,
		Protocols:           []string{ProtocolChat, ProtocolMessages, ProtocolResponses},
	}
}

func (c ModelPoolConfig) Normalize() ModelPoolConfig {
	d := DefaultModelPoolConfig()
	if c.RefreshMinutes == 0 {
		c.RefreshMinutes = d.RefreshMinutes
	}
	if c.ProbeValidityHours == 0 {
		c.ProbeValidityHours = d.ProbeValidityHours
	}
	if c.ProbeRatePerMinute == 0 {
		c.ProbeRatePerMinute = d.ProbeRatePerMinute
	}
	if c.DiscoveryDailyLimit == 0 {
		c.DiscoveryDailyLimit = d.DiscoveryDailyLimit
	}
	if c.TrafficFreshMinutes == 0 {
		c.TrafficFreshMinutes = d.TrafficFreshMinutes
	}
	if len(c.Protocols) == 0 {
		c.Protocols = append([]string(nil), d.Protocols...)
	}
	return c
}

// ----------------------------- 分发 Key -----------------------------

type SourceRules struct {
	Site    []string `json:"site,omitempty"`
	Account []string `json:"account,omitempty"`
	Token   []string `json:"token,omitempty"`
}

// KeyPolicy 是 downstream_keys.policy 的 JSON 结构（MH-SPEC-03 §3）。
type KeyPolicy struct {
	ID        int64      `json:"id,omitempty"`
	Name      string     `json:"name"`
	Prefix    string     `json:"prefix,omitempty"`
	Enabled   bool       `json:"enabled"`
	Revoked   bool       `json:"revoked,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`

	SiteIDs    []int64 `json:"siteIds,omitempty"`
	AccountIDs []int64 `json:"accountIds,omitempty"`
	TokenIDs   []int64 `json:"tokenIds,omitempty"`

	SourceRules SourceRules `json:"sourceRules,omitempty"`

	Models []string    `json:"models,omitempty"`
	Scope  *ModelScope `json:"scope,omitempty"`

	MinRate *float64 `json:"minRate,omitempty"`
	MaxRate *float64 `json:"maxRate,omitempty"`

	MaxRPM          int    `json:"maxRpm"`
	MaxInflight     int    `json:"maxInflight"`
	BudgetMicro     *int64 `json:"budgetMicro"`
	MaxRequestMicro *int64 `json:"maxRequestMicro"`

	Strategy string `json:"strategy,omitempty"`
	Version  int    `json:"version,omitempty"`

	CreatedAt  time.Time  `json:"createdAt,omitempty"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
}

// Source 是判定来源授权所需的静态事实（不参与健康判定）。
type Source struct {
	SiteID      int64
	AccountID   int64
	TokenID     int64
	SiteName    string
	AccountName string
	TokenName   string
}

// KeyStateProblem 返回 Key 本身不可用的原因；ok=false 表示拒绝。
func (p KeyPolicy) KeyStateProblem(now time.Time) (bool, string) {
	if p.Revoked {
		return false, ReasonKeyDisabled
	}
	if !p.Enabled {
		return false, ReasonKeyDisabled
	}
	if p.ExpiresAt != nil && !p.ExpiresAt.After(now) {
		return false, ReasonKeyDisabled
	}
	return true, ""
}

// ----------------------------- 路由与渠道 -----------------------------

type ChannelGatewaySettings struct {
	ChannelID            int64      `json:"channelId,omitempty"`
	Protocol             string     `json:"protocol,omitempty"`
	Protocols            []string   `json:"protocols,omitempty"`
	Weight               int        `json:"weight,omitempty"`
	InputPriceMicro      *int64     `json:"inputPriceMicro"`
	OutputPriceMicro     *int64     `json:"outputPriceMicro"`
	CacheReadPriceMicro  *int64     `json:"cacheReadPriceMicro"`
	CacheWritePriceMicro *int64     `json:"cacheWritePriceMicro"`
	PriceValidUntil      *time.Time `json:"priceValidUntil,omitempty"`
	PriceSource          string     `json:"priceSource,omitempty"`
}

type RouteGatewaySettings struct {
	Strategy          string                   `json:"strategy,omitempty"`
	MaxAttempts       int                      `json:"maxAttempts"`
	TimeoutSeconds    int                      `json:"timeoutSeconds"`
	AllowConversion   bool                     `json:"allowConversion"`
	AllowContinuation bool                     `json:"allowContinuation"`
	MaxContextTokens  int                      `json:"maxContextTokens,omitempty"`
	Channels          []ChannelGatewaySettings `json:"channels,omitempty"`
	Version           int                      `json:"version,omitempty"`
}

func DefaultRouteSettings() RouteGatewaySettings {
	return RouteGatewaySettings{
		Strategy:       StrategyPriority,
		MaxAttempts:    3,
		TimeoutSeconds: 300,
	}
}

func (s RouteGatewaySettings) Normalize() RouteGatewaySettings {
	if s.Strategy == "" {
		s.Strategy = StrategyPriority
	}
	if s.MaxAttempts == 0 {
		s.MaxAttempts = 3
	}
	if s.TimeoutSeconds == 0 {
		s.TimeoutSeconds = 300
	}
	return s
}

type RouteChannel struct {
	ID            int64                  `json:"id"`
	RouteID       int64                  `json:"routeId"`
	TokenID       int64                  `json:"tokenId"`
	UpstreamModel string                 `json:"upstreamModel"`
	Priority      int                    `json:"priority"`
	Enabled       bool                   `json:"enabled"`
	Settings      ChannelGatewaySettings `json:"settings,omitempty"`

	SiteID      int64  `json:"siteId,omitempty"`
	SiteName    string `json:"siteName,omitempty"`
	AccountID   int64  `json:"accountId,omitempty"`
	AccountName string `json:"accountName,omitempty"`
	TokenName   string `json:"tokenName,omitempty"`
}

type Route struct {
	ID        int64                `json:"id"`
	Name      string               `json:"name"`
	Strategy  string               `json:"strategy"`
	Enabled   bool                 `json:"enabled"`
	CreatedAt time.Time            `json:"createdAt"`
	Settings  RouteGatewaySettings `json:"settings"`
	Channels  []RouteChannel       `json:"channels,omitempty"`
}

// ----------------------------- 探测证据 -----------------------------

type Probe struct {
	TokenID  int64  `json:"tokenId"`
	Model    string `json:"model"`
	Protocol string `json:"protocol"`
	Status   string `json:"status"`
	// Owner 是调度归属（FR-POOL-038）：first = 独立首探队列，active = 主动探测。
	Owner        string     `json:"owner,omitempty"`
	TestedAt     *time.Time `json:"testedAt,omitempty"`
	ValidUntil   *time.Time `json:"validUntil,omitempty"`
	DueAt        *time.Time `json:"dueAt,omitempty"`
	NextAt       *time.Time `json:"nextAt,omitempty"`
	ErrorCode    string     `json:"errorCode,omitempty"`
	FailureClass string     `json:"failureClass,omitempty"`
	HTTPStatus   int        `json:"httpStatus,omitempty"`
	FailCount    int        `json:"failCount,omitempty"`
	// 以下为查询时联表带出的静态事实，不落库。
	SiteID      int64  `json:"siteId,omitempty"`
	AccountID   int64  `json:"accountId,omitempty"`
	SiteName    string `json:"siteName,omitempty"`
	AccountName string `json:"accountName,omitempty"`
	TokenName   string `json:"tokenName,omitempty"`
}

func (p Probe) EvidenceValid(now time.Time) bool {
	return p.Status == ProbePassed && p.ValidUntil != nil && p.ValidUntil.After(now)
}

type ProtocolEvidence struct {
	TokenID          int64     `json:"tokenId"`
	Model            string    `json:"model"`
	ClientProtocol   string    `json:"clientProtocol"`
	UpstreamProtocol string    `json:"upstreamProtocol"`
	Feature          string    `json:"feature"`
	Status           string    `json:"status"`
	TestedAt         time.Time `json:"testedAt"`
	ValidUntil       time.Time `json:"validUntil"`
	ErrorCode        string    `json:"errorCode,omitempty"`
	Source           string    `json:"source,omitempty"`
	Endpoint         string    `json:"endpoint,omitempty"`
	Version          int       `json:"version,omitempty"`
	SiteID           int64     `json:"siteId,omitempty"`
}

func (e ProtocolEvidence) Supported(now time.Time) bool {
	return e.Status == SupportSupported && e.ValidUntil.After(now)
}

// ----------------------------- 决策与请求 -----------------------------

type Candidate struct {
	RouteID          int64   `json:"routeId"`
	ChannelID        int64   `json:"channelId"`
	TokenID          int64   `json:"tokenId"`
	SiteID           int64   `json:"siteId"`
	AccountID        int64   `json:"accountId"`
	PublicModel      string  `json:"model"`
	UpstreamModel    string  `json:"upstreamModel"`
	ClientProtocol   string  `json:"clientProtocol"`
	UpstreamProtocol string  `json:"upstreamProtocol"`
	Converted        bool    `json:"converted,omitempty"`
	Priority         int     `json:"priority"`
	Reason           string  `json:"reason"`
	Score            float64 `json:"score,omitempty"`
	// M3 策略可解释字段（FR-RT-011）：平滑成功率、样本数、平均首响应时间。
	// 未取得样本时为 0 且不参与展示；冷启动先验 19/20 体现在 SuccessRate。
	Samples          int     `json:"samples,omitempty"`
	SuccessRate      float64 `json:"successRate,omitempty"`
	AverageTTFTMs    float64 `json:"averageTtftMs,omitempty"`
	InputPriceMicro  *int64  `json:"inputPriceMicro,omitempty"`
	OutputPriceMicro *int64  `json:"outputPriceMicro,omitempty"`
	EstimatedMicro   *int64  `json:"estimatedMicro,omitempty"`
	// ManagementEpoch 是准入时该账号的管理代次（FR-UP-012），由网关注入尝试记录。
	ManagementEpoch int64 `json:"managementEpoch,omitempty"`
	// FR-UI-015：只传给实际发送的尝试，不作为准入倍率。
	GroupRate *float64 `json:"-"`
}

// CandidateKey 是一次请求内"链路"的唯一键（FR-RT-016 / FR-POOL-032）：
// 同一渠道可以承载多个协议路径（原生与转换、或转换到不同上游协议），
// 已尝试判定按 (channelID, upstreamProtocol) 而不是只按渠道。
func CandidateKey(channelID int64, upstreamProtocol string) string {
	return strconv.FormatInt(channelID, 10) + "/" + upstreamProtocol
}

type Decision struct {
	RouteID      int64       `json:"routeId,omitempty"`
	RouteVersion int         `json:"routeVersion,omitempty"`
	CapturedAt   time.Time   `json:"capturedAt"`
	Candidates   []Candidate `json:"candidates"`
	Degraded     bool        `json:"degraded,omitempty"`
}

type Usage struct {
	PromptTokens     *int64 `json:"promptTokens,omitempty"`
	CompletionTokens *int64 `json:"completionTokens,omitempty"`
	TotalTokens      *int64 `json:"totalTokens,omitempty"`
	Source           string `json:"source,omitempty"`
}

type RequestData struct {
	KeyName     string     `json:"keyName,omitempty"`
	KeySnapshot *KeyPolicy `json:"keySnapshot,omitempty"`
	Model       string     `json:"model,omitempty"`
	// Platform 是读取时按规范公开模型名派生的模型平台（FR-UI-015），不落库。
	Platform   string    `json:"platform,omitempty"`
	Protocol   string    `json:"protocol,omitempty"`
	Stream     bool      `json:"stream,omitempty"`
	Decision   Decision  `json:"decision"`
	Usage      *Usage    `json:"usage,omitempty"`
	CostSource string    `json:"costSource,omitempty"`
	ErrorCode  string    `json:"errorCode,omitempty"`
	HTTPStatus int       `json:"httpStatus,omitempty"`
	DurationMS int64     `json:"durationMs,omitempty"`
	ClientAddr string    `json:"-"` // 永不落库/输出（NFR-SEC-010）
	Attempts   []Attempt `json:"attempts,omitempty"`
}

type Attempt struct {
	ID        int64       `json:"id,omitempty"`
	RequestID int64       `json:"requestId"`
	Sequence  int         `json:"sequence"`
	TokenID   int64       `json:"tokenId"`
	ChannelID int64       `json:"channelId"`
	Status    string      `json:"status"`
	Data      AttemptData `json:"data"`
}

type AttemptData struct {
	SiteID           int64  `json:"siteId,omitempty"`
	AccountID        int64  `json:"accountId,omitempty"`
	UpstreamModel    string `json:"upstreamModel,omitempty"`
	ClientProtocol   string `json:"clientProtocol,omitempty"`
	UpstreamProtocol string `json:"upstreamProtocol,omitempty"`
	Converted        bool   `json:"converted,omitempty"`
	HTTPStatus       int    `json:"httpStatus,omitempty"`
	ErrorCode        string `json:"errorCode,omitempty"`
	ErrorClass       string `json:"errorClass,omitempty"`
	// DiagnosticCode 是转换失败的稳定细码（FR-PROTO-014），只进尝试记录与日志，
	// 不进客户端错误信封；非转换失败为空。
	DiagnosticCode string `json:"diagnosticCode,omitempty"`
	DurationMS     int64  `json:"durationMs,omitempty"`
	TTFTMS         int64  `json:"ttftMs,omitempty"`
	Bytes          int64  `json:"bytes,omitempty"`
	Usage          *Usage `json:"usage,omitempty"`
	CostMicro      *int64 `json:"costMicro,omitempty"`
	Switched       bool   `json:"switched,omitempty"`

	// 账单对账关联（MH-SPEC-07 FR-BILL-001/006）：只有真正发往上游的尝试才入账单队。
	UpstreamSent            bool       `json:"upstreamSent,omitempty"`
	GroupRate               *float64   `json:"groupRate"`
	StartedAt               *time.Time `json:"startedAt,omitempty"`
	FinishedAt              *time.Time `json:"finishedAt,omitempty"`
	UpstreamRequestID       string     `json:"upstreamRequestId,omitempty"`
	UpstreamClientRequestID string     `json:"upstreamClientRequestId,omitempty"`
	// M4：尝试所属账号的管理代次（FR-UP-012 / GAP-32）。
	ManagementEpoch int64 `json:"managementEpoch,omitempty"`
}

type RequestRecord struct {
	ID            int64     `json:"id"`
	KeyID         int64     `json:"keyId,omitempty"`
	RouteID       int64     `json:"routeId,omitempty"`
	StartedAt     time.Time `json:"startedAt"`
	Status        string    `json:"status"`
	ReservedMicro *int64    `json:"reservedMicro"`
	SettledMicro  *int64    `json:"settledMicro"`
	// FR-BILL-035: populated from matched upstream billing actual_cost rows.
	// It is intentionally separate from the local quota settlement fields.
	UpstreamActualCostUSD *string     `json:"upstreamActualCostUsd"`
	Data                  RequestData `json:"data"`
	Attempts              []Attempt   `json:"attempts,omitempty"`
}

type Cooldown struct {
	Scope   string    `json:"scope"`
	UntilAt time.Time `json:"untilAt"`
	Reason  string    `json:"reason"`
}

type GatewaySettings struct {
	GatePolicy        string `json:"gatePolicy"`
	CapabilitySoftTTL int    `json:"capabilitySoftTtl"`
}

func DefaultGatewaySettings() GatewaySettings {
	return GatewaySettings{GatePolicy: "balanced", CapabilitySoftTTL: 3600}
}

// RequestFilter 是请求列表/概览的查询条件（MH-SPEC-10 §3.4）。
type RequestFilter struct {
	Page     int
	PageSize int
	KeyID    int64
	Status   string
	Model    string
	// Platform 是请求公开模型名归类的模型平台（FR-UI-015）；空串表示不筛选。
	Platform string
	Switched bool
	From     *time.Time
	To       *time.Time
}

func (f RequestFilter) Normalize() RequestFilter {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize <= 0 {
		f.PageSize = 20
	}
	if f.PageSize > 100 {
		f.PageSize = 100
	}
	f.Platform = strings.ToLower(strings.TrimSpace(f.Platform))
	return f
}

// ----------------------------- 错误 -----------------------------

// ValidationError 由准入规则/参数校验返回，处理器映射为 400 + code。
type ValidationError struct {
	Code    string
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

func Invalid(code, format string, args ...any) *ValidationError {
	return &ValidationError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// 稳定错误码（与 MH-SPEC-10 §5 对齐；M0 用到的子集）。
const (
	CodeInvalidJSON                  = "invalid_json"
	CodeInvalidID                    = "invalid_id"
	CodeInvalidKeyPolicy             = "invalid_key_policy"
	CodeInvalidScope                 = "invalid_scope"
	CodeInvalidScopeModel            = "invalid_scope_models"
	CodeInvalidModels                = "invalid_models"
	CodeInvalidExpiry                = "invalid_expiry"
	CodeInvalidState                 = "invalid_state"
	CodeKeyNotFound                  = "key_not_found"
	CodeKeyStateConflict             = "key_state_conflict"
	CodeVersionConflict              = "version_conflict"
	CodeSecretUnavailable            = "secret_unavailable"
	CodeNotFound                     = "not_found"
	CodeUnauthorized                 = "unauthorized"
	CodeStorageError                 = "storage_error"
	CodeInternalError                = "internal_error"
	CodeDuplicateRecord              = "duplicate_record"
	CodeInvalidSite                  = "invalid_site"
	CodeInvalidURL                   = "invalid_url"
	CodeSiteNotFound                 = "site_not_found"
	CodeAccountNotFound              = "account_not_found"
	CodeTokenNotFound                = "account_token_not_found"
	CodeRouteNotFound                = "route_not_found"
	CodeInvalidCredential            = "invalid_credential"
	CodeUnsupportedPlatform          = "unsupported_platform"
	CodeSiteAddressBound             = "site_address_bound"
	CodePlatformImmutable            = "platform_immutable"
	CodeInvalidGatewaySettings       = "invalid_gateway_settings"
	CodeRouteVersionConflict         = "route_version_conflict"
	CodeRouteVersionRequired         = "route_version_required"
	CodeDuplicateModel               = "duplicate_model"
	CodeModelDisabled                = "model_disabled"
	CodeInvalidPoolConfig            = "invalid_pool_config"
	CodePoolVersionConflict          = "pool_version_conflict"
	CodeSyncRequired                 = "sync_required"
	CodeUpstreamModelsFailed         = "upstream_models_failed"
	CodeDatabaseUnavailable          = "database_unavailable"
	CodeInvalidPagination            = "invalid_pagination"
	CodeInvalidFilter                = "invalid_filter"
	CodeRequestNotFound              = "request_not_found"
	CodeInvalidCooldownReset         = "invalid_cooldown_reset"
	CodeUnsupportedBillingInspection = "unsupported_billing_inspection"

	// M4 管理面闭环新增错误码（docs/10 §5.1；docs/plan-m4.md §3/§7）。
	CodeSessionVerificationFailed  = "session_verification_failed"
	CodeInvalidSessionAccount      = "invalid_session_account"
	CodeSessionAccountDisabled     = "session_account_disabled"
	CodeDuplicateSessionAccount    = "duplicate_session_account"
	CodeInvalidSessionSettings     = "invalid_session_settings"
	CodeSessionUpdateFailed        = "session_update_failed"
	CodeReauthRequired             = "reauth_required"
	CodeRefreshBackoff             = "refresh_backoff"
	CodeInvalidSyncSettings        = "invalid_sync_settings"
	CodeSyncBusy                   = "sync_busy"
	CodeSyncDisabled               = "sync_disabled"
	CodeSyncUnsupported            = "sync_unsupported"
	CodeSyncIdentityChanged        = "sync_identity_changed"
	CodeManagementSyncFailed       = "management_sync_failed"
	CodeManagementIdentityMismatch = "management_identity_mismatch"
	CodeAccountHasKeys             = "account_has_keys"
	CodeCredentialSetUnverified    = "credential_set_unverified"
	CodeInvalidTokenEdit           = "invalid_token_edit"
	CodeInvalidTokenName           = "invalid_token_name"
	CodeUpstreamWriteFailed        = "upstream_write_failed"
	CodeUpstreamKeyGone            = "upstream_key_gone"
	CodeUpstreamForbidden          = "upstream_forbidden"
	CodeUpstreamSyncRequired       = "upstream_sync_required"
	CodeManagementSessionRequired  = "management_session_required"
	CodeManagementBackoff          = "management_backoff"
	CodeBillingManualLocked        = "billing_manual_locked"
	CodeBillingInspectionStale     = "billing_inspection_stale"
	CodeBillingInspectionFailed    = "billing_inspection_failed"
	CodeInvalidPrefix              = "invalid_prefix"
	CodeInvalidSelection           = "invalid_selection"
	CodeInvalidBilling             = "invalid_billing"
	CodeInvalidAccountManagement   = "invalid_account_management"
)

// SortCandidatesStable 让输出顺序稳定（测试与页面都依赖）。
func SortCandidatesStable(c []Candidate) {
	sort.SliceStable(c, func(i, j int) bool {
		if c[i].Priority != c[j].Priority {
			return c[i].Priority < c[j].Priority
		}
		if c[i].ChannelID != c[j].ChannelID {
			return c[i].ChannelID < c[j].ChannelID
		}
		return c[i].TokenID < c[j].TokenID
	})
}

// TrimSpaceAll 给规则/名称做统一的空白处理。
func TrimSpaceAll(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if s := strings.TrimSpace(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}
