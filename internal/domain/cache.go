package domain

// CacheReport is the cache-and-reuse view of the reconciled provider ledger.
//
// It answers a different question than ConsumptionReport: not "how much did this
// cost" but "how much of the prompt side was served from cache, what did the
// cache classes themselves cost, and what did caching save compared with paying
// the provider's own input price for the same tokens". The data source is the
// same `billing_pending` ledger, so the two pages can be compared row by row.
//
// Token classes follow the provider's own separation (Sub2API input / cache_read
// / cache_creation); they are mutually exclusive, and output is reported apart
// because it is never part of the cache denominator.
type CacheReport struct {
	Window      ConsumptionWindow    `json:"window"`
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

// CacheStats is one scope's cache picture. Every amount is a decimal string
// because provider USD keeps more precision than float64; nil means the provider
// did not report that class, and is never rendered as a zero.
//
// The hit rate is deliberately not stored here. It is the ratio of two integers
// the page already has (CacheRead / Prompt), so it has one definition instead of
// a float that can disagree with the counts it is drawn from.
type CacheStats struct {
	// Matched counts settled ledger rows that carry a provider amount; Unpriced
	// counts settled rows the provider billed without an amount. Both still
	// contribute their reported tokens. Pending and Unknown are rows the ledger
	// has not settled yet and contribute nothing, which is why the page states
	// coverage instead of silently reporting a lower total.
	Matched       int `json:"matched"`
	Unpriced      int `json:"unpriced"`
	Pending       int `json:"pending"`
	Unknown       int `json:"unknown"`
	NotApplicable int `json:"notApplicable"`
	// Unreported counts settled rows that did not report all three prompt-side
	// classes. Their known tokens still count, but the page names them so a
	// partially reported row is not read as a genuine zero.
	Unreported int `json:"unreported"`

	Input         int64 `json:"input"`
	CacheRead     int64 `json:"cacheRead"`
	CacheCreation int64 `json:"cacheCreation"`
	Output        int64 `json:"output"`
	// Prompt is Input + CacheRead + CacheCreation: the cache denominator.
	Prompt int64 `json:"prompt"`

	InputCostUSD         *string `json:"inputCostUsd"`
	OutputCostUSD        *string `json:"outputCostUsd"`
	CacheReadCostUSD     *string `json:"cacheReadCostUsd"`
	CacheCreationCostUSD *string `json:"cacheCreationCostUsd"`
	// CacheCostUSD is CacheReadCostUSD + CacheCreationCostUSD, nil when neither
	// class was priced.
	CacheCostUSD  *string `json:"cacheCostUsd"`
	ListedCostUSD *string `json:"listedCostUsd"`

	// Savings are computed per settled row from that row's own reported input
	// unit price (inputCost / input), so they compare the cache classes against
	// the provider's own price for the same call instead of a local price table.
	// They are expressed in pre-rate (listed) USD because the cost components are
	// listed costs; multiplying by the row rate would need a second per-row sum.
	//
	// GrossSavedUSD = reads priced as input − reads actually charged.
	// WritePremiumUSD = writes actually charged − writes priced as input (the
	// extra the provider charges for creating cache instead of sending input).
	// NetSavedUSD = GrossSavedUSD − WritePremiumUSD; it is legitimately negative
	// when writes outweigh hits, and the page must say so instead of clamping.
	GrossSavedUSD   *string `json:"grossSavedUsd"`
	WritePremiumUSD *string `json:"writePremiumUsd"`
	NetSavedUSD     *string `json:"netSavedUsd"`
	// SavingsRows counts the settled rows that carried both an input price and
	// both cache costs, i.e. the rows the three sums above are built from.
	SavingsRows int `json:"savingsRows"`
}

// CacheDay keeps a row for every day in the window so a trend draws a gap
// instead of a zero for a day with no settled ledger row. State uses the same
// vocabulary as ConsumptionDay: settled, partial, today, empty.
type CacheDay struct {
	CacheStats
	Day   string `json:"day"`
	State string `json:"state"`
}

// CacheGroup is one aggregation dimension (site, account, upstream key,
// downstream key or model). Detail carries the parent names shown under the
// label, and the four ids let the page filter by any dimension without a second
// lookup.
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
