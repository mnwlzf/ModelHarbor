package domain

// Pricing audit answers one question: what did each upstream charge per token
// class for each model, and did that price move.
//
// Every number here is derived from the provider's own usage rows that were
// already reconciled into the local ledger (billing_pending, status "matched").
// A unit price is the provider's per-class cost divided by the tokens that cost
// pays for, per million tokens — the same arithmetic the provider's usage page
// shows ("输入单价 / 输出单价"). Prices are USD per million tokens and travel as
// decimal strings; a nil price means "cannot be derived from this row", never
// zero.
//
// The price is taken before the row's rate multiplier, because the multiplier is
// a group rate rather than the model's price. CurrentEffective multiplies the two
// so an operator can also read what a request really pays.

// PricingClass names one token class in API payloads.
const (
	PricingClassInput         = "input"
	PricingClassOutput        = "output"
	PricingClassCacheRead     = "cacheRead"
	PricingClassCacheCreation = "cacheCreation"
)

// Pricing directions. A class with a single price level is "flat". Two levels
// that never overlap in time are a price move ("up"/"down"); two levels that are
// in use at the same time are either a token-size tier ("tiered") or prices that
// coexist for the same kind of request ("mixed", e.g. peak and off-peak hours).
// Only "up" is a price increase by itself; the other multi-level states are
// reported so an operator can look, without claiming they are increases.
const (
	PricingDirectionFlat   = "flat"
	PricingDirectionUp     = "up"
	PricingDirectionDown   = "down"
	PricingDirectionTiered = "tiered"
	PricingDirectionMixed  = "mixed"
)

type PricingReport struct {
	Window      PricingWindow     `json:"window"`
	Totals      PricingTotals     `json:"totals"`
	Changes     []PricingChange   `json:"changes"`
	Upstreams   []PricingUpstream `json:"upstreams"`
	Models      []PricingModel    `json:"models"`
	GeneratedAt string            `json:"generatedAt"`
}

type PricingWindow struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Days     int    `json:"days"`
	TimeZone string `json:"timeZone"`
}

// PricingTotals counts rows and findings; it never sums money across upstreams,
// because a price is only meaningful next to the model and upstream it belongs to.
type PricingTotals struct {
	Rows          int `json:"rows"`
	Matched       int `json:"matched"`
	Priced        int `json:"priced"`
	Unpriced      int `json:"unpriced"`
	Pending       int `json:"pending"`
	Unknown       int `json:"unknown"`
	NotApplicable int `json:"notApplicable"`
	Models        int `json:"models"`
	Upstreams     int `json:"upstreams"`
	// Raises and Lowers count (upstream × class) price moves; MultiLevel counts the
	// classes with several price levels in use at once.
	Raises     int `json:"raises"`
	Lowers     int `json:"lowers"`
	MultiLevel int `json:"multiLevel"`
	// AbovePeers counts upstreams whose current price is above the cheapest
	// upstream for the same model; AboveConfigured those whose effective price is
	// above the price an operator configured locally for routing.
	AbovePeers      int `json:"abovePeers"`
	AboveConfigured int `json:"aboveConfigured"`
	RateChanges     int `json:"rateChanges"`
}

// PricingClass is one token class of one upstream for one model.
type PricingClass struct {
	Rows    int     `json:"rows"`
	Tokens  int64   `json:"tokens"`
	CostUSD *string `json:"costUsd"`
	// Weighted is the whole window: total cost over total tokens.
	Weighted *string `json:"weighted"`
	Min      *string `json:"min"`
	Max      *string `json:"max"`
	// Baseline is the price level that appeared first, Current the level that is
	// still in use at the end of the window.
	Baseline   *string `json:"baseline"`
	BaselineAt string  `json:"baselineAt"`
	Current    *string `json:"current"`
	CurrentAt  string  `json:"currentAt"`
	// CurrentEffective is Current times the rate multiplier of the rows it was
	// read from; it is nil when any of those rows has no multiplier.
	CurrentEffective *string `json:"currentEffective"`
	Levels           int     `json:"levels"`
	Direction        string  `json:"direction"`
	// Change is Current divided by Baseline.
	Change *string `json:"change"`
}

