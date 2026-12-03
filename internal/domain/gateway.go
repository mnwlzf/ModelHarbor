package domain

// All monetary amounts are integer micro-units in the operator's single configured
// accounting currency. Price fields are final prices, after group/FX conversion.
type KeyPolicy struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Prefix          string   `json:"prefix"`
	Enabled         bool     `json:"enabled"`
	Revoked         bool     `json:"revoked"`
	ExpiresAt       string   `json:"expiresAt"`
	RouteIDs        []int64  `json:"routeIds"`
	SiteIDs         []int64  `json:"siteIds"`
	AccountIDs      []int64  `json:"accountIds"`
	TokenIDs        []int64  `json:"tokenIds"`
	MinRate         *float64 `json:"minRate"`
	MaxRate         *float64 `json:"maxRate"`
	Strategy        string   `json:"strategy"`
	MaxRpm          int      `json:"maxRpm"`
	MaxInflight     int      `json:"maxInflight"`
	BudgetMicro     *int64   `json:"budgetMicro"`
	MaxRequestMicro *int64   `json:"maxRequestMicro"`
	CreatedAt       string   `json:"createdAt"`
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
	Strategy       string                   `json:"strategy"`
	MaxAttempts    int                      `json:"maxAttempts"`
	TimeoutSeconds int                      `json:"timeoutSeconds"`
	Channels       []ChannelGatewaySettings `json:"channels"`
}

type GatewayCandidate struct {
	Channel       Channel                `json:"channel"`
	Settings      ChannelGatewaySettings `json:"settings"`
	TokenSettings TokenGatewaySettings   `json:"tokenSettings"`
	Eligible      bool                   `json:"eligible"`
	Reason        string                 `json:"reason"`
	Score         float64                `json:"score"`
	ExpectedMicro *int64                 `json:"expectedMicro"`
	ReserveMicro  *int64                 `json:"reserveMicro"`
	SuccessRate   float64                `json:"successRate"`
	Samples       int                    `json:"samples"`
	AverageTTFTMs float64                `json:"averageTtftMs"`
	Inflight      int                    `json:"inflight"`
	CooldownUntil string                 `json:"cooldownUntil"`
}

type GatewayDecision struct {
	RouteID    int64              `json:"routeId"`
	Model      string             `json:"model"`
	Protocol   string             `json:"protocol"`
	Strategy   string             `json:"strategy"`
	CapturedAt string             `json:"capturedAt"`
	Candidates []GatewayCandidate `json:"candidates"`
}

type Usage struct {
	Input      *int64 `json:"input"`
	Output     *int64 `json:"output"`
	CacheRead  *int64 `json:"cacheRead"`
	CacheWrite *int64 `json:"cacheWrite"`
	Source     string `json:"source"`
}

type ProxyRequest struct {
	Decision      GatewayDecision      `json:"decision"`
	ID            string               `json:"id"`
	KeyID         int64                `json:"keyId"`
	KeyName       string               `json:"keyName"`
	RouteID       int64                `json:"routeId"`
	Model         string               `json:"model"`
	Protocol      string               `json:"protocol"`
	Stream        bool                 `json:"stream"`
	Status        string               `json:"status"`
	HTTPStatus    int                  `json:"httpStatus"`
	ErrorCode     string               `json:"errorCode"`
	StartedAt     string               `json:"startedAt"`
	FinishedAt    string               `json:"finishedAt"`
	DurationMs    int64                `json:"durationMs"`
	AttemptCount  int                  `json:"attemptCount"`
	Usage         Usage                `json:"usage"`
	CostMicro     *int64               `json:"costMicro"`
	CostSource    string               `json:"costSource"`
	ReservedMicro int64                `json:"reservedMicro"`
	KeySnapshot   KeyPolicy            `json:"keySnapshot"`
	RouteSnapshot RouteGatewaySettings `json:"routeSnapshot"`
}

type ProxyAttempt struct {
	RequestID         string          `json:"requestId"`
	Sequence          int             `json:"sequence"`
	SiteID            int64           `json:"siteId"`
	AccountID         int64           `json:"accountId"`
	TokenID           int64           `json:"tokenId"`
	ChannelID         int64           `json:"channelId"`
	SiteName          string          `json:"siteName"`
	AccountName       string          `json:"accountName"`
	TokenName         string          `json:"tokenName"`
	UpstreamModel     string          `json:"upstreamModel"`
	Protocol          string          `json:"protocol"`
	Status            string          `json:"status"`
	HTTPStatus        int             `json:"httpStatus"`
	Reason            string          `json:"reason"`
	StartedAt         string          `json:"startedAt"`
	FinishedAt        string          `json:"finishedAt"`
	DurationMs        int64           `json:"durationMs"`
	TTFTMs            *int64          `json:"ttftMs"`
	UpstreamRequestID string          `json:"upstreamRequestId"`
	ResponseBytes     int64           `json:"responseBytes"`
	Usage             Usage           `json:"usage"`
	CostMicro         *int64          `json:"costMicro"`
	CostSource        string          `json:"costSource"`
	Decision          GatewayDecision `json:"decision"`
}

type RequestDetail struct {
	Request  ProxyRequest   `json:"request"`
	Attempts []ProxyAttempt `json:"attempts"`
}
type RequestPage struct {
	Items    []ProxyRequest `json:"items"`
	Total    int            `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
}
