package domain

import "strings"

// All monetary amounts are integer micro-units in the operator's single configured
// accounting currency. Price fields are final prices, after group/FX conversion.
type KeyPolicy struct {
	FollowModelPool bool    `json:"followModelPool"`
	ID              int64   `json:"id"`
	Name            string  `json:"name"`
	Prefix          string  `json:"prefix"`
	Enabled         bool    `json:"enabled"`
	Revoked         bool    `json:"revoked"`
	ExpiresAt       string  `json:"expiresAt"`
	RouteIDs        []int64 `json:"routeIds"`
	SiteIDs         []int64 `json:"siteIds"`
	AccountIDs      []int64 `json:"accountIds"`
	TokenIDs        []int64 `json:"tokenIds"`
	// SourceRules admit sources by name (a site / account / upstream-key pattern)
	// in addition to the id lists above. They are what keeps a newly added key
	// usable without editing this policy; see KeyPolicy.AllowsSource.
	SourceRules     SourceRules `json:"sourceRules"`
	MinRate         *float64    `json:"minRate"`
	MaxRate         *float64    `json:"maxRate"`
	Strategy        string      `json:"strategy"`
	MaxRpm          int         `json:"maxRpm"`
	MaxInflight     int         `json:"maxInflight"`
	BudgetMicro     *int64      `json:"budgetMicro"`
	MaxRequestMicro *int64      `json:"maxRequestMicro"`
	CreatedAt       string      `json:"createdAt"`
	// Models is the legacy exact-name allow-list of a client key: the route names
	// the key may reach. An empty list means unrestricted, which is what every key
	// issued before this scope existed decodes to, so old policies stay valid.
	// New policies use Scope instead; see KeyPolicy.AllowsModel.
	Models []string `json:"models"`
	// Scope is the pattern-based model authorization. When nil the legacy Models
	// list decides, which keeps every stored policy readable without a migration.
	Scope *ModelScope `json:"scope,omitempty"`
	// Version guards a policy against last-write-wins: PUT must echo the version
	// it read. Zero means "unversioned" for policies written before the field.
	Version int `json:"version,omitempty"`
}

type TokenGatewaySettings struct {
	BillingMode        string   `json:"billingMode"` // balance, subscription, unknown
	BillingSource      string   `json:"billingSource"`
	GroupID            string   `json:"groupId"`
	GroupRate          *float64 `json:"groupRate"`
	EffectiveRate      *float64 `json:"effectiveRate"`
	ValidUntil         string   `json:"validUntil"`
	MaxAccountInflight int      `json:"maxAccountInflight"`
	MaxKeyInflight     int      `json:"maxKeyInflight"`
	// LogRate is the rate the provider actually applied to the latest matched
	// usage row of this key; LogRateAt is when that upstream call happened and
	// LogRateMatchedAt is when reconciliation matched the row. They are written
	// by billing reconciliation alone: a sync, an inspection and an operator
	// edit never produce or erase them, because only the provider's ledger can
	// report what was charged.
	LogRate          *float64 `json:"logRate,omitempty"`
	LogRateAt        string   `json:"logRateAt,omitempty"`
	LogRateMatchedAt string   `json:"logRateMatchedAt,omitempty"`
	// SnapshotRate is the rate the last management snapshot reports for the key's
	// group (per-user override, else group rate, raised to the peak multiplier
	// while peak pricing is on). It is the rate-window fallback when no fresh
	// ledger rate exists.
	SnapshotRate *float64 `json:"snapshotRate,omitempty"`
}

type ChannelGatewaySettings struct {
	Protocols            []string `json:"protocols"`
	ChannelID            int64    `json:"channelId"`
	Protocol             string   `json:"protocol"` // chat, messages, responses; no implicit conversion
	Weight               float64  `json:"weight"`
	InputPriceMicro      *int64   `json:"inputPriceMicro"` // per million uncached input tokens
	OutputPriceMicro     *int64   `json:"outputPriceMicro"`
	CacheReadPriceMicro  *int64   `json:"cacheReadPriceMicro"`
	CacheWritePriceMicro *int64   `json:"cacheWritePriceMicro"`
	PriceValidUntil      string   `json:"priceValidUntil"`
	PriceSource          string   `json:"priceSource"`
}

type RouteGatewaySettings struct {
	Version           int64                    `json:"version"`
	AllowConversion   bool                     `json:"allowConversion"`
	AllowContinuation bool                     `json:"allowContinuation"`
	MaxContextTokens  int64                    `json:"maxContextTokens"`
	Strategy          string                   `json:"strategy"`
	MaxAttempts       int                      `json:"maxAttempts"`
	TimeoutSeconds    int                      `json:"timeoutSeconds"`
	Channels          []ChannelGatewaySettings `json:"channels"`
}

