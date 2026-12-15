// Package domain 中与金额/价格/缓存三类报表相关的 JSON 视图类型
// （MH-SPEC-07 FR-BILL-013~034；docs/plan-m2.md §4）。
//
// 约定：
//   - 金额、单价、比率一律十进制字符串（*string）或 null；未知不补 0，真实 0 写 "0"。
//   - 报表只读本地账本（billing_pending / model_pool_probe_events / billing_tasks /
//     billing_gates），不访问上游、不增加 billing_reads（FR-BILL-020）。
//   - 命中率、覆盖率等百分比由前端用整数比计算，后端不返回（FR-BILL-030）。
package domain

import "time"

// ----------------------------- 公共窗口 -----------------------------

// ConsumptionWindow 是三类报表共用的业务日窗口描述（docs/plan-m2.md §4.1）。
// 存储用 UTC，切日与展示时区走业务时区（NFR-COMPAT-001）。
type ConsumptionWindow struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Days     int    `json:"days"`
	TimeZone string `json:"timeZone"`
}

// PricingWindow 与 ConsumptionWindow 同构（MH-SPEC-07 §6 共用窗口参数）。
type PricingWindow = ConsumptionWindow

// CacheWindow 与 ConsumptionWindow 同构。
type CacheWindow = ConsumptionWindow

// ----------------------------- 金额与消费（FR-BILL-013~020） -----------------------------

// ConsumptionReport 是 GET /api/v1/admin/consumption 的响应（docs/plan-m2.md §4.2）。
type ConsumptionReport struct {
	Window      ConsumptionWindow    `json:"window"`
	Totals      ConsumptionTotals    `json:"totals"`
	Freshness   ConsumptionFreshness `json:"freshness"`
	Days        []ConsumptionDay     `json:"days"`
	Models      []ConsumptionGroup   `json:"models"`
	Sites       []ConsumptionGroup   `json:"sites"`
	Accounts    []ConsumptionGroup   `json:"accounts"`
	Tokens      []ConsumptionGroup   `json:"tokens"`
	Keys        []ConsumptionGroup   `json:"keys"`
	GeneratedAt string               `json:"generatedAt"`
}

// ConsumptionProbeSpend 是探测消耗切片（FR-BILL-016）。
// 探测是真实计费的上游调用，但没有下游请求、也不进入 pending/unknown 状态机：
// 金额并入 combined*，Requests/Matched/Pending 只描述业务流量。
// Unpriced 是没有实际金额（只计 token）的探测条数，不能当 0 展示。
type ConsumptionProbeSpend struct {
	ActualUSD     *string `json:"actualUsd"`
	ListedUSD     *string `json:"listedUsd"`
	Calls         int     `json:"calls"`
	Unpriced      int     `json:"unpriced"`
	Input         int64   `json:"input"`
	Output        int64   `json:"output"`
	CacheRead     int64   `json:"cacheRead"`
	CacheCreation int64   `json:"cacheCreation"`
}

