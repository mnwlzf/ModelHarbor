package domain

// ConsumptionReport describes the provider's own usage ledger after exact-ID
// reconciliation. Amounts are decimal strings because the provider reports USD
// with more precision than float64 can carry. A nil amount means "unknown" and
// is never presented as zero.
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

type ConsumptionWindow struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Days     int    `json:"days"`
	TimeZone string `json:"timeZone"`
}

// ConsumptionProbeSpend is the probe slice of a window. Probes are real billable
// upstream calls, but they belong to no downstream request and never enter the
// pending/unknown state machine, so their money is added on top of the business
// ledger while Requests/Matched/Pending keep describing business traffic only.
// Unpriced counts probes whose provider amount was never matched: they consumed
// tokens, yet no USD figure exists, so they must not read as zero.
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

// ConsumptionTotals only sums rows whose provider amount is known. Pending and
// unreconcilable attempts are counted separately so a page can show coverage
// instead of silently reporting a lower spend. ActualUSD/ListedUSD stay
// business-only; Combined* adds Probe so the headline figure matches what the
// provider actually billed.
type ConsumptionTotals struct {
	ActualUSD            *string               `json:"actualUsd"`
	ListedUSD            *string               `json:"listedUsd"`
	CombinedActualUSD    *string               `json:"combinedActualUsd"`
	CombinedListedUSD    *string               `json:"combinedListedUsd"`
	Probe                ConsumptionProbeSpend `json:"probe"`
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
}

// ConsumptionDay keeps a row for every day in the window so a trend never
// invents a zero for a day without a completed sweep.
type ConsumptionDay struct {
	Day                  string                `json:"day"`
	ActualUSD            *string               `json:"actualUsd"`
	ListedUSD            *string               `json:"listedUsd"`
	CombinedActualUSD    *string               `json:"combinedActualUsd"`
	CombinedListedUSD    *string               `json:"combinedListedUsd"`
	Probe                ConsumptionProbeSpend `json:"probe"`
	InputCostUSD         *string               `json:"inputCostUsd"`
	OutputCostUSD        *string               `json:"outputCostUsd"`
	CacheReadCostUSD     *string               `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string               `json:"cacheCreationCostUsd"`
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
	State                string                `json:"state"` // complete, partial, today, empty
}

// ConsumptionGroup is one aggregation dimension. Matched is the number of
// provider log rows (the billable unit); distinct downstream requests are only
// reported for the window and day totals to keep aggregation memory bounded.
type ConsumptionGroup struct {
	ActualUSD            *string               `json:"actualUsd"`
	ListedUSD            *string               `json:"listedUsd"`
	CombinedActualUSD    *string               `json:"combinedActualUsd"`
	CombinedListedUSD    *string               `json:"combinedListedUsd"`
	Probe                ConsumptionProbeSpend `json:"probe"`
	InputCostUSD         *string               `json:"inputCostUsd"`
	OutputCostUSD        *string               `json:"outputCostUsd"`
	CacheReadCostUSD     *string               `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string               `json:"cacheCreationCostUsd"`
	Kind                 string                `json:"kind"`
	Name                 string                `json:"name"`
	Detail               string                `json:"detail"`
	ID                   int64                 `json:"id"`
	SiteID               int64                 `json:"siteId"`
	AccountID            int64                 `json:"accountId"`
	TokenID              int64                 `json:"tokenId"`
	KeyID                int64                 `json:"keyId"`
	Matched              int                   `json:"matched"`
	QuotaDerived         int                   `json:"quotaDerived"`
	Pending              int                   `json:"pending"`
	Unknown              int                   `json:"unknown"`
	NotApplicable        int                   `json:"notApplicable"`
	Input                int64                 `json:"input"`
	Output               int64                 `json:"output"`
	CacheRead            int64                 `json:"cacheRead"`
	CacheCreation        int64                 `json:"cacheCreation"`
}

// ConsumptionFreshness is read from persisted collection state only; opening
// the page never calls the provider.
type ConsumptionFreshness struct {
	LastMatchedAt    string `json:"lastMatchedAt"`
	LastCollectionAt string `json:"lastCollectionAt"`
	OldestPendingAt  string `json:"oldestPendingAt"`
	NextAttemptAt    string `json:"nextAttemptAt"`
	Pending          int    `json:"pending"`
	PausedAccounts   int    `json:"pausedAccounts"`
	TargetSeconds    int    `json:"targetSeconds"`
}

type ConsumptionRecord struct {
	ActualUSD            *string `json:"actualUsd"`
	ListedUSD            *string `json:"listedUsd"`
	InputCostUSD         *string `json:"inputCostUsd"`
	OutputCostUSD        *string `json:"outputCostUsd"`
	CacheReadCostUSD     *string `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string `json:"cacheCreationCostUsd"`
	RateMultiplier       *string `json:"rateMultiplier"`
	CostCheck            string  `json:"costCheck"`
	QuotaUnits           *int64  `json:"quotaUnits"`
	Input                *int64  `json:"input"`
	Output               *int64  `json:"output"`
	CacheRead            *int64  `json:"cacheRead"`
	CacheCreation        *int64  `json:"cacheCreation"`
	RequestID            string  `json:"requestId"`
	Day                  string  `json:"day"`
	MatchedAt            string  `json:"matchedAt"`
	Model                string  `json:"model"`
	SiteName             string  `json:"siteName"`
	AccountName          string  `json:"accountName"`
	TokenName            string  `json:"tokenName"`
	KeyName              string  `json:"keyName"`
	Status               string  `json:"status"`
	CostSource           string  `json:"costSource"`
	SiteID               int64   `json:"siteId"`
	AccountID            int64   `json:"accountId"`
	TokenID              int64   `json:"tokenId"`
	KeyID                int64   `json:"keyId"`
	Sequence             int     `json:"sequence"`
}

type ConsumptionRecordPage struct {
	Items    []ConsumptionRecord `json:"items"`
	Total    int                 `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"pageSize"`
}