type GatewayCandidate struct {
	Cooldowns        []GatewayCooldown `json:"cooldowns,omitempty"`
	UpstreamProtocol string            `json:"upstreamProtocol"`
	// Conversion is true when this candidate needs a protocol translator. Native
	// candidates are preferred before priority/cost ordering because a lower
	// fidelity path must never win merely due to its price.
	Conversion    bool                   `json:"conversion"`
	Pinned        bool                   `json:"pinned"`
	Channel       Channel                `json:"channel"`
	Settings      ChannelGatewaySettings `json:"settings"`
	TokenSettings TokenGatewaySettings   `json:"tokenSettings"`
	Eligible      bool                   `json:"eligible"`
	Reason        string                 `json:"reason"`
	Score         float64                `json:"score"`
	// WindowRate is the rate this candidate was judged against when the key has a
	// min/max window, and WindowRateSource says where it came from (log, snapshot
	// or effective). Both are part of the snapshot: a reader shows what decided
	// this request instead of recomputing it from numbers that have since moved.
	WindowRate       *float64 `json:"windowRate,omitempty"`
	WindowRateSource string   `json:"windowRateSource,omitempty"`
	// ImageRank orders the candidates of a request that carries inline images:
	// 2 means this exact (key, model, protocol) chain already carried one, 1 means
	// the same site proved it on another key, 0 means unverified. A fresh failure
	// is never a rank — the planner already applied it as eligibility — so a rank
	// can only ever reorder candidates that are otherwise equal.
	ImageRank     int     `json:"imageRank,omitempty"`
	ExpectedMicro *int64  `json:"expectedMicro"`
	ReserveMicro  *int64  `json:"reserveMicro"`
	SuccessRate   float64 `json:"successRate"`
	Samples       int     `json:"samples"`
	AverageTTFTMs float64 `json:"averageTtftMs"`
	Inflight      int     `json:"inflight"`
	CooldownUntil string  `json:"cooldownUntil"`
}

type GatewayCooldown struct {
	Scope  string `json:"scope"`
	Until  string `json:"until"`
	Reason string `json:"reason"`
}

type CooldownReset struct {
	ID        int64  `json:"id"`
	RouteID   int64  `json:"routeId"`
	ChannelID int64  `json:"channelId"`
	Scope     string `json:"scope"`
	Until     string `json:"until"`
	Reason    string `json:"reason"`
	ResetAt   string `json:"resetAt"`
}

type GatewayDecision struct {
	RequiredCapabilities []string           `json:"requiredCapabilities,omitempty"`
	RouteVersion         int64              `json:"routeVersion"`
	RouteID              int64              `json:"routeId"`
	Model                string             `json:"model"`
	Protocol             string             `json:"protocol"`
	Strategy             string             `json:"strategy"`
	CapturedAt           string             `json:"capturedAt"`
	Candidates           []GatewayCandidate `json:"candidates"`
	// RateBounds is the downstream key's effective-rate bounds as they stood when this
	// decision was made. It is part of the snapshot so that editing the key policy
	// later can never rewrite what an old request was judged against. The pointer is
	// always set by the planner (its fields are null when unbounded) and omitted on
	// records written before this snapshot existed: a reader must be able to tell
	// "no bounds at the time" from "not recorded", and must never fill the gap from
	// the key's current settings.
	RateBounds *RateBounds `json:"rateBounds,omitempty"`
	// Degraded marks the all-cooling fallback: no candidate was selectable and the
	// healthiest excluded one was admitted anyway. The durable attempt re-check
	// reads it to grant the same candidate the same exemption, and the response
	// surface reports it as a degraded fallback.
	Degraded bool `json:"degraded,omitempty"`
}

type RateBounds struct {
	Min *float64 `json:"min"`
	Max *float64 `json:"max"`
}

type Usage struct {
	Input      *int64 `json:"input"`
	Output     *int64 `json:"output"`
	CacheRead  *int64 `json:"cacheRead"`
	CacheWrite *int64 `json:"cacheWrite"`
	Source     string `json:"source"`
}

type ProxyRequest struct {
	LastAttempt   *RequestAttemptSummary `json:"lastAttempt,omitempty"`
	Decision      GatewayDecision        `json:"decision"`
	ID            string                 `json:"id"`
	KeyID         int64                  `json:"keyId"`
	KeyName       string                 `json:"keyName"`
	RouteID       int64                  `json:"routeId"`
	Model         string                 `json:"model"`
	Protocol      string                 `json:"protocol"`
	Stream        bool                   `json:"stream"`
	Status        string                 `json:"status"`
	HTTPStatus    int                    `json:"httpStatus"`
	ErrorCode     string                 `json:"errorCode"`
	StartedAt     string                 `json:"startedAt"`
	FinishedAt    string                 `json:"finishedAt"`
	DurationMs    int64                  `json:"durationMs"`
	AttemptCount  int                    `json:"attemptCount"`
	Usage         Usage                  `json:"usage"`
	Billing       UpstreamBilling        `json:"upstreamBilling"`
	CostMicro     *int64                 `json:"costMicro"`
	CostSource    string                 `json:"costSource"`
	ReservedMicro int64                  `json:"reservedMicro"`
	KeySnapshot   KeyPolicy              `json:"keySnapshot"`
	RouteSnapshot RouteGatewaySettings   `json:"routeSnapshot"`
}