// ConsumptionTotals 是窗口/每日/维度共用的金额与计数字段（docs/plan-m2.md §4.2）。
// ActualUSD/ListedUSD 只含业务账本；Combined* 加上探测消耗。
// 四段费用任一行缺该段时整段为 null，不补 0（FR-BILL-013）。
type ConsumptionTotals struct {
	ActualUSD            *string               `json:"actualUsd"`
	ListedUSD            *string               `json:"listedUsd"`
	CombinedActualUSD    *string               `json:"combinedActualUsd"`
	CombinedListedUSD    *string               `json:"combinedListedUsd"`
	InputCostUSD         *string               `json:"inputCostUsd"`
	OutputCostUSD        *string               `json:"outputCostUsd"`
	CacheReadCostUSD     *string               `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string               `json:"cacheCreationCostUsd"`
	QuotaUnits           *int64                `json:"quotaUnits"`
	Requests             int                   `json:"requests"`
	Matched              int                   `json:"matched"`
	QuotaDerived         int                   `json:"quotaDerived"`
	Pending              int                   `json:"pending"`
	Unknown              int                   `json:"unknown"`
	NotApplicable        int                   `json:"notApplicable"`
	Input                int64                 `json:"input"`
	Output               int64                 `json:"output"`
	CacheRead            int64                 `json:"cacheRead"`
	CacheCreation        int64                 `json:"cacheCreation"`
	Probe                ConsumptionProbeSpend `json:"probe"`
}

// ConsumptionDay 是窗口内的一天；State 取值 settled / partial / empty / today
// （FR-BILL-018）。只有探测花费、没有业务请求的一天不是 empty。
type ConsumptionDay struct {
	Day   string `json:"day"`
	State string `json:"state"`
	ConsumptionTotals
}

// ConsumptionGroup 是一个维度聚合（model/site/account/token/key）。
// 与 ConsumptionTotals 同构，额外带维度标识；无层级的 id 为 0。
type ConsumptionGroup struct {
	ConsumptionTotals
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Detail    string `json:"detail"`
	ID        int64  `json:"id"`
	SiteID    int64  `json:"siteId"`
	AccountID int64  `json:"accountId"`
	TokenID   int64  `json:"tokenId"`
	KeyID     int64  `json:"keyId"`
}

// 每日状态（FR-BILL-018；docs/plan-m2.md §4.2）。
const (
	ReportDayToday   = "today"
	ReportDayPartial = "partial"
	ReportDayEmpty   = "empty"
	ReportDaySettled = "settled"
)

// ConsumptionRecord 是 GET /api/v1/admin/consumption/records 的一条账单明细
// （docs/plan-m2.md §4.2）。金额/倍率为十进制字符串或 null；token 未知为 null。
type ConsumptionRecord struct {
	RequestID   int64  `json:"requestId"`
	Sequence    int    `json:"sequence"`
	Day         string `json:"day"`
	Model       string `json:"model"`
	SiteID      int64  `json:"siteId"`
	SiteName    string `json:"siteName"`
	AccountID   int64  `json:"accountId"`
	AccountName string `json:"accountName"`
	TokenID     int64  `json:"tokenId"`
	TokenName   string `json:"tokenName"`
	KeyID       int64  `json:"keyId"`
	KeyName     string `json:"keyName"`

	Status    string  `json:"status"`
	QueuedAt  *string `json:"queuedAt"`
	MatchedAt *string `json:"matchedAt"`

	ActualCostUSD        *string `json:"actualCostUsd"`
	ListedCostUSD        *string `json:"listedCostUsd"`
	InputCostUSD         *string `json:"inputCostUsd"`
	OutputCostUSD        *string `json:"outputCostUsd"`
	CacheReadCostUSD     *string `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string `json:"cacheCreationCostUsd"`
	RateMultiplier       *string `json:"rateMultiplier"`

	// 四段 token 与缓存/记录页一致按非负整数输出（缺失按 0 计数，缺失事实由
	// 缓存页 unreported 披露）；图片 token 单独计价，缺失保持 null（FR-BILL-022）。
	InputTokens         int64  `json:"inputTokens"`
	OutputTokens        int64  `json:"outputTokens"`
	CacheReadTokens     int64  `json:"cacheReadTokens"`
	CacheCreationTokens int64  `json:"cacheCreationTokens"`
	ImageInputTokens    *int64 `json:"imageInputTokens"`
	ImageOutputTokens   *int64 `json:"imageOutputTokens"`

	CostSource     string `json:"costSource"`
	CostCheck      string `json:"costCheck"`
	ReconcileError string `json:"reconcileError"`
}

// ConsumptionRecordPage 是分页明细响应（page 默认 1，pageSize 默认 20 ≤100）。
type ConsumptionRecordPage struct {
	Items    []ConsumptionRecord `json:"items"`
	Total    int                 `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"pageSize"`
}

// ----------------------------- 价格核查（FR-BILL-021~028） -----------------------------

