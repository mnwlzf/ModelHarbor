package domain

type Site struct {
	SiteOptions
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	Platform     string   `json:"platform"`
	BaseURL      string   `json:"baseUrl"`
	Enabled      bool     `json:"enabled"`
	AccountCount int      `json:"accountCount"`
	KeyCount     int      `json:"keyCount"`
	Balance      *float64 `json:"balance"`
	// BalanceSyncedAt / BalanceAccounts 说明「总余额」是什么时候、由多少个账号得来的：
	// 余额合计只能和其中**最旧**的一次快照一样新，所以时间取最早的那个。
	BalanceSyncedAt string   `json:"balanceSyncedAt"`
	BalanceAccounts int      `json:"balanceAccounts"`
	TodayCost       *float64 `json:"todayCost"`
	TodayCostPartly bool     `json:"todayCostPartial"`
	CreatedAt       string   `json:"createdAt"`
}

type Account struct {
	ID                 int64    `json:"id"`
	SiteID             int64    `json:"siteId"`
	Name               string   `json:"name"`
	Enabled            bool     `json:"enabled"`
	HasManagementToken bool     `json:"hasManagementToken"`
	KeyCount           int      `json:"keyCount"`
	Balance            *float64 `json:"balance"`
	TodayCost          *float64 `json:"todayCost"`
	CostSyncedAt       string   `json:"costSyncedAt"`
	CreatedAt          string   `json:"createdAt"`
}

type AccountToken struct {
	ID            int64    `json:"id"`
	AccountID     int64    `json:"accountId"`
	Name          string   `json:"name"`
	Enabled       bool     `json:"enabled"`
	IsDefault     bool     `json:"isDefault"`
	HasKey        bool     `json:"hasKey"`
	SecretHint    string   `json:"secretHint"`
	SiteName      string   `json:"siteName"`
	GroupID       *int64   `json:"groupId"`
	GroupName     string   `json:"groupName"`
	GroupPlatform string   `json:"groupPlatform"`
	GroupRate     *float64 `json:"groupRate"`
	// Rates that decide whether a downstream key's rate window admits this key:
	// the latest matched provider ledger row (with the time of that call and the
	// time reconciliation matched it), the rate the last snapshot reports for the
	// key's group, and whether the two disagree.
	LogRate          *float64 `json:"logRate"`
	LogRateAt        string   `json:"logRateAt"`
	LogRateMatchedAt string   `json:"logRateMatchedAt"`
	SnapshotRate     *float64 `json:"snapshotRate"`
	RateDrift        bool     `json:"rateDrift"`
	UpstreamID       int64    `json:"upstreamId"`
	// Upstream facts come from the last management snapshot only; they are never
	// fetched live, and an empty UpstreamStatus means "not synced yet" rather
	// than "healthy".
	UpstreamStatus    string   `json:"upstreamStatus"`
	UpstreamExpiresAt string   `json:"upstreamExpiresAt"`
	Quota             *float64 `json:"quota"`
	QuotaUsed         *float64 `json:"quotaUsed"`
	UpstreamSyncedAt  string   `json:"upstreamSyncedAt"`
	UpdatedAt         string   `json:"updatedAt"`
	CreatedAt         string   `json:"createdAt"`
}

type Channel struct {
	VerifiedProtocols []string `json:"verifiedProtocols,omitempty"`
	AutoManaged       bool     `json:"autoManaged"`
	Disabled          bool     `json:"disabled"`
	Position          int      `json:"position"`
	ID                int64    `json:"id"`
	TokenID           int64    `json:"tokenId"`
	AccountID         int64    `json:"accountId"`
	SiteID            int64    `json:"siteId"`
	SiteName          string   `json:"siteName"`
	AccountName       string   `json:"accountName"`
	TokenName         string   `json:"tokenName"`
	Platform          string   `json:"platform"`
	SiteEnabled       bool     `json:"siteEnabled"`
	AccountEnabled    bool     `json:"accountEnabled"`
	TokenEnabled      bool     `json:"tokenEnabled"`
	HasKey            bool     `json:"hasKey"`
	ModelDisabled     bool     `json:"modelDisabled"`
	UpstreamModel     string   `json:"upstreamModel"`
	Priority          int      `json:"priority"`
}

type Route struct {
	Managed  bool                  `json:"managed"`
	Version  int64                 `json:"version"`
	Gateway  *RouteGatewaySettings `json:"-"`
	ID       int64                 `json:"id"`
	Name     string                `json:"name"`
	Strategy string                `json:"strategy"`
	Enabled  bool                  `json:"enabled"`
	Channels []Channel             `json:"channels"`
}

type TokenModel struct {
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
}

type Candidate struct {
	TokenID       int64  `json:"tokenId"`
	AccountID     int64  `json:"accountId"`
	SiteID        int64  `json:"siteId"`
	SiteName      string `json:"siteName"`
	AccountName   string `json:"accountName"`
	TokenName     string `json:"tokenName"`
	Platform      string `json:"platform"`
	UpstreamModel string `json:"upstreamModel"`
	Priority      int    `json:"priority"`
	Eligible      bool   `json:"eligible"`
	Reason        string `json:"reason"`
}

type Decision struct {
	RouteID    int64       `json:"routeId"`
	Model      string      `json:"model"`
	Strategy   string      `json:"strategy"`
	Candidates []Candidate `json:"candidates"`
}
