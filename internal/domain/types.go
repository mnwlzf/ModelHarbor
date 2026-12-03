package domain

type Site struct {
	SiteOptions
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Platform     string `json:"platform"`
	BaseURL      string `json:"baseUrl"`
	Enabled      bool   `json:"enabled"`
	AccountCount int    `json:"accountCount"`
	KeyCount     int    `json:"keyCount"`
	CreatedAt    string `json:"createdAt"`
}

type Account struct {
	ID                 int64  `json:"id"`
	SiteID             int64  `json:"siteId"`
	Name               string `json:"name"`
	Enabled            bool   `json:"enabled"`
	HasManagementToken bool   `json:"hasManagementToken"`
	KeyCount           int    `json:"keyCount"`
	CreatedAt          string `json:"createdAt"`
}

type AccountToken struct {
	ID        int64  `json:"id"`
	AccountID int64  `json:"accountId"`
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	IsDefault bool   `json:"isDefault"`
	HasKey    bool   `json:"hasKey"`
	CreatedAt string `json:"createdAt"`
}

type Channel struct {
	ID             int64  `json:"id"`
	TokenID        int64  `json:"tokenId"`
	AccountID      int64  `json:"accountId"`
	SiteID         int64  `json:"siteId"`
	SiteName       string `json:"siteName"`
	AccountName    string `json:"accountName"`
	TokenName      string `json:"tokenName"`
	Platform       string `json:"platform"`
	SiteEnabled    bool   `json:"siteEnabled"`
	AccountEnabled bool   `json:"accountEnabled"`
	TokenEnabled   bool   `json:"tokenEnabled"`
	HasKey         bool   `json:"hasKey"`
	ModelDisabled  bool   `json:"modelDisabled"`
	UpstreamModel  string `json:"upstreamModel"`
	Priority       int    `json:"priority"`
}

type Route struct {
	ID       int64     `json:"id"`
	Name     string    `json:"name"`
	Strategy string    `json:"strategy"`
	Enabled  bool      `json:"enabled"`
	Channels []Channel `json:"channels"`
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