// 单价类别（FR-BILL-021）。
const (
	PricingClassInput         = "input"
	PricingClassOutput        = "output"
	PricingClassCacheRead     = "cacheRead"
	PricingClassCacheCreation = "cacheCreation"
)

// 价格方向（FR-BILL-023~025）。只有 up 是涨价；down 是降价；tiered/mixed 只列出。
const (
	PricingDirectionFlat   = "flat"
	PricingDirectionUp     = "up"
	PricingDirectionDown   = "down"
	PricingDirectionTiered = "tiered"
	PricingDirectionMixed  = "mixed"
)

// 本地配置价状态（FR-BILL-026；docs/plan-m2.md §4.3）。
const (
	PricingConfigOK       = "ok"
	PricingConfigConflict = "conflict"
	PricingConfigExpired  = "expired"
)

// PricingReport 是 GET /api/v1/admin/pricing 的响应（docs/plan-m2.md §4.3）。
type PricingReport struct {
	Window      PricingWindow     `json:"window"`
	Totals      PricingTotals     `json:"totals"`
	Changes     []PricingChange   `json:"changes"`
	Upstreams   []PricingUpstream `json:"upstreams"`
	Models      []PricingModel    `json:"models"`
	GeneratedAt string            `json:"generatedAt"`
}

// PricingTotals 计数与发现；不跨上游汇总金额（单价只对模型+上游有意义）。
type PricingTotals struct {
	Rows            int `json:"rows"`
	Matched         int `json:"matched"`
	Priced          int `json:"priced"`
	Unpriced        int `json:"unpriced"`
	Pending         int `json:"pending"`
	Unknown         int `json:"unknown"`
	NotApplicable   int `json:"notApplicable"`
	Models          int `json:"models"`
	Upstreams       int `json:"upstreams"`
	Raises          int `json:"raises"`
	Lowers          int `json:"lowers"`
	MultiLevel      int `json:"multiLevel"`
	AbovePeers      int `json:"abovePeers"`
	AboveConfigured int `json:"aboveConfigured"`
	RateChanges     int `json:"rateChanges"`
}

// PricingClass 是一个上游对一个模型的某一类 token 的价格视图。
// 单价均为倍率前（FR-BILL-021）；CurrentEffective 是现价 × 倍率（实付单价）。
type PricingClass struct {
	Rows             int     `json:"rows"`
	Tokens           int64   `json:"tokens"`
	CostUSD          *string `json:"costUsd"`
	Weighted         *string `json:"weighted"`
	Min              *string `json:"min"`
	Max              *string `json:"max"`
	Baseline         *string `json:"baseline"`
	BaselineAt       *string `json:"baselineAt"`
	Current          *string `json:"current"`
	CurrentAt        *string `json:"currentAt"`
	CurrentEffective *string `json:"currentEffective"`
	Levels           int     `json:"levels"`
	Direction        string  `json:"direction"`
	Change           *string `json:"change"`
}

// PricingRate 是一个上游的倍率范围与最近值。
type PricingRate struct {
	Min     *string `json:"min"`
	Max     *string `json:"max"`
	Current *string `json:"current"`
	Changed bool    `json:"changed"`
}

// PricingConfigured 是路由渠道里人工填写的本地配置价比对（FR-BILL-026）。
// Input/Output 为最终价（含倍率，美元/百万 token）；InputBeforeRate/OutputBeforeRate
// 是折回倍率前的模型价；InputRatio/OutputRatio 是上游倍率前现价 ÷ 折回后的配置价。
// Status: ok / conflict（多通道冲突，不给任何数值） / expired（已过期，不给结论）。
type PricingConfigured struct {
	Input            *string `json:"input"`
	Output           *string `json:"output"`
	InputBeforeRate  *string `json:"inputBeforeRate"`
	OutputBeforeRate *string `json:"outputBeforeRate"`
	InputRatio       *string `json:"inputRatio"`
	OutputRatio      *string `json:"outputRatio"`
	Status           string  `json:"status"`
}