// PricingLevel is one distinct unit price of one class, with the span of rows it
// was read from. Token ranges matter: a higher price that only ever appears on
// much larger requests is a tier, not a price increase.
type PricingLevel struct {
	Class       string  `json:"class"`
	Price       *string `json:"price"`
	Min         *string `json:"min"`
	Max         *string `json:"max"`
	Effective   *string `json:"effective"`
	CostUSD     *string `json:"costUsd"`
	Rows        int     `json:"rows"`
	Tokens      int64   `json:"tokens"`
	FirstAt     string  `json:"firstAt"`
	LastAt      string  `json:"lastAt"`
	MinTokens   int64   `json:"minTokens"`
	MaxTokens   int64   `json:"maxTokens"`
	LongContext int     `json:"longContext"`
}

// PricingRate is the multiplier the provider applied to the rows of one upstream.
type PricingRate struct {
	Min     *string `json:"min"`
	Max     *string `json:"max"`
	Current *string `json:"current"`
	Changed bool    `json:"changed"`
}

// PricingPeer compares one upstream with the cheapest upstream of the same model.
type PricingPeer struct {
	Lowest         *string `json:"lowest"`
	LowestUpstream string  `json:"lowestUpstream"`
	Ratio          *string `json:"ratio"`
	Above          bool    `json:"above"`
}

// PricingConfigured is the price an operator entered for this key and upstream
// model in the routing settings. It is the final price per million tokens
// including the upstream multiplier, so it is only comparable with the effective
// price. Conflict means several channels price the same pair differently: then
// no price is claimed.
type PricingConfigured struct {
	Input       *string `json:"input"`
	Output      *string `json:"output"`
	CacheRead   *string `json:"cacheRead"`
	CacheWrite  *string `json:"cacheWrite"`
	ValidUntil  string  `json:"validUntil"`
	Expired     bool    `json:"expired"`
	Conflict    bool    `json:"conflict"`
	Channels    int     `json:"channels"`
	InputRatio  *string `json:"inputRatio"`
	OutputRatio *string `json:"outputRatio"`
}

// PricingUpstream is one (model × site × account × upstream key) with its price
// per token class.
type PricingUpstream struct {
	Model       string `json:"model"`
	SiteID      int64  `json:"siteId"`
	AccountID   int64  `json:"accountId"`
	TokenID     int64  `json:"tokenId"`
	SiteName    string `json:"siteName"`
	AccountName string `json:"accountName"`
	TokenName   string `json:"tokenName"`
	Rows        int    `json:"rows"`
	FirstAt     string `json:"firstAt"`
	LastAt      string `json:"lastAt"`

	Input         PricingClass `json:"input"`
	Output        PricingClass `json:"output"`
	CacheRead     PricingClass `json:"cacheRead"`
	CacheCreation PricingClass `json:"cacheCreation"`

	Rate       PricingRate        `json:"rate"`
	PeerInput  *PricingPeer       `json:"peerInput"`
	PeerOutput *PricingPeer       `json:"peerOutput"`
	Configured *PricingConfigured `json:"configured"`
	// Flags are raised, lowered, tiered, mixed, above_peers, above_configured and
	// rate_changed, in that order when present.
	Flags []string `json:"flags"`
}

// PricingModel summarises how far apart the upstreams of one model are.
type PricingModel struct {
	Model         string  `json:"model"`
	Upstreams     int     `json:"upstreams"`
	Rows          int     `json:"rows"`
	InputLowest   *string `json:"inputLowest"`
	InputHighest  *string `json:"inputHighest"`
	InputSpread   *string `json:"inputSpread"`
	OutputLowest  *string `json:"outputLowest"`
	OutputHighest *string `json:"outputHighest"`
	OutputSpread  *string `json:"outputSpread"`
	Raises        int     `json:"raises"`
}

// PricingChange is one price move of one class on one upstream.
type PricingChange struct {
	Model       string  `json:"model"`
	SiteID      int64   `json:"siteId"`
	AccountID   int64   `json:"accountId"`
	TokenID     int64   `json:"tokenId"`
	SiteName    string  `json:"siteName"`
	AccountName string  `json:"accountName"`
	TokenName   string  `json:"tokenName"`
	Class       string  `json:"class"`
	Direction   string  `json:"direction"`
	From        *string `json:"from"`
	To          *string `json:"to"`
	Ratio       *string `json:"ratio"`
	FromAt      string  `json:"fromAt"`
	ToAt        string  `json:"toAt"`
	RowsBefore  int     `json:"rowsBefore"`
	RowsAfter   int     `json:"rowsAfter"`
	TokensAfter int64   `json:"tokensAfter"`
	// LongContextAfter counts rows of the new level the provider billed at its
	// long-context tier.
	LongContextAfter int `json:"longContextAfter"`
}