// RequestAttemptSummary is computed for list responses from the persisted last
// attempt. It adds no duplicate stored logs or candidate/credential snapshots.
type RequestAttemptSummary struct {
	SiteName         string          `json:"siteName"`
	AccountName      string          `json:"accountName"`
	TokenName        string          `json:"tokenName"`
	UpstreamModel    string          `json:"upstreamModel"`
	UpstreamProtocol string          `json:"upstreamProtocol"`
	DurationMs       int64           `json:"durationMs"`
	TTFTMs           *int64          `json:"ttftMs"`
	Usage            Usage           `json:"usage"`
	Billing          UpstreamBilling `json:"upstreamBilling"`
}

type ProxyAttempt struct {
	ManagementEpoch         int64           `json:"managementEpoch"`
	UpstreamProtocol        string          `json:"upstreamProtocol"`
	RequestID               string          `json:"requestId"`
	Sequence                int             `json:"sequence"`
	SiteID                  int64           `json:"siteId"`
	AccountID               int64           `json:"accountId"`
	TokenID                 int64           `json:"tokenId"`
	ChannelID               int64           `json:"channelId"`
	SiteName                string          `json:"siteName"`
	AccountName             string          `json:"accountName"`
	TokenName               string          `json:"tokenName"`
	UpstreamModel           string          `json:"upstreamModel"`
	Protocol                string          `json:"protocol"`
	Status                  string          `json:"status"`
	HTTPStatus              int             `json:"httpStatus"`
	Reason                  string          `json:"reason"`
	StartedAt               string          `json:"startedAt"`
	FinishedAt              string          `json:"finishedAt"`
	DurationMs              int64           `json:"durationMs"`
	TTFTMs                  *int64          `json:"ttftMs"`
	UpstreamRequestID       string          `json:"upstreamRequestId"`
	UpstreamClientRequestID string          `json:"upstreamClientRequestId"`
	ResponseBytes           int64           `json:"responseBytes"`
	Usage                   Usage           `json:"usage"`
	Billing                 UpstreamBilling `json:"upstreamBilling"`
	CostMicro               *int64          `json:"costMicro"`
	CostSource              string          `json:"costSource"`
	Decision                GatewayDecision `json:"decision"`
}