// PricingUpstream 是一个 (模型 × 站点 × 账号 × 上游 Key) 的单价视图。
// Rows 是该组的已对账行数；Priced/Unpriced 按能否算出至少一类单价拆分。
type PricingUpstream struct {
	Model       string `json:"model"`
	SiteID      int64  `json:"siteId"`
	SiteName    string `json:"siteName"`
	AccountID   int64  `json:"accountId"`
	AccountName string `json:"accountName"`
	TokenID     int64  `json:"tokenId"`
	TokenName   string `json:"tokenName"`
	Rows        int    `json:"rows"`
	Priced      int    `json:"priced"`
	Unpriced    int    `json:"unpriced"`

	Rate          PricingRate        `json:"rate"`
	Input         PricingClass       `json:"input"`
	Output        PricingClass       `json:"output"`
	CacheRead     PricingClass       `json:"cacheRead"`
	CacheCreation PricingClass       `json:"cacheCreation"`
	PeerInput     *string            `json:"peerInput"`
	PeerOutput    *string            `json:"peerOutput"`
	Configured    *PricingConfigured `json:"configured"`
	// Flags 按 raised/lowered/tiered/mixed/above_peers/above_configured/rate_changed 顺序。
	Flags []string `json:"flags"`
}

// PricingModel 汇总同一模型下各上游现价的区间（FR-BILL-026）。
type PricingModel struct {
	Model     string  `json:"model"`
	Upstreams int     `json:"upstreams"`
	Rows      int     `json:"rows"`
	InputMin  *string `json:"inputMin"`
	InputMax  *string `json:"inputMax"`
	OutputMin *string `json:"outputMin"`
	OutputMax *string `json:"outputMax"`
	Raises    int     `json:"raises"`
}

// PricingChange 是一次单价变动（涨价/降价，FR-BILL-024）。
type PricingChange struct {
	Model           string  `json:"model"`
	SiteID          int64   `json:"siteId"`
	SiteName        string  `json:"siteName"`
	AccountID       int64   `json:"accountId"`
	AccountName     string  `json:"accountName"`
	TokenID         int64   `json:"tokenId"`
	TokenName       string  `json:"tokenName"`
	Class           string  `json:"class"`
	Direction       string  `json:"direction"`
	From            *string `json:"from"`
	To              *string `json:"to"`
	Ratio           *string `json:"ratio"`
	OldLastAt       string  `json:"oldLastAt"`
	NewFirstAt      string  `json:"newFirstAt"`
	OldRows         int     `json:"oldRows"`
	NewRows         int     `json:"newRows"`
	NewTokens       int64   `json:"newTokens"`
	LongContextRows int     `json:"longContextRows"`
}