// PricingRecord is one reconciled upstream log row with its unit prices.
type PricingRecord struct {
	RequestID string `json:"requestId"`
	Sequence  int    `json:"sequence"`
	Day       string `json:"day"`
	// OccurredAt is when the upstream call happened; MatchedAt when reconciliation
	// matched it.
	OccurredAt string `json:"occurredAt"`
	MatchedAt  string `json:"matchedAt"`
	Model      string `json:"model"`

	SiteID      int64  `json:"siteId"`
	AccountID   int64  `json:"accountId"`
	TokenID     int64  `json:"tokenId"`
	KeyID       int64  `json:"keyId"`
	SiteName    string `json:"siteName"`
	AccountName string `json:"accountName"`
	TokenName   string `json:"tokenName"`
	KeyName     string `json:"keyName"`

	Status     string  `json:"status"`
	CostSource string  `json:"costSource"`
	CostCheck  string  `json:"costCheck"`
	ActualUSD  *string `json:"actualUsd"`
	ListedUSD  *string `json:"listedUsd"`
	Rate       *string `json:"rateMultiplier"`

	Input         *int64 `json:"input"`
	Output        *int64 `json:"output"`
	CacheRead     *int64 `json:"cacheRead"`
	CacheCreation *int64 `json:"cacheCreation"`
	ImageInput    *int64 `json:"imageInput"`
	ImageOutput   *int64 `json:"imageOutput"`

	InputCostUSD         *string `json:"inputCostUsd"`
	OutputCostUSD        *string `json:"outputCostUsd"`
	CacheReadCostUSD     *string `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string `json:"cacheCreationCostUsd"`

	// Unit prices per million tokens. Input and output divide by text tokens
	// (the class total minus its image share), exactly like the provider's own
	// usage page; cache classes divide by their own tokens.
	InputPrice         *string `json:"inputPrice"`
	OutputPrice        *string `json:"outputPrice"`
	CacheReadPrice     *string `json:"cacheReadPrice"`
	CacheCreationPrice *string `json:"cacheCreationPrice"`
	// Effective prices are the unit prices times the row's rate multiplier.
	InputEffective  *string `json:"inputEffective"`
	OutputEffective *string `json:"outputEffective"`

	LongContext bool   `json:"longContext"`
	ServiceTier string `json:"serviceTier"`
	BillingMode string `json:"billingMode"`
}

type PricingRecordPage struct {
	Items    []PricingRecord `json:"items"`
	Total    int             `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"pageSize"`
}

// PricingSeries is the day-by-day price of one scope, with every price level it
// contains.
type PricingSeries struct {
	Window      PricingWindow  `json:"window"`
	Model       string         `json:"model"`
	SiteID      int64          `json:"siteId"`
	AccountID   int64          `json:"accountId"`
	TokenID     int64          `json:"tokenId"`
	SiteName    string         `json:"siteName"`
	AccountName string         `json:"accountName"`
	TokenName   string         `json:"tokenName"`
	Rows        int            `json:"rows"`
	Days        []PricingDay   `json:"days"`
	Levels      []PricingLevel `json:"levels"`
}

type PricingDay struct {
	Day           string          `json:"day"`
	Rows          int             `json:"rows"`
	Input         PricingDayClass `json:"input"`
	Output        PricingDayClass `json:"output"`
	CacheRead     PricingDayClass `json:"cacheRead"`
	CacheCreation PricingDayClass `json:"cacheCreation"`
	RateMin       *string         `json:"rateMin"`
	RateMax       *string         `json:"rateMax"`
	LongContext   int             `json:"longContext"`
}

type PricingDayClass struct {
	Rows    int     `json:"rows"`
	Tokens  int64   `json:"tokens"`
	CostUSD *string `json:"costUsd"`
	Price   *string `json:"price"`
	Min     *string `json:"min"`
	Max     *string `json:"max"`
}