// UpstreamBilling is an exact-ID reconciliation result from the provider's
// own usage ledger. USD amounts stay decimal strings to preserve source precision.
type UpstreamBilling struct {
	Status        string `json:"status"` // not_applicable, pending, matched, paused, expired
	Source        string `json:"source"` // sub2api_usage_log
	RequestID     string `json:"requestId"`
	MatchedAt     string `json:"matchedAt"`
	Input         *int64 `json:"input"`
	Output        *int64 `json:"output"`
	CacheRead     *int64 `json:"cacheRead"`
	CacheCreation *int64 `json:"cacheCreation"`
	// The provider prices each token class separately and multiplies the sum by
	// the row's rate. Keeping the split lets an operator reconcile a bill instead
	// of trusting one opaque total.
	InputCostUSD         *string `json:"inputCostUsd"`
	OutputCostUSD        *string `json:"outputCostUsd"`
	CacheReadCostUSD     *string `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string `json:"cacheCreationCostUsd"`
	ActualCostUSD        *string `json:"actualCostUsd"`
	ListedCostUSD        *string `json:"listedCostUsd"`
	RateMultiplier       *string `json:"rateMultiplier"`
	// CostCheck is ok, incomplete, components_mismatch or rate_mismatch; see
	// DeriveBillingCost.
	CostCheck      string `json:"costCheck"`
	QuotaUnits     *int64 `json:"quotaUnits"`
	CostSource     string `json:"costSource"` // actual_cost, rate_derived or quota_derived
	ReconcileError string `json:"reconcileError"`
	NextAttemptAt  string `json:"nextAttemptAt"`
	// Fields below only refine how a unit price is read; they never take part in
	// an amount or in the cost identities above, so a row written before they
	// existed simply lacks them and stays "unknown".
	//
	// ImageInput/ImageOutput are the image share of Input/Output. The provider
	// prices image tokens separately (image_input_cost / image_output_cost), so
	// the text price is the text cost over the text tokens, exactly like the
	// provider's own usage page computes it.
	ImageInput  *int64 `json:"imageInput,omitempty"`
	ImageOutput *int64 `json:"imageOutput,omitempty"`
	// LongContext marks a row the provider billed at its long-context tier,
	// ServiceTier its service tier (priority/flex/...) and BillingMode its
	// billing mode (token/image). They explain why one model on one key can
	// legitimately show more than one unit price.
	LongContext bool   `json:"longContext,omitempty"`
	ServiceTier string `json:"serviceTier,omitempty"`
	BillingMode string `json:"billingMode,omitempty"`
}

type BillingSyncAccount struct {
	CacheRecords      int    `json:"cacheRecords"`
	ScanningScopes    int    `json:"scanningScopes"`
	ApproximateScopes int    `json:"approximateScopes"`
	CheckpointAt      string `json:"checkpointAt"`
	AccountReads      int    `json:"accountReads"`
	OriginReads       int    `json:"originReads"`
	PageSize          int    `json:"pageSize"`
	SiteID            int64  `json:"siteId"`
	SiteName          string `json:"siteName"`
	AccountID         int64  `json:"accountId"`
	AccountName       string `json:"accountName"`
	Pending           int    `json:"pending"`
	Matched           int    `json:"matched"`
	Paused            int    `json:"paused"`
	LastPageAt        string `json:"lastPageAt"`
	NextAllowedAt     string `json:"nextAllowedAt"`
	CooldownUntil     string `json:"cooldownUntil"`
	LastError         string `json:"lastError"`
}

type Sub2APIUsageRecord struct {
	ID            int64
	RequestID     string
	Model         string
	CreatedAt     string
	Input         *int64
	Output        *int64
	CacheRead     *int64
	CacheCreation *int64
	// Per token class price as the provider charged it, plus the rate it applied
	// to reach ActualCostUSD from ListedCostUSD.
	InputCostUSD         *string
	OutputCostUSD        *string
	CacheReadCostUSD     *string
	CacheCreationCostUSD *string
	ActualCostUSD        *string
	ListedCostUSD        *string
	RateMultiplier       *string
	QuotaUnits           *int64
	RequestTimeMs        *int64
	// Optional facts that only refine a unit price (see UpstreamBilling).
	ImageInput  *int64
	ImageOutput *int64
	LongContext bool
	ServiceTier string
	BillingMode string
}

type RequestDetail struct {
	Request  ProxyRequest   `json:"request"`
	Attempts []ProxyAttempt `json:"attempts"`
}

// Correlation IDs come only from provider response metadata.
func ValidCorrelationID(id string) bool {
	if id == "" || len(id) > 200 || strings.TrimSpace(id) != id {
		return false
	}
	for _, r := range id {
		if r < 33 || r > 126 || r == ',' {
			return false
		}
	}
	return true
}
func Sub2APIBillingRequestID(clientID string) string {
	if !ValidCorrelationID(clientID) {
		return ""
	}
	return "client:" + clientID
}

type RequestPage struct {
	Items    []ProxyRequest `json:"items"`
	Total    int            `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
}

// RequestSummaryBucket is one row of a distribution over the filtered requests
// (a status, a reason code or a model). Name is the raw identifier, never a
// translated label: the console owns the wording, the store owns the counting.
type RequestSummaryBucket struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// RequestSummaryPercentiles describes the latency shape of the finished
// requests in the window. Sampled says how many rows produced the numbers, so a
// P95 over three requests can be recognised as noise instead of a trend.
type RequestSummaryPercentiles struct {
	P50     int64 `json:"p50"`
	P95     int64 `json:"p95"`
	Max     int64 `json:"max"`
	Sampled int   `json:"sampled"`
}

// RequestSummaryUsage totals only what upstreams actually reported. Reported
// says how many requests contributed tokens; the difference to Total is the
// number of requests whose usage is unknown, which must never be shown as zero.
type RequestSummaryUsage struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cacheRead"`
	CacheCreation int64 `json:"cacheCreation"`
	Reported      int   `json:"reported"`
}

// RequestSummary is the answer to "how did the traffic in this window behave"
// for exactly the same filter the list uses. It deliberately carries raw counts
// and instants-free numbers only: the console derives success rates and labels,
// so there is one place where a status counts as OK and one place where it
// counts as failed.
type RequestSummary struct {
	Total      int                       `json:"total"`
	Switched   int                       `json:"switched"`
	ByStatus   []RequestSummaryBucket    `json:"byStatus"`
	Reasons    []RequestSummaryBucket    `json:"reasons"`
	Models     []RequestSummaryBucket    `json:"models"`
	DurationMs RequestSummaryPercentiles `json:"durationMs"`
	Usage      RequestSummaryUsage       `json:"usage"`
}