// PricingRecord 是 GET /api/v1/admin/pricing/records 的一条逐行单价明细
// （docs/plan-m2.md §4.3）。只含已 matched 行。
type PricingRecord struct {
	RequestID int64   `json:"requestId"`
	Sequence  int     `json:"sequence"`
	Day       string  `json:"day"`
	StartedAt *string `json:"startedAt"`
	Model     string  `json:"model"`

	SiteID      int64  `json:"siteId"`
	SiteName    string `json:"siteName"`
	AccountID   int64  `json:"accountId"`
	AccountName string `json:"accountName"`
	TokenID     int64  `json:"tokenId"`
	TokenName   string `json:"tokenName"`
	KeyID       int64  `json:"keyId"`

	InputTokens         int64  `json:"inputTokens"`
	OutputTokens        int64  `json:"outputTokens"`
	CacheReadTokens     int64  `json:"cacheReadTokens"`
	CacheCreationTokens int64  `json:"cacheCreationTokens"`
	ImageInputTokens    *int64 `json:"imageInputTokens"`
	ImageOutputTokens   *int64 `json:"imageOutputTokens"`

	InputCostUSD         *string `json:"inputCostUsd"`
	OutputCostUSD        *string `json:"outputCostUsd"`
	CacheReadCostUSD     *string `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string `json:"cacheCreationCostUsd"`

	InputPrice           *string `json:"inputPrice"`
	OutputPrice          *string `json:"outputPrice"`
	CacheReadPrice       *string `json:"cacheReadPrice"`
	CacheCreationPrice   *string `json:"cacheCreationPrice"`
	EffectiveInputPrice  *string `json:"effectiveInputPrice"`
	EffectiveOutputPrice *string `json:"effectiveOutputPrice"`
	RateMultiplier       *string `json:"rateMultiplier"`

	ActualCostUSD *string `json:"actualCostUsd"`
	ListedCostUSD *string `json:"listedCostUsd"`
	CostCheck     string  `json:"costCheck"`
	CostSource    string  `json:"costSource"`

	LongContext bool   `json:"longContext"`
	ServiceTier string `json:"serviceTier"`
	BillingMode string `json:"billingMode"`
}

// PricingRecordPage 是分页明细响应。
type PricingRecordPage struct {
	Items    []PricingRecord `json:"items"`
	Total    int             `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"pageSize"`
}

// PricingSeries 是 GET /api/v1/admin/pricing/series 的响应（model 必填，FR-BILL-027）。
type PricingSeries struct {
	Model       string         `json:"model"`
	Window      PricingWindow  `json:"window"`
	Days        []PricingDay   `json:"days"`
	Levels      []PricingLevel `json:"levels"`
	GeneratedAt string         `json:"generatedAt"`
}

// PricingDay 是某模型一天的四类单价；没有已对账行时 tokens=0、金额/单价为 null。
type PricingDay struct {
	Day             string          `json:"day"`
	Rows            int             `json:"rows"`
	Input           PricingDayClass `json:"input"`
	Output          PricingDayClass `json:"output"`
	CacheRead       PricingDayClass `json:"cacheRead"`
	CacheCreation   PricingDayClass `json:"cacheCreation"`
	RateMin         *string         `json:"rateMin"`
	RateMax         *string         `json:"rateMax"`
	LongContextRows int             `json:"longContextRows"`
}

// PricingDayClass 是某天某一类的 token/费用/加权单价/行内极值。
type PricingDayClass struct {
	Tokens   int64   `json:"tokens"`
	CostUSD  *string `json:"costUsd"`
	Weighted *string `json:"weighted"`
	Min      *string `json:"min"`
	Max      *string `json:"max"`
}

// PricingLevel 是一个聚出来的单价档位（FR-BILL-023/027）。
type PricingLevel struct {
	Class           string  `json:"class"`
	Price           *string `json:"price"`
	Effective       *string `json:"effective"`
	Min             *string `json:"min"`
	Max             *string `json:"max"`
	Rows            int     `json:"rows"`
	Tokens          int64   `json:"tokens"`
	FirstAt         string  `json:"firstAt"`
	LastAt          string  `json:"lastAt"`
	MinTokens       int64   `json:"minTokens"`
	MaxTokens       int64   `json:"maxTokens"`
	LongContextRows int     `json:"longContextRows"`
}

// ----------------------------- 缓存与复用（FR-BILL-029~034） -----------------------------

// CacheStats 是一个范围的缓存画像（docs/plan-m2.md §4.4）。
// 命中率不落在这里：它由前端用 CacheRead/Prompt 整数比向下截断计算（FR-BILL-030）。
type CacheStats struct {
	Matched       int `json:"matched"`
	Unpriced      int `json:"unpriced"`
	Pending       int `json:"pending"`
	Unknown       int `json:"unknown"`
	NotApplicable int `json:"notApplicable"`
	Unreported    int `json:"unreported"`

	Input         int64 `json:"input"`
	CacheRead     int64 `json:"cacheRead"`
	CacheCreation int64 `json:"cacheCreation"`
	Output        int64 `json:"output"`
	Prompt        int64 `json:"prompt"`

	InputCostUSD         *string `json:"inputCostUsd"`
	OutputCostUSD        *string `json:"outputCostUsd"`
	CacheReadCostUSD     *string `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string `json:"cacheCreationCostUsd"`
	CacheCostUSD         *string `json:"cacheCostUsd"`
	ListedCostUSD        *string `json:"listedCostUsd"`

	GrossSavedUSD   *string `json:"grossSavedUsd"`
	WritePremiumUSD *string `json:"writePremiumUsd"`
	NetSavedUSD     *string `json:"netSavedUsd"`
	SavingsRows     int     `json:"savingsRows"`
}

// CacheDay 是窗口内的一天；State 与金额页同词表（settled/partial/empty/today）。
type CacheDay struct {
	Day   string `json:"day"`
	State string `json:"state"`
	CacheStats
}

// CacheGroup 是一个维度聚合（model/site/account/token/key）。
type CacheGroup struct {
	CacheStats
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Detail    string `json:"detail"`
	ID        int64  `json:"id"`
	SiteID    int64  `json:"siteId"`
	AccountID int64  `json:"accountId"`
	TokenID   int64  `json:"tokenId"`
	KeyID     int64  `json:"keyId"`
}

// CacheReport 是 GET /api/v1/admin/cache 的响应（docs/plan-m2.md §4.4）。
type CacheReport struct {
	Window      CacheWindow          `json:"window"`
	Totals      CacheStats           `json:"totals"`
	Freshness   ConsumptionFreshness `json:"freshness"`
	Days        []CacheDay           `json:"days"`
	Models      []CacheGroup         `json:"models"`
	Sites       []CacheGroup         `json:"sites"`
	Accounts    []CacheGroup         `json:"accounts"`
	Tokens      []CacheGroup         `json:"tokens"`
	Keys        []CacheGroup         `json:"keys"`
	GeneratedAt string               `json:"generatedAt"`
}

// CacheTrend 是 GET /api/v1/admin/cache/trend 的响应（docs/plan-m2.md §4.4）：
// 窗口内最近 limit 天，按日期升序。
type CacheTrend struct {
	Window      CacheWindow `json:"window"`
	Days        []CacheDay  `json:"days"`
	GeneratedAt string      `json:"generatedAt"`
}

// ----------------------------- 采集状态（FR-BILL-012/018） -----------------------------

// BillingSync 是 GET /api/v1/admin/billing-sync 的响应（docs/plan-m2.md §4.4）。
// Enabled 取环境变量（MODELHARBOR_DISABLE_WORKERS=1 时为 false），报表仍可读已落库数据。
type BillingSync struct {
	Enabled     bool                 `json:"enabled"`
	Freshness   ConsumptionFreshness `json:"freshness"`
	Scopes      []BillingScope       `json:"scopes"`
	GeneratedAt string               `json:"generatedAt"`
}

// BillingOptions 是每账号的采集页大小设置（FR-BILL-011）。
type BillingOptions struct {
	PageSize int `json:"pageSize"`
}

// BillingAccountScopes 是 GET /api/v1/admin/accounts/{id}/billing-scopes 的响应。
type BillingAccountScopes struct {
	AccountID     int64          `json:"accountId"`
	AccountName   string         `json:"accountName"`
	Options       BillingOptions `json:"options"`
	Paused        bool           `json:"paused"`
	PausedReason  string         `json:"pausedReason"`
	CooldownUntil *time.Time     `json:"cooldownUntil"`
	Scopes        []BillingScope `json:"scopes"`
}

// BillingResumeResult 是 POST /accounts/{id}/billing-resume 的响应（FR-BILL-008）：
// 只清 paused，保留 cooldown 与小时预算。
type BillingResumeResult struct {
	AccountID int64 `json:"accountId"`
	Resumed   bool  `json:"resumed"`
	Paused    bool  `json:"paused"`
}

// BillingOptionsResult 是 PUT /accounts/{id}/billing-options 的响应（FR-BILL-011）。
type BillingOptionsResult struct {
	AccountID int64 `json:"accountId"`
	PageSize  int   `json:"pageSize"`
}
